package store

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// CumulativeAssetSeries represents a top asset's aligned cumulative volume curve over time.
type CumulativeAssetSeries struct {
	AssetID       string   `json:"asset_id"`
	DisplayName   string   `json:"display_name"`
	IP            string   `json:"ip"`
	VLANID        uint16   `json:"vlan_id"`
	VLANName      string   `json:"vlan_name"`
	TotalDown     uint64   `json:"total_down_bytes"`
	TotalUp       uint64   `json:"total_up_bytes"`
	TotalInet     uint64   `json:"total_inet_bytes"`
	SharePct      float64  `json:"share_pct"`
	CumDownPoints []uint64 `json:"cum_down_points"`
	CumUpPoints   []uint64 `json:"cum_up_points"`
	CumTotPoints  []uint64 `json:"cum_total_points"`
}

// CumulativeAssetRow summarizes one asset's cumulative contribution over a time window.
type CumulativeAssetRow struct {
	ID              string    `json:"id"`
	MAC             string    `json:"mac"`
	IP              string    `json:"ip"`
	VLANID          uint16    `json:"vlan_id"`
	VLANName        string    `json:"vlan_name"`
	VLANColor       string    `json:"vlan_color"`
	DisplayName     string    `json:"display_name"`
	Vendor          string    `json:"vendor"`
	FirstSeen       int64     `json:"first_seen"`
	LastSeen        int64     `json:"last_seen"`
	CumDownBytes    uint64    `json:"cum_down_bytes"`
	CumUpBytes      uint64    `json:"cum_up_bytes"`
	CumTotalBytes   uint64    `json:"cum_total_bytes"`
	LanBytes        uint64    `json:"lan_bytes"`
	SharePct        float64   `json:"share_pct"`
	UpRatioPct      float64   `json:"up_ratio_pct"`
	PeakBucketBytes uint64    `json:"peak_bucket_bytes"`
	CumSparkline    []float64 `json:"cum_sparkline"`
}

// CumulativeVLANRow summarizes one VLAN's cumulative volume and share over a time window.
type CumulativeVLANRow struct {
	VLANID        uint16  `json:"vlan_id"`
	Name          string  `json:"name"`
	Color         string  `json:"color"`
	AssetCount    int     `json:"asset_count"`
	CumDownBytes  uint64  `json:"cum_down_bytes"`
	CumUpBytes    uint64  `json:"cum_up_bytes"`
	CumTotalBytes uint64  `json:"cum_total_bytes"`
	LanBytes      uint64  `json:"lan_bytes"`
	SharePct      float64 `json:"share_pct"`
}

// CumulativeResponse bundles the cumulative volume timeline, top-asset growth curves,
// VLAN shares, and per-asset contribution leaderboard for the Cumulative Web GUI view.
type CumulativeResponse struct {
	Range               string                  `json:"range"`
	From                int64                   `json:"from"`
	To                  int64                   `json:"to"`
	BucketSec           int64                   `json:"bucket_sec"`
	TotalDownBytes      uint64                  `json:"total_down_bytes"`
	TotalUpBytes        uint64                  `json:"total_up_bytes"`
	TotalInetBytes      uint64                  `json:"total_inet_bytes"`
	TotalLanBytes       uint64                  `json:"total_lan_bytes"`
	DownSharePct        float64                 `json:"down_share_pct"`
	UpSharePct          float64                 `json:"up_share_pct"`
	BurnRateBytesPerDay float64                 `json:"burn_rate_bytes_per_day"`
	PeakBucketBytes     uint64                  `json:"peak_bucket_bytes"`
	PeakBucketTS        int64                   `json:"peak_bucket_ts"`
	AssetCount          int                     `json:"asset_count"`
	VLANCount           int                     `json:"vlan_count"`
	Points              []TracePoint            `json:"points"`
	TopAssets           []CumulativeAssetSeries `json:"top_assets"`
	VLANs               []CumulativeVLANRow     `json:"vlans"`
	Assets              []CumulativeAssetRow    `json:"assets"`
}

// ResolveRangeForStore resolves named ranges including "all" (full DB history).
func (s *Store) ResolveRangeForStore(rangeName string, now time.Time) (int64, int64, int64, bool) {
	if rangeName != "all" {
		return ResolveRange(rangeName, now)
	}
	to := now.Unix()
	earliest := s.earliestTimestamp()
	if earliest <= 0 || earliest >= to-60 {
		return to - 24*3600, to, 600, true
	}
	span := to - earliest
	useRollup := span > 6*3600
	// Target ~120 buckets across the full observed span
	bucketSec := span / 120
	if useRollup {
		if bucketSec < 300 {
			bucketSec = 300
		} else {
			bucketSec = ((bucketSec + 299) / 300) * 300
		}
	} else {
		if bucketSec < 30 {
			bucketSec = 30
		} else {
			bucketSec = ((bucketSec + 29) / 30) * 30
		}
	}
	return earliest, to, bucketSec, useRollup
}

func (s *Store) earliestTimestamp() int64 {
	var minTS int64
	_ = s.db.Query("SELECT COALESCE(MIN(ts), 0) FROM traffic_rollups_5m", nil, func(row sqliteRow) error {
		minTS = row.Int64(0)
		return nil
	})
	if minTS == 0 {
		_ = s.db.Query("SELECT COALESCE(MIN(ts), 0) FROM traffic_samples", nil, func(row sqliteRow) error {
			minTS = row.Int64(0)
			return nil
		})
	}
	return minTS
}

// QueryCumulative computes cumulative Internet volume trajectories over time, per-asset
// cumulative contributions, growth curves for top N assets, and per-VLAN cumulative shares.
func (s *Store) QueryCumulative(
	rangeName string,
	fromTS, toTS, bucketSec int64,
	useRollup bool,
	vlanID *int,
	search string,
	topN int,
	topMetric string,
) (CumulativeResponse, error) {
	if topN <= 0 || topN > 10 {
		topN = 6
	}
	trace, err := s.QueryTrace(rangeName, fromTS, toTS, bucketSec, useRollup, "", vlanID)
	if err != nil {
		return CumulativeResponse{}, err
	}

	totalInet := trace.TotalDownBytes + trace.TotalUpBytes
	resp := CumulativeResponse{
		Range:          rangeName,
		From:           trace.From,
		To:             trace.To,
		BucketSec:      trace.BucketSec,
		TotalDownBytes: trace.TotalDownBytes,
		TotalUpBytes:   trace.TotalUpBytes,
		TotalInetBytes: totalInet,
		TotalLanBytes:  trace.TotalLanBytes,
		Points:         trace.Points,
	}

	if totalInet > 0 {
		resp.DownSharePct = float64(trace.TotalDownBytes) / float64(totalInet) * 100
		resp.UpSharePct = 100 - resp.DownSharePct
	}

	// Find peak single-interval Internet volume and active span for daily burn projection
	var firstActiveTS, lastActiveTS int64
	for _, pt := range trace.Points {
		bucketInet := pt.InetDownBytes + pt.InetUpBytes
		if bucketInet > resp.PeakBucketBytes {
			resp.PeakBucketBytes = bucketInet
			resp.PeakBucketTS = pt.Timestamp
		}
		if bucketInet > 0 {
			if firstActiveTS == 0 {
				firstActiveTS = pt.Timestamp
			}
			lastActiveTS = pt.Timestamp + pt.BucketSec
		}
	}

	elapsedSec := float64(lastActiveTS - firstActiveTS)
	if elapsedSec < float64(trace.BucketSec) {
		elapsedSec = float64(len(trace.Points)) * float64(trace.BucketSec)
	}
	if elapsedSec > 0 && totalInet > 0 {
		resp.BurnRateBytesPerDay = (float64(totalInet) / elapsedSec) * 86400.0
	}

	// VLAN cumulative breakdown (always full network VLANs so user can switch filter freely)
	vlans, err := s.QueryVLANs(fromTS, toTS, useRollup)
	if err != nil {
		return CumulativeResponse{}, err
	}
	var allVLANInet uint64
	for _, v := range vlans {
		allVLANInet += v.InetDown + v.InetUp
	}
	vlanRows := make([]CumulativeVLANRow, 0, len(vlans))
	for _, v := range vlans {
		tot := v.InetDown + v.InetUp
		share := 0.0
		if allVLANInet > 0 {
			share = float64(tot) / float64(allVLANInet) * 100
		}
		vlanRows = append(vlanRows, CumulativeVLANRow{
			VLANID:        v.VLANID,
			Name:          v.Name,
			Color:         v.Color,
			AssetCount:    v.AssetCount,
			CumDownBytes:  v.InetDown,
			CumUpBytes:    v.InetUp,
			CumTotalBytes: tot,
			LanBytes:      v.LanBytes,
			SharePct:      share,
		})
	}
	resp.VLANs = vlanRows
	resp.VLANCount = len(vlanRows)

	// Per-asset cumulative metrics in the selected window & VLAN/search filter
	assets, err := s.QueryAssets(AssetQueryOptions{
		FromTS:    fromTS,
		ToTS:      toTS,
		VLANID:    vlanID,
		Search:    search,
		UseRollup: useRollup,
	})
	if err != nil {
		return CumulativeResponse{}, err
	}

	// Fetch bucketed per-asset volumes in a single grouped query for peak interval + growth sparklines + top asset curves
	table := "traffic_samples"
	if useRollup {
		table = "traffic_rollups_5m"
	}
	var where []string
	var args []any
	args = append(args, trace.BucketSec, trace.BucketSec, trace.From, trace.To+trace.BucketSec)
	where = append(where, "ts >= ? AND ts <= ?")
	if vlanID != nil {
		where = append(where, "vlan_id = ?")
		args = append(args, *vlanID)
	}

	bucketQuery := fmt.Sprintf(`
		SELECT
			asset_id,
			(ts / ?) * ? AS bucket,
			COALESCE(SUM(inet_down_bytes), 0),
			COALESCE(SUM(inet_up_bytes), 0)
		FROM %s
		WHERE %s
		GROUP BY asset_id, bucket
		ORDER BY asset_id, bucket ASC
	`, table, strings.Join(where, " AND "))

	perAssetBuckets := make(map[string]map[int64]bucketVal)
	perAssetPeak := make(map[string]uint64)

	err = s.db.Query(bucketQuery, args, func(row sqliteRow) error {
		aid := row.String(0)
		b := row.Int64(1)
		d := row.Uint64(2)
		u := row.Uint64(3)
		m, ok := perAssetBuckets[aid]
		if !ok {
			m = make(map[int64]bucketVal)
			perAssetBuckets[aid] = m
		}
		m[b] = bucketVal{down: d, up: u}
		if d+u > perAssetPeak[aid] {
			perAssetPeak[aid] = d + u
		}
		return nil
	})
	if err != nil {
		return CumulativeResponse{}, err
	}

	// Build asset contribution rows with normalized 24-point cumulative growth sparklines
	nPts := len(trace.Points)
	assetRows := make([]CumulativeAssetRow, 0, len(assets))
	for _, a := range assets {
		share := 0.0
		if totalInet > 0 {
			share = float64(a.InetTotalBytes) / float64(totalInet) * 100
		}
		upRatio := 0.0
		if a.InetTotalBytes > 0 {
			upRatio = float64(a.InetUpBytes) / float64(a.InetTotalBytes) * 100
		}

		bMap := perAssetBuckets[a.ID]
		spark := buildCumulativeSparkline(trace.Points, bMap, 24)

		assetRows = append(assetRows, CumulativeAssetRow{
			ID:              a.ID,
			MAC:             a.MAC,
			IP:              a.IP,
			VLANID:          a.VLANID,
			VLANName:        a.VLANName,
			VLANColor:       a.VLANColor,
			DisplayName:     a.DisplayName,
			Vendor:          a.Vendor,
			FirstSeen:       a.FirstSeen,
			LastSeen:        a.LastSeen,
			CumDownBytes:    a.InetDownBytes,
			CumUpBytes:      a.InetUpBytes,
			CumTotalBytes:   a.InetTotalBytes,
			LanBytes:        a.LanBytes,
			SharePct:        share,
			UpRatioPct:      upRatio,
			PeakBucketBytes: perAssetPeak[a.ID],
			CumSparkline:    spark,
		})
	}
	resp.Assets = assetRows
	resp.AssetCount = len(assetRows)

	// Select top N assets by chosen metric for the aligned Cumulative Growth chart
	sorted := append([]CumulativeAssetRow(nil), assetRows...)
	sort.SliceStable(sorted, func(i, j int) bool {
		switch topMetric {
		case "down":
			return sorted[i].CumDownBytes > sorted[j].CumDownBytes
		case "up":
			return sorted[i].CumUpBytes > sorted[j].CumUpBytes
		default:
			return sorted[i].CumTotalBytes > sorted[j].CumTotalBytes
		}
	})
	if len(sorted) > topN {
		sorted = sorted[:topN]
	}

	topSeries := make([]CumulativeAssetSeries, 0, len(sorted))
	for _, a := range sorted {
		bMap := perAssetBuckets[a.ID]
		cumDown := make([]uint64, nPts)
		cumUp := make([]uint64, nPts)
		cumTot := make([]uint64, nPts)
		var rd, ru uint64
		for i, pt := range trace.Points {
			if bv, ok := bMap[pt.Timestamp]; ok {
				rd += bv.down
				ru += bv.up
			}
			cumDown[i] = rd
			cumUp[i] = ru
			cumTot[i] = rd + ru
		}
		topSeries = append(topSeries, CumulativeAssetSeries{
			AssetID:       a.ID,
			DisplayName:   a.DisplayName,
			IP:            a.IP,
			VLANID:        a.VLANID,
			VLANName:      a.VLANName,
			TotalDown:     a.CumDownBytes,
			TotalUp:       a.CumUpBytes,
			TotalInet:     a.CumTotalBytes,
			SharePct:      a.SharePct,
			CumDownPoints: cumDown,
			CumUpPoints:   cumUp,
			CumTotPoints:  cumTot,
		})
	}
	resp.TopAssets = topSeries
	return resp, nil
}

type bucketVal struct {
	down uint64
	up   uint64
}

func buildCumulativeSparkline(points []TracePoint, bMap map[int64]bucketVal, targetLen int) []float64 {
	if len(points) == 0 {
		return nil
	}
	raw := make([]float64, len(points))
	var running uint64
	for i, pt := range points {
		if bv, ok := bMap[pt.Timestamp]; ok {
			running += bv.down + bv.up
		}
		raw[i] = float64(running)
	}
	if len(raw) <= targetLen {
		return raw
	}
	out := make([]float64, targetLen)
	for i := 0; i < targetLen; i++ {
		idx := (i * (len(raw) - 1)) / (targetLen - 1)
		out[i] = raw[idx]
	}
	return out
}
