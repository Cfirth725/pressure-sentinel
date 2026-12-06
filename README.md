# 🛰️ Pressure Sentinel
A lightweight, containerized barometric telemetry and migraine-correlation microservice built in Go. `pressure-sentinel` polls atmospheric pressure and meteorological states at aligned 15-minute intervals, evaluates dual-window barometric deltas (`1h` and `3h`), and serves authenticated JSON telemetry over HTTP to home lab dashboards and downstream clients.

> **Architectural Evolution:** Originally built as a single-file Go daemon managed via `systemd` on a Raspberry Pi—using CGO SQLite and shelling out hourly `sqlite3` commands to export flat `.csv` files into a headless Obsidian vault—`pressure-sentinel` has since evolved into a self-contained, zero-CGO containerized microservice. By moving to a pure-Go SQLite WAL engine, aligned 15-minute sampling with 60-minute sliding weather aggregation, and an authenticated HTTP JSON API, it eliminates host-level shell dependencies and serves live telemetry directly over the network.

## ✨ Key Architectural Features
- **Aligned 15-Minute Meteorological Ingestion:** Synchronizes background collection ticks to clean clock boundaries (`:00`, `:15`, `:30`, `:45`) in your configured `TZ` to match Open-Meteo's high-resolution model refresh cadence without drift.
- **60-Minute Sliding Weather Window Aggregation:** Eliminates point-in-time precipitation data loss by inspecting Open-Meteo's trailing four `minutely_15` intervals alongside a SQLite severity-ranked sliding window (`Thunderstorm > Freezing Rain > Rain > Snow > Drizzle > Fog > Cloudy > Clear`).
- **Dual-Window Migraine Delta Engine:** Evaluates both **1-hour** (`±0.02 inHg` moderate, `±0.04 inHg` severe) and **3-hour rolling** (`±0.06 inHg` moderate, `±0.09 inHg` severe) pressure shifts to capture both rapid squall drops and gradual storm fronts.
- **Pure-Go SQLite Persistence (WAL Mode):** Backed by `modernc.org/sqlite` with zero CGO dependencies, single-writer pool serialization, and explicit `wal_checkpoint(TRUNCATE)` flushing on shutdown.
- **Security-First API Perimeter:** Enforces fail-fast boot validation on `API_KEY`, `PORT`, `TZ`, and coordinates, authenticating `/status` and `/history` via constant-time `X-API-Key` header comparison while keeping `/health` isolated for container liveness probes.
- **Graceful Provider Failover:** Uses Open-Meteo as the primary zero-key meteorological source with optional OpenWeatherMap failover when `OWM_KEY` is configured.
- **Structured DevOps Telemetry:** Emits scannable, token-prefixed logs (`[INIT]`, `[SECURE]`, `[IDLE]`, `[REALTIME]`, `[SERVER]`, `[OK]`, `[ERROR]`, `[SHUTDOWN]`) for clean container observability.

## 🛠️ Project File Layout
```text
├── cmd/
│   └── main.go                  # Entry point, --healthcheck probe, fail-fast init, & 15m aligned worker
├── internal/
│   ├── collector/
│   │   └── collector.go         # Open-Meteo client, optional OWM fallback, & WMO severity ranker
│   ├── config/
│   │   └── config.go            # Environment ingestion & strict coordinate/TZ/API key validation
│   ├── db/
│   │   ├── db.go                # Defensive DAO layer, WAL pragmas, & 1h/3h delta math
│   │   └── schema.sql           # Embedded DDL for pressure_data telemetry table
│   └── server/
│       └── server.go            # HTTP mux, X-API-Key middleware, /status, /history, & /health
├── .dockerignore                # Shields local SQLite databases and .env secrets from build layers
├── .env.example                 # Sanitized environment configuration template
├── .gitignore                   # Prevents secrets, local databases, and binaries from being tracked
├── docker-compose.yml           # Production Compose manifest with persistent volume & healthcheck
├── Dockerfile                   # Multi-stage static Go 1.27 build on Alpine Linux (non-root user)
└── go.mod
````

## 🧠 Pain Level Definitions (Functional Scale)
_To ensure data consistency even during "foggy brain" moments:_

|**Level**|**Name**|**Functional Definition**|
|---|---|---|
|**1**|**Background**|Pressure/Discomfort is present but does not interfere with tasks. "I feel it, but I'm fine."|
|**2**|**Distraction**|Requires effort to focus. Might need to slow down. "I'm working, but I'm annoyed/foggy."|
|**3**|**Critical**|Major functional impairment. Need to stop complex work (coding/managing). "I need to lie down soon."|
|**4**|**Emergency**|Total shutdown. Light/Sound sensitivity. "I am in bed, no screens, immediate recovery mode."|

## 🔌 HTTP API Contract
All endpoints except `/health` require `X-API-Key: <API_KEY>` (or `Authorization: Bearer <API_KEY>`).

|**Method**|**Endpoint**|**Auth**|**Description**|
|---|---|---|---|
|`GET`|`/health`|Public|Lightweight container liveness probe (`{"status":"ok"}`).|
|`GET`|`/status`|`X-API-Key`|Latest `hPa`/`inHg`, `1h` & `3h` deltas, migraine risk level, and 60m worst-case weather.|
|`GET`|`/history?limit=96`|`X-API-Key`|Returns the most recent barometric observations (default `96` rows = 24 hours).|

### Example `GET /status` Response
```JSON
{
  "current_hpa": 1010.5,
  "current_inhg": 29.84,
  "delta_1h": -0.042,
  "delta_3h": -0.075,
  "warning_level": "severe",
  "warning_label": "Rapidly Dropping",
  "weather_code": 61,
  "weather_desc": "Rain",
  "provider": "Open-Meteo",
  "reading_timestamp": "2026-12-06T15:15:00-05:00"
}
```

## 🚀 Deployment

1. **Configure Environment:**
    ```bash
    cp .env.example .env
    # Populate PORT, TZ, API_KEY, LATITUDE, and LONGITUDE inside .env
    ```
    
2. **Build & Start Container:**
    ```bash
    docker compose up -d --build
    ```
    
3. **Verify Telemetry:**
    ```bash
    curl -H "X-API-Key: <your_api_key>" http://localhost:<PORT>/status
    ```

## 🗺️ Engineering Roadmap

### Phase 1: Containerized Core & Sliding-Window Telemetry (Current)
- [x] Migrate off host-level `systemd` & CSV shell exports into a self-contained container runtime.
- [x] Implement fail-fast `.env` validation (`PORT`, `TZ`, `API_KEY`, coordinates) with optional `OWM_KEY` failover.
- [x] Replace CGO SQLite with pure-Go `modernc.org/sqlite` in WAL mode with clean shutdown checkpoints.
- [x] Fix point-in-time weather loss via 15-minute aligned polling + 60-minute sliding WMO severity aggregation.
- [x] Expose `X-API-Key`-protected `GET /status` and `GET /history` endpoints for downstream dashboards.

### Phase 2: Symptom State Machine & Remote Logging (`POST /log`)
- [ ] Add the `symptoms` table (`id`, `timestamp`, `pain_level` 0–4, `meds_taken`, `notes`) and `POST /log` endpoint.
- [ ] Implement event-driven state persistence (`getActivePainLevel`) so logged pain levels carry forward automatically across barometric samples until a new transition is recorded.
- [ ] Add an away-from-home input bridge (chat bot command or mobile shortcut webhook) so flare-ups can be logged over cellular data without requiring local network access.

### Phase 3: Network Hardening & Statistical Trigger Correlation
- [ ] Tighten internal network access controls and remove unnecessary host-level port exposure.
- [ ] Build correlation queries and endpoints analyzing average `1h` and `3h` $\Delta P$ and WMO weather transitions preceding Level 3/4 episodes.
