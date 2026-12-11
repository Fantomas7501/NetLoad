//go:build linux

package capture

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	solPacket           = 263
	packetAddMembership = 1
	packetMrPromisc     = 1
	packetAuxData       = 8
	tpStatusVlanValid   = 1 << 4
	ethPAll             = 0x0003
)

type packetMreq struct {
	Ifindex int32
	Type    uint16
	Alen    uint16
	Address [8]byte
}

type tpacketAuxdata struct {
	Status   uint32
	Len      uint32
	Snaplen  uint32
	Mac      uint16
	Net      uint16
	VlanTCI  uint16
	VlanTPID uint16
}

// Stats exposes runtime packet capture telemetry.
type Stats struct {
	Mode          string   `json:"mode"`
	Interfaces    []string `json:"interfaces"`
	PacketsRead   uint64   `json:"packets_read"`
	PacketsParsed uint64   `json:"packets_parsed"`
	VLANTagged    uint64   `json:"vlan_tagged_packets"`
	ReadErrors    uint64   `json:"read_errors"`
	StartedAt     int64    `json:"started_at"`
}

// Source represents any packet stream (live Linux AF_PACKET, PCAP replay, or simulator).
type Source interface {
	Start(ctx context.Context, handler func(PacketMeta)) error
	Stats() Stats
}

// LiveCapture captures Ethernet frames on one or more Linux interfaces using AF_PACKET
// with PACKET_AUXDATA enabled so kernel-stripped hardware-offloaded 802.1Q VLAN tags
// are always preserved alongside in-band 802.1Q/QinQ tags and Linux VLAN sub-interfaces.
type LiveCapture struct {
	requestedIfaces []string
	promiscuous     bool

	mu          sync.RWMutex
	activeNames []string
	vlanByIface map[string]uint16

	packetsRead   atomic.Uint64
	packetsParsed atomic.Uint64
	vlanTagged    atomic.Uint64
	readErrors    atomic.Uint64
	startedAt     int64
}

// NewLiveCapture creates a Linux AF_PACKET capture source.
func NewLiveCapture(ifaces []string, promiscuous bool) *LiveCapture {
	return &LiveCapture{
		requestedIfaces: ifaces,
		promiscuous:     promiscuous,
		vlanByIface:     readProcNetVLANs(),
		startedAt:       time.Now().Unix(),
	}
}

// Start opens raw AF_PACKET sockets on resolved interfaces and streams parsed packets to handler.
func (lc *LiveCapture) Start(ctx context.Context, handler func(PacketMeta)) error {
	ifaces, err := resolveInterfaces(lc.requestedIfaces)
	if err != nil {
		return err
	}
	if len(ifaces) == 0 {
		return errors.New("no active non-loopback network interfaces found")
	}

	names := make([]string, 0, len(ifaces))
	for _, iface := range ifaces {
		names = append(names, iface.Name)
	}
	lc.mu.Lock()
	lc.activeNames = names
	lc.mu.Unlock()

	type openSock struct {
		iface net.Interface
		fd    int
	}
	opened := make([]openSock, 0, len(ifaces))
	for _, iface := range ifaces {
		fd, err := openAFPacketSocket(iface.Index, lc.promiscuous)
		if err != nil {
			for _, s := range opened {
				_ = syscall.Close(s.fd)
			}
			return fmt.Errorf("open AF_PACKET on %s (need CAP_NET_RAW or root): %w", iface.Name, err)
		}
		opened = append(opened, openSock{iface: iface, fd: fd})
	}

	log.Printf("capture: listening via AF_PACKET on %v (promisc=%v, proc_vlans=%v)", names, lc.promiscuous, lc.vlanByIface)

	var wg sync.WaitGroup
	for _, s := range opened {
		s := s
		defaultVLAN, hasDefaultVLAN := lc.vlanByIface[s.iface.Name]
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer syscall.Close(s.fd)
			lc.readLoop(ctx, s.fd, s.iface.Name, defaultVLAN, hasDefaultVLAN, handler)
		}()
	}

	<-ctx.Done()
	wg.Wait()
	return nil
}

func (lc *LiveCapture) readLoop(ctx context.Context, fd int, ifaceName string, defaultVLAN uint16, hasDefaultVLAN bool, handler func(PacketMeta)) {
	buf := make([]byte, 65536)
	oob := make([]byte, 256)

	for {
		if ctx.Err() != nil {
			return
		}
		n, oobn, _, _, err := syscall.Recvmsg(fd, buf, oob, 0)
		if err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EINTR) {
				continue
			}
			if ctx.Err() != nil {
				return
			}
			lc.readErrors.Add(1)
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if n <= 0 {
			continue
		}

		lc.packetsRead.Add(1)

		wireLen := n
		auxVLAN := defaultVLAN
		hasAuxVLAN := hasDefaultVLAN

		if oobn > 0 {
			if cmsgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
				for _, cmsg := range cmsgs {
					if cmsg.Header.Level == solPacket && cmsg.Header.Type == packetAuxData && len(cmsg.Data) >= int(unsafe.Sizeof(tpacketAuxdata{})) {
						aux := (*tpacketAuxdata)(unsafe.Pointer(&cmsg.Data[0]))
						if int(aux.Len) > wireLen {
							wireLen = int(aux.Len)
						}
						if (aux.Status & tpStatusVlanValid) != 0 {
							auxVLAN = aux.VlanTCI & 0x0FFF
							hasAuxVLAN = true
						}
					}
				}
			}
		}

		meta, ok := ParseEthernetFrame(buf[:n], wireLen, ifaceName, time.Now(), auxVLAN, hasAuxVLAN)
		if !ok {
			continue
		}
		lc.packetsParsed.Add(1)
		if meta.HasVLANTag && meta.VLANID != 0 {
			lc.vlanTagged.Add(1)
		}
		handler(meta)
	}
}

// Stats returns live capture counters.
func (lc *LiveCapture) Stats() Stats {
	lc.mu.RLock()
	names := append([]string(nil), lc.activeNames...)
	lc.mu.RUnlock()
	return Stats{
		Mode:          "live-af_packet",
		Interfaces:    names,
		PacketsRead:   lc.packetsRead.Load(),
		PacketsParsed: lc.packetsParsed.Load(),
		VLANTagged:    lc.vlanTagged.Load(),
		ReadErrors:    lc.readErrors.Load(),
		StartedAt:     lc.startedAt,
	}
}

func openAFPacketSocket(ifindex int, promisc bool) (int, error) {
	proto := htons(ethPAll)
	fd, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, int(proto))
	if err != nil {
		return -1, err
	}

	// Set a 250ms receive timeout so cancellation exits cleanly without busy spinning.
	tv := syscall.Timeval{Sec: 0, Usec: 250000}
	_ = syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &tv)

	// Enlarge kernel socket receive buffer to reduce packet drops under bursts.
	_ = syscall.SetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_RCVBUF, 4*1024*1024)

	// Enable PACKET_AUXDATA to capture hardware-offloaded 802.1Q VLAN tags.
	if err := syscall.SetsockoptInt(fd, solPacket, packetAuxData, 1); err != nil {
		log.Printf("capture: warning: PACKET_AUXDATA unavailable on ifindex %d: %v", ifindex, err)
	}

	// Bind to the specific interface.
	sll := &syscall.SockaddrLinklayer{
		Protocol: proto,
		Ifindex:  ifindex,
	}
	if err := syscall.Bind(fd, sll); err != nil {
		_ = syscall.Close(fd)
		return -1, fmt.Errorf("bind interface %d: %w", ifindex, err)
	}

	if promisc {
		mreq := packetMreq{
			Ifindex: int32(ifindex),
			Type:    packetMrPromisc,
		}
		_, _, errno := syscall.Syscall6(
			syscall.SYS_SETSOCKOPT,
			uintptr(fd),
			uintptr(solPacket),
			uintptr(packetAddMembership),
			uintptr(unsafe.Pointer(&mreq)),
			unsafe.Sizeof(mreq),
			0,
		)
		if errno != 0 {
			log.Printf("capture: warning: failed to enable promiscuous mode on ifindex %d: %v", ifindex, errno)
		}
	}

	return fd, nil
}

func htons(v uint16) uint16 {
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	return *(*uint16)(unsafe.Pointer(&b[0]))
}

func resolveInterfaces(requested []string) ([]net.Interface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, err
	}

	if len(requested) == 0 || (len(requested) == 1 && (requested[0] == "auto" || requested[0] == "all")) {
		modeAll := len(requested) == 1 && requested[0] == "all"
		var chosen []net.Interface
		for _, iface := range all {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			// Skip virtual docker/veth noise in 'auto' mode unless explicitly requested
			if !modeAll && (strings.HasPrefix(iface.Name, "veth") || strings.HasPrefix(iface.Name, "docker")) {
				continue
			}
			chosen = append(chosen, iface)
			if !modeAll {
				// In auto mode, capture all active physical/vlan/bridge interfaces
				continue
			}
		}
		return chosen, nil
	}

	byName := make(map[string]net.Interface, len(all))
	for _, iface := range all {
		byName[iface.Name] = iface
	}

	var chosen []net.Interface
	for _, name := range requested {
		iface, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("network interface %q not found", name)
		}
		chosen = append(chosen, iface)
	}
	return chosen, nil
}

// readProcNetVLANs parses /proc/net/vlan/config to map Linux VLAN sub-interfaces
// (e.g. "eth0.10" -> 10) to their configured 802.1Q VLAN IDs.
func readProcNetVLANs() map[string]uint16 {
	out := make(map[string]uint16)
	f, err := os.Open("/proc/net/vlan/config")
	if err != nil {
		return out
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.Contains(line, "|") || strings.HasPrefix(line, "VLAN Dev name") {
			continue
		}
		parts := strings.Split(line, "|")
		if len(parts) < 2 {
			continue
		}
		dev := strings.TrimSpace(parts[0])
		vidStr := strings.TrimSpace(parts[1])
		if vid, err := strconv.Atoi(vidStr); err == nil && vid > 0 && vid < 4096 {
			out[dev] = uint16(vid)
		}
	}
	return out
}

// DiscoverLocalSubnets inspects active Linux interfaces to automatically include
// any local IPv4/IPv6 prefixes configured on the host.
func DiscoverLocalSubnets() []string {
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return out
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok {
				out = append(out, ipnet.String())
			}
		}
	}
	return out
}
