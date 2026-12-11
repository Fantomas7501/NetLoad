package capture

import (
	"context"
	"encoding/binary"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func buildEthVLANIPv4TCP(srcMAC, dstMAC [6]byte, vlanID uint16, srcIP, dstIP [4]byte, srcPort, dstPort uint16) []byte {
	var frame []byte
	frame = append(frame, dstMAC[:]...)
	frame = append(frame, srcMAC[:]...)
	if vlanID > 0 {
		var tag [4]byte
		binary.BigEndian.PutUint16(tag[0:2], EtherType8021Q)
		binary.BigEndian.PutUint16(tag[2:4], vlanID&0x0FFF)
		frame = append(frame, tag[:]...)
	}
	var et [2]byte
	binary.BigEndian.PutUint16(et[:], EtherTypeIPv4)
	frame = append(frame, et[:]...)

	// Minimal 20-byte IPv4 header
	ipHdr := make([]byte, 20)
	ipHdr[0] = 0x45
	binary.BigEndian.PutUint16(ipHdr[2:4], 40)
	ipHdr[9] = ProtoTCP
	copy(ipHdr[12:16], srcIP[:])
	copy(ipHdr[16:20], dstIP[:])
	frame = append(frame, ipHdr...)

	// Minimal 20-byte TCP header
	tcpHdr := make([]byte, 20)
	binary.BigEndian.PutUint16(tcpHdr[0:2], srcPort)
	binary.BigEndian.PutUint16(tcpHdr[2:4], dstPort)
	frame = append(frame, tcpHdr...)
	return frame
}

func TestParseEthernet8021QAndAuxVLAN(t *testing.T) {
	srcMAC := [6]byte{0xa4, 0x83, 0xe7, 0x01, 0x02, 0x03}
	dstMAC := [6]byte{0x00, 0x0c, 0x29, 0xaa, 0xbb, 0xcc}
	frame := buildEthVLANIPv4TCP(srcMAC, dstMAC, 42, [4]byte{10, 0, 42, 15}, [4]byte{1, 1, 1, 1}, 51234, 443)

	meta, ok := ParseEthernetFrame(frame, 1400, "eth0", time.Unix(1700000000, 0), 0, false)
	if !ok {
		t.Fatalf("expected valid parse")
	}
	if !meta.HasVLANTag || meta.VLANID != 42 {
		t.Fatalf("expected VLAN 42, got has=%v id=%d", meta.HasVLANTag, meta.VLANID)
	}
	if meta.SrcIP != netip.MustParseAddr("10.0.42.15") || meta.DstIP != netip.MustParseAddr("1.1.1.1") {
		t.Fatalf("unexpected IPs: src=%v dst=%v", meta.SrcIP, meta.DstIP)
	}
	if meta.DstPort != 443 || meta.Proto != ProtoTCP || meta.Length != 1400 {
		t.Fatalf("unexpected L4/length: proto=%d port=%d len=%d", meta.Proto, meta.DstPort, meta.Length)
	}

	// Hardware-offloaded VLAN passed via auxVLAN (untagged raw bytes)
	untagged := buildEthVLANIPv4TCP(srcMAC, dstMAC, 0, [4]byte{10, 0, 99, 7}, [4]byte{8, 8, 8, 8}, 55555, 53)
	meta2, ok := ParseEthernetFrame(untagged, len(untagged), "eth0", time.Now(), 99, true)
	if !ok || !meta2.HasVLANTag || meta2.VLANID != 99 {
		t.Fatalf("expected aux VLAN 99, got ok=%v has=%v id=%d", ok, meta2.HasVLANTag, meta2.VLANID)
	}
}

func TestParseQinQIPv6(t *testing.T) {
	var frame []byte
	frame = append(frame, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66)
	frame = append(frame, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff)
	// Outer S-TAG 802.1ad (VLAN 100) + Inner C-TAG 802.1Q (VLAN 20)
	frame = append(frame, 0x88, 0xa8, 0x00, 100)
	frame = append(frame, 0x81, 0x00, 0x00, 20)
	frame = append(frame, 0x86, 0xdd) // IPv6

	ip6 := make([]byte, 40)
	ip6[0] = 0x60
	ip6[6] = ProtoUDP
	copy(ip6[8:24], netip.MustParseAddr("fd00:20::5").AsSlice())
	copy(ip6[24:40], netip.MustParseAddr("2606:4700:4700::1111").AsSlice())
	frame = append(frame, ip6...)
	frame = append(frame, 0xc0, 0x01, 0x01, 0xbb, 0x00, 0x08, 0x00, 0x00) // UDP src=49153 dst=443

	meta, ok := ParseEthernetFrame(frame, len(frame), "eth0", time.Now(), 0, false)
	if !ok {
		t.Fatalf("expected valid QinQ IPv6 parse")
	}
	if meta.OuterVLANID != 100 || meta.VLANID != 20 {
		t.Fatalf("expected outer=100 inner=20, got outer=%d inner=%d", meta.OuterVLANID, meta.VLANID)
	}
	if meta.DstPort != 443 || meta.Proto != ProtoUDP {
		t.Fatalf("unexpected L4: proto=%d dstPort=%d", meta.Proto, meta.DstPort)
	}
}

func TestPcapReader(t *testing.T) {
	dir := t.TempDir()
	pcapPath := filepath.Join(dir, "sample.pcap")

	frame := buildEthVLANIPv4TCP(
		[6]byte{0x00, 0x11, 0x32, 0x01, 0x02, 0x03},
		[6]byte{0x00, 0x0c, 0x29, 0x01, 0x02, 0x03},
		10,
		[4]byte{192, 168, 10, 5},
		[4]byte{140, 82, 121, 4},
		50000,
		443,
	)

	var data []byte
	gh := make([]byte, 24)
	binary.LittleEndian.PutUint32(gh[0:4], 0xa1b2c3d4)
	binary.LittleEndian.PutUint16(gh[4:6], 2)
	binary.LittleEndian.PutUint16(gh[6:8], 4)
	binary.LittleEndian.PutUint32(gh[16:20], 65535)
	binary.LittleEndian.PutUint32(gh[20:24], 1) // Ethernet
	data = append(data, gh...)

	ph := make([]byte, 16)
	binary.LittleEndian.PutUint32(ph[0:4], 1700000100)
	binary.LittleEndian.PutUint32(ph[4:8], 0)
	binary.LittleEndian.PutUint32(ph[8:12], uint32(len(frame)))
	binary.LittleEndian.PutUint32(ph[12:16], 1500)
	data = append(data, ph...)
	data = append(data, frame...)

	if err := os.WriteFile(pcapPath, data, 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var got []PacketMeta
	pc := NewPcapCapture(pcapPath)
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()
	if err := pc.Start(ctx, func(m PacketMeta) {
		got = append(got, m)
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].VLANID != 10 || got[0].Length != 1500 {
		t.Fatalf("unexpected pcap parsed packets: %+v", got)
	}
}
