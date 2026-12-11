package capture

import (
	"encoding/binary"
	"net/netip"
	"time"
)

const (
	EtherTypeIPv4  uint16 = 0x0800
	EtherTypeARP   uint16 = 0x0806
	EtherType8021Q uint16 = 0x8100
	EtherTypeIPv6  uint16 = 0x86DD
	EtherTypeQinQ  uint16 = 0x88A8
	EtherType9100  uint16 = 0x9100

	ProtoICMP   uint8 = 1
	ProtoTCP    uint8 = 6
	ProtoUDP    uint8 = 17
	ProtoICMPv6 uint8 = 58
)

// PacketMeta represents parsed L2/L3/L4 metadata extracted from a captured frame.
type PacketMeta struct {
	Timestamp     time.Time
	Interface     string
	Length        uint64 // Full on-wire byte length (preferring original length when truncated)
	SrcMAC        [6]byte
	DstMAC        [6]byte
	HasMAC        bool
	VLANID        uint16 // Effective VLAN ID (0 = untagged / native)
	OuterVLANID   uint16 // Outer S-TAG for 802.1ad QinQ frames (0 if single/untagged)
	HasVLANTag    bool
	EtherType     uint16
	SrcIP         netip.Addr
	DstIP         netip.Addr
	Proto         uint8
	SrcPort       uint16
	DstPort       uint16
	DHCPHostname  string // Snooped from DHCP Option 12 if present
	DHCPClientMAC [6]byte
	IsARP         bool
	ARPSenderIP   netip.Addr
	ARPSenderMAC  [6]byte
}

// ParseEthernetFrame parses an L2 Ethernet frame (including 802.1Q / 802.1ad QinQ tags)
// into a PacketMeta struct. If auxVLAN > 0 (for example from Linux PACKET_AUXDATA hardware
// VLAN offload or a VLAN sub-interface), it is applied as the outer/effective VLAN ID.
func ParseEthernetFrame(raw []byte, wireLen int, iface string, ts time.Time, auxVLAN uint16, hasAuxVLAN bool) (PacketMeta, bool) {
	if len(raw) < 14 {
		return PacketMeta{}, false
	}

	if wireLen < len(raw) {
		wireLen = len(raw)
	}

	var meta PacketMeta
	meta.Timestamp = ts
	meta.Interface = iface
	meta.Length = uint64(wireLen)
	copy(meta.DstMAC[:], raw[0:6])
	copy(meta.SrcMAC[:], raw[6:12])
	meta.HasMAC = true

	if hasAuxVLAN {
		meta.VLANID = auxVLAN & 0x0FFF
		meta.HasVLANTag = meta.VLANID != 0
	}

	offset := 12
	etherType := binary.BigEndian.Uint16(raw[offset : offset+2])
	offset += 2

	// Peel up to 2 stacked VLAN tags (802.1ad QinQ + 802.1Q).
	for tags := 0; tags < 2; tags++ {
		if etherType != EtherType8021Q && etherType != EtherTypeQinQ && etherType != EtherType9100 {
			break
		}
		if offset+4 > len(raw) {
			return meta, false
		}
		tci := binary.BigEndian.Uint16(raw[offset : offset+2])
		vid := tci & 0x0FFF
		if meta.HasVLANTag && meta.OuterVLANID == 0 {
			meta.OuterVLANID = meta.VLANID
		}
		meta.VLANID = vid
		meta.HasVLANTag = true
		etherType = binary.BigEndian.Uint16(raw[offset+2 : offset+4])
		offset += 4
	}

	meta.EtherType = etherType
	return parseL3(raw[offset:], meta)
}

// ParseLinuxSLL parses a Linux cooked capture (SLL v1, linktype 113) frame from a pcap.
func ParseLinuxSLL(raw []byte, wireLen int, iface string, ts time.Time) (PacketMeta, bool) {
	if len(raw) < 16 {
		return PacketMeta{}, false
	}
	if wireLen < len(raw) {
		wireLen = len(raw)
	}
	var meta PacketMeta
	meta.Timestamp = ts
	meta.Interface = iface
	meta.Length = uint64(wireLen)

	addrLen := binary.BigEndian.Uint16(raw[4:6])
	if addrLen == 6 {
		copy(meta.SrcMAC[:], raw[6:12])
		meta.HasMAC = true
	}

	offset := 14
	etherType := binary.BigEndian.Uint16(raw[offset : offset+2])
	offset += 2

	for tags := 0; tags < 2; tags++ {
		if etherType != EtherType8021Q && etherType != EtherTypeQinQ && etherType != EtherType9100 {
			break
		}
		if offset+4 > len(raw) {
			return meta, false
		}
		tci := binary.BigEndian.Uint16(raw[offset : offset+2])
		vid := tci & 0x0FFF
		if meta.HasVLANTag && meta.OuterVLANID == 0 {
			meta.OuterVLANID = meta.VLANID
		}
		meta.VLANID = vid
		meta.HasVLANTag = true
		etherType = binary.BigEndian.Uint16(raw[offset+2 : offset+4])
		offset += 4
	}

	meta.EtherType = etherType
	return parseL3(raw[offset:], meta)
}

func parseL3(payload []byte, meta PacketMeta) (PacketMeta, bool) {
	switch meta.EtherType {
	case EtherTypeIPv4:
		if len(payload) < 20 {
			return meta, false
		}
		version := payload[0] >> 4
		ihl := int(payload[0]&0x0F) * 4
		if version != 4 || ihl < 20 || len(payload) < ihl {
			return meta, false
		}
		meta.Proto = payload[9]
		meta.SrcIP = netip.AddrFrom4([4]byte{payload[12], payload[13], payload[14], payload[15]})
		meta.DstIP = netip.AddrFrom4([4]byte{payload[16], payload[17], payload[18], payload[19]})

		l4 := payload[ihl:]
		parseL4(l4, &meta)
		return meta, true

	case EtherTypeIPv6:
		if len(payload) < 40 {
			return meta, false
		}
		if payload[0]>>4 != 6 {
			return meta, false
		}
		var src, dst [16]byte
		copy(src[:], payload[8:24])
		copy(dst[:], payload[24:40])
		meta.SrcIP = netip.AddrFrom16(src)
		meta.DstIP = netip.AddrFrom16(dst)

		nextHdr := payload[6]
		l4Offset := 40
		// Skip common IPv6 extension headers (Hop-by-Hop=0, Routing=43, Fragment=44, DestOpts=60)
		for hops := 0; hops < 4; hops++ {
			switch nextHdr {
			case 0, 43, 60:
				if l4Offset+2 > len(payload) {
					meta.Proto = nextHdr
					return meta, true
				}
				extLen := (int(payload[l4Offset+1]) + 1) * 8
				nextHdr = payload[l4Offset]
				l4Offset += extLen
			case 44:
				if l4Offset+8 > len(payload) {
					meta.Proto = nextHdr
					return meta, true
				}
				nextHdr = payload[l4Offset]
				l4Offset += 8
			default:
				hops = 4
			}
		}
		meta.Proto = nextHdr
		if l4Offset < len(payload) {
			parseL4(payload[l4Offset:], &meta)
		}
		return meta, true

	case EtherTypeARP:
		// Standard Ethernet/IPv4 ARP packet is 28 bytes
		if len(payload) >= 28 {
			htype := binary.BigEndian.Uint16(payload[0:2])
			ptype := binary.BigEndian.Uint16(payload[2:4])
			if htype == 1 && ptype == EtherTypeIPv4 && payload[4] == 6 && payload[5] == 4 {
				meta.IsARP = true
				copy(meta.ARPSenderMAC[:], payload[8:14])
				meta.ARPSenderIP = netip.AddrFrom4([4]byte{payload[14], payload[15], payload[16], payload[17]})
				return meta, true
			}
		}
		return meta, false

	default:
		return meta, false
	}
}

func parseL4(l4 []byte, meta *PacketMeta) {
	switch meta.Proto {
	case ProtoTCP:
		if len(l4) >= 4 {
			meta.SrcPort = binary.BigEndian.Uint16(l4[0:2])
			meta.DstPort = binary.BigEndian.Uint16(l4[2:4])
		}
	case ProtoUDP:
		if len(l4) >= 8 {
			meta.SrcPort = binary.BigEndian.Uint16(l4[0:2])
			meta.DstPort = binary.BigEndian.Uint16(l4[2:4])
			// Passive DHCP hostname snooping (UDP 68 -> 67)
			if (meta.SrcPort == 68 && meta.DstPort == 67) && len(l4) > 8+240 {
				if host, chaddr, ok := parseDHCPHostname(l4[8:]); ok {
					meta.DHCPHostname = host
					meta.DHCPClientMAC = chaddr
				}
			}
		}
	}
}

// parseDHCPHostname extracts DHCP Option 12 (Host Name) and client hardware address (chaddr).
func parseDHCPHostname(dhcp []byte) (string, [6]byte, bool) {
	var chaddr [6]byte
	if len(dhcp) < 244 {
		return "", chaddr, false
	}
	// BOOTREQUEST = 1, Ethernet htype = 1, hlen = 6
	if dhcp[0] != 1 || dhcp[1] != 1 || dhcp[2] != 6 {
		return "", chaddr, false
	}
	// DHCP magic cookie: 99.130.83.99
	if dhcp[236] != 99 || dhcp[237] != 130 || dhcp[238] != 83 || dhcp[239] != 99 {
		return "", chaddr, false
	}
	copy(chaddr[:], dhcp[28:34])

	pos := 240
	for pos < len(dhcp) {
		opt := dhcp[pos]
		if opt == 255 { // End
			break
		}
		if opt == 0 { // Pad
			pos++
			continue
		}
		if pos+1 >= len(dhcp) {
			break
		}
		optLen := int(dhcp[pos+1])
		pos += 2
		if pos+optLen > len(dhcp) {
			break
		}
		if opt == 12 && optLen > 0 && optLen <= 64 {
			name := sanitizeHostname(dhcp[pos : pos+optLen])
			if name != "" {
				return name, chaddr, true
			}
		}
		pos += optLen
	}
	return "", chaddr, false
}

func sanitizeHostname(b []byte) string {
	out := make([]byte, 0, len(b))
	for _, c := range b {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' {
			out = append(out, c)
		}
	}
	return string(out)
}
