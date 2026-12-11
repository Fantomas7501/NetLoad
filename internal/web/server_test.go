package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Fantomas7501/NetLoad/internal/capture"
	"github.com/Fantomas7501/NetLoad/internal/config"
	"github.com/Fantomas7501/NetLoad/internal/store"
	"github.com/Fantomas7501/NetLoad/internal/tracker"
)

func TestWebAPIEndToEnd(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DemoMode = true
	cfg.DBPath = filepath.Join(t.TempDir(), "webtest.db")

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sim := capture.NewSimCapture()
	if err := tracker.SeedDemoHistory(st, sim.Devices); err != nil {
		t.Fatal(err)
	}

	eng, err := tracker.NewEngine(cfg, st, sim)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(cfg, st, eng)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Static HTML Web GUI served
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "NetLoad") {
		t.Fatalf("expected index.html, got status=%d", rec.Code)
	}

	// 2. Overview returns multi-VLAN stats & top upload/download leaders
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/overview?range=1h", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("overview status=%d body=%s", rec.Code, rec.Body.String())
	}
	var ov map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if ov["vlan_count"].(float64) < 5 {
		t.Fatalf("expected >=5 demo VLANs, got %v", ov["vlan_count"])
	}

	// 3. Assets sorted by upload bytes descending
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assets?range=1h&sort=up_bytes&dir=desc", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("assets status=%d", rec.Code)
	}
	var assetsResp struct {
		Assets []store.AssetRecord `json:"assets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &assetsResp); err != nil {
		t.Fatal(err)
	}
	if len(assetsResp.Assets) < 10 {
		t.Fatalf("expected >=10 demo assets, got %d", len(assetsResp.Assets))
	}
	if assetsResp.Assets[0].InetUpBytes < assetsResp.Assets[1].InetUpBytes {
		t.Fatalf("assets not sorted descending by up_bytes")
	}

	// 4. Patch asset custom name & export CSV historical trace
	firstID := assetsResp.Assets[0].ID
	encID := url.PathEscape(firstID)
	patchBody := bytes.NewBufferString(`{"custom_name":"Primary Backup NAS","notes":"Rack A"}`)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPatch, "/api/assets/"+encID, patchBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("patch status=%d", rec.Code)
	}

	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/assets/"+encID+"/export?range=24h&format=csv", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "inet_download_bytes,inet_upload_bytes") {
		t.Fatalf("expected CSV trace export, got status=%d", rec.Code)
	}
}
