package tracker

import (
	"context"
	"fmt"
	"log"
	"math"
	"math/rand"
	"sync"
	"time"

	"github.com/Fantomas7501/NetLoad/internal/capture"
	"github.com/Fantomas7501/NetLoad/internal/config"
	"github.com/Fantomas7501/NetLoad/internal/store"
)

const (
	rateWindowSec  = 10
	sparklineSlots = 30
)

type secondSlot struct {
	sec  int64
	down uint64
	up   uint64
}

type liveAssetState struct {
	id       string
	mac      string
	ip       string
	vlanID   uint16
	hostname string
	vendor   string
	lastSeen int64

	// Pending delta since last SQLite flush
	pendingUpBytes   uint64
	pendingDownBytes uint64
	pendingUpPkts    uint64
	pendingDownPkts  uint64
	pendingLanBytes  uint64

	// Rolling 1-second ring buffer for live rates & mini sparklines
	ring [sparklineSlots]secondSlot
}

type endpointKey struct {
	assetID  string
	remoteIP string
	port     uint16
	proto    uint8
}

type pendingEndpoint struct {
	key       endpointKey
	upBytes   uint64
	downBytes uint64
	lastSeen  int64
}

// LiveMetrics represents instantaneous rate & sparkline state for one asset.
type LiveMetrics struct {
	DownRateBps  float64
	UpRateBps    float64
	TotalRateBps float64
	Sparkline    []float64
	LastSeen     int64
}

// LiveTick is broadcast every second over SSE to keep the Web GUI crisp and real-time.
type LiveTick struct {
	Timestamp     int64          `json:"ts"`
	TotalDownBps  float64        `json:"total_down_bps"`
	TotalUpBps    float64        `json:"total_up_bps"`
	ActiveAssets  int            `json:"active_assets"`
	Capture       capture.Stats  `json:"capture"`
	VLANRates     map[uint16][2]float64 `json:"vlan_rates"` // vlan -> [downBps, upBps]
}

// Engine ties together packet capture, traffic classification, live rate calculation,
// hostname/OUI resolution, and periodic persistence into SQLite.
type Engine struct {
	cfg        *config.Config
	store      *store.Store
	classifier *Classifier
	resolver   *Resolver
	source     capture.Source

	mu        sync.Mutex
	assets    map[string]*liveAssetState
	endpoints map[endpointKey]*pendingEndpoint

	subMu sync.RWMutex
	subs  map[chan LiveTick]struct{}
}

// NewEngine creates a new NetLoad tracking engine.
func NewEngine(cfg *config.Config, st *store.Store, src capture.Source) (*Engine, error) {
	cidrs := append([]string(nil), cfg.LocalCIDRs...)
	if !cfg.DemoMode && cfg.PcapFile == "" {
		cidrs = append(cidrs, capture.DiscoverLocalSubnets()...)
	}
	cls, err := NewClassifier(cidrs, cfg.GatewayMACs, cfg.IdentityMode)
	if err != nil {
		return nil, err
	}
	res := NewResolver(cfg.EnableDNS && !cfg.DemoMode && cfg.PcapFile == "")

	// Seed configured VLAN labels
	for _, v := range cfg.VLANs {
		_ = st.EnsureVLAN(store.VLANInfo{
			VLANID:      v.ID,
			Name:        v.Name,
			Description: v.Description,
			Color:       v.Color,
		})
	}

	return &Engine{
		cfg:        cfg,
		store:      st,
		classifier: cls,
		resolver:   res,
		source:     src,
		assets:     make(map[string]*liveAssetState),
		endpoints:  make(map[endpointKey]*pendingEndpoint),
		subs:       make(map[chan LiveTick]struct{}),
	}, nil
}

// Start launches the resolver, periodic SQLite flusher, live SSE ticker, and packet capture.
func (e *Engine) Start(ctx context.Context) error {
	e.resolver.Start(ctx)

	// Periodically flush accumulated deltas to SQLite
	go e.flushLoop(ctx)
	// Broadcast 1-second live telemetry ticks to Web GUI clients
	go e.tickLoop(ctx)
	// Periodically enforce retention policies
	go e.pruneLoop(ctx)

	return e.source.Start(ctx, e.HandlePacket)
}

// HandlePacket processes a single parsed packet from any capture source.
func (e *Engine) HandlePacket(pkt capture.PacketMeta) {
	if pkt.DHCPHostname != "" {
		macStr := formatMAC(pkt.DHCPClientMAC)
		if !pkt.HasMAC || pkt.DHCPClientMAC == [6]byte{} {
			macStr = ""
		}
		if pkt.SrcIP.IsValid() && e.classifier.IsLocal(pkt.SrcIP) {
			e.resolver.RecordDHCPHost(macStr, pkt.SrcIP.String(), pkt.DHCPHostname)
		} else if pkt.DstIP.IsValid() && e.classifier.IsLocal(pkt.DstIP) {
			e.resolver.RecordDHCPHost(macStr, pkt.DstIP.String(), pkt.DHCPHostname)
		}
	}

	cls := e.classifier.Classify(pkt)
	if cls.Direction == DirIgnore || cls.AssetID == "" {
		return
	}

	ts := pkt.Timestamp.Unix()
	if ts <= 0 {
		ts = time.Now().Unix()
	}

	ipStr := cls.LocalIP.String()
	host := pkt.DHCPHostname
	if host == "" {
		host = e.resolver.LookupHost(ipStr, cls.LocalMAC)
	} else {
		e.resolver.RecordDHCPHost(cls.LocalMAC, ipStr, host)
	}

	e.mu.Lock()
	st, ok := e.assets[cls.AssetID]
	if !ok {
		st = &liveAssetState{
			id:     cls.AssetID,
			mac:    cls.LocalMAC,
			ip:     ipStr,
			vlanID: cls.VLANID,
			vendor: LookupVendor(cls.LocalMAC),
		}
		e.assets[cls.AssetID] = st
	}
	if cls.LocalMAC != "" && st.mac == "" {
		st.mac = cls.LocalMAC
		st.vendor = LookupVendor(cls.LocalMAC)
	}
	if ipStr != "" {
		st.ip = ipStr
	}
	if host != "" {
		st.hostname = host
	}
	if ts > st.lastSeen {
		st.lastSeen = ts
	}

	slotIdx := ts % sparklineSlots
	if slotIdx < 0 {
		slotIdx += sparklineSlots
	}
	if st.ring[slotIdx].sec != ts {
		st.ring[slotIdx] = secondSlot{sec: ts}
	}

	switch cls.Direction {
	case DirInternetDownload:
		st.pendingDownBytes += pkt.Length
		st.pendingDownPkts++
		st.ring[slotIdx].down += pkt.Length
		e.recordEndpointLocked(cls, 0, pkt.Length, ts)

	case DirInternetUpload:
		st.pendingUpBytes += pkt.Length
		st.pendingUpPkts++
		st.ring[slotIdx].up += pkt.Length
		e.recordEndpointLocked(cls, pkt.Length, 0, ts)

	case DirLocalLAN:
		st.pendingLanBytes += pkt.Length
	}
	e.mu.Unlock()
}

func (e *Engine) recordEndpointLocked(cls Classification, up, down uint64, ts int64) {
	if !cls.RemoteIP.IsValid() {
		return
	}
	// Cap in-memory pending endpoints to protect RAM during port scans
	if len(e.endpoints) > 8192 {
		return
	}
	k := endpointKey{
		assetID:  cls.AssetID,
		remoteIP: cls.RemoteIP.String(),
		port:     cls.RemotePort,
		proto:    cls.Proto,
	}
	ep, ok := e.endpoints[k]
	if !ok {
		ep = &pendingEndpoint{key: k}
		e.endpoints[k] = ep
	}
	ep.upBytes += up
	ep.downBytes += down
	if ts > ep.lastSeen {
		ep.lastSeen = ts
	}
}

// FlushNow writes all pending in-memory traffic deltas into SQLite immediately.
func (e *Engine) FlushNow() error {
	now := time.Now().Unix()
	bucketSec := int64(e.cfg.FlushIntervalSec)
	if bucketSec < 1 {
		bucketSec = 10
	}
	bucketTS := (now / bucketSec) * bucketSec

	e.mu.Lock()
	deltas := make([]store.AssetDelta, 0, len(e.assets))
	for _, st := range e.assets {
		if st.pendingUpBytes == 0 && st.pendingDownBytes == 0 && st.pendingLanBytes == 0 {
			continue
		}
		if st.hostname == "" {
			st.hostname = e.resolver.LookupHost(st.ip, st.mac)
		}
		deltas = append(deltas, store.AssetDelta{
			ID:            st.id,
			MAC:           st.mac,
			IP:            st.ip,
			VLANID:        st.vlanID,
			Hostname:      st.hostname,
			Vendor:        st.vendor,
			SeenAt:        st.lastSeen,
			InetUpBytes:   st.pendingUpBytes,
			InetDownBytes: st.pendingDownBytes,
			InetUpPkts:    st.pendingUpPkts,
			InetDownPkts:  st.pendingDownPkts,
			LanBytes:      st.pendingLanBytes,
		})
		st.pendingUpBytes = 0
		st.pendingDownBytes = 0
		st.pendingUpPkts = 0
		st.pendingDownPkts = 0
		st.pendingLanBytes = 0
	}

	endpoints := make([]store.EndpointDelta, 0, len(e.endpoints))
	for _, ep := range e.endpoints {
		endpoints = append(endpoints, store.EndpointDelta{
			AssetID:    ep.key.assetID,
			RemoteIP:   ep.key.remoteIP,
			RemoteHost: e.resolver.LookupHost(ep.key.remoteIP, ""),
			Port:       ep.key.port,
			Proto:      ep.key.proto,
			UpBytes:    ep.upBytes,
			DownBytes:  ep.downBytes,
			LastSeen:   ep.lastSeen,
		})
	}
	e.endpoints = make(map[endpointKey]*pendingEndpoint)
	e.mu.Unlock()

	if len(deltas) == 0 && len(endpoints) == 0 {
		return nil
	}
	return e.store.FlushBatch(bucketTS, deltas, endpoints)
}

// LiveSnapshot returns real-time throughput rates (last 10s average) and 30s sparklines
// for all currently active assets, plus aggregate per-VLAN live rates.
func (e *Engine) LiveSnapshot() (map[string]LiveMetrics, map[uint16][2]float64, float64, float64) {
	now := time.Now().Unix()
	cutoff := now - rateWindowSec

	e.mu.Lock()
	defer e.mu.Unlock()

	byAsset := make(map[string]LiveMetrics, len(e.assets))
	byVLAN := make(map[uint16][2]float64)
	var totalDown, totalUp float64

	for id, st := range e.assets {
		var winDown, winUp uint64
		spark := make([]float64, sparklineSlots)
		for offset := 0; offset < sparklineSlots; offset++ {
			sec := now - int64(sparklineSlots-1-offset)
			idx := sec % sparklineSlots
			if idx < 0 {
				idx += sparklineSlots
			}
			slot := st.ring[idx]
			if slot.sec == sec {
				spark[offset] = float64(slot.down + slot.up)
				if sec > cutoff && sec <= now {
					winDown += slot.down
					winUp += slot.up
				}
			}
		}

		downBps := float64(winDown) / float64(rateWindowSec)
		upBps := float64(winUp) / float64(rateWindowSec)
		if downBps > 0 || upBps > 0 || st.lastSeen >= now-60 {
			byAsset[id] = LiveMetrics{
				DownRateBps:  downBps,
				UpRateBps:    upBps,
				TotalRateBps: downBps + upBps,
				Sparkline:    spark,
				LastSeen:     st.lastSeen,
			}
			vr := byVLAN[st.vlanID]
			vr[0] += downBps
			vr[1] += upBps
			byVLAN[st.vlanID] = vr
			totalDown += downBps
			totalUp += upBps
		}
	}
	return byAsset, byVLAN, totalDown, totalUp
}

// CaptureStats returns live capture telemetry.
func (e *Engine) CaptureStats() capture.Stats {
	return e.source.Stats()
}

// Subscribe registers a listener channel for 1-second LiveTick updates.
func (e *Engine) Subscribe() chan LiveTick {
	ch := make(chan LiveTick, 4)
	e.subMu.Lock()
	e.subs[ch] = struct{}{}
	e.subMu.Unlock()
	return ch
}

// Unsubscribe removes a LiveTick listener channel.
func (e *Engine) Unsubscribe(ch chan LiveTick) {
	e.subMu.Lock()
	delete(e.subs, ch)
	e.subMu.Unlock()
}

func (e *Engine) flushLoop(ctx context.Context) {
	ticker := time.NewTicker(e.cfg.FlushInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = e.FlushNow()
			return
		case <-ticker.C:
			if err := e.FlushNow(); err != nil {
				log.Printf("tracker: flush error: %v", err)
			}
		}
	}
}

func (e *Engine) tickLoop(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			assets, vlans, downBps, upBps := e.LiveSnapshot()
			active := 0
			for _, m := range assets {
				if m.TotalRateBps > 0 {
					active++
				}
			}
			tick := LiveTick{
				Timestamp:    now.Unix(),
				TotalDownBps: downBps,
				TotalUpBps:   upBps,
				ActiveAssets: active,
				Capture:      e.source.Stats(),
				VLANRates:    vlans,
			}
			e.subMu.RLock()
			for ch := range e.subs {
				select {
				case ch <- tick:
				default:
				}
			}
			e.subMu.RUnlock()
		}
	}
}

func (e *Engine) pruneLoop(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := e.store.PruneOldData(e.cfg.RawRetentionHrs, e.cfg.RollupRetDays); err != nil {
				log.Printf("tracker: prune error: %v", err)
			}
		}
	}
}

// SeedDemoHistory populates 24 hours of realistic multi-VLAN historical traces on a fresh DB
// when running in --demo mode, so historical charts, sorting, and VLAN breakdowns work immediately.
func SeedDemoHistory(st *store.Store, devices []capture.SimDevice) error {
	has, err := st.HasSamples()
	if err != nil || has {
		return err
	}

	demoVLANs := []store.VLANInfo{
		{VLANID: 0, Name: "Management (Native)", Description: "Untagged infrastructure & hypervisors", Color: "#475569"},
		{VLANID: 10, Name: "Workstations", Description: "Engineering & design desktops/laptops", Color: "#0284c7"},
		{VLANID: 20, Name: "Servers & NAS", Description: "Kubernetes nodes & cloud-synced storage", Color: "#0d9488"},
		{VLANID: 30, Name: "IoT & Cameras", Description: "Isolated smart home & security cameras", Color: "#d97706"},
		{VLANID: 40, Name: "Guest Wi-Fi", Description: "Client-isolated visitor wireless", Color: "#be123c"},
		{VLANID: 50, Name: "Media & AV", Description: "4K streaming boxes & smart TVs", Color: "#4f46e5"},
	}
	for _, v := range demoVLANs {
		_ = st.EnsureVLAN(v)
	}

	remoteNames := map[string]string{
		"140.82.121.4":    "github.com",
		"142.250.179.110": "dl.google.com",
		"104.18.32.7":     "registry.npmjs.org",
		"52.216.108.45":   "s3.eu-west-3.amazonaws.com",
		"149.137.131.90":  "b2.backblazeb2.com",
		"23.246.48.132":   "cdn.nflxvideo.net",
		"151.101.65.140":  "fastly.media.net",
		"34.117.59.81":    "k8s.gcr.io",
		"185.199.108.153": "ghcr.io",
		"162.159.135.42":  "figma.com",
		"13.107.42.14":    "teams.microsoft.com",
		"35.186.224.25":   "ingest.camcloud.io",
		"172.217.22.14":   "googlevideo.com",
		"157.240.20.35":   "edge-star.instagram.com",
		"17.253.144.10":   "updates.cdn-apple.com",
		"104.16.132.229":  "cloudflare.com",
		"18.165.122.44":   "huggingface.co",
		"104.26.10.228":   "pypi.org",
		"1.1.1.1":         "one.one.one.one",
		"140.82.114.4":    "api.github.com",
		"151.101.194.132": "deb.debian.org",
		"8.8.8.8":         "dns.google",
	}

	rng := rand.New(rand.NewSource(42))
	now := time.Now().Unix()

	// 1) Seed 24h at 5-minute intervals (288 buckets) and last 2 hours at 60-second intervals
	start24h := ((now - 24*3600) / 300) * 300
	end5m := ((now - 3600) / 300) * 300

	for ts := start24h; ts < end5m; ts += 300 {
		hourFrac := float64((ts%86400)) / 3600.0
		deltas := make([]store.AssetDelta, 0, len(devices))
		for _, dev := range devices {
			mult := diurnalMultiplier(dev.VLANID, dev.Name, hourFrac)
			downB := uint64(dev.BaseDownKB * 1024 * 300 * mult * (0.75 + 0.5*rng.Float64()))
			upB := uint64(dev.BaseUpKB * 1024 * 300 * mult * (0.75 + 0.5*rng.Float64()))
			lanB := uint64(dev.LanKB * 1024 * 300 * (0.6 + 0.8*rng.Float64()))
			macStr := formatMAC(dev.MAC)
			id := fmt.Sprintf("mac:%s@v%d", macStr, dev.VLANID)
			deltas = append(deltas, store.AssetDelta{
				ID:            id,
				MAC:           macStr,
				IP:            dev.IP.String(),
				VLANID:        dev.VLANID,
				Hostname:      dev.Name,
				Vendor:        LookupVendor(macStr),
				SeenAt:        ts,
				InetDownBytes: downB,
				InetUpBytes:   upB,
				InetDownPkts:  downB/1200 + 1,
				InetUpPkts:    upB/900 + 1,
				LanBytes:      lanB,
			})
		}
		if err := st.FlushBatch(ts, deltas, nil); err != nil {
			return err
		}
	}

	// 2) Seed the most recent 60 minutes at 30-second resolution + realistic remote endpoints
	start1h := ((now - 3600) / 30) * 30
	end1h := (now / 10) * 10
	for ts := start1h; ts <= end1h; ts += 30 {
		wave := 1.0 + 0.35*math.Sin(float64(ts-start1h)/240.0)
		deltas := make([]store.AssetDelta, 0, len(devices))
		var eps []store.EndpointDelta

		for _, dev := range devices {
			spike := 1.0
			if rng.Float64() < dev.BurstProb*0.5 {
				spike = dev.BurstMult * 0.85
			}
			downB := uint64(dev.BaseDownKB * 1024 * 30 * wave * spike * (0.7 + 0.6*rng.Float64()))
			upB := uint64(dev.BaseUpKB * 1024 * 30 * (0.7 + 0.6*rng.Float64()) * (1.0 + 0.3*(spike-1.0)))
			lanB := uint64(dev.LanKB * 1024 * 30 * (0.6 + 0.8*rng.Float64()))
			macStr := formatMAC(dev.MAC)
			id := fmt.Sprintf("mac:%s@v%d", macStr, dev.VLANID)
			deltas = append(deltas, store.AssetDelta{
				ID:            id,
				MAC:           macStr,
				IP:            dev.IP.String(),
				VLANID:        dev.VLANID,
				Hostname:      dev.Name,
				Vendor:        LookupVendor(macStr),
				SeenAt:        ts,
				InetDownBytes: downB,
				InetUpBytes:   upB,
				InetDownPkts:  downB/1200 + 1,
				InetUpPkts:    upB/900 + 1,
				LanBytes:      lanB,
			})

			if len(dev.PeerIPs) > 0 && ts%120 == 0 {
				pIdx := rng.Intn(len(dev.PeerIPs))
				pip := dev.PeerIPs[pIdx].String()
				eps = append(eps, store.EndpointDelta{
					AssetID:    id,
					RemoteIP:   pip,
					RemoteHost: remoteNames[pip],
					Port:       dev.PeerPorts[pIdx],
					Proto:      dev.PeerProto,
					UpBytes:    upB,
					DownBytes:  downB,
					LastSeen:   ts,
				})
			}
		}
		if err := st.FlushBatch(ts, deltas, eps); err != nil {
			return err
		}
	}
	return nil
}

func diurnalMultiplier(vlan uint16, name string, hourUTC float64) float64 {
	switch {
	case name == "backup-nas-01":
		// Heavy off-site cloud backup window overnight, lighter during day
		if hourUTC >= 1 && hourUTC <= 6 {
			return 2.4
		}
		return 0.65
	case vlan == 50:
		// Evening streaming peak
		if hourUTC >= 18 && hourUTC <= 23 {
			return 1.9
		}
		return 0.35
	case vlan == 30:
		// Security cameras upload steadily 24/7
		return 0.95 + 0.15*math.Sin(hourUTC/3.8)
	case vlan == 10:
		// Workstations busy during work hours
		if hourUTC >= 8 && hourUTC <= 19 {
			return 1.4
		}
		return 0.25
	default:
		return 0.7 + 0.4*math.Sin(hourUTC/3.8)
	}
}
