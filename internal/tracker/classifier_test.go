package tracker

import (
	"fmt"
	"net/netip"
	"testing"

	"github.com/Fantomas7501/NetLoad/internal/capture"
	"github.com/Fantomas7501/NetLoad/internal/config"
)

func TestClassifierUploadDownloadLANAndVLAN(t *testing.T) {
	cls, err := NewClassifier(config.DefaultLocalCIDRs(), nil, "auto")
	if err != nil {
		t.Fatal(err)
	}

	devMAC := [6]byte{0xa4, 0x83, 0xe7, 0x11, 0x22, 0x33}
	gwMAC := [6]byte{0x00, 0x0c, 0x29, 0x00, 0x00, 0x01}

	// 1. Internet Upload: Local -> Public
	up := cls.Classify(capture.PacketMeta{
		SrcMAC: devMAC, DstMAC: gwMAC, HasMAC: true,
		VLANID: 10,
		SrcIP:  netip.MustParseAddr("10.10.10.5"),
		DstIP:  netip.MustParseAddr("1.1.1.1"),
		Proto:  capture.ProtoTCP, SrcPort: 50000, DstPort: 443,
	})
	if up.Direction != DirInternetUpload || up.AssetID != "mac:a4:83:e7:11:22:33@v10" || up.RemotePort != 443 {
		t.Fatalf("unexpected upload classification: %+v", up)
	}

	// 2. Internet Download: Public -> Local
	down := cls.Classify(capture.PacketMeta{
		SrcMAC: gwMAC, DstMAC: devMAC, HasMAC: true,
		VLANID: 10,
		SrcIP:  netip.MustParseAddr("1.1.1.1"),
		DstIP:  netip.MustParseAddr("10.10.10.5"),
		Proto:  capture.ProtoTCP, SrcPort: 443, DstPort: 50000,
	})
	if down.Direction != DirInternetDownload || down.AssetID != "mac:a4:83:e7:11:22:33@v10" || down.RemotePort != 443 {
		t.Fatalf("unexpected download classification: %+v", down)
	}

	// 3. Same MAC on VLAN 20 must get a distinct asset ID
	vlan20 := cls.Classify(capture.PacketMeta{
		SrcMAC: devMAC, DstMAC: gwMAC, HasMAC: true,
		VLANID: 20,
		SrcIP:  netip.MustParseAddr("10.10.20.5"),
		DstIP:  netip.MustParseAddr("8.8.8.8"),
	})
	if vlan20.AssetID != "mac:a4:83:e7:11:22:33@v20" {
		t.Fatalf("expected separate VLAN 20 asset ID, got %s", vlan20.AssetID)
	}

	// 4. Local LAN traffic (RFC1918 -> RFC1918) must NOT be classified as Internet
	lan := cls.Classify(capture.PacketMeta{
		SrcMAC: devMAC, DstMAC: gwMAC, HasMAC: true,
		VLANID: 10,
		SrcIP:  netip.MustParseAddr("10.10.10.5"),
		DstIP:  netip.MustParseAddr("192.168.1.50"),
	})
	if lan.Direction != DirLocalLAN {
		t.Fatalf("expected DirLocalLAN, got %v", lan.Direction)
	}

	// 5. Gateway MAC auto-detection (>5 distinct local IPs behind one MAC switches to ip-vlan)
	routerMAC := [6]byte{0x00, 0xaa, 0xbb, 0xcc, 0xdd, 0xee}
	var last Classification
	for i := 1; i <= 7; i++ {
		last = cls.Classify(capture.PacketMeta{
			SrcMAC: routerMAC, DstMAC: gwMAC, HasMAC: true,
			VLANID: 30,
			SrcIP:  netip.MustParseAddr(fmt.Sprintf("10.10.30.%d", i)),
			DstIP:  netip.MustParseAddr("140.82.121.4"),
		})
	}
	if last.AssetID != "ip:10.10.30.7@v30" {
		t.Fatalf("expected auto gateway MAC fallback to ip:10.10.30.7@v30, got %s", last.AssetID)
	}
}
