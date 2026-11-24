package config

import (
    "fmt"
    "os"
    "strconv"
)

type Config struct {
    AppEnv string
    APIPort int

    DBHost     string
    DBPort     int
    DBUser     string
    DBPassword string
    DBName     string
    DBSSLMode  string
}

func Load() (*Config, error) {
    apiPort, err := getEnvInt("API_PORT", 8080)
    if err != nil {
        return nil, err
    }

    dbPort, err := getEnvInt("DB_PORT", 5432)
    if err != nil {
        return nil, err
    }

    cfg := &Config{
        AppEnv:     getEnv("APP_ENV", "development"),
        APIPort:    apiPort,
        DBHost:     getEnv("DB_HOST", "localhost"),
        DBPort:     dbPort,
        DBUser:     getEnv("DB_USER", ""),
        DBPassword: getEnv("DB_PASSWORD", ""),
        DBName:     getEnv("DB_NAME", ""),
        DBSSLMode:  getEnv("DB_SSLMODE", "disable"),
    }

    if cfg.DBUser == "" || cfg.DBName == "" {
        return nil, fmt.Errorf("DB_USER and DB_NAME are required")
    }

    return cfg, nil
}

func getEnv(key, fallback string) string {
    value := os.Getenv(key)

    if value == "" {
        return fallback
    }

    return value
}

func getEnvInt(key string, fallback int) (int, error) {
    value := os.Getenv(key)

    if value == "" {
        return fallback, nil
    }

    parsed, err := strconv.Atoi(value)
    if err != nil {
        return 0, fmt.Errorf("invalid integer value for %s: %w", key, err)
    }

    return parsed, nil
}