package capture

import (
	"context"
	"math"
	"math/rand"
	"net/netip"
	"sync/atomic"
	"time"
)

// SimDevice describes a simulated LAN asset on a specific VLAN with realistic traffic profiles.
type SimDevice struct {
	Name       string
	MAC        [6]byte
	IP         netip.Addr
	VLANID     uint16
	BaseDownKB float64 // Baseline Internet download KB/s
	BaseUpKB   float64 // Baseline Internet upload KB/s
	BurstProb  float64 // Chance per second of a burst
	BurstMult  float64
	PeerIPs    []netip.Addr
	PeerPorts  []uint16
	PeerProto  uint8
	LanKB      float64 // Local LAN-only traffic (should be separated from Internet stats)
}

// SimCapture emits realistic multi-VLAN network packets (and seeds recent history)
// for testing, CI verification, and interactive UI exploration without root privileges.
type SimCapture struct {
	Devices       []SimDevice
	packetsRead   atomic.Uint64
	packetsParsed atomic.Uint64
	vlanTagged    atomic.Uint64
	startedAt     int64
}

// DefaultSimDevices returns a realistic small-office / homelab multi-VLAN topology.
func DefaultSimDevices() []SimDevice {
	return []SimDevice{
		{
			Name:       "workstation-dev-01",
			MAC:        [6]byte{0xa4, 0x83, 0xe7, 0x12, 0x44, 0x01}, // Apple
			IP:         netip.MustParseAddr("10.10.10.21"),
			VLANID:     10,
			BaseDownKB: 4200,
			BaseUpKB:   680,
			BurstProb:  0.18,
			BurstMult:  4.2,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("140.82.121.4"), netip.MustParseAddr("142.250.179.110"), netip.MustParseAddr("104.18.32.7")},
			PeerPorts:  []uint16{443, 443, 22},
			PeerProto:  ProtoTCP,
			LanKB:      950,
		},
		{
			Name:       "backup-nas-01",
			MAC:        [6]byte{0x00, 0x11, 0x32, 0x9a, 0x10, 0x02}, // Synology
			IP:         netip.MustParseAddr("10.10.20.10"),
			VLANID:     20,
			BaseDownKB: 420,
			BaseUpKB:   5800, // Heavy cloud backup uploader!
			BurstProb:  0.22,
			BurstMult:  2.8,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("52.216.108.45"), netip.MustParseAddr("149.137.131.90")},
			PeerPorts:  []uint16{443, 443},
			PeerProto:  ProtoTCP,
			LanKB:      14500, // Heavy local LAN traffic too
		},
		{
			Name:       "media-livingroom-tv",
			MAC:        [6]byte{0x3c, 0x22, 0xfb, 0x67, 0x88, 0x03}, // Apple TV
			IP:         netip.MustParseAddr("10.10.50.14"),
			VLANID:     50,
			BaseDownKB: 6400, // 4K HDR streaming heavy downloader!
			BaseUpKB:   140,
			BurstProb:  0.15,
			BurstMult:  2.1,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("23.246.48.132"), netip.MustParseAddr("151.101.65.140")},
			PeerPorts:  []uint16{443, 443},
			PeerProto:  ProtoUDP,
			LanKB:      220,
		},
		{
			Name:       "k8s-node-01",
			MAC:        [6]byte{0x52, 0x54, 0x00, 0xaa, 0x20, 0x11}, // QEMU/KVM
			IP:         netip.MustParseAddr("10.10.20.31"),
			VLANID:     20,
			BaseDownKB: 2100,
			BaseUpKB:   1950,
			BurstProb:  0.14,
			BurstMult:  3.5,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("34.117.59.81"), netip.MustParseAddr("185.199.108.153")},
			PeerPorts:  []uint16{443, 443},
			PeerProto:  ProtoTCP,
			LanKB:      3800,
		},
		{
			Name:       "laptop-design-04",
			MAC:        [6]byte{0xd8, 0xbb, 0xc1, 0x41, 0x55, 0x04}, // Intel
			IP:         netip.MustParseAddr("10.10.10.44"),
			VLANID:     10,
			BaseDownKB: 1850,
			BaseUpKB:   1120,
			BurstProb:  0.12,
			BurstMult:  3.0,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("162.159.135.42"), netip.MustParseAddr("13.107.42.14")},
			PeerPorts:  []uint16{443, 443},
			PeerProto:  ProtoUDP,
			LanKB:      410,
		},
		{
			Name:       "cam-front-door",
			MAC:        [6]byte{0xe4, 0x5f, 0x01, 0x33, 0x70, 0x05}, // Raspberry Pi / IoT
			IP:         netip.MustParseAddr("10.10.30.18"),
			VLANID:     30,
			BaseDownKB: 35,
			BaseUpKB:   1480, // Continuous cloud CCTV upload
			BurstProb:  0.08,
			BurstMult:  1.8,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("35.186.224.25")},
			PeerPorts:  []uint16{443},
			PeerProto:  ProtoTCP,
			LanKB:      600,
		},
		{
			Name:       "cam-driveway",
			MAC:        [6]byte{0xb8, 0x27, 0xeb, 0x33, 0x70, 0x06}, // Raspberry Pi / IoT
			IP:         netip.MustParseAddr("10.10.30.19"),
			VLANID:     30,
			BaseDownKB: 28,
			BaseUpKB:   980,
			BurstProb:  0.06,
			BurstMult:  2.0,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("35.186.224.25")},
			PeerPorts:  []uint16{443},
			PeerProto:  ProtoTCP,
			LanKB:      480,
		},
		{
			Name:       "guest-pixel-9",
			MAC:        [6]byte{0x74, 0xd4, 0x35, 0x19, 0xaa, 0x07},
			IP:         netip.MustParseAddr("10.10.40.102"),
			VLANID:     40,
			BaseDownKB: 1240,
			BaseUpKB:   290,
			BurstProb:  0.10,
			BurstMult:  2.6,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("172.217.22.14"), netip.MustParseAddr("157.240.20.35")},
			PeerPorts:  []uint16{443, 443},
			PeerProto:  ProtoUDP,
			LanKB:      0,
		},
		{
			Name:       "guest-ipad-pro",
			MAC:        [6]byte{0xac, 0xbc, 0x32, 0x91, 0xbb, 0x08}, // Apple
			IP:         netip.MustParseAddr("10.10.40.118"),
			VLANID:     40,
			BaseDownKB: 780,
			BaseUpKB:   110,
			BurstProb:  0.09,
			BurstMult:  2.2,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("17.253.144.10"), netip.MustParseAddr("104.16.132.229")},
			PeerPorts:  []uint16{443, 443},
			PeerProto:  ProtoTCP,
			LanKB:      0,
		},
		{
			Name:       "workstation-ml-rig",
			MAC:        [6]byte{0x2c, 0xf0, 0x5d, 0x77, 0x12, 0x09}, // MSI / Workstation
			IP:         netip.MustParseAddr("10.10.10.88"),
			VLANID:     10,
			BaseDownKB: 3150,
			BaseUpKB:   2450,
			BurstProb:  0.16,
			BurstMult:  3.2,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("18.165.122.44"), netip.MustParseAddr("104.26.10.228")},
			PeerPorts:  []uint16{443, 443},
			PeerProto:  ProtoTCP,
			LanKB:      1800,
		},
		{
			Name:       "home-assistant-hub",
			MAC:        [6]byte{0xdc, 0xa6, 0x32, 0x08, 0xc4, 0x10}, // Raspberry Pi
			IP:         netip.MustParseAddr("10.10.30.5"),
			VLANID:     30,
			BaseDownKB: 120,
			BaseUpKB:   85,
			BurstProb:  0.05,
			BurstMult:  2.0,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("140.82.114.4")},
			PeerPorts:  []uint16{53, 443},
			PeerProto:  ProtoUDP,
			LanKB:      340,
		},
		{
			Name:       "proxmox-mgmt",
			MAC:        [6]byte{0x00, 0x25, 0x90, 0x51, 0x33, 0x11}, // Supermicro
			IP:         netip.MustParseAddr("192.168.1.10"),
			VLANID:     0, // Native / Untagged management
			BaseDownKB: 460,
			BaseUpKB:   190,
			BurstProb:  0.07,
			BurstMult:  2.5,
			PeerIPs:    []netip.Addr{netip.MustParseAddr("151.101.194.132"), netip.MustParseAddr("8.8.8.8")},
			PeerPorts:  []uint16{443, 53},
			PeerProto:  ProtoTCP,
			LanKB:      2200,
		},
	}
}

// NewSimCapture builds a new realistic multi-VLAN simulator.
func NewSimCapture() *SimCapture {
	return &SimCapture{
		Devices:   DefaultSimDevices(),
		startedAt: time.Now().Unix(),
	}
}

// Start runs a 1-second tick loop emitting simulated packets for all virtual VLAN assets.
func (sc *SimCapture) Start(ctx context.Context, handler func(PacketMeta)) error {
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	gwMAC := [6]byte{0x00, 0x0c, 0x29, 0xfe, 0x00, 0x01}
	lanPeerIP := netip.MustParseAddr("10.10.20.99")
	lanPeerMAC := [6]byte{0x00, 0x11, 0x32, 0x9a, 0x10, 0x99}

	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()

	step := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			step++
			wave := 1.0 + 0.32*math.Sin(float64(step)/18.0)
			for i, dev := range sc.Devices {
				devWave := wave * (0.75 + 0.5*rng.Float64())
				if rng.Float64() < dev.BurstProb {
					devWave *= dev.BurstMult
				}

				peerIdx := rng.Intn(len(dev.PeerIPs))
				peerIP := dev.PeerIPs[peerIdx]
				peerPort := dev.PeerPorts[peerIdx]

				// Emit Internet Download packet aggregate (represented as realistic MTU chunks)
				downBytes := uint64(dev.BaseDownKB * 1024 * devWave)
				if downBytes > 0 {
					sc.emitBurst(handler, PacketMeta{
						Timestamp:    now,
						Interface:    "eth0-trunk",
						Length:       downBytes,
						SrcMAC:       gwMAC,
						DstMAC:       dev.MAC,
						HasMAC:       true,
						VLANID:       dev.VLANID,
						HasVLANTag:   dev.VLANID != 0,
						EtherType:    EtherTypeIPv4,
						SrcIP:        peerIP,
						DstIP:        dev.IP,
						Proto:        dev.PeerProto,
						SrcPort:      peerPort,
						DstPort:      uint16(42000 + i*17 + rng.Intn(10)),
						DHCPHostname: dev.Name,
					})
				}

				// Emit Internet Upload packet aggregate
				upWave := (0.7 + 0.6*rng.Float64())
				if rng.Float64() < dev.BurstProb*0.8 {
					upWave *= dev.BurstMult
				}
				upBytes := uint64(dev.BaseUpKB * 1024 * upWave)
				if upBytes > 0 {
					sc.emitBurst(handler, PacketMeta{
						Timestamp:    now,
						Interface:    "eth0-trunk",
						Length:       upBytes,
						SrcMAC:       dev.MAC,
						DstMAC:       gwMAC,
						HasMAC:       true,
						VLANID:       dev.VLANID,
						HasVLANTag:   dev.VLANID != 0,
						EtherType:    EtherTypeIPv4,
						SrcIP:        dev.IP,
						DstIP:        peerIP,
						Proto:        dev.PeerProto,
						SrcPort:      uint16(42000 + i*17 + rng.Intn(10)),
						DstPort:      peerPort,
						DHCPHostname: dev.Name,
					})
				}

				// Emit Local LAN-only traffic (separated from Internet counters)
				if dev.LanKB > 0 {
					lanBytes := uint64(dev.LanKB * 1024 * (0.6 + 0.8*rng.Float64()))
					sc.emitBurst(handler, PacketMeta{
						Timestamp:  now,
						Interface:  "eth0-trunk",
						Length:     lanBytes,
						SrcMAC:     dev.MAC,
						DstMAC:     lanPeerMAC,
						HasMAC:     true,
						VLANID:     dev.VLANID,
						HasVLANTag: dev.VLANID != 0,
						EtherType:  EtherTypeIPv4,
						SrcIP:      dev.IP,
						DstIP:      lanPeerIP,
						Proto:      ProtoTCP,
						SrcPort:    49152,
						DstPort:    445,
					})
				}
			}
		}
	}
}

func (sc *SimCapture) emitBurst(handler func(PacketMeta), meta PacketMeta) {
	sc.packetsRead.Add(1)
	sc.packetsParsed.Add(1)
	if meta.HasVLANTag && meta.VLANID != 0 {
		sc.vlanTagged.Add(1)
	}
	handler(meta)
}

// Stats returns simulator capture counters.
func (sc *SimCapture) Stats() Stats {
	return Stats{
		Mode:          "demo-simulator",
		Interfaces:    []string{"eth0-trunk (simulated VLANs 0,10,20,30,40,50)"},
		PacketsRead:   sc.packetsRead.Load(),
		PacketsParsed: sc.packetsParsed.Load(),
		VLANTagged:    sc.vlanTagged.Load(),
		StartedAt:     sc.startedAt,
	}
}
