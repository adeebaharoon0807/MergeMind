package database

import (
    "fmt"
    "time"

    "github.com/adeebaharoon0807/MergeMind/internal/config"

    "gorm.io/driver/postgres"
    "gorm.io/gorm"
)

func NewPostgres(cfg *config.Config) (*gorm.DB, error) {
    dsn := fmt.Sprintf(
        "host=%s port=%d user=%s password=%s dbname=%s sslmode=%s",
        cfg.DBHost,
        cfg.DBPort,
        cfg.DBUser,
        cfg.DBPassword,
        cfg.DBName,
        cfg.DBSSLMode,
    )

    db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
    if err != nil {
        return nil, fmt.Errorf("failed to connect to PostgreSQL: %w", err)
    }

    sqlDB, err := db.DB()
    if err != nil {
        return nil, fmt.Errorf("failed to get underlying SQL connection: %w", err)
    }

    // Connection pool configuration.
    sqlDB.SetMaxOpenConns(25)
    sqlDB.SetMaxIdleConns(10)
    sqlDB.SetConnMaxLifetime(time.Hour)

    // Verify the database is reachable.
    if err := sqlDB.Ping(); err != nil {
        return nil, fmt.Errorf("PostgreSQL ping failed: %w", err)
    }

    return db, nil
}