// Package collector fetches barometric pressure and meteorological telemetry from Open-Meteo
// (with optional OpenWeatherMap failover) and resolves WMO weather severity across sliding windows.
package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// ====================================================================
// -- CONSTANTS & EXTERNAL API PAYLOAD MODELS --
// ====================================================================

const (
	// hpaToInHgRate converts hectopascals (hPa) to inches of mercury (inHg).
	hpaToInHgRate = 0.029529983

	openMeteoURL = "https://api.open-meteo.com/v1/forecast?latitude=%.4f&longitude=%.4f&current=surface_pressure,weather_code&minutely_15=weather_code&past_minutely_15=4&forecast_minutely_15=0"
	owmURL       = "https://api.openweathermap.org/data/2.5/weather?lat=%.4f&lon=%.4f&appid=%s&units=standard"
)

// Observation represents a normalized meteorological snapshot ready for SQLite persistence.
type Observation struct {
	TimestampUTC time.Time
	Hpa          float64
	InHg         float64
	WeatherCode  int
	WeatherDesc  string
	Provider     string
}

type openMeteoResponse struct {
	Current struct {
		SurfacePressure float64 `json:"surface_pressure"`
		WeatherCode     int     `json:"weather_code"`
	} `json:"current"`
	Minutely15 struct {
		WeatherCode []int `json:"weather_code"`
	} `json:"minutely_15"`
}

type owmResponse struct {
	Main struct {
		Pressure float64 `json:"pressure"`
	} `json:"main"`
	Weather []struct {
		ID int `json:"id"`
	} `json:"weather"`
}

// ====================================================================
// -- TELEMETRY CLIENT & FAILOVER INGESTION --
// ====================================================================

// Client orchestrates HTTP requests to primary and optional fallback weather providers.
type Client struct {
	httpClient *http.Client
	lat        float64
	lon        float64
	owmKey     string
}

// NewClient constructs a bounded-timeout telemetry collector for the target coordinates.
func NewClient(lat, lon float64, owmKey string) *Client {
	return &Client{
		httpClient: &http.Client{Timeout: 8 * time.Second},
		lat:        lat,
		lon:        lon,
		owmKey:     owmKey,
	}
}

// FetchObservation queries Open-Meteo for current surface pressure and the trailing four
// 15-minute weather intervals (60-minute window) so brief precipitation events are never missed.
// Falls back to OpenWeatherMap only when OWM_KEY is configured and Open-Meteo fails.
func (c *Client) FetchObservation(ctx context.Context) (Observation, error) {
	obs, err := c.fetchOpenMeteo(ctx)
	if err == nil {
		return obs, nil
	}

	if c.owmKey == "" {
		return Observation{}, fmt.Errorf("primary provider Open-Meteo failed (no OWM_KEY fallback configured): %w", err)
	}

	fallbackObs, fbErr := c.fetchOWM(ctx)
	if fbErr != nil {
		return Observation{}, fmt.Errorf("both providers failed (Open-Meteo: %v | OWM: %w)", err, fbErr)
	}

	return fallbackObs, nil
}

func (c *Client) fetchOpenMeteo(ctx context.Context) (Observation, error) {
	endpoint := fmt.Sprintf(openMeteoURL, c.lat, c.lon)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Observation{}, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Observation{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Observation{}, fmt.Errorf("open-meteo unexpected HTTP status: %d", resp.StatusCode)
	}

	var payload openMeteoResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return Observation{}, fmt.Errorf("decode open-meteo payload: %w", err)
	}

	if payload.Current.SurfacePressure <= 0 {
		return Observation{}, fmt.Errorf("open-meteo returned invalid zero/negative pressure: %.2f", payload.Current.SurfacePressure)
	}

	// Select the highest-severity WMO code across current + past four 15-minute intervals
	worstCode := payload.Current.WeatherCode
	bestRank := WmoSeverityRank(worstCode)
	for _, code := range payload.Minutely15.WeatherCode {
		if rank := WmoSeverityRank(code); rank > bestRank {
			bestRank = rank
			worstCode = code
		}
	}

	hpa := payload.Current.SurfacePressure
	return Observation{
		TimestampUTC: time.Now().UTC(),
		Hpa:          hpa,
		InHg:         hpa * hpaToInHgRate,
		WeatherCode:  worstCode,
		WeatherDesc:  GetWmoDescription(worstCode),
		Provider:     "Open-Meteo",
	}, nil
}

func (c *Client) fetchOWM(ctx context.Context) (Observation, error) {
	endpoint := fmt.Sprintf(owmURL, c.lat, c.lon, c.owmKey)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Observation{}, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return Observation{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return Observation{}, fmt.Errorf("openweathermap unexpected HTTP status: %d", resp.StatusCode)
	}

	var payload owmResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return Observation{}, fmt.Errorf("decode openweathermap payload: %w", err)
	}

	if payload.Main.Pressure <= 0 {
		return Observation{}, fmt.Errorf("openweathermap returned invalid zero/negative pressure: %.2f", payload.Main.Pressure)
	}

	wmoCode := 3 // Default overcast/cloudy if OWM weather slice is empty
	if len(payload.Weather) > 0 {
		wmoCode = mapOWMToWMO(payload.Weather[0].ID)
	}

	hpa := payload.Main.Pressure
	return Observation{
		TimestampUTC: time.Now().UTC(),
		Hpa:          hpa,
		InHg:         hpa * hpaToInHgRate,
		WeatherCode:  wmoCode,
		WeatherDesc:  GetWmoDescription(wmoCode),
		Provider:     "OpenWeatherMap",
	}, nil
}

// ====================================================================
// -- WMO WEATHER CODE TRANSLATION & SEVERITY RANKING --
// ====================================================================

// WmoSeverityRank assigns a relative meteorological impact weight to WMO codes so that
// significant events (thunderstorms, freezing rain, rain, snow) take precedence over clear skies
// during 60-minute sliding window aggregation.
func WmoSeverityRank(code int) int {
	switch code {
	case 95, 96, 99: // Thunderstorm / Hail
		return 90
	case 66, 67, 56, 57: // Freezing Rain / Freezing Drizzle
		return 80
	case 61, 63, 65, 80, 81, 82: // Rain / Rain Showers
		return 70
	case 71, 73, 75, 77, 85, 86: // Snow / Snow Showers
		return 60
	case 51, 53, 55: // Drizzle
		return 50
	case 45, 48: // Fog
		return 40
	case 1, 2, 3: // Partly Cloudy / Overcast
		return 20
	case 0: // Clear Sky
		return 10
	default:
		return 0
	}
}

// GetWmoDescription maps standard WMO weather interpretation codes to clean human labels.
func GetWmoDescription(code int) string {
	switch code {
	case 0:
		return "Clear Sky"
	case 1, 2, 3:
		return "Mostly Clear / Partly Cloudy"
	case 45, 48:
		return "Fog"
	case 51, 53, 55:
		return "Drizzle"
	case 56, 57:
		return "Freezing Drizzle"
	case 61, 63, 65:
		return "Rain"
	case 66, 67:
		return "Freezing Rain"
	case 71, 73, 75, 77:
		return "Snow"
	case 80, 81, 82:
		return "Rain Showers"
	case 85, 86:
		return "Snow Showers"
	case 95, 96, 99:
		return "Thunderstorm"
	default:
		return fmt.Sprintf("Unknown (%d)", code)
	}
}

// mapOWMToWMO normalizes OpenWeatherMap condition IDs onto standard WMO codes.
func mapOWMToWMO(owmID int) int {
	switch {
	case owmID >= 200 && owmID < 300:
		return 95
	case owmID >= 300 && owmID < 400:
		return 53
	case owmID == 511:
		return 66
	case owmID >= 500 && owmID < 600:
		return 63
	case owmID >= 600 && owmID < 700:
		return 73
	case owmID >= 700 && owmID < 800:
		return 45
	case owmID == 800:
		return 0
	default:
		return 2
	}
}
