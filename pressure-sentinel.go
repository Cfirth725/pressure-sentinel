package main
import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"time"
	"os"
	"os/exec"

	_ "github.com/mattn/go-sqlite3"
)

var (
    Lat string
    Lon string
    OWMKey string
)

const (
	DBPath        = "./baro_guard.db"
	HpaToInhgRate = 0.029529983
	
	// OpenWeatherMap Fallback Config
	OWMUrl = "https://api.openweathermap.org/data/2.5/weather?lat=%s&lon=%s&appid=%s&units=standard"
)

// --- Structs ---
type StatusResponse struct {
	CurrentHpa   float64 `json:"current_hpa"`
	CurrentInHg  float64 `json:"current_inhg"`
	WeatherDesc  string  `json:"weather_desc"`
	Trend        float64 `json:"trend_per_hour"`
	WarningLevel string  `json:"warning_level"`
	Timestamp    string  `json:"timestamp"`
}

type OpenMeteoResponse struct {
	Current struct {
		SurfacePressure float64 `json:"surface_pressure"`
		WeatherCode     int     `json:"weather_code"`
	} `json:"current"`
}

type OWMResponse struct {
	Main struct {
		Pressure float64 `json:"pressure"`
		WeatherCode     int     `json:"weather_code"` 
	} `json:"main"`
}

// --- Main Execution ---
func main() {
	// Fetch secrets from the environment
    Lat = os.Getenv("OWM_LAT")
    Lon = os.Getenv("OWM_LON")
    OWMKey = os.Getenv("OWM_KEY")

    // Safety Check
    if Lat == "" || Lon == "" || OWMKey == "" {
        log.Fatal("Error: OWM_LAT, OWM_LON, or OWM_KEY environment variables are not set.")
    }

	db, err := sql.Open("sqlite3", DBPath)
	if err != nil {
		log.Fatalf("Fatal DB error on startup: %v", err)
	}
	defer db.Close()

	// Initialize Table
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS pressure_log (
		id INTEGER PRIMARY KEY AUTOINCREMENT, 
		timestamp DATETIME DEFAULT CURRENT_TIMESTAMP, 
		hpa REAL, 
		inhg REAL,
		weather_desc TEXT
	)`)
	if err != nil {
		log.Fatalf("Failed to initialize database schema: %v", err)
	}

	// Start the background worker
// 1. Log immediately on startup
    fetchAndLog(db) 
    
    for {
        // 2. Calculate the "Gap" to the next whole hour
        now := time.Now()
        // Truncate drops the minutes/seconds, Add moves it forward 1 hour
        nextHour := now.Truncate(time.Hour).Add(time.Hour)
        sleepDuration := time.Until(nextHour)
        
        log.Printf("Next log scheduled for %s (Sleeping for %v)", nextHour.Format("15:04:05"), sleepDuration)
        
        // 3. Wait until the clock strikes :00
        time.Sleep(sleepDuration)
        
        // 4. Execute the task
        fetchAndLog(db)
    }

	// JSON endpoint for Obsidian dataviewjs.
	http.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		status := getStatus(db)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(status)
	})

	log.Println("Barometric Guard running on :8085...")
	log.Fatal(http.ListenAndServe(":8085", nil))
}

// --- Data Fetching & Storage ---

func fetchAndLog(db *sql.DB) {
	var hpa float64
	var wmoCode int
	var weatherDesc string
	var err error

	// --- TRY THE PRIMARY SOURCE ---
	hpa, wmoCode, err = fetchOpenMeteo()

	if err == nil {
		// SUCCESS: Use the WMO code
    	weatherDesc = getWmoDesc(wmoCode)
		log.Printf("Primary Source Active: %s", weatherDesc)
	} else {
		// FAILURE: Open-Meteo is down, try the Fallback (OpenWeatherMap)
		log.Printf("Primary source failed: %v. Attempting OpenWeatherMap fallback...", err)
		hpa, err = fetchOWM()

		// Since OWM doesn't use WMO...
        weatherDesc = "Fallback Used"

		// FAILURE: Exit if both fail to prevent logging zero values
		if err != nil {
			log.Printf("CRITICAL: Both weather providers failed: %v", err)
			return
		}
	}

	// Process and Store
	inhg := hpa * HpaToInhgRate
	_, err = db.Exec("INSERT INTO pressure_log (hpa, inhg, weather_desc) VALUES (?, ?, ?)", hpa, inhg, weatherDesc)
	if err != nil {
		log.Printf("DB Insert Error: %v", err)
	} else {
		log.Printf("Successfully logged pressure: %.2f hPa (%.2f inHg) | Condition: %s", hpa, inhg, weatherDesc)
	
		// --- AUTO-EXPORT TO OBSIDIAN ---
        // Only runs if the DB insert was successful
        log.Println("Exporting fresh 24-hour history to Obsidian CSV...")

        // Using sh -c to allow the > redirection to work
        // Update the SQL query inside your exec.Command:
		exportCmd := exec.Command("sh", "-c", "sqlite3 -header -csv /home/pi/projects/pressure-sentinel/baro_guard.db \"SELECT timestamp, hpa, inhg, weather_desc FROM pressure_log ORDER BY timestamp DESC LIMIT 24;\" > '/home/pi/obsidian-vault/milford-obsidian/Obsidian Notes/pressure_history.csv'")

        if exportErr := exportCmd.Run(); exportErr != nil {
            log.Printf("CSV Export Error: %v", exportErr)
        } else {
            log.Println("Obsidian CSV updated successfully.")
        }
	}
}

func fetchOpenMeteo() (float64, int, error) {
	url := fmt.Sprintf("https://api.open-meteo.com/v1/forecast?latitude=%s&longitude=%s&current=surface_pressure,weather_code", Lat, Lon)
	resp, err := http.Get(url)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, 0, fmt.Errorf("Open-Meteo returned status: %d", resp.StatusCode)
	}

	var data OpenMeteoResponse
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return 0, 0, err
	}
	return data.Current.SurfacePressure, data.Current.WeatherCode, nil
}

func fetchOWM() (float64, error) {
	url := fmt.Sprintf(OWMUrl, Lat, Lon, OWMKey)
	resp, err := http.Get(url)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("OWM returned status: %d", resp.StatusCode)
	}

	var data OWMResponse
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return 0, err
	}
	return data.Main.Pressure, nil
}

// --- Logic & Analysis ---

func getStatus(db *sql.DB) StatusResponse {
	var currentInHg float64
	var currentTs time.Time
	
	// Get latest reading
	err := db.QueryRow("SELECT inhg, timestamp FROM pressure_log ORDER BY timestamp DESC LIMIT 1").Scan(&currentInHg, &currentTs)
	if err != nil {
		// Handle case where DB is completely empty
		return StatusResponse{WarningLevel: "Initializing/No Data"}
	}

	// Graceful Delta Logic: Find closest record to 3 hours ago within a 4-hour window
	var pastInHg float64
	var pastTs time.Time
	query := `
		SELECT inhg, timestamp FROM pressure_log 
		WHERE timestamp >= datetime('now', '-4 hours') 
		AND timestamp <= datetime('now', '-2 hours')
		ORDER BY ABS(strftime('%s', timestamp) - strftime('%s', datetime('now', '-3 hours'))) 
		LIMIT 1`
	
	err = db.QueryRow(query).Scan(&pastInHg, &pastTs)
	
	trend := 0.0
	warning := "Stable"

	if err == nil {
		hoursDiff := currentTs.Sub(pastTs).Hours()
		if hoursDiff > 0 {
			trend = (currentInHg - pastInHg) / hoursDiff
		}
	}

	absTrend := math.Abs(trend)
	if absTrend >= 0.06 {
		warning = "ALERT"
	} else if absTrend >= 0.03 {
		warning = "Warning"
	}

	return StatusResponse{
		CurrentInHg:  math.Round(currentInHg*100) / 100,
		Trend:        math.Round(trend*1000) / 1000,
		WarningLevel: warning,
		Timestamp:    currentTs.Format(time.RFC3339),
	}
}

// --- Weather Codes Interpreter  ---
func getWmoDesc(code int) string {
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