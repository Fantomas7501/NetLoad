package store

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Store manages persistent SQLite storage for assets, VLAN labels, historical traffic traces,
// and top remote Internet endpoints.
type Store struct {
	db   *sqliteDB
	path string
}

// VLANInfo describes a monitored VLAN and its optional label/color metadata.
type VLANInfo struct {
	VLANID      uint16  `json:"vlan_id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Color       string  `json:"color"`
	AssetCount  int     `json:"asset_count,omitempty"`
	InetDown    uint64  `json:"inet_down_bytes,omitempty"`
	InetUp      uint64  `json:"inet_up_bytes,omitempty"`
	LanBytes    uint64  `json:"lan_bytes,omitempty"`
	DownRateBps float64 `json:"down_rate_bps,omitempty"`
	UpRateBps   float64 `json:"up_rate_bps,omitempty"`
}

// AssetRecord represents a tracked LAN device (identified by MAC+VLAN or IP+VLAN).
type AssetRecord struct {
	ID             string    `json:"id"`
	MAC            string    `json:"mac"`
	IP             string    `json:"ip"`
	VLANID         uint16    `json:"vlan_id"`
	VLANName       string    `json:"vlan_name"`
	VLANColor      string    `json:"vlan_color"`
	Hostname       string    `json:"hostname"`
	CustomName     string    `json:"custom_name"`
	DisplayName    string    `json:"display_name"`
	Vendor         string    `json:"vendor"`
	Notes          string    `json:"notes"`
	FirstSeen      int64     `json:"first_seen"`
	LastSeen       int64     `json:"last_seen"`
	InetDownBytes  uint64    `json:"inet_down_bytes"`
	InetUpBytes    uint64    `json:"inet_up_bytes"`
	InetTotalBytes uint64    `json:"inet_total_bytes"`
	InetDownPkts   uint64    `json:"inet_down_pkts"`
	InetUpPkts     uint64    `json:"inet_up_pkts"`
	LanBytes       uint64    `json:"lan_bytes"`
	DownRateBps    float64   `json:"down_rate_bps"`
	UpRateBps      float64   `json:"up_rate_bps"`
	TotalRateBps   float64   `json:"total_rate_bps"`
	Sparkline      []float64 `json:"sparkline,omitempty"`
}

// AssetDelta is a periodic flush batch for a single asset.
type AssetDelta struct {
	ID            string
	MAC           string
	IP            string
	VLANID        uint16
	Hostname      string
	Vendor        string
	SeenAt        int64
	InetUpBytes   uint64
	InetDownBytes uint64
	InetUpPkts    uint64
	InetDownPkts  uint64
	LanBytes      uint64
}

// EndpointDelta records Internet bytes exchanged between a local asset and a remote endpoint.
type EndpointDelta struct {
	AssetID    string
	RemoteIP   string
	RemoteHost string
	Port       uint16
	Proto      uint8
	UpBytes    uint64
	DownBytes  uint64
	LastSeen   int64
}

// EndpointRecord represents an aggregated remote Internet destination for an asset.
type EndpointRecord struct {
	RemoteIP   string `json:"remote_ip"`
	RemoteHost string `json:"remote_host"`
	Port       uint16 `json:"port"`
	Proto      string `json:"proto"`
	Service    string `json:"service"`
	UpBytes    uint64 `json:"up_bytes"`
	DownBytes  uint64 `json:"down_bytes"`
	TotalBytes uint64 `json:"total_bytes"`
	LastSeen   int64  `json:"last_seen"`
}

// TracePoint is a single time-bucket sample in a historical activity trace.
type TracePoint struct {
	Timestamp     int64   `json:"ts"`
	BucketSec     int64   `json:"bucket_sec"`
	InetDownBytes uint64  `json:"inet_down_bytes"`
	InetUpBytes   uint64  `json:"inet_up_bytes"`
	LanBytes      uint64  `json:"lan_bytes"`
	DownRateBps   float64 `json:"down_rate_bps"`
	UpRateBps     float64 `json:"up_rate_bps"`
	CumDownBytes  uint64  `json:"cum_down_bytes"`
	CumUpBytes    uint64  `json:"cum_up_bytes"`
	CumTotalBytes uint64  `json:"cum_total_bytes"`
	CumLanBytes   uint64  `json:"cum_lan_bytes"`
}

// TraceResponse bundles a time-series trace with summary statistics.
type TraceResponse struct {
	Range          string       `json:"range"`
	From           int64        `json:"from"`
	To             int64        `json:"to"`
	BucketSec      int64        `json:"bucket_sec"`
	TotalDownBytes uint64       `json:"total_down_bytes"`
	TotalUpBytes   uint64       `json:"total_up_bytes"`
	TotalLanBytes  uint64       `json:"total_lan_bytes"`
	PeakDownBps    float64      `json:"peak_down_bps"`
	PeakUpBps      float64      `json:"peak_up_bps"`
	AvgDownBps     float64      `json:"avg_down_bps"`
	AvgUpBps       float64      `json:"avg_up_bps"`
	Points         []TracePoint `json:"points"`
}

// CompareSeries holds one asset's trace for multi-asset historical comparison.
type CompareSeries struct {
	AssetID     string       `json:"asset_id"`
	DisplayName string       `json:"display_name"`
	IP          string       `json:"ip"`
	VLANID      uint16       `json:"vlan_id"`
	Points      []TracePoint `json:"points"`
}

// AssetQueryOptions controls windowing, filtering, and sorting of assets.
type AssetQueryOptions struct {
	FromTS    int64
	ToTS      int64
	VLANID    *int // nil = all VLANs
	Search    string
	SortBy    string
	SortDir   string
	Limit     int
	UseRollup bool
}

// Open opens or initializes the NetLoad SQLite database at path.
func Open(path string) (*Store, error) {
	db, err := openSQLite(path)
	if err != nil {
		return nil, err
	}
	st := &Store{db: db, path: path}
	if err := st.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return st, nil
}

// Close closes the underlying SQLite connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// FileSizeBytes returns the current SQLite file size on disk.
func (s *Store) FileSizeBytes() int64 {
	if fi, err := os.Stat(s.path); err == nil {
		return fi.Size()
	}
	return 0
}

func (s *Store) migrate() error {
	schema := `
CREATE TABLE IF NOT EXISTS vlans (
	vlan_id     INTEGER PRIMARY KEY,
	name        TEXT NOT NULL DEFAULT '',
	description TEXT NOT NULL DEFAULT '',
	color       TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS assets (
	id                    TEXT PRIMARY KEY,
	mac                   TEXT NOT NULL DEFAULT '',
	ip                    TEXT NOT NULL DEFAULT '',
	vlan_id               INTEGER NOT NULL DEFAULT 0,
	hostname              TEXT NOT NULL DEFAULT '',
	custom_name           TEXT NOT NULL DEFAULT '',
	vendor                TEXT NOT NULL DEFAULT '',
	notes                 TEXT NOT NULL DEFAULT '',
	first_seen            INTEGER NOT NULL,
	last_seen             INTEGER NOT NULL,
	total_inet_up_bytes   INTEGER NOT NULL DEFAULT 0,
	total_inet_down_bytes INTEGER NOT NULL DEFAULT 0,
	total_inet_up_pkts    INTEGER NOT NULL DEFAULT 0,
	total_inet_down_pkts  INTEGER NOT NULL DEFAULT 0,
	total_lan_bytes       INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_assets_vlan ON assets(vlan_id);
CREATE INDEX IF NOT EXISTS idx_assets_last_seen ON assets(last_seen);

CREATE TABLE IF NOT EXISTS traffic_samples (
	ts              INTEGER NOT NULL,
	asset_id        TEXT NOT NULL,
	vlan_id         INTEGER NOT NULL DEFAULT 0,
	inet_up_bytes   INTEGER NOT NULL DEFAULT 0,
	inet_down_bytes INTEGER NOT NULL DEFAULT 0,
	inet_up_pkts    INTEGER NOT NULL DEFAULT 0,
	inet_down_pkts  INTEGER NOT NULL DEFAULT 0,
	lan_bytes       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (asset_id, ts)
);
CREATE INDEX IF NOT EXISTS idx_samples_ts ON traffic_samples(ts, vlan_id);

CREATE TABLE IF NOT EXISTS traffic_rollups_5m (
	ts              INTEGER NOT NULL,
	asset_id        TEXT NOT NULL,
	vlan_id         INTEGER NOT NULL DEFAULT 0,
	inet_up_bytes   INTEGER NOT NULL DEFAULT 0,
	inet_down_bytes INTEGER NOT NULL DEFAULT 0,
	inet_up_pkts    INTEGER NOT NULL DEFAULT 0,
	inet_down_pkts  INTEGER NOT NULL DEFAULT 0,
	lan_bytes       INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (asset_id, ts)
);
CREATE INDEX IF NOT EXISTS idx_rollups_ts ON traffic_rollups_5m(ts, vlan_id);

CREATE TABLE IF NOT EXISTS asset_endpoints (
	asset_id    TEXT NOT NULL,
	remote_ip   TEXT NOT NULL,
	remote_host TEXT NOT NULL DEFAULT '',
	port        INTEGER NOT NULL DEFAULT 0,
	proto       INTEGER NOT NULL DEFAULT 0,
	up_bytes    INTEGER NOT NULL DEFAULT 0,
	down_bytes  INTEGER NOT NULL DEFAULT 0,
	last_seen   INTEGER NOT NULL,
	PRIMARY KEY (asset_id, remote_ip, port, proto)
);
CREATE INDEX IF NOT EXISTS idx_endpoints_asset ON asset_endpoints(asset_id, (up_bytes + down_bytes) DESC);
`
	return s.db.Exec(schema)
}

// HasSamples reports whether any historical traffic samples already exist in the database.
func (s *Store) HasSamples() (bool, error) {
	var count int64
	err := s.db.Query("SELECT COUNT(1) FROM traffic_samples LIMIT 1", nil, func(row sqliteRow) error {
		count = row.Int64(0)
		return nil
	})
	return count > 0, err
}

// UpsertVLAN saves or updates human-friendly VLAN metadata.
func (s *Store) UpsertVLAN(v VLANInfo) error {
	return s.db.Exec(`
		INSERT INTO vlans (vlan_id, name, description, color)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(vlan_id) DO UPDATE SET
			name = excluded.name,
			description = excluded.description,
			color = excluded.color
	`, v.VLANID, v.Name, v.Description, v.Color)
}

// EnsureVLAN inserts a default VLAN entry only if it does not yet exist.
func (s *Store) EnsureVLAN(v VLANInfo) error {
	return s.db.Exec(`
		INSERT INTO vlans (vlan_id, name, description, color)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(vlan_id) DO NOTHING
	`, v.VLANID, v.Name, v.Description, v.Color)
}

// UpdateAssetMeta updates editable user metadata (custom_name and notes) on an asset.
func (s *Store) UpdateAssetMeta(id, customName, notes string) error {
	return s.db.Exec(`UPDATE assets SET custom_name = ?, notes = ? WHERE id = ?`, customName, notes, id)
}

// FlushBatch writes a bucket of traffic deltas and endpoint deltas atomically.
func (s *Store) FlushBatch(bucketTS int64, deltas []AssetDelta, endpoints []EndpointDelta) error {
	if len(deltas) == 0 && len(endpoints) == 0 {
		return nil
	}
	rollupTS := (bucketTS / 300) * 300

	return s.db.WithTx(func(tx *sqliteTx) error {
		upsertAsset, err := tx.Prepare(`
			INSERT INTO assets (
				id, mac, ip, vlan_id, hostname, vendor, first_seen, last_seen,
				total_inet_up_bytes, total_inet_down_bytes, total_inet_up_pkts, total_inet_down_pkts, total_lan_bytes
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				mac = CASE WHEN excluded.mac != '' THEN excluded.mac ELSE assets.mac END,
				ip = CASE WHEN excluded.ip != '' THEN excluded.ip ELSE assets.ip END,
				hostname = CASE WHEN excluded.hostname != '' THEN excluded.hostname ELSE assets.hostname END,
				vendor = CASE WHEN excluded.vendor != '' THEN excluded.vendor ELSE assets.vendor END,
				first_seen = MIN(assets.first_seen, excluded.first_seen),
				last_seen = MAX(assets.last_seen, excluded.last_seen),
				total_inet_up_bytes = assets.total_inet_up_bytes + excluded.total_inet_up_bytes,
				total_inet_down_bytes = assets.total_inet_down_bytes + excluded.total_inet_down_bytes,
				total_inet_up_pkts = assets.total_inet_up_pkts + excluded.total_inet_up_pkts,
				total_inet_down_pkts = assets.total_inet_down_pkts + excluded.total_inet_down_pkts,
				total_lan_bytes = assets.total_lan_bytes + excluded.total_lan_bytes
		`)
		if err != nil {
			return err
		}
		defer upsertAsset.Close()

		upsertSample, err := tx.Prepare(`
			INSERT INTO traffic_samples (ts, asset_id, vlan_id, inet_up_bytes, inet_down_bytes, inet_up_pkts, inet_down_pkts, lan_bytes)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(asset_id, ts) DO UPDATE SET
				inet_up_bytes = traffic_samples.inet_up_bytes + excluded.inet_up_bytes,
				inet_down_bytes = traffic_samples.inet_down_bytes + excluded.inet_down_bytes,
				inet_up_pkts = traffic_samples.inet_up_pkts + excluded.inet_up_pkts,
				inet_down_pkts = traffic_samples.inet_down_pkts + excluded.inet_down_pkts,
				lan_bytes = traffic_samples.lan_bytes + excluded.lan_bytes
		`)
		if err != nil {
			return err
		}
		defer upsertSample.Close()

		upsertRollup, err := tx.Prepare(`
			INSERT INTO traffic_rollups_5m (ts, asset_id, vlan_id, inet_up_bytes, inet_down_bytes, inet_up_pkts, inet_down_pkts, lan_bytes)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(asset_id, ts) DO UPDATE SET
				inet_up_bytes = traffic_rollups_5m.inet_up_bytes + excluded.inet_up_bytes,
				inet_down_bytes = traffic_rollups_5m.inet_down_bytes + excluded.inet_down_bytes,
				inet_up_pkts = traffic_rollups_5m.inet_up_pkts + excluded.inet_up_pkts,
				inet_down_pkts = traffic_rollups_5m.inet_down_pkts + excluded.inet_down_pkts,
				lan_bytes = traffic_rollups_5m.lan_bytes + excluded.lan_bytes
		`)
		if err != nil {
			return err
		}
		defer upsertRollup.Close()

		for _, d := range deltas {
			if err := upsertAsset.Exec(
				d.ID, d.MAC, d.IP, d.VLANID, d.Hostname, d.Vendor, d.SeenAt, d.SeenAt,
				d.InetUpBytes, d.InetDownBytes, d.InetUpPkts, d.InetDownPkts, d.LanBytes,
			); err != nil {
				return err
			}
			if d.InetUpBytes > 0 || d.InetDownBytes > 0 || d.LanBytes > 0 {
				if err := upsertSample.Exec(
					bucketTS, d.ID, d.VLANID, d.InetUpBytes, d.InetDownBytes, d.InetUpPkts, d.InetDownPkts, d.LanBytes,
				); err != nil {
					return err
				}
				if err := upsertRollup.Exec(
					rollupTS, d.ID, d.VLANID, d.InetUpBytes, d.InetDownBytes, d.InetUpPkts, d.InetDownPkts, d.LanBytes,
				); err != nil {
					return err
				}
			}
		}

		if len(endpoints) > 0 {
			upsertEP, err := tx.Prepare(`
				INSERT INTO asset_endpoints (asset_id, remote_ip, remote_host, port, proto, up_bytes, down_bytes, last_seen)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT(asset_id, remote_ip, port, proto) DO UPDATE SET
					remote_host = CASE WHEN excluded.remote_host != '' THEN excluded.remote_host ELSE asset_endpoints.remote_host END,
					up_bytes = asset_endpoints.up_bytes + excluded.up_bytes,
					down_bytes = asset_endpoints.down_bytes + excluded.down_bytes,
					last_seen = MAX(asset_endpoints.last_seen, excluded.last_seen)
			`)
			if err != nil {
				return err
			}
			defer upsertEP.Close()

			for _, ep := range endpoints {
				if err := upsertEP.Exec(
					ep.AssetID, ep.RemoteIP, ep.RemoteHost, ep.Port, ep.Proto, ep.UpBytes, ep.DownBytes, ep.LastSeen,
				); err != nil {
					return err
				}
			}
		}

		return nil
	})
}

// PruneOldData enforces raw sample and 5-minute rollup retention windows.
func (s *Store) PruneOldData(rawHours, rollupDays int) error {
	now := time.Now().Unix()
	rawCutoff := now - int64(rawHours)*3600
	rollupCutoff := now - int64(rollupDays)*86400
	return s.db.WithTx(func(tx *sqliteTx) error {
		if err := tx.Exec("DELETE FROM traffic_samples WHERE ts < ?", rawCutoff); err != nil {
			return err
		}
		return tx.Exec("DELETE FROM traffic_rollups_5m WHERE ts < ?", rollupCutoff)
	})
}

// QueryAssets returns assets with Internet upload/download metrics aggregated over [FromTS, ToTS].
func (s *Store) QueryAssets(opts AssetQueryOptions) ([]AssetRecord, error) {
	table := "traffic_samples"
	if opts.UseRollup {
		table = "traffic_rollups_5m"
	}

	var args []any
	var where []string

	args = append(args, opts.FromTS, opts.ToTS)

	if opts.VLANID != nil {
		where = append(where, "a.vlan_id = ?")
		args = append(args, *opts.VLANID)
	}
	if q := strings.TrimSpace(opts.Search); q != "" {
		like := "%" + strings.ToLower(q) + "%"
		where = append(where, "(LOWER(a.custom_name) LIKE ? OR LOWER(a.hostname) LIKE ? OR LOWER(a.ip) LIKE ? OR LOWER(a.mac) LIKE ? OR LOWER(a.vendor) LIKE ? OR LOWER(COALESCE(v.name, '')) LIKE ?)")
		args = append(args, like, like, like, like, like, like)
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = "WHERE " + strings.Join(where, " AND ")
	}

	orderCol := "inet_total_bytes"
	switch opts.SortBy {
	case "down_bytes":
		orderCol = "inet_down_bytes"
	case "up_bytes":
		orderCol = "inet_up_bytes"
	case "total_bytes":
		orderCol = "inet_total_bytes"
	case "lan_bytes":
		orderCol = "lan_bytes"
	case "vlan":
		orderCol = "a.vlan_id"
	case "name":
		orderCol = "LOWER(COALESCE(NULLIF(a.custom_name,''), NULLIF(a.hostname,''), a.ip, a.mac))"
	case "ip":
		orderCol = "a.ip"
	case "last_seen":
		orderCol = "a.last_seen"
	}
	dir := "DESC"
	if strings.EqualFold(opts.SortDir, "asc") {
		dir = "ASC"
	}

	limitClause := ""
	if opts.Limit > 0 {
		limitClause = fmt.Sprintf("LIMIT %d", opts.Limit)
	}

	query := fmt.Sprintf(`
		WITH win AS (
			SELECT
				asset_id,
				COALESCE(SUM(inet_down_bytes), 0) AS win_down,
				COALESCE(SUM(inet_up_bytes), 0)   AS win_up,
				COALESCE(SUM(inet_down_pkts), 0)  AS win_down_pkts,
				COALESCE(SUM(inet_up_pkts), 0)    AS win_up_pkts,
				COALESCE(SUM(lan_bytes), 0)       AS win_lan
			FROM %s
			WHERE ts >= ? AND ts <= ?
			GROUP BY asset_id
		)
		SELECT
			a.id, a.mac, a.ip, a.vlan_id,
			COALESCE(v.name, ''), COALESCE(v.color, ''),
			a.hostname, a.custom_name, a.vendor, a.notes,
			a.first_seen, a.last_seen,
			COALESCE(w.win_down, 0) AS inet_down_bytes,
			COALESCE(w.win_up, 0) AS inet_up_bytes,
			COALESCE(w.win_down, 0) + COALESCE(w.win_up, 0) AS inet_total_bytes,
			COALESCE(w.win_down_pkts, 0) AS inet_down_pkts,
			COALESCE(w.win_up_pkts, 0) AS inet_up_pkts,
			COALESCE(w.win_lan, 0) AS lan_bytes
		FROM assets a
		LEFT JOIN win w ON w.asset_id = a.id
		LEFT JOIN vlans v ON v.vlan_id = a.vlan_id
		%s
		ORDER BY %s %s, inet_total_bytes DESC
		%s
	`, table, whereClause, orderCol, dir, limitClause)

	var out []AssetRecord
	err := s.db.Query(query, args, func(row sqliteRow) error {
		rec := AssetRecord{
			ID:             row.String(0),
			MAC:            row.String(1),
			IP:             row.String(2),
			VLANID:         uint16(row.Int(3)),
			VLANName:       row.String(4),
			VLANColor:      row.String(5),
			Hostname:       row.String(6),
			CustomName:     row.String(7),
			Vendor:         row.String(8),
			Notes:          row.String(9),
			FirstSeen:      row.Int64(10),
			LastSeen:       row.Int64(11),
			InetDownBytes:  row.Uint64(12),
			InetUpBytes:    row.Uint64(13),
			InetTotalBytes: row.Uint64(14),
			InetDownPkts:   row.Uint64(15),
			InetUpPkts:     row.Uint64(16),
			LanBytes:       row.Uint64(17),
		}
		rec.DisplayName = ComputeDisplayName(rec)
		if rec.VLANName == "" {
			rec.VLANName = DefaultVLANName(rec.VLANID)
		}
		if rec.VLANColor == "" {
			rec.VLANColor = DefaultVLANColor(rec.VLANID)
		}
		out = append(out, rec)
		return nil
	})
	return out, err
}

// GetAsset returns a single asset with metrics over [fromTS, toTS].
func (s *Store) GetAsset(id string, fromTS, toTS int64, useRollup bool) (*AssetRecord, error) {
	table := "traffic_samples"
	if useRollup {
		table = "traffic_rollups_5m"
	}
	query := fmt.Sprintf(`
		WITH win AS (
			SELECT
				COALESCE(SUM(inet_down_bytes), 0) AS win_down,
				COALESCE(SUM(inet_up_bytes), 0)   AS win_up,
				COALESCE(SUM(inet_down_pkts), 0)  AS win_down_pkts,
				COALESCE(SUM(inet_up_pkts), 0)    AS win_up_pkts,
				COALESCE(SUM(lan_bytes), 0)       AS win_lan
			FROM %s
			WHERE asset_id = ? AND ts >= ? AND ts <= ?
		)
		SELECT
			a.id, a.mac, a.ip, a.vlan_id,
			COALESCE(v.name, ''), COALESCE(v.color, ''),
			a.hostname, a.custom_name, a.vendor, a.notes,
			a.first_seen, a.last_seen,
			w.win_down, w.win_up, w.win_down + w.win_up,
			w.win_down_pkts, w.win_up_pkts, w.win_lan
		FROM assets a
		CROSS JOIN win w
		LEFT JOIN vlans v ON v.vlan_id = a.vlan_id
		WHERE a.id = ?
	`, table)

	var found *AssetRecord
	err := s.db.Query(query, []any{id, fromTS, toTS, id}, func(row sqliteRow) error {
		rec := AssetRecord{
			ID:             row.String(0),
			MAC:            row.String(1),
			IP:             row.String(2),
			VLANID:         uint16(row.Int(3)),
			VLANName:       row.String(4),
			VLANColor:      row.String(5),
			Hostname:       row.String(6),
			CustomName:     row.String(7),
			Vendor:         row.String(8),
			Notes:          row.String(9),
			FirstSeen:      row.Int64(10),
			LastSeen:       row.Int64(11),
			InetDownBytes:  row.Uint64(12),
			InetUpBytes:    row.Uint64(13),
			InetTotalBytes: row.Uint64(14),
			InetDownPkts:   row.Uint64(15),
			InetUpPkts:     row.Uint64(16),
			LanBytes:       row.Uint64(17),
		}
		rec.DisplayName = ComputeDisplayName(rec)
		if rec.VLANName == "" {
			rec.VLANName = DefaultVLANName(rec.VLANID)
		}
		if rec.VLANColor == "" {
			rec.VLANColor = DefaultVLANColor(rec.VLANID)
		}
		found = &rec
		return nil
	})
	return found, err
}

// QueryVLANs returns per-VLAN Internet download/upload totals and asset counts over [fromTS, toTS].
func (s *Store) QueryVLANs(fromTS, toTS int64, useRollup bool) ([]VLANInfo, error) {
	table := "traffic_samples"
	if useRollup {
		table = "traffic_rollups_5m"
	}

	query := fmt.Sprintf(`
		WITH all_vids AS (
			SELECT vlan_id FROM vlans
			UNION
			SELECT DISTINCT vlan_id FROM assets
			UNION
			SELECT DISTINCT vlan_id FROM %s WHERE ts >= ? AND ts <= ?
		),
		acount AS (
			SELECT vlan_id, COUNT(1) AS cnt FROM assets GROUP BY vlan_id
		),
		win AS (
			SELECT
				vlan_id,
				COALESCE(SUM(inet_down_bytes), 0) AS down_b,
				COALESCE(SUM(inet_up_bytes), 0) AS up_b,
				COALESCE(SUM(lan_bytes), 0) AS lan_b
			FROM %s
			WHERE ts >= ? AND ts <= ?
			GROUP BY vlan_id
		)
		SELECT
			av.vlan_id,
			COALESCE(v.name, ''),
			COALESCE(v.description, ''),
			COALESCE(v.color, ''),
			COALESCE(ac.cnt, 0),
			COALESCE(w.down_b, 0),
			COALESCE(w.up_b, 0),
			COALESCE(w.lan_b, 0)
		FROM all_vids av
		LEFT JOIN vlans v ON v.vlan_id = av.vlan_id
		LEFT JOIN acount ac ON ac.vlan_id = av.vlan_id
		LEFT JOIN win w ON w.vlan_id = av.vlan_id
		ORDER BY (COALESCE(w.down_b, 0) + COALESCE(w.up_b, 0)) DESC, av.vlan_id ASC
	`, table, table)

	var out []VLANInfo
	err := s.db.Query(query, []any{fromTS, toTS, fromTS, toTS}, func(row sqliteRow) error {
		v := VLANInfo{
			VLANID:      uint16(row.Int(0)),
			Name:        row.String(1),
			Description: row.String(2),
			Color:       row.String(3),
			AssetCount:  row.Int(4),
			InetDown:    row.Uint64(5),
			InetUp:      row.Uint64(6),
			LanBytes:    row.Uint64(7),
		}
		if v.Name == "" {
			v.Name = DefaultVLANName(v.VLANID)
		}
		if v.Color == "" {
			v.Color = DefaultVLANColor(v.VLANID)
		}
		out = append(out, v)
		return nil
	})
	return out, err
}

// QueryTrace returns a bucketed historical time series for the entire network, a single VLAN,
// or a specific asset ID.
func (s *Store) QueryTrace(rangeName string, fromTS, toTS, bucketSec int64, useRollup bool, assetID string, vlanID *int) (TraceResponse, error) {
	if bucketSec < 10 {
		bucketSec = 10
	}
	table := "traffic_samples"
	if useRollup {
		table = "traffic_rollups_5m"
	}

	var where []string
	var args []any
	args = append(args, bucketSec, bucketSec)

	where = append(where, "ts >= ? AND ts <= ?")
	args = append(args, fromTS, toTS)

	if assetID != "" {
		where = append(where, "asset_id = ?")
		args = append(args, assetID)
	}
	if vlanID != nil {
		where = append(where, "vlan_id = ?")
		args = append(args, *vlanID)
	}

	query := fmt.Sprintf(`
		SELECT
			(ts / ?) * ? AS bucket,
			COALESCE(SUM(inet_down_bytes), 0),
			COALESCE(SUM(inet_up_bytes), 0),
			COALESCE(SUM(lan_bytes), 0)
		FROM %s
		WHERE %s
		GROUP BY bucket
		ORDER BY bucket ASC
	`, table, strings.Join(where, " AND "))

	byBucket := make(map[int64]TracePoint)
	err := s.db.Query(query, args, func(row sqliteRow) error {
		b := row.Int64(0)
		down := row.Uint64(1)
		up := row.Uint64(2)
		lan := row.Uint64(3)
		byBucket[b] = TracePoint{
			Timestamp:     b,
			BucketSec:     bucketSec,
			InetDownBytes: down,
			InetUpBytes:   up,
			LanBytes:      lan,
			DownRateBps:   float64(down) / float64(bucketSec),
			UpRateBps:     float64(up) / float64(bucketSec),
		}
		return nil
	})
	if err != nil {
		return TraceResponse{}, err
	}

	// Fill continuous timeline buckets so charts have accurate zero-activity valleys.
	startBucket := (fromTS / bucketSec) * bucketSec
	endBucket := (toTS / bucketSec) * bucketSec
	numBuckets := int((endBucket-startBucket)/bucketSec) + 1
	if numBuckets < 1 {
		numBuckets = 1
	}
	if numBuckets > 1200 {
		// Safety guard against huge ranges with tiny buckets
		numBuckets = 1200
		startBucket = endBucket - int64(numBuckets-1)*bucketSec
	}

	points := make([]TracePoint, 0, numBuckets)
	resp := TraceResponse{
		Range:     rangeName,
		From:      startBucket,
		To:        endBucket,
		BucketSec: bucketSec,
	}

	var runDown, runUp, runLan uint64
	for ts := startBucket; ts <= endBucket; ts += bucketSec {
		if pt, ok := byBucket[ts]; ok {
			runDown += pt.InetDownBytes
			runUp += pt.InetUpBytes
			runLan += pt.LanBytes
			pt.CumDownBytes = runDown
			pt.CumUpBytes = runUp
			pt.CumTotalBytes = runDown + runUp
			pt.CumLanBytes = runLan
			points = append(points, pt)
			resp.TotalDownBytes += pt.InetDownBytes
			resp.TotalUpBytes += pt.InetUpBytes
			resp.TotalLanBytes += pt.LanBytes
			if pt.DownRateBps > resp.PeakDownBps {
				resp.PeakDownBps = pt.DownRateBps
			}
			if pt.UpRateBps > resp.PeakUpBps {
				resp.PeakUpBps = pt.UpRateBps
			}
		} else {
			points = append(points, TracePoint{
				Timestamp:     ts,
				BucketSec:     bucketSec,
				CumDownBytes:  runDown,
				CumUpBytes:    runUp,
				CumTotalBytes: runDown + runUp,
				CumLanBytes:   runLan,
			})
		}
	}

	spanSec := float64(len(points)) * float64(bucketSec)
	if spanSec > 0 {
		resp.AvgDownBps = float64(resp.TotalDownBytes) / spanSec
		resp.AvgUpBps = float64(resp.TotalUpBytes) / spanSec
	}
	resp.Points = points
	return resp, nil
}

// QueryCompareTraces returns aligned historical traces for multiple asset IDs.
func (s *Store) QueryCompareTraces(rangeName string, fromTS, toTS, bucketSec int64, useRollup bool, assetIDs []string) ([]CompareSeries, error) {
	series := make([]CompareSeries, 0, len(assetIDs))
	for _, id := range assetIDs {
		asset, err := s.GetAsset(id, fromTS, toTS, useRollup)
		if err != nil || asset == nil {
			continue
		}
		tr, err := s.QueryTrace(rangeName, fromTS, toTS, bucketSec, useRollup, id, nil)
		if err != nil {
			return nil, err
		}
		series = append(series, CompareSeries{
			AssetID:     asset.ID,
			DisplayName: asset.DisplayName,
			IP:          asset.IP,
			VLANID:      asset.VLANID,
			Points:      tr.Points,
		})
	}
	return series, nil
}

// QueryAssetEndpoints returns the top remote Internet endpoints contacted by an asset.
func (s *Store) QueryAssetEndpoints(assetID string, limit int) ([]EndpointRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	query := `
		SELECT remote_ip, remote_host, port, proto, up_bytes, down_bytes, last_seen
		FROM asset_endpoints
		WHERE asset_id = ?
		ORDER BY (up_bytes + down_bytes) DESC
		LIMIT ?
	`
	var out []EndpointRecord
	err := s.db.Query(query, []any{assetID, limit}, func(row sqliteRow) error {
		port := uint16(row.Int(2))
		protoNum := uint8(row.Int(3))
		up := row.Uint64(4)
		down := row.Uint64(5)
		out = append(out, EndpointRecord{
			RemoteIP:   row.String(0),
			RemoteHost: row.String(1),
			Port:       port,
			Proto:      protoName(protoNum),
			Service:    serviceLabel(port, protoNum),
			UpBytes:    up,
			DownBytes:  down,
			TotalBytes: up + down,
			LastSeen:   row.Int64(6),
		})
		return nil
	})
	return out, err
}

// ComputeDisplayName picks the best human-readable label for an asset.
func ComputeDisplayName(a AssetRecord) string {
	if a.CustomName != "" {
		return a.CustomName
	}
	if a.Hostname != "" {
		return a.Hostname
	}
	if a.IP != "" {
		return a.IP
	}
	if a.MAC != "" {
		return a.MAC
	}
	return a.ID
}

// DefaultVLANName produces a clean default label for an unnamed VLAN.
func DefaultVLANName(vlanID uint16) string {
	if vlanID == 0 {
		return "Untagged / Native"
	}
	return fmt.Sprintf("VLAN %d", vlanID)
}

// DefaultVLANColor returns a deterministic, muted semantic swatch for a VLAN ID.
func DefaultVLANColor(vlanID uint16) string {
	palette := []string{
		"#475569", // Slate (native)
		"#0284c7", // Ocean
		"#0d9488", // Teal
		"#d97706", // Amber
		"#be123c", // Crimson
		"#4f46e5", // Indigo
		"#15803d", // Forest
		"#b45309", // Ochre
	}
	if vlanID == 0 {
		return palette[0]
	}
	return palette[1+int(vlanID)%len(palette[1:])]
}

func protoName(p uint8) string {
	switch p {
	case 6:
		return "TCP"
	case 17:
		return "UDP"
	case 1:
		return "ICMP"
	case 58:
		return "ICMPv6"
	default:
		return fmt.Sprintf("%d", p)
	}
}

func serviceLabel(port uint16, proto uint8) string {
	switch port {
	case 443:
		if proto == 17 {
			return "QUIC / HTTP3"
		}
		return "HTTPS"
	case 80:
		return "HTTP"
	case 53:
		return "DNS"
	case 22:
		return "SSH"
	case 123:
		return "NTP"
	case 853:
		return "DoT"
	case 51820:
		return "WireGuard"
	case 1194:
		return "OpenVPN"
	case 465, 587, 993:
		return "Mail TLS"
	case 3478, 19302:
		return "WebRTC / STUN"
	case 6881:
		return "BitTorrent"
	default:
		if port == 0 {
			return protoName(proto)
		}
		return fmt.Sprintf("%s/%d", protoName(proto), port)
	}
}

// ResolveRange maps a named range ("15m", "1h", "6h", "24h", "7d", "30d") into
// (fromTS, toTS, bucketSec, useRollup).
func ResolveRange(rangeName string, now time.Time) (int64, int64, int64, bool) {
	to := now.Unix()
	switch rangeName {
	case "5m":
		return to - 5*60, to, 10, false
	case "15m":
		return to - 15*60, to, 10, false
	case "1h":
		return to - 3600, to, 30, false
	case "6h":
		return to - 6*3600, to, 180, false
	case "24h":
		return to - 24*3600, to, 600, true
	case "7d":
		return to - 7*86400, to, 3600, true
	case "30d":
		return to - 30*86400, to, 14400, true
	default:
		return to - 3600, to, 30, false
	}
}
