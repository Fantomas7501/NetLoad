package store

import (
	"path/filepath"
	"testing"
	"time"
)

func TestStoreFlushQueryTracesAndVLANs(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.UpsertVLAN(VLANInfo{VLANID: 10, Name: "Workstations", Color: "#0284c7"}); err != nil {
		t.Fatal(err)
	}

	baseTS := (time.Now().Unix() / 10) * 10
	err = st.FlushBatch(baseTS-20, []AssetDelta{
		{
			ID: "mac:aa:bb:cc:00:00:01@v10", MAC: "aa:bb:cc:00:00:01", IP: "10.0.10.1",
			VLANID: 10, Hostname: "alpha", Vendor: "Apple", SeenAt: baseTS - 20,
			InetDownBytes: 50000, InetUpBytes: 10000, LanBytes: 9000,
		},
		{
			ID: "mac:aa:bb:cc:00:00:02@v20", MAC: "aa:bb:cc:00:00:02", IP: "10.0.20.2",
			VLANID: 20, Hostname: "nas", Vendor: "Synology", SeenAt: baseTS - 20,
			InetDownBytes: 5000, InetUpBytes: 120000, LanBytes: 400000,
		},
	}, []EndpointDelta{
		{
			AssetID: "mac:aa:bb:cc:00:00:02@v20", RemoteIP: "52.216.108.45",
			RemoteHost: "s3.amazonaws.com", Port: 443, Proto: 6,
			UpBytes: 120000, DownBytes: 5000, LastSeen: baseTS - 20,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := st.UpdateAssetMeta("mac:aa:bb:cc:00:00:01@v10", "Alice MacBook", "Desk 4"); err != nil {
		t.Fatal(err)
	}

	// Query sorted by upload descending -> NAS must be first
	assets, err := st.QueryAssets(AssetQueryOptions{
		FromTS:  baseTS - 300,
		ToTS:    baseTS + 10,
		SortBy:  "up_bytes",
		SortDir: "desc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(assets) != 2 {
		t.Fatalf("expected 2 assets, got %d", len(assets))
	}
	if assets[0].ID != "mac:aa:bb:cc:00:00:02@v20" || assets[0].InetUpBytes != 120000 {
		t.Fatalf("expected NAS first by upload, got %+v", assets[0])
	}
	if assets[1].DisplayName != "Alice MacBook" || assets[1].VLANName != "Workstations" {
		t.Fatalf("expected custom alias and VLAN name, got %+v", assets[1])
	}

	// Historical trace for VLAN 10 only
	v10 := 10
	trace, err := st.QueryTrace("15m", baseTS-60, baseTS, 10, false, "", &v10)
	if err != nil {
		t.Fatal(err)
	}
	if trace.TotalDownBytes != 50000 || trace.TotalUpBytes != 10000 {
		t.Fatalf("unexpected VLAN 10 trace totals: %+v", trace)
	}

	// Compare two assets
	cmp, err := st.QueryCompareTraces("15m", baseTS-60, baseTS, 10, false, []string{
		"mac:aa:bb:cc:00:00:01@v10",
		"mac:aa:bb:cc:00:00:02@v20",
	})
	if err != nil || len(cmp) != 2 {
		t.Fatalf("expected 2 compare series, got len=%d err=%v", len(cmp), err)
	}

	// Endpoints
	eps, err := st.QueryAssetEndpoints("mac:aa:bb:cc:00:00:02@v20", 10)
	if err != nil || len(eps) != 1 || eps[0].Service != "HTTPS" {
		t.Fatalf("unexpected endpoints: %+v err=%v", eps, err)
	}

	// Cumulative view query across all VLANs
	cum, err := st.QueryCumulative("15m", baseTS-60, baseTS, 10, false, nil, "", 6, "total")
	if err != nil {
		t.Fatal(err)
	}
	if cum.TotalDownBytes != 55000 || cum.TotalUpBytes != 130000 || cum.TotalInetBytes != 185000 {
		t.Fatalf("unexpected cumulative totals: %+v", cum)
	}
	if len(cum.Points) == 0 || cum.Points[len(cum.Points)-1].CumTotalBytes != 185000 {
		t.Fatalf("expected final cumulative point to equal 185000, got %+v", cum.Points)
	}
	for i := 1; i < len(cum.Points); i++ {
		if cum.Points[i].CumTotalBytes < cum.Points[i-1].CumTotalBytes {
			t.Fatalf("cumulative curve must be monotonically non-decreasing")
		}
	}
	if len(cum.TopAssets) != 2 || len(cum.VLANs) != 2 {
		t.Fatalf("expected 2 top assets and 2 VLANs, got assets=%d vlans=%d", len(cum.TopAssets), len(cum.VLANs))
	}
}
