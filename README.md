# 🛰️ Pressure Sentinel (Barometric Guard)

A lightweight, Go-based microservice designed for the **Raspberry Pi** to monitor barometric pressure trends. This project was built to assist in managing migraine complications by providing real-time data tracking and automated reporting into an **Obsidian** vault.

### 🛠️ Tech Stack
* **Language:** Go (Golang)
* **Database:** SQLite3
* **Infrastructure:** Systemd (Linux Service)
* **Integrations:** Open-Meteo API, OpenWeatherMap (Fallback), Obsidian (CSV Export)

### 🚀 Key Features
* **Environment-Driven Security:** All PII (Latitude, Longitude) and API keys are injected via `systemd` environment variables, keeping the source code "clean" and safe for public repositories.
* **Dual-Provider Failover:** Implements a primary fetch from Open-Meteo with an automated fallback to OpenWeatherMap to ensure data continuity.
* **Graceful Delta Logic:** A custom SQL query calculates the pressure change over a rolling 3-hour window, identifying rapid drops that may trigger migraines.
* **Automated Data Pipeline:** Every hour, the service triggers a localized `sqlite3` export to a CSV file within a synced Obsidian vault for immediate mobile visualization.

### 📂 Project Structure
```text
.
├── main.go            # Core service logic and API handling
├── .gitignore         # Prevents PII and binaries from being tracked
├── go.mod             # Go module dependencies
└── baro_guard.db      # Local SQLite storage (excluded from Git)
```

### ⚙️ Installation & Deployment
1. **Build:** `go build -o pressure-sentinel`
2. **Configure:** Add `Environment=` variables to the `/etc/systemd/system/pressure-sentinel.service` file.
3. **Deploy:** ```bash sudo systemctl daemon-reload sudo systemctl enable pressure-sentinel sudo systemctl start pressure-sentinel