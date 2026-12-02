package database

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/adeebaharoon0807/MergeMind/migrations"
	"github.com/golang-migrate/migrate/v4"
	migratepgx "github.com/golang-migrate/migrate/v4/database/pgx/v5"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver
)

// NewMigrator prepares the embedded migrations. The caller must close it.
func NewMigrator(databaseURL string) (*migrate.Migrate, error) {
	db, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	driver, err := migratepgx.WithInstance(db, &migratepgx.Config{})
	if err != nil {
		return nil, errors.Join(fmt.Errorf("connect to database: %w", err), db.Close())
	}

	source, err := iofs.New(migrations.FS, ".")
	if err != nil {
		return nil, errors.Join(fmt.Errorf("read migrations: %w", err), driver.Close())
	}

	m, err := migrate.NewWithInstance("iofs", source, "pgx5", driver)
	if err != nil {
		return nil, errors.Join(err, source.Close(), driver.Close())
	}

	return m, nil
}
