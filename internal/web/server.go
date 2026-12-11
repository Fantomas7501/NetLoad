package web

import (
	"embed"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Fantomas7501/NetLoad/internal/config"
	"github.com/Fantomas7501/NetLoad/internal/store"
	"github.com/Fantomas7501/NetLoad/internal/tracker"
)

//go:embed static/*
var staticFS embed.FS

// Server exposes the NetLoad REST API, SSE live telemetry stream, and embedded Web GUI.
type Server struct {
	cfg    *config.Config
	store  *store.Store
	engine *tracker.Engine
	mux    *http.ServeMux
}

// NewServer constructs an HTTP server wired to the store and live tracker engine.
func NewServer(cfg *config.Config, st *store.Store, eng *tracker.Engine) (*Server, error) {
	s := &Server{
		cfg:    cfg,
		store:  st,
		engine: eng,
		mux:    http.NewServeMux(),
	}

	s.mux.HandleFunc("/api/overview", s.handleOverview)
	s.mux.HandleFunc("/api/assets", s.handleAssets)
	s.mux.HandleFunc("/api/assets/", s.handleAssetByID)
	s.mux.HandleFunc("/api/trace", s.handleTrace)
	s.mux.HandleFunc("/api/cumulative", s.handleCumulative)
	s.mux.HandleFunc("/api/cumulative/export", s.handleCumulativeExport)
	s.mux.HandleFunc("/api/compare", s.handleCompare)
	s.mux.HandleFunc("/api/vlans", s.handleVLANs)
	s.mux.HandleFunc("/api/vlans/", s.handleVLANByID)
	s.mux.HandleFunc("/api/status", s.handleStatus)
	s.mux.HandleFunc("/api/stream", s.handleStream)

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return nil, err
	}
	fileServer := http.FileServer(http.FS(sub))
	s.mux.Handle("/", fileServer)

	return s, nil
}

// Handler returns the root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rangeName := queryDefault(r, "range", "1h")
	fromTS, toTS, _, useRollup := store.ResolveRange(rangeName, time.Now())
	vlanFilter := parseOptionalInt(r.URL.Query().Get("vlan"))

	assets, err := s.store.QueryAssets(store.AssetQueryOptions{
		FromTS:    fromTS,
		ToTS:      toTS,
		VLANID:    vlanFilter,
		UseRollup: useRollup,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	liveByAsset, liveByVLAN, totalDownBps, totalUpBps := s.engine.LiveSnapshot()
	var winDown, winUp, winLan uint64
	var topDownloader, topUploader *store.AssetRecord
	activeNow := 0

	for i := range assets {
		if lm, ok := liveByAsset[assets[i].ID]; ok {
			assets[i].DownRateBps = lm.DownRateBps
			assets[i].UpRateBps = lm.UpRateBps
			assets[i].TotalRateBps = lm.TotalRateBps
			if lm.LastSeen > assets[i].LastSeen {
				assets[i].LastSeen = lm.LastSeen
			}
			if lm.TotalRateBps > 0 {
				activeNow++
			}
		}
		winDown += assets[i].InetDownBytes
		winUp += assets[i].InetUpBytes
		winLan += assets[i].LanBytes

		if topDownloader == nil || assets[i].InetDownBytes > topDownloader.InetDownBytes {
			c := assets[i]
			topDownloader = &c
		}
		if topUploader == nil || assets[i].InetUpBytes > topUploader.InetUpBytes {
			c := assets[i]
			topUploader = &c
		}
	}

	// If filtered by VLAN, scope live aggregate rate to that VLAN.
	if vlanFilter != nil {
		if vr, ok := liveByVLAN[uint16(*vlanFilter)]; ok {
			totalDownBps = vr[0]
			totalUpBps = vr[1]
		} else {
			totalDownBps = 0
			totalUpBps = 0
		}
	}

	vlans, err := s.store.QueryVLANs(fromTS, toTS, useRollup)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for i := range vlans {
		if vr, ok := liveByVLAN[vlans[i].VLANID]; ok {
			vlans[i].DownRateBps = vr[0]
			vlans[i].UpRateBps = vr[1]
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"range":              rangeName,
		"from":               fromTS,
		"to":                 toTS,
		"total_down_bytes":   winDown,
		"total_up_bytes":     winUp,
		"total_inet_bytes":   winDown + winUp,
		"total_lan_bytes":    winLan,
		"live_down_bps":      totalDownBps,
		"live_up_bps":        totalUpBps,
		"asset_count":        len(assets),
		"active_asset_count": activeNow,
		"vlan_count":         len(vlans),
		"top_downloader":     topDownloader,
		"top_uploader":       topUploader,
		"vlans":              vlans,
		"capture":            s.engine.CaptureStats(),
		"db_size_bytes":      s.store.FileSizeBytes(),
	})
}

func (s *Server) handleAssets(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	rangeName := queryDefault(r, "range", "1h")
	fromTS, toTS, _, useRollup := store.ResolveRange(rangeName, time.Now())
	vlanFilter := parseOptionalInt(q.Get("vlan"))
	search := q.Get("search")
	sortBy := queryDefault(r, "sort", "total_bytes")
	sortDir := queryDefault(r, "dir", "desc")
	activity := queryDefault(r, "activity", "all")

	assets, err := s.store.QueryAssets(store.AssetQueryOptions{
		FromTS:    fromTS,
		ToTS:      toTS,
		VLANID:    vlanFilter,
		Search:    search,
		UseRollup: useRollup,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	liveByAsset, _, _, _ := s.engine.LiveSnapshot()
	filtered := make([]store.AssetRecord, 0, len(assets))
	for i := range assets {
		a := assets[i]
		if lm, ok := liveByAsset[a.ID]; ok {
			a.DownRateBps = lm.DownRateBps
			a.UpRateBps = lm.UpRateBps
			a.TotalRateBps = lm.TotalRateBps
			a.Sparkline = lm.Sparkline
			if lm.LastSeen > a.LastSeen {
				a.LastSeen = lm.LastSeen
			}
		}

		switch activity {
		case "active":
			if a.TotalRateBps <= 0 {
				continue
			}
		case "upload_heavy":
			if a.InetTotalBytes == 0 || float64(a.InetUpBytes)/float64(a.InetTotalBytes) < 0.5 {
				continue
			}
		case "download_heavy":
			if a.InetTotalBytes == 0 || float64(a.InetDownBytes)/float64(a.InetTotalBytes) < 0.5 {
				continue
			}
		}
		filtered = append(filtered, a)
	}

	sortAssets(filtered, sortBy, sortDir)

	writeJSON(w, http.StatusOK, map[string]any{
		"range":  rangeName,
		"from":   fromTS,
		"to":     toTS,
		"count":  len(filtered),
		"assets": filtered,
	})
}

func (s *Server) handleAssetByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/assets/")
	if rest == "" {
		writeErr(w, http.StatusBadRequest, "missing asset id")
		return
	}

	// Check for /api/assets/{id}/export
	if strings.HasSuffix(rest, "/export") {
		rawID := strings.TrimSuffix(rest, "/export")
		assetID, err := url.PathUnescape(rawID)
		if err != nil || assetID == "" {
			writeErr(w, http.StatusBadRequest, "invalid asset id")
			return
		}
		s.handleAssetExport(w, r, assetID)
		return
	}

	assetID, err := url.PathUnescape(rest)
	if err != nil || assetID == "" {
		writeErr(w, http.StatusBadRequest, "invalid asset id")
		return
	}

	switch r.Method {
	case http.MethodGet:
		rangeName := queryDefault(r, "range", "1h")
		fromTS, toTS, bucketSec, useRollup := s.store.ResolveRangeForStore(rangeName, time.Now())

		asset, err := s.store.GetAsset(assetID, fromTS, toTS, useRollup)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if asset == nil {
			writeErr(w, http.StatusNotFound, "asset not found")
			return
		}

		liveByAsset, _, _, _ := s.engine.LiveSnapshot()
		if lm, ok := liveByAsset[asset.ID]; ok {
			asset.DownRateBps = lm.DownRateBps
			asset.UpRateBps = lm.UpRateBps
			asset.TotalRateBps = lm.TotalRateBps
			asset.Sparkline = lm.Sparkline
			if lm.LastSeen > asset.LastSeen {
				asset.LastSeen = lm.LastSeen
			}
		}

		trace, err := s.store.QueryTrace(rangeName, fromTS, toTS, bucketSec, useRollup, assetID, nil)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		endpoints, err := s.store.QueryAssetEndpoints(assetID, 15)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"asset":     asset,
			"trace":     trace,
			"endpoints": endpoints,
		})

	case http.MethodPatch:
		var body struct {
			CustomName string `json:"custom_name"`
			Notes      string `json:"notes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
		if err := s.store.UpdateAssetMeta(assetID, strings.TrimSpace(body.CustomName), strings.TrimSpace(body.Notes)); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *Server) handleAssetExport(w http.ResponseWriter, r *http.Request, assetID string) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rangeName := queryDefault(r, "range", "24h")
	format := queryDefault(r, "format", "csv")
	fromTS, toTS, bucketSec, useRollup := s.store.ResolveRangeForStore(rangeName, time.Now())

	asset, err := s.store.GetAsset(assetID, fromTS, toTS, useRollup)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if asset == nil {
		writeErr(w, http.StatusNotFound, "asset not found")
		return
	}
	trace, err := s.store.QueryTrace(rangeName, fromTS, toTS, bucketSec, useRollup, assetID, nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	safeName := strings.NewReplacer(":", "-", "@", "_", "/", "_", " ", "_").Replace(asset.DisplayName)
	if format == "json" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"netload_%s_%s.json\"", safeName, rangeName))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"asset": asset,
			"trace": trace,
		})
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"netload_%s_%s.csv\"", safeName, rangeName))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		"timestamp_utc", "unix_ts", "bucket_sec",
		"inet_download_bytes", "inet_upload_bytes", "inet_download_bps", "inet_upload_bps",
		"cum_download_bytes", "cum_upload_bytes", "cum_total_bytes", "lan_bytes",
	})
	for _, pt := range trace.Points {
		_ = cw.Write([]string{
			time.Unix(pt.Timestamp, 0).UTC().Format(time.RFC3339),
			strconv.FormatInt(pt.Timestamp, 10),
			strconv.FormatInt(pt.BucketSec, 10),
			strconv.FormatUint(pt.InetDownBytes, 10),
			strconv.FormatUint(pt.InetUpBytes, 10),
			fmt.Sprintf("%.2f", pt.DownRateBps),
			fmt.Sprintf("%.2f", pt.UpRateBps),
			strconv.FormatUint(pt.CumDownBytes, 10),
			strconv.FormatUint(pt.CumUpBytes, 10),
			strconv.FormatUint(pt.CumTotalBytes, 10),
			strconv.FormatUint(pt.LanBytes, 10),
		})
	}
	cw.Flush()
}

func (s *Server) handleTrace(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rangeName := queryDefault(r, "range", "1h")
	vlanFilter := parseOptionalInt(r.URL.Query().Get("vlan"))
	assetID := r.URL.Query().Get("asset_id")
	fromTS, toTS, bucketSec, useRollup := s.store.ResolveRangeForStore(rangeName, time.Now())

	trace, err := s.store.QueryTrace(rangeName, fromTS, toTS, bucketSec, useRollup, assetID, vlanFilter)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, trace)
}

func (s *Server) handleCumulative(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	rangeName := queryDefault(r, "range", "24h")
	vlanFilter := parseOptionalInt(q.Get("vlan"))
	search := q.Get("search")
	topMetric := queryDefault(r, "metric", "total")
	sortBy := queryDefault(r, "sort", "cum_total")
	sortDir := queryDefault(r, "dir", "desc")
	topN := 6
	if v, err := strconv.Atoi(q.Get("top")); err == nil && v >= 1 && v <= 10 {
		topN = v
	}

	fromTS, toTS, bucketSec, useRollup := s.store.ResolveRangeForStore(rangeName, time.Now())
	resp, err := s.store.QueryCumulative(rangeName, fromTS, toTS, bucketSec, useRollup, vlanFilter, search, topN, topMetric)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	sortCumulativeAssets(resp.Assets, sortBy, sortDir)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleCumulativeExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rangeName := queryDefault(r, "range", "24h")
	format := queryDefault(r, "format", "csv")
	vlanFilter := parseOptionalInt(r.URL.Query().Get("vlan"))

	fromTS, toTS, bucketSec, useRollup := s.store.ResolveRangeForStore(rangeName, time.Now())
	resp, err := s.store.QueryCumulative(rangeName, fromTS, toTS, bucketSec, useRollup, vlanFilter, "", 6, "total")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	scope := "all-vlans"
	if vlanFilter != nil {
		scope = fmt.Sprintf("vlan%d", *vlanFilter)
	}
	if format == "json" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"netload_cumulative_%s_%s.json\"", scope, rangeName))
		_ = json.NewEncoder(w).Encode(resp)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"netload_cumulative_%s_%s.csv\"", scope, rangeName))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		"timestamp_utc", "unix_ts", "bucket_sec",
		"interval_down_bytes", "interval_up_bytes", "interval_lan_bytes",
		"cumulative_down_bytes", "cumulative_up_bytes", "cumulative_total_bytes", "cumulative_lan_bytes",
	})
	for _, pt := range resp.Points {
		_ = cw.Write([]string{
			time.Unix(pt.Timestamp, 0).UTC().Format(time.RFC3339),
			strconv.FormatInt(pt.Timestamp, 10),
			strconv.FormatInt(pt.BucketSec, 10),
			strconv.FormatUint(pt.InetDownBytes, 10),
			strconv.FormatUint(pt.InetUpBytes, 10),
			strconv.FormatUint(pt.LanBytes, 10),
			strconv.FormatUint(pt.CumDownBytes, 10),
			strconv.FormatUint(pt.CumUpBytes, 10),
			strconv.FormatUint(pt.CumTotalBytes, 10),
			strconv.FormatUint(pt.CumLanBytes, 10),
		})
	}
	cw.Flush()
}

func sortCumulativeAssets(assets []store.CumulativeAssetRow, sortBy, sortDir string) {
	asc := strings.EqualFold(sortDir, "asc")
	sort.SliceStable(assets, func(i, j int) bool {
		a, b := assets[i], assets[j]
		var cmp int
		switch sortBy {
		case "name":
			cmp = strings.Compare(strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName))
		case "vlan":
			cmp = cmpUint(uint64(a.VLANID), uint64(b.VLANID))
		case "cum_down":
			cmp = cmpUint(a.CumDownBytes, b.CumDownBytes)
		case "cum_up":
			cmp = cmpUint(a.CumUpBytes, b.CumUpBytes)
		case "cum_total":
			cmp = cmpUint(a.CumTotalBytes, b.CumTotalBytes)
		case "share":
			cmp = cmpFloat(a.SharePct, b.SharePct)
		case "up_ratio":
			cmp = cmpFloat(a.UpRatioPct, b.UpRatioPct)
		case "peak_bucket":
			cmp = cmpUint(a.PeakBucketBytes, b.PeakBucketBytes)
		case "lan":
			cmp = cmpUint(a.LanBytes, b.LanBytes)
		default:
			cmp = cmpUint(a.CumTotalBytes, b.CumTotalBytes)
		}
		if cmp == 0 {
			cmp = cmpUint(a.CumTotalBytes, b.CumTotalBytes)
		}
		if asc {
			return cmp < 0
		}
		return cmp > 0
	})
}

func (s *Server) handleCompare(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	idsRaw := r.URL.Query().Get("ids")
	if idsRaw == "" {
		writeJSON(w, http.StatusOK, map[string]any{"series": []any{}})
		return
	}
	parts := strings.Split(idsRaw, ",")
	ids := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && len(ids) < 6 {
			ids = append(ids, p)
		}
	}

	rangeName := queryDefault(r, "range", "1h")
	fromTS, toTS, bucketSec, useRollup := s.store.ResolveRangeForStore(rangeName, time.Now())
	series, err := s.store.QueryCompareTraces(rangeName, fromTS, toTS, bucketSec, useRollup, ids)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"range":      rangeName,
		"from":       fromTS,
		"to":         toTS,
		"bucket_sec": bucketSec,
		"series":     series,
	})
}

func (s *Server) handleVLANs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	rangeName := queryDefault(r, "range", "1h")
	fromTS, toTS, _, useRollup := store.ResolveRange(rangeName, time.Now())
	vlans, err := s.store.QueryVLANs(fromTS, toTS, useRollup)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_, liveByVLAN, _, _ := s.engine.LiveSnapshot()
	for i := range vlans {
		if vr, ok := liveByVLAN[vlans[i].VLANID]; ok {
			vlans[i].DownRateBps = vr[0]
			vlans[i].UpRateBps = vr[1]
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"vlans": vlans})
}

func (s *Server) handleVLANByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	idStr := strings.TrimPrefix(r.URL.Path, "/api/vlans/")
	vid, err := strconv.Atoi(idStr)
	if err != nil || vid < 0 || vid > 4095 {
		writeErr(w, http.StatusBadRequest, "invalid VLAN ID (0-4095)")
		return
	}
	var body struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Color       string `json:"color"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	if err := s.store.UpsertVLAN(store.VLANInfo{
		VLANID:      uint16(vid),
		Name:        strings.TrimSpace(body.Name),
		Description: strings.TrimSpace(body.Description),
		Color:       strings.TrimSpace(body.Color),
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"capture":               s.engine.CaptureStats(),
		"listen_addr":           s.cfg.ListenAddr,
		"db_path":               s.cfg.DBPath,
		"db_size_bytes":         s.store.FileSizeBytes(),
		"identity_mode":         s.cfg.IdentityMode,
		"promiscuous":           s.cfg.Promiscuous,
		"flush_interval_sec":    s.cfg.FlushIntervalSec,
		"raw_retention_hours":   s.cfg.RawRetentionHrs,
		"rollup_retention_days": s.cfg.RollupRetDays,
		"local_cidrs":           s.cfg.LocalCIDRs,
	})
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := s.engine.Subscribe()
	defer s.engine.Unsubscribe(ch)

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case tick := <-ch:
			data, err := json.Marshal(tick)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: tick\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}
}

func sortAssets(assets []store.AssetRecord, sortBy, sortDir string) {
	asc := strings.EqualFold(sortDir, "asc")
	sort.SliceStable(assets, func(i, j int) bool {
		a, b := assets[i], assets[j]
		var cmp int
		switch sortBy {
		case "down_rate":
			cmp = cmpFloat(a.DownRateBps, b.DownRateBps)
		case "up_rate":
			cmp = cmpFloat(a.UpRateBps, b.UpRateBps)
		case "total_rate":
			cmp = cmpFloat(a.TotalRateBps, b.TotalRateBps)
		case "down_bytes":
			cmp = cmpUint(a.InetDownBytes, b.InetDownBytes)
		case "up_bytes":
			cmp = cmpUint(a.InetUpBytes, b.InetUpBytes)
		case "total_bytes":
			cmp = cmpUint(a.InetTotalBytes, b.InetTotalBytes)
		case "up_ratio":
			ra := upRatio(a)
			rb := upRatio(b)
			cmp = cmpFloat(ra, rb)
		case "lan_bytes":
			cmp = cmpUint(a.LanBytes, b.LanBytes)
		case "vlan":
			cmp = cmpUint(uint64(a.VLANID), uint64(b.VLANID))
		case "name":
			cmp = strings.Compare(strings.ToLower(a.DisplayName), strings.ToLower(b.DisplayName))
		case "ip":
			cmp = strings.Compare(a.IP, b.IP)
		case "last_seen":
			cmp = cmpInt64(a.LastSeen, b.LastSeen)
		default:
			cmp = cmpUint(a.InetTotalBytes, b.InetTotalBytes)
		}
		if cmp == 0 {
			cmp = cmpUint(a.InetTotalBytes, b.InetTotalBytes)
		}
		if asc {
			return cmp < 0
		}
		return cmp > 0
	})
}

func upRatio(a store.AssetRecord) float64 {
	if a.InetTotalBytes == 0 {
		return 0
	}
	return float64(a.InetUpBytes) / float64(a.InetTotalBytes)
}

func cmpFloat(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func cmpUint(a, b uint64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func cmpInt64(a, b int64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func queryDefault(r *http.Request, key, def string) string {
	if v := r.URL.Query().Get(key); v != "" {
		return v
	}
	return def
}

func parseOptionalInt(s string) *int {
	if s == "" || s == "all" {
		return nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return nil
	}
	return &v
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
