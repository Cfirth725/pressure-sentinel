-- ====================================================================
-- -- BAROMETRIC & WEATHER TELEMETRY TABLE --
-- ====================================================================

CREATE TABLE IF NOT EXISTS pressure_data (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    timestamp TEXT NOT NULL,              -- Stored strictly in UTC (YYYY-MM-DD HH:MM:SS)
    hpa REAL NOT NULL,                    -- Surface atmospheric pressure in hectopascals
    inhg REAL NOT NULL,                   -- Surface atmospheric pressure in inches of mercury
    weather_code INTEGER NOT NULL,        -- Highest-severity WMO weather code observed in window
    weather_desc TEXT NOT NULL,           -- Mapped human-readable weather description
    provider TEXT NOT NULL                -- Ingestion source ("Open-Meteo" or "OpenWeatherMap")
);

CREATE INDEX IF NOT EXISTS idx_pressure_data_timestamp ON pressure_data(timestamp DESC);
