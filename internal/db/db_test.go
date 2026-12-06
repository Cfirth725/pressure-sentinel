// Package db_test verifies SQLite DAO persistence, rolling 1h/3h barometric delta math,
// migraine risk thresholds, and 60-minute sliding weather severity aggregation.
package db

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// ====================================================================
// -- TEST FIXTURES & STUB HELPERS --
// ====================================================================

// openTestStore provisions an isolated SQLite WAL database inside t.TempDir().
func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test_pressure.db")
	testLoc := time.FixedZone("EST", -5*3600)

	store, err := Open(dbPath, testLoc)
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store
}

// stubSeverityRank mirrors WMO severity ordering for isolated DAO testing.
func stubSeverityRank(code int) int {
	switch code {
	case 95:
		return 90 // Thunderstorm
	case 61:
		return 70 // Rain
	case 51:
		return 50 // Drizzle
	case 2:
		return 20 // Partly Cloudy
	case 0:
		return 10 // Clear Sky
	default:
		return 0
	}
}

func stubWmoDesc(code int) string {
	switch code {
	case 95:
		return "Thunderstorm"
	case 61:
		return "Rain"
	case 51:
		return "Drizzle"
	case 2:
		return "Partly Cloudy"
	case 0:
		return "Clear Sky"
	default:
		return "Unknown"
	}
}

// ====================================================================
// -- EMPTY STORE & HISTORY QUERY TESTS --
// ====================================================================

func TestGetCurrentStatus_EmptyDatabase(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	status, err := store.GetCurrentStatus(ctx, stubSeverityRank, stubWmoDesc)
	if err != nil {
		t.Fatalf("unexpected error on empty database: %v", err)
	}
	if status.WarningLevel != "initializing" {
		t.Errorf("expected warning_level %q, got %q", "initializing", status.WarningLevel)
	}
	if status.Delta1h != nil || status.Delta3h != nil {
		t.Errorf("expected nil deltas on empty database, got delta_1h=%v, delta_3h=%v", status.Delta1h, status.Delta3h)
	}
}

func TestGetRecentHistory_OrderingAndLimit(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 6, 12, 0, 0, 0, store.loc)

	for i := 0; i < 5; i++ {
		ts := base.Add(time.Duration(i*15) * time.Minute)
		if err := store.InsertPressureReading(ctx, ts, 1010.0+float64(i), 29.82+float64(i)*0.01, 0, "Clear Sky", "Open-Meteo"); err != nil {
			t.Fatalf("insert reading %d: %v", i, err)
		}
	}

	records, err := store.GetRecentHistory(ctx, 3)
	if err != nil {
		t.Fatalf("query recent history: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 records, got %d", len(records))
	}
	if records[0].Hpa != 1014.0 {
		t.Errorf("expected newest reading (1014.0 hPa) first, got %.2f", records[0].Hpa)
	}
}

// ====================================================================
// -- DUAL-WINDOW DELTA & MIGRAINE THRESHOLD TESTS --
// ====================================================================

func TestEvaluateMigraineRisk_Thresholds(t *testing.T) {
	fPtr := func(v float64) *float64 { return &v }

	tests := []struct {
		name          string
		delta1h       *float64
		delta3h       *float64
		wantLevel     string
		wantLabelPart string
	}{
		{
			name:          "Nil deltas default to stable",
			delta1h:       nil,
			delta3h:       nil,
			wantLevel:     "stable",
			wantLabelPart: "Trending Stable",
		},
		{
			name:          "Minor fluctuations within threshold stay stable",
			delta1h:       fPtr(-0.019),
			delta3h:       fPtr(-0.059),
			wantLevel:     "stable",
			wantLabelPart: "Trending Stable",
		},
		{
			name:          "1h moderate drop (-0.02 inHg)",
			delta1h:       fPtr(-0.020),
			delta3h:       fPtr(-0.020),
			wantLevel:     "moderate",
			wantLabelPart: "Pressure Dropping",
		},
		{
			name:          "1h severe drop (-0.04 inHg)",
			delta1h:       fPtr(-0.040),
			delta3h:       fPtr(-0.050),
			wantLevel:     "severe",
			wantLabelPart: "Rapidly Dropping",
		},
		{
			name:          "1h severe spike (+0.045 inHg)",
			delta1h:       fPtr(0.045),
			delta3h:       nil,
			wantLevel:     "severe",
			wantLabelPart: "Rapidly Increasing",
		},
		{
			name:          "Slow 3h moderate drop (-0.065 inHg) overrides stable 1h",
			delta1h:       fPtr(-0.015),
			delta3h:       fPtr(-0.065),
			wantLevel:     "moderate",
			wantLabelPart: "Pressure Dropping (3h)",
		},
		{
			name:          "Steady 3h severe drop (-0.095 inHg) overrides moderate 1h",
			delta1h:       fPtr(-0.025),
			delta3h:       fPtr(-0.095),
			wantLevel:     "severe",
			wantLabelPart: "Rapidly Dropping (3h)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotLevel, gotLabel := evaluateMigraineRisk(tc.delta1h, tc.delta3h)
			if gotLevel != tc.wantLevel {
				t.Errorf("got warning_level %q, want %q", gotLevel, tc.wantLevel)
			}
			if gotLabel != tc.wantLabelPart {
				t.Errorf("got warning_label %q, want %q", gotLabel, tc.wantLabelPart)
			}
		})
	}
}

func TestGetCurrentStatus_Rolling1hAnd3hDeltas(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 15, 0, 0, 0, store.loc)

	// Seed 3h ago (30.000), 1h ago (29.960), and current (29.910) -> 1h delta = -0.050, 3h delta = -0.090
	samples := []struct {
		offset time.Duration
		inhg   float64
	}{
		{-180 * time.Minute, 30.000},
		{-60 * time.Minute, 29.960},
		{0, 29.910},
	}

	for _, s := range samples {
		ts := now.Add(s.offset)
		if err := store.InsertPressureReading(ctx, ts, s.inhg/0.029529983, s.inhg, 2, "Partly Cloudy", "Open-Meteo"); err != nil {
			t.Fatalf("seed sample at %v: %v", s.offset, err)
		}
	}

	status, err := store.GetCurrentStatus(ctx, stubSeverityRank, stubWmoDesc)
	if err != nil {
		t.Fatalf("get current status: %v", err)
	}

	if status.Delta1h == nil || *status.Delta1h != -0.050 {
		t.Fatalf("expected delta_1h -0.050, got %v", status.Delta1h)
	}
	if status.Delta3h == nil || *status.Delta3h != -0.090 {
		t.Fatalf("expected delta_3h -0.090, got %v", status.Delta3h)
	}
	if status.WarningLevel != "severe" {
		t.Errorf("expected severe warning_level, got %q", status.WarningLevel)
	}
}

// ====================================================================
// -- 60-MINUTE SLIDING WEATHER SEVERITY WINDOW TESTS --
// ====================================================================

func TestGetCurrentStatus_Sliding60MinWeatherAggregation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 13, 0, 0, 0, store.loc)

	// Simulate brief heavy rain at 12:15 PM (-45m) followed by Clear Sky at 1:00 PM (0m).
	// Also seed an older Thunderstorm at 11:30 AM (-90m) that must fall outside the 60m window.
	entries := []struct {
		offset time.Duration
		code   int
		desc   string
	}{
		{-90 * time.Minute, 95, "Thunderstorm"}, // Outside trailing 60m window
		{-45 * time.Minute, 61, "Rain"},         // Inside trailing 60m window
		{-15 * time.Minute, 2, "Partly Cloudy"}, // Inside trailing 60m window
		{0, 0, "Clear Sky"},                     // Current snapshot
	}

	for _, e := range entries {
		ts := now.Add(e.offset)
		if err := store.InsertPressureReading(ctx, ts, 1013.25, 29.921, e.code, e.desc, "Open-Meteo"); err != nil {
			t.Fatalf("insert weather entry %v: %v", e.offset, err)
		}
	}

	status, err := store.GetCurrentStatus(ctx, stubSeverityRank, stubWmoDesc)
	if err != nil {
		t.Fatalf("get current status: %v", err)
	}

	if status.WeatherCode != 61 {
		t.Errorf("expected aggregated WMO code 61 (Rain) within 60m window, got %d (%s)", status.WeatherCode, status.WeatherDesc)
	}
	if status.WeatherDesc != "Rain" {
		t.Errorf("expected aggregated description %q, got %q", "Rain", status.WeatherDesc)
	}
}
