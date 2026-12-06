// Package db encapsulates all SQLite persistence, schema initialization, and rolling barometric
// delta math behind a defensive DAO abstraction.
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// ====================================================================
// -- EMBEDDED DDL & DATA TRANSFER OBJECTS --
// ====================================================================

//go:embed schema.sql
var schemaDDL string

// Store wraps the SQLite database connection pool and configured timezone location.
type Store struct {
	conn *sql.DB
	loc  *time.Location
}

// PressureRecord represents a single barometric and weather observation.
type PressureRecord struct {
	ID          int64   `json:"id"`
	Timestamp   string  `json:"timestamp"`
	Hpa         float64 `json:"hpa"`
	InHg        float64 `json:"inhg"`
	WeatherCode int     `json:"weather_code"`
	WeatherDesc string  `json:"weather_desc"`
	Provider    string  `json:"provider"`
}

// StatusPayload defines the unified telemetry response served on GET /status.
type StatusPayload struct {
	CurrentHpa       float64  `json:"current_hpa"`
	CurrentInHg      float64  `json:"current_inhg"`
	Delta1h          *float64 `json:"delta_1h"`
	Delta3h          *float64 `json:"delta_3h"`
	WarningLevel     string   `json:"warning_level"` // "stable", "moderate", "severe", "initializing"
	WarningLabel     string   `json:"warning_label"` // Human-readable trend classification
	WeatherCode      int      `json:"weather_code"`
	WeatherDesc      string   `json:"weather_desc"` // Aggregated 60-minute worst-case weather state
	Provider         string   `json:"provider"`
	ReadingTimestamp string   `json:"reading_timestamp"` // RFC3339 local timestamp with offset
}

// ====================================================================
// -- DATABASE LIFECYCLE & WAL CONFIGURATION --
// ====================================================================

// Open initializes the SQLite database file, configures Write-Ahead Logging (WAL) and
// busy timeouts, and applies idempotent schema migrations.
func Open(dbPath string, loc *time.Location) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}

	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)",
		dbPath,
	)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite connection: %w", err)
	}

	conn.SetMaxOpenConns(1)

	if err := conn.Ping(); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ping sqlite database: %w", err)
	}

	if _, err := conn.Exec(schemaDDL); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("apply database schema: %w", err)
	}

	return &Store{conn: conn, loc: loc}, nil
}

// Close flushes the WAL journal via a TRUNCATE checkpoint and closes the database handle.
func (s *Store) Close() error {
	_, _ = s.conn.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
	return s.conn.Close()
}

// ====================================================================
// -- TELEMETRY INGESTION & SLIDING WINDOW QUERIES --
// ====================================================================

// InsertPressureReading normalizes the observation timestamp to UTC before persisting
// so SQLite time-series windows remain immune to Daylight Saving Time transitions.
func (s *Store) InsertPressureReading(ctx context.Context, ts time.Time, hpa, inhg float64, weatherCode int, weatherDesc, provider string) error {
	const query = `
		INSERT INTO pressure_data (timestamp, hpa, inhg, weather_code, weather_desc, provider)
		VALUES (?, ?, ?, ?, ?, ?)`

	utcStr := ts.UTC().Format("2006-01-02 15:04:05")
	_, err := s.conn.ExecContext(ctx, query, utcStr, hpa, inhg, weatherCode, weatherDesc, provider)
	if err != nil {
		return fmt.Errorf("insert pressure_data row: %w", err)
	}
	return nil
}

// GetRecentHistory returns the most recent barometric observations up to limit rows,
// converting stored UTC timestamps into the configured local timezone for presentation.
func (s *Store) GetRecentHistory(ctx context.Context, limit int) ([]PressureRecord, error) {
	if limit <= 0 || limit > 500 {
		limit = 96
	}

	const query = `
		SELECT id, timestamp, hpa, inhg, weather_code, weather_desc, provider
		FROM pressure_data
		ORDER BY timestamp DESC
		LIMIT ?`

	rows, err := s.conn.QueryContext(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("query pressure history: %w", err)
	}
	defer rows.Close()

	var records []PressureRecord
	for rows.Next() {
		var rec PressureRecord
		if err := rows.Scan(&rec.ID, &rec.Timestamp, &rec.Hpa, &rec.InHg, &rec.WeatherCode, &rec.WeatherDesc, &rec.Provider); err != nil {
			return nil, fmt.Errorf("scan pressure history row: %w", err)
		}
		if parsedUTC, err := parseStoredTimestamp(rec.Timestamp); err == nil {
			rec.Timestamp = parsedUTC.In(s.loc).Format(time.RFC3339)
		}
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pressure history rows: %w", err)
	}

	return records, nil
}

// ====================================================================
// -- MIGRAINE DELTA ENGINE & SLIDING WEATHER AGGREGATION --
// ====================================================================

// GetCurrentStatus computes the latest barometric metrics, evaluates both 1-hour and
// 3-hour rolling pressure deltas, and aggregates the worst-case weather state over the past 60 minutes.
func (s *Store) GetCurrentStatus(ctx context.Context, severityRankFn func(int) int, descFn func(int) string) (StatusPayload, error) {
	var latest PressureRecord
	const latestQuery = `
		SELECT id, timestamp, hpa, inhg, weather_code, weather_desc, provider
		FROM pressure_data
		ORDER BY timestamp DESC
		LIMIT 1`

	err := s.conn.QueryRowContext(ctx, latestQuery).Scan(
		&latest.ID, &latest.Timestamp, &latest.Hpa, &latest.InHg,
		&latest.WeatherCode, &latest.WeatherDesc, &latest.Provider,
	)
	if err == sql.ErrNoRows {
		return StatusPayload{
			WarningLevel: "initializing",
			WarningLabel: "Initializing / No Data",
		}, nil
	}
	if err != nil {
		return StatusPayload{}, fmt.Errorf("query latest pressure reading: %w", err)
	}

	latestUTC, err := parseStoredTimestamp(latest.Timestamp)
	if err != nil {
		return StatusPayload{}, fmt.Errorf("parse latest timestamp %q: %w", latest.Timestamp, err)
	}

	delta1h := s.lookupDelta(ctx, latest.InHg, latestUTC, 60*time.Minute, 20*time.Minute)
	delta3h := s.lookupDelta(ctx, latest.InHg, latestUTC, 180*time.Minute, 30*time.Minute)
	warningLevel, warningLabel := evaluateMigraineRisk(delta1h, delta3h)

	aggCode, aggDesc := s.aggregateWindowWeather(ctx, latestUTC, latest.WeatherCode, latest.WeatherDesc, severityRankFn, descFn)

	return StatusPayload{
		CurrentHpa:       math.Round(latest.Hpa*100) / 100,
		CurrentInHg:      math.Round(latest.InHg*1000) / 1000,
		Delta1h:          delta1h,
		Delta3h:          delta3h,
		WarningLevel:     warningLevel,
		WarningLabel:     warningLabel,
		WeatherCode:      aggCode,
		WeatherDesc:      aggDesc,
		Provider:         latest.Provider,
		ReadingTimestamp: latestUTC.In(s.loc).Format(time.RFC3339),
	}, nil
}

// parseStoredTimestamp parses stored UTC database strings into a UTC time.Time instance.
func parseStoredTimestamp(raw string) (time.Time, error) {
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", raw, time.UTC); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp layout: %q", raw)
}

func (s *Store) lookupDelta(ctx context.Context, latestInHg float64, latestUTC time.Time, targetOffset, tolerance time.Duration) *float64 {
	targetTime := latestUTC.Add(-targetOffset)
	windowStart := targetTime.Add(-tolerance).Format("2006-01-02 15:04:05")
	windowEnd := targetTime.Add(tolerance).Format("2006-01-02 15:04:05")
	targetStr := targetTime.Format("2006-01-02 15:04:05")

	const query = `
		SELECT inhg
		FROM pressure_data
		WHERE timestamp >= ? AND timestamp <= ?
		ORDER BY ABS(strftime('%s', timestamp) - strftime('%s', ?)) ASC
		LIMIT 1`

	var pastInHg float64
	if err := s.conn.QueryRowContext(ctx, query, windowStart, windowEnd, targetStr).Scan(&pastInHg); err != nil {
		return nil
	}

	delta := math.Round((latestInHg-pastInHg)*1000) / 1000
	return &delta
}

func (s *Store) aggregateWindowWeather(
	ctx context.Context,
	latestUTC time.Time,
	fallbackCode int,
	fallbackDesc string,
	severityRankFn func(int) int,
	descFn func(int) string,
) (int, string) {
	windowStart := latestUTC.Add(-60 * time.Minute).Format("2006-01-02 15:04:05")
	const query = `SELECT DISTINCT weather_code FROM pressure_data WHERE timestamp >= ?`

	rows, err := s.conn.QueryContext(ctx, query, windowStart)
	if err != nil {
		return fallbackCode, fallbackDesc
	}
	defer rows.Close()

	bestCode := fallbackCode
	bestRank := severityRankFn(fallbackCode)

	for rows.Next() {
		var code int
		if err := rows.Scan(&code); err != nil {
			continue
		}
		if rank := severityRankFn(code); rank > bestRank {
			bestRank = rank
			bestCode = code
		}
	}

	return bestCode, descFn(bestCode)
}

func evaluateMigraineRisk(delta1h, delta3h *float64) (string, string) {
	severity := 0
	label := "Trending Stable"

	if delta1h != nil {
		d := *delta1h
		switch {
		case d <= -0.04:
			severity, label = 2, "Rapidly Dropping"
		case d <= -0.02 && severity < 1:
			severity, label = 1, "Pressure Dropping"
		case d >= 0.04:
			severity, label = 2, "Rapidly Increasing"
		case d >= 0.02 && severity < 1:
			severity, label = 1, "Pressure Increasing"
		}
	}

	if delta3h != nil {
		d := *delta3h
		switch {
		case d <= -0.09 && severity < 2:
			severity, label = 2, "Rapidly Dropping (3h)"
		case d <= -0.06 && severity < 1:
			severity, label = 1, "Pressure Dropping (3h)"
		case d >= 0.09 && severity < 2:
			severity, label = 2, "Rapidly Increasing (3h)"
		case d >= 0.06 && severity < 1:
			severity, label = 1, "Pressure Increasing (3h)"
		}
	}

	switch severity {
	case 2:
		return "severe", label
	case 1:
		return "moderate", label
	default:
		return "stable", label
	}
}
