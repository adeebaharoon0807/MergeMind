//go:build integration

// Package testutil starts disposable Postgres and Redis containers for tests.
package testutil

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/platform/database"
	goredis "github.com/redis/go-redis/v9"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"
	"gorm.io/gorm"
)

var (
	counter atomic.Int64

	// One container per test package; the testcontainers reaper removes it.
	postgresURL = sync.OnceValues(func() (string, error) {
		ctx := context.Background()
		c, err := tcpostgres.Run(ctx, "postgres:17", tcpostgres.BasicWaitStrategies())
		if err != nil {
			return "", err
		}
		return c.ConnectionString(ctx, "sslmode=disable")
	})

	redisURL = sync.OnceValues(func() (string, error) {
		ctx := context.Background()
		c, err := tcredis.Run(ctx, "redis:7", testcontainers.WithCmd("redis-server", "--databases", "100"))
		if err != nil {
			return "", err
		}
		return c.ConnectionString(ctx)
	})
)

// Logger discards output.
func Logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// DatabaseURL creates an empty, migrated database for one test.
func DatabaseURL(t *testing.T) string {
	t.Helper()

	base, err := postgresURL()
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}

	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()

	name := fmt.Sprintf("test_%d", counter.Add(1))
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}

	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name

	m, err := database.NewMigrator(u.String())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Up(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if sourceErr, dbErr := m.Close(); sourceErr != nil || dbErr != nil {
		t.Fatal(sourceErr, dbErr)
	}

	return u.String()
}

// OpenDB connects to a database and closes the pool when the test ends.
func OpenDB(t *testing.T, databaseURL string) *gorm.DB {
	t.Helper()

	db, err := database.NewPostgres(t.Context(), databaseURL, Logger())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	return db
}

// RedisOptions returns an unused Redis database for one test.
func RedisOptions(t *testing.T) *goredis.Options {
	t.Helper()

	raw, err := redisURL()
	if err != nil {
		t.Fatalf("start redis: %v", err)
	}
	opts, err := goredis.ParseURL(raw)
	if err != nil {
		t.Fatal(err)
	}
	opts.DB = int(counter.Add(1))

	return opts
}

// OpenRedis connects to Redis and closes the client when the test ends.
func OpenRedis(t *testing.T, opts *goredis.Options) *goredis.Client {
	t.Helper()

	client := goredis.NewClient(opts)
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Ping(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}

	return client
}
