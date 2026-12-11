package capture

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"os"
	"sync/atomic"
	"time"
)

const (
	linkTypeEthernet = 1
	linkTypeLinuxSLL = 113
)

// PcapCapture reads standard libpcap (.pcap) files with nanosecond or microsecond timestamps
// and feeds parsed Ethernet/VLAN frames into the tracker.
type PcapCapture struct {
	path          string
	packetsRead   atomic.Uint64
	packetsParsed atomic.Uint64
	vlanTagged    atomic.Uint64
	readErrors    atomic.Uint64
	startedAt     int64
}

// NewPcapCapture creates an offline .pcap replay source.
func NewPcapCapture(path string) *PcapCapture {
	return &PcapCapture{
		path:      path,
		startedAt: time.Now().Unix(),
	}
}

// Start parses the .pcap file and emits each packet to handler. After reaching EOF it
// stays idle until ctx is cancelled so the Web GUI remains browsable.
func (pc *PcapCapture) Start(ctx context.Context, handler func(PacketMeta)) error {
	f, err := os.Open(pc.path)
	if err != nil {
		return fmt.Errorf("open pcap %s: %w", pc.path, err)
	}
	defer f.Close()

	br := bufio.NewReaderSize(f, 256*1024)
	var globalHdr [24]byte
	if _, err := io.ReadFull(br, globalHdr[:]); err != nil {
		return fmt.Errorf("read pcap header: %w", err)
	}

	var bo binary.ByteOrder
	var nanoTS bool
	magicLE := binary.LittleEndian.Uint32(globalHdr[0:4])
	switch magicLE {
	case 0xa1b2c3d4:
		bo = binary.LittleEndian
		nanoTS = false
	case 0xa1b23c4d:
		bo = binary.LittleEndian
		nanoTS = true
	case 0xd4c3b2a1:
		bo = binary.BigEndian
		nanoTS = false
	case 0x4d3cb2a1:
		bo = binary.BigEndian
		nanoTS = true
	default:
		return fmt.Errorf("unsupported pcap magic: 0x%08x (expected classic .pcap)", magicLE)
	}

	network := bo.Uint32(globalHdr[20:24])
	if network != linkTypeEthernet && network != linkTypeLinuxSLL {
		return fmt.Errorf("unsupported pcap linktype %d (expected Ethernet=1 or LinuxSLL=113)", network)
	}

	var pktHdr [16]byte
	var buf []byte
	for {
		if ctx.Err() != nil {
			return nil
		}
		if _, err := io.ReadFull(br, pktHdr[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				break
			}
			pc.readErrors.Add(1)
			return fmt.Errorf("read pcap record header: %w", err)
		}

		tsSec := int64(bo.Uint32(pktHdr[0:4]))
		tsSub := int64(bo.Uint32(pktHdr[4:8]))
		inclLen := int(bo.Uint32(pktHdr[8:12]))
		origLen := int(bo.Uint32(pktHdr[12:16]))
		if inclLen < 0 || inclLen > 1<<20 {
			pc.readErrors.Add(1)
			break
		}
		if cap(buf) < inclLen {
			buf = make([]byte, inclLen)
		}
		pktData := buf[:inclLen]
		if _, err := io.ReadFull(br, pktData); err != nil {
			pc.readErrors.Add(1)
			break
		}

		pc.packetsRead.Add(1)
		var ts time.Time
		if nanoTS {
			ts = time.Unix(tsSec, tsSub)
		} else {
			ts = time.Unix(tsSec, tsSub*1000)
		}

		var meta PacketMeta
		var ok bool
		if network == linkTypeEthernet {
			meta, ok = ParseEthernetFrame(pktData, origLen, "pcap", ts, 0, false)
		} else {
			meta, ok = ParseLinuxSLL(pktData, origLen, "pcap", ts)
		}
		if !ok {
			continue
		}
		pc.packetsParsed.Add(1)
		if meta.HasVLANTag && meta.VLANID != 0 {
			pc.vlanTagged.Add(1)
		}
		handler(meta)
	}

	log.Printf("pcap: finished replaying %s (%d packets parsed)", pc.path, pc.packetsParsed.Load())
	<-ctx.Done()
	return nil
}

// Stats returns capture metrics for the pcap source.
func (pc *PcapCapture) Stats() Stats {
	return Stats{
		Mode:          "pcap-replay",
		Interfaces:    []string{pc.path},
		PacketsRead:   pc.packetsRead.Load(),
		PacketsParsed: pc.packetsParsed.Load(),
		VLANTagged:    pc.vlanTagged.Load(),
		ReadErrors:    pc.readErrors.Load(),
		StartedAt:     pc.startedAt,
	}
}
