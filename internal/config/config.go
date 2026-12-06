// Package config handles environment ingestion and fail-fast validation for Pressure Sentinel.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

// ====================================================================
// -- CONFIGURATION DATA MODELS --
// ====================================================================

// Config holds all runtime parameters injected via environment variables or .env files.
type Config struct {
	Port            string
	DBPath          string
	Timezone        string
	Location        *time.Location
	APIKey          string
	Latitude        float64
	Longitude       float64
	OWMKey          string // Optional fallback provider key
	PollIntervalMin int
}

// ====================================================================
// -- ENVIRONMENT INITIALIZATION & FAIL-FAST GUARDRAILS --
// ====================================================================

// Load ingests variables from an optional .env file and enforces strict presence
// and type checks on required coordinates, credentials, timezone, and network bindings.
func Load() (*Config, error) {
	_ = godotenv.Load()

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		return nil, fmt.Errorf("missing required environment variable: PORT")
	}

	dbPath := getEnvOrDefault("DB_PATH", "/app/data/pressure_sentinel.db")

	tzName := strings.TrimSpace(os.Getenv("TZ"))
	if tzName == "" {
		return nil, fmt.Errorf("missing required environment variable: TZ")
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return nil, fmt.Errorf("invalid TZ value %q: %w", tzName, err)
	}

	apiKey := strings.TrimSpace(os.Getenv("API_KEY"))
	if apiKey == "" {
		return nil, fmt.Errorf("missing required environment variable: API_KEY")
	}

	latRaw := strings.TrimSpace(os.Getenv("LATITUDE"))
	lonRaw := strings.TrimSpace(os.Getenv("LONGITUDE"))
	if latRaw == "" || lonRaw == "" {
		return nil, fmt.Errorf("missing required coordinates: LATITUDE and LONGITUDE must both be set")
	}

	lat, err := strconv.ParseFloat(latRaw, 64)
	if err != nil || lat < -90 || lat > 90 {
		return nil, fmt.Errorf("invalid LATITUDE value %q: must be between -90 and 90", latRaw)
	}

	lon, err := strconv.ParseFloat(lonRaw, 64)
	if err != nil || lon < -180 || lon > 180 {
		return nil, fmt.Errorf("invalid LONGITUDE value %q: must be between -180 and 180", lonRaw)
	}

	pollMin := 15
	if rawPoll := strings.TrimSpace(os.Getenv("POLL_INTERVAL_MINUTES")); rawPoll != "" {
		parsed, err := strconv.Atoi(rawPoll)
		if err != nil || parsed < 5 || parsed > 60 {
			return nil, fmt.Errorf("invalid POLL_INTERVAL_MINUTES %q: must be between 5 and 60", rawPoll)
		}
		pollMin = parsed
	}

	return &Config{
		Port:            port,
		DBPath:          dbPath,
		Timezone:        tzName,
		Location:        loc,
		APIKey:          apiKey,
		Latitude:        lat,
		Longitude:       lon,
		OWMKey:          strings.TrimSpace(os.Getenv("OWM_KEY")),
		PollIntervalMin: pollMin,
	}, nil
}

func getEnvOrDefault(key, fallback string) string {
	if val := strings.TrimSpace(os.Getenv(key)); val != "" {
		return val
	}
	return fallback
}
