// Package collector_test verifies Open-Meteo minutely_15 severity aggregation,
// optional OpenWeatherMap failover, and WMO code normalization.
package collector

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// ====================================================================
// -- WMO SEVERITY RANKING & MAPPING TESTS --
// ====================================================================

func TestWmoSeverityRank_Ordering(t *testing.T) {
	ordered := []int{0, 2, 45, 51, 71, 61, 66, 95} // Clear < Cloudy < Fog < Drizzle < Snow < Rain < Freezing Rain < Thunderstorm
	for i := 1; i < len(ordered); i++ {
		prevRank := WmoSeverityRank(ordered[i-1])
		currRank := WmoSeverityRank(ordered[i])
		if currRank <= prevRank {
			t.Errorf("expected WMO %d (rank %d) to outrank WMO %d (rank %d)",
				ordered[i], currRank, ordered[i-1], prevRank)
		}
	}
}

func TestMapOWMToWMO(t *testing.T) {
	cases := []struct {
		owmID   int
		wantWMO int
	}{
		{201, 95}, // Thunderstorm
		{300, 53}, // Drizzle
		{511, 66}, // Freezing Rain
		{502, 63}, // Heavy Rain
		{601, 73}, // Snow
		{741, 45}, // Fog
		{800, 0},  // Clear Sky
		{803, 2},  // Broken Clouds
	}

	for _, tc := range cases {
		if got := mapOWMToWMO(tc.owmID); got != tc.wantWMO {
			t.Errorf("mapOWMToWMO(%d) = %d, want %d", tc.owmID, got, tc.wantWMO)
		}
	}
}

// ====================================================================
// -- OPEN-METEO MINUTELY_15 AGGREGATION & FAILOVER TESTS --
// ====================================================================

// rewriteTransport redirects outbound client requests to local httptest servers by host.
type rewriteTransport struct {
	openMeteoHost string
	owmHost       string
	base          http.RoundTripper
}

func (rt *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	switch clone.URL.Host {
	case "api.open-meteo.com":
		clone.URL.Scheme = "http"
		clone.URL.Host = rt.openMeteoHost
	case "api.openweathermap.org":
		clone.URL.Scheme = "http"
		clone.URL.Host = rt.owmHost
	}
	return rt.base.RoundTrip(clone)
}

func TestFetchObservation_CapturesMinutely15RainWindow(t *testing.T) {
	omServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Current weather is Clear (0), but a 15-minute interval within the past hour had Rain (61)
		_, _ = w.Write([]byte(`{
			"current": {
				"surface_pressure": 1012.4,
				"weather_code": 0
			},
			"minutely_15": {
				"weather_code": [2, 61, 2, 0]
			}
		}`))
	}))
	defer omServer.Close()

	client := NewClient(40.7128, -74.0060, "")
	client.httpClient.Transport = &rewriteTransport{
		openMeteoHost: omServer.Listener.Addr().String(),
		base:          http.DefaultTransport,
	}

	obs, err := client.FetchObservation(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if obs.Provider != "Open-Meteo" {
		t.Errorf("expected provider Open-Meteo, got %q", obs.Provider)
	}
	if obs.WeatherCode != 61 || obs.WeatherDesc != "Rain" {
		t.Errorf("expected Rain (61) from trailing minutely_15 window, got %d (%s)", obs.WeatherCode, obs.WeatherDesc)
	}
	if obs.Hpa != 1012.4 {
		t.Errorf("expected 1012.4 hPa, got %.2f", obs.Hpa)
	}
}

func TestFetchObservation_FailoverBehavior(t *testing.T) {
	omDown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer omDown.Close()

	owmUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"main": { "pressure": 1008.0 },
			"weather": [{ "id": 500 }]
		}`))
	}))
	defer owmUp.Close()

	t.Run("Returns error when Open-Meteo fails and OWM_KEY is blank", func(t *testing.T) {
		client := NewClient(40.7128, -74.0060, "")
		client.httpClient.Transport = &rewriteTransport{
			openMeteoHost: omDown.Listener.Addr().String(),
			owmHost:       owmUp.Listener.Addr().String(),
			base:          http.DefaultTransport,
		}

		if _, err := client.FetchObservation(context.Background()); err == nil {
			t.Fatal("expected error when Open-Meteo fails without OWM_KEY configured")
		}
	})

	t.Run("Fails over cleanly to OpenWeatherMap when OWM_KEY is set", func(t *testing.T) {
		client := NewClient(40.7128, -74.0060, "test_owm_key")
		client.httpClient.Transport = &rewriteTransport{
			openMeteoHost: omDown.Listener.Addr().String(),
			owmHost:       owmUp.Listener.Addr().String(),
			base:          http.DefaultTransport,
		}

		obs, err := client.FetchObservation(context.Background())
		if err != nil {
			t.Fatalf("unexpected failover error: %v", err)
		}
		if obs.Provider != "OpenWeatherMap" {
			t.Errorf("expected provider OpenWeatherMap, got %q", obs.Provider)
		}
		if obs.WeatherCode != 63 || obs.WeatherDesc != "Rain" {
			t.Errorf("expected mapped Rain (63), got %d (%s)", obs.WeatherCode, obs.WeatherDesc)
		}
	})
}

func TestFetchObservation_RejectsZeroPressure(t *testing.T) {
	omBad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"current": { "surface_pressure": 0, "weather_code": 0 },
			"minutely_15": { "weather_code": [0] }
		}`))
	}))
	defer omBad.Close()

	client := NewClient(40.7128, -74.0060, "")
	client.httpClient.Transport = &rewriteTransport{
		openMeteoHost: omBad.Listener.Addr().String(),
		base:          http.DefaultTransport,
	}

	if _, err := client.FetchObservation(context.Background()); err == nil {
		t.Fatal("expected error for zero surface_pressure payload")
	}
}
