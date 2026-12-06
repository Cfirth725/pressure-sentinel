// Package main bootstraps Pressure Sentinel, initializing configuration, SQLite WAL persistence,
// aligned 15-minute meteorological polling, and the authenticated HTTP telemetry server.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Cfirth725/pressure-sentinel/internal/collector"
	"github.com/Cfirth725/pressure-sentinel/internal/config"
	"github.com/Cfirth725/pressure-sentinel/internal/db"
	"github.com/Cfirth725/pressure-sentinel/internal/server"
)

// ====================================================================
// -- APPLICATION ENTRY POINT & LIFECYCLE ORCHESTRATION --
// ====================================================================

func main() {
	healthCheck := flag.Bool("healthcheck", false, "Run container liveness probe against local /health endpoint and exit")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("[ERROR] Configuration validation failed: %v", err)
	}

	if *healthCheck {
		os.Exit(runHealthcheck(cfg.Port))
	}

	log.Println("[INIT] Booting Pressure Sentinel microservice...")
	log.Printf("[INIT] Configuration verified (Port: %s | TZ: %s | Interval: %dm | Fallback OWM: %t)",
		cfg.Port, cfg.Timezone, cfg.PollIntervalMin, cfg.OWMKey != "")

	store, err := db.Open(cfg.DBPath, cfg.Location)
	if err != nil {
		log.Fatalf("[ERROR] Database initialization failed: %v", err)
	}
	log.Printf("[OK] SQLite WAL storage initialized at %s", cfg.DBPath)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	weatherClient := collector.NewClient(cfg.Latitude, cfg.Longitude, cfg.OWMKey)
	srv := server.New(store, cfg.APIKey)

	go runAlignedCollector(ctx, store, weatherClient, cfg.Location, time.Duration(cfg.PollIntervalMin)*time.Minute)

	httpServer := &http.Server{
		Addr:         ":" + cfg.Port,
		Handler:      srv.Handler(),
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 10 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	go func() {
		log.Printf("[SERVER] Pressure Sentinel HTTP API listening on :%s", cfg.Port)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("[ERROR] HTTP server listener failed: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("[SHUTDOWN] Interruption signal received; draining HTTP server and flushing WAL...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("[ERROR] HTTP server graceful shutdown error: %v", err)
	}

	if err := store.Close(); err != nil {
		log.Printf("[ERROR] SQLite WAL checkpoint/close error: %v", err)
	} else {
		log.Println("[OK] SQLite WAL flushed and closed cleanly")
	}

	log.Println("[SHUTDOWN] Pressure Sentinel exited cleanly.")
}

// ====================================================================
// -- CONTAINER LIVENESS PROBE --
// ====================================================================

// runHealthcheck executes a bounded HTTP GET against the local /health endpoint
// and returns exit code 0 when healthy or 1 on failure.
func runHealthcheck(port string) int {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://localhost:%s/health", port))
	if err != nil {
		return 1
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

// ====================================================================
// -- ALIGNED BACKGROUND TELEMETRY WORKER --
// ====================================================================

func runAlignedCollector(ctx context.Context, store *db.Store, client *collector.Client, loc *time.Location, interval time.Duration) {
	ingestOnce(ctx, store, client, loc)

	for {
		now := time.Now().In(loc)
		nextTick := now.Truncate(interval).Add(interval)
		waitDuration := time.Until(nextTick)

		log.Printf("[IDLE] Next telemetry ingestion aligned for %s (sleeping %v)",
			nextTick.Format("15:04:05 MST"), waitDuration.Round(time.Second))

		timer := time.NewTimer(waitDuration)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			ingestOnce(ctx, store, client, loc)
		}
	}
}

func ingestOnce(ctx context.Context, store *db.Store, client *collector.Client, loc *time.Location) {
	log.Println("[REALTIME] Fetching barometric pressure and 60m weather window...")
	obs, err := client.FetchObservation(ctx)
	if err != nil {
		log.Printf("[ERROR] Telemetry ingestion failed: %v", err)
		return
	}

	localTs := obs.TimestampUTC.In(loc)
	if err := store.InsertPressureReading(ctx, localTs, obs.Hpa, obs.InHg, obs.WeatherCode, obs.WeatherDesc, obs.Provider); err != nil {
		log.Printf("[ERROR] Failed to persist barometric reading: %v", err)
		return
	}

	log.Printf("[OK] Logged %.2f hPa (%.3f inHg) | %s (WMO %d) via %s",
		obs.Hpa, obs.InHg, obs.WeatherDesc, obs.WeatherCode, obs.Provider)
}
