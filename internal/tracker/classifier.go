package tracker

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"

	"github.com/Fantomas7501/NetLoad/internal/capture"
)

// Direction identifies how a packet relates to the local network and the Internet.
type Direction uint8

const (
	DirIgnore Direction = iota
	DirInternetUpload
	DirInternetDownload
	DirLocalLAN
)

// Classification holds the resolved local asset identity and remote peer for one packet.
type Classification struct {
	Direction  Direction
	AssetID    string
	LocalMAC   string
	LocalIP    netip.Addr
	VLANID     uint16
	RemoteIP   netip.Addr
	RemotePort uint16
	Proto      uint8
}

// Classifier distinguishes Local vs. Internet IPs and attributes traffic to LAN assets
// across VLANs, handling both L2 switch SPAN/trunk ports and L3 routed uplinks.
type Classifier struct {
	localPrefixes []netip.Prefix
	identityMode  string
	gatewayMACs   map[string]bool

	mu          sync.RWMutex
	macIPs      map[string]map[netip.Addr]struct{} // mac@vlan -> observed local IPs
	detectedGW  map[string]bool                    // auto-detected router/gateway MACs
}

// NewClassifier creates a Classifier from local CIDR strings, gateway MACs, and identity mode.
func NewClassifier(localCIDRs []string, gatewayMACs []string, identityMode string) (*Classifier, error) {
	prefixes := make([]netip.Prefix, 0, len(localCIDRs))
	for _, s := range localCIDRs {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("parse local CIDR %q: %w", s, err)
		}
		prefixes = append(prefixes, p.Masked())
	}

	gw := make(map[string]bool, len(gatewayMACs))
	for _, m := range gatewayMACs {
		gw[strings.ToLower(strings.TrimSpace(m))] = true
	}

	return &Classifier{
		localPrefixes: prefixes,
		identityMode:  identityMode,
		gatewayMACs:   gw,
		macIPs:        make(map[string]map[netip.Addr]struct{}),
		detectedGW:    make(map[string]bool),
	}, nil
}

// IsLocal reports whether addr belongs to any configured local/private/link-local subnet.
func (c *Classifier) IsLocal(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range c.localPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// IsInternet reports whether addr is a routable public Internet unicast address.
func (c *Classifier) IsInternet(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsLoopback() || addr.IsMulticast() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
		return false
	}
	return !c.IsLocal(addr)
}

// Classify inspects a parsed PacketMeta and returns its direction and local device identity.
func (c *Classifier) Classify(pkt capture.PacketMeta) Classification {
	if pkt.IsARP || !pkt.SrcIP.IsValid() || !pkt.DstIP.IsValid() {
		return Classification{Direction: DirIgnore}
	}

	srcLocal := c.IsLocal(pkt.SrcIP)
	dstLocal := c.IsLocal(pkt.DstIP)
	srcInet := !srcLocal && c.IsInternet(pkt.SrcIP)
	dstInet := !dstLocal && c.IsInternet(pkt.DstIP)

	var res Classification
	res.VLANID = pkt.VLANID
	res.Proto = pkt.Proto

	switch {
	case srcLocal && dstInet:
		res.Direction = DirInternetUpload
		res.LocalIP = pkt.SrcIP.Unmap()
		res.RemoteIP = pkt.DstIP.Unmap()
		res.RemotePort = pkt.DstPort
		if pkt.HasMAC && !isZeroOrBroadcastMAC(pkt.SrcMAC) {
			res.LocalMAC = formatMAC(pkt.SrcMAC)
		}
		res.AssetID = c.resolveAssetID(res.LocalMAC, res.LocalIP, pkt.VLANID)
		return res

	case srcInet && dstLocal:
		res.Direction = DirInternetDownload
		res.LocalIP = pkt.DstIP.Unmap()
		res.RemoteIP = pkt.SrcIP.Unmap()
		res.RemotePort = pkt.SrcPort
		if pkt.HasMAC && !isZeroOrBroadcastMAC(pkt.DstMAC) {
			res.LocalMAC = formatMAC(pkt.DstMAC)
		}
		res.AssetID = c.resolveAssetID(res.LocalMAC, res.LocalIP, pkt.VLANID)
		return res

	case srcLocal && dstLocal:
		// Ignore broadcast/multicast noise on LAN
		if pkt.DstIP.IsMulticast() || pkt.SrcIP.IsUnspecified() {
			return Classification{Direction: DirIgnore}
		}
		res.Direction = DirLocalLAN
		res.LocalIP = pkt.SrcIP.Unmap()
		res.RemoteIP = pkt.DstIP.Unmap()
		if pkt.HasMAC && !isZeroOrBroadcastMAC(pkt.SrcMAC) {
			res.LocalMAC = formatMAC(pkt.SrcMAC)
		}
		res.AssetID = c.resolveAssetID(res.LocalMAC, res.LocalIP, pkt.VLANID)
		return res

	default:
		return Classification{Direction: DirIgnore}
	}
}

func (c *Classifier) resolveAssetID(mac string, ip netip.Addr, vlan uint16) string {
	if c.identityMode == "ip-vlan" || mac == "" {
		return fmt.Sprintf("ip:%s@v%d", ip.String(), vlan)
	}
	if c.gatewayMACs[mac] {
		return fmt.Sprintf("ip:%s@v%d", ip.String(), vlan)
	}
	if c.identityMode == "auto" {
		if c.isDetectedGateway(mac, ip, vlan) {
			return fmt.Sprintf("ip:%s@v%d", ip.String(), vlan)
		}
	}
	return fmt.Sprintf("mac:%s@v%d", mac, vlan)
}

func (c *Classifier) isDetectedGateway(mac string, ip netip.Addr, vlan uint16) bool {
	key := fmt.Sprintf("%s@%d", mac, vlan)
	c.mu.RLock()
	if c.detectedGW[key] {
		c.mu.RUnlock()
		return true
	}
	if ips, ok := c.macIPs[key]; ok {
		if _, seen := ips[ip]; seen {
			c.mu.RUnlock()
			return false
		}
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.detectedGW[key] {
		return true
	}
	ips, ok := c.macIPs[key]
	if !ok {
		ips = make(map[netip.Addr]struct{}, 4)
		c.macIPs[key] = ips
	}
	ips[ip] = struct{}{}
	// If a single MAC originates >5 distinct local IPs on the same VLAN, it is a routed L3 hop/gateway.
	if len(ips) > 5 {
		c.detectedGW[key] = true
		delete(c.macIPs, key)
		return true
	}
	return false
}

func formatMAC(m [6]byte) string {
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", m[0], m[1], m[2], m[3], m[4], m[5])
}

func isZeroOrBroadcastMAC(m [6]byte) bool {
	if m == [6]byte{0, 0, 0, 0, 0, 0} || m == [6]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff} {
		return true
	}
	// Multicast MAC (LSB of first octet = 1)
	return (m[0] & 0x01) != 0
}
