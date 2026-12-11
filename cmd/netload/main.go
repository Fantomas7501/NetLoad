package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/Fantomas7501/NetLoad/internal/capture"
	"github.com/Fantomas7501/NetLoad/internal/config"
	"github.com/Fantomas7501/NetLoad/internal/store"
	"github.com/Fantomas7501/NetLoad/internal/tracker"
	"github.com/Fantomas7501/NetLoad/internal/web"
)

var (
	version   = "1.0.0"
	commit    = "dev"
	buildDate = "unknown"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[netload] ")

	cfg, err := config.ParseFlags(os.Args[1:])
	if err != nil {
		log.Fatalf("configuration error: %v", err)
	}
	if cfg.ShowVersion {
		fmt.Printf("netload %s (commit=%s, built=%s, %s/%s)\n", version, commit, buildDate, runtime.GOOS, runtime.GOARCH)
		return
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("failed to open sqlite store %s: %v", cfg.DBPath, err)
	}
	defer st.Close()

	var src capture.Source
	switch {
	case cfg.DemoMode:
		sim := capture.NewSimCapture()
		if err := tracker.SeedDemoHistory(st, sim.Devices); err != nil {
			log.Printf("warning: failed to seed demo history: %v", err)
		}
		src = sim
		log.Printf("starting in DEMO mode (simulated multi-VLAN traffic)")
	case cfg.PcapFile != "":
		src = capture.NewPcapCapture(cfg.PcapFile)
		log.Printf("starting in PCAP replay mode (%s)", cfg.PcapFile)
	default:
		src = capture.NewLiveCapture(cfg.Interfaces, cfg.Promiscuous)
	}

	eng, err := tracker.NewEngine(cfg, st, src)
	if err != nil {
		log.Fatalf("failed to initialize tracker engine: %v", err)
	}

	webSrv, err := web.NewServer(cfg, st, eng)
	if err != nil {
		log.Fatalf("failed to initialize web server: %v", err)
	}

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           webSrv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Start capture & tracking engine
	engErrCh := make(chan error, 1)
	go func() {
		engErrCh <- eng.Start(ctx)
	}()

	// Start HTTP Web GUI server
	httpErrCh := make(chan error, 1)
	go func() {
		log.Printf("Web GUI & API listening on http://%s", cfg.ListenAddr)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			httpErrCh <- err
		}
		close(httpErrCh)
	}()

	select {
	case <-ctx.Done():
		log.Printf("shutting down gracefully...")
	case err := <-engErrCh:
		if err != nil {
			log.Fatalf("capture engine exited with error: %v", err)
		}
	case err := <-httpErrCh:
		if err != nil {
			log.Fatalf("http server error: %v", err)
		}
	}

	stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	if err := eng.FlushNow(); err != nil {
		log.Printf("final flush warning: %v", err)
	}
	log.Printf("shutdown complete")
}
