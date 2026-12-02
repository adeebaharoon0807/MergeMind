// Command migrate applies the embedded database migrations.
package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/adeebaharoon0807/MergeMind/internal/config"
	"github.com/adeebaharoon0807/MergeMind/internal/platform/database"
	"github.com/golang-migrate/migrate/v4"
)

const usage = `usage: migrate <command>

  up            apply all pending migrations
  down [N]      roll back N migrations (default 1)
  version       print the current version
  force VERSION set the version after repairing a failed migration`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

func run(args []string) (err error) {
	if len(args) == 0 {
		return errors.New(usage)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	m, err := database.NewMigrator(cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() {
		sourceErr, dbErr := m.Close()
		err = errors.Join(err, sourceErr, dbErr)
	}()

	switch args[0] {
	case "up":
		err = m.Up()
	case "down":
		steps := 1
		if len(args) > 1 {
			if steps, err = strconv.Atoi(args[1]); err != nil || steps < 1 {
				return errors.New("down needs a positive number")
			}
		}
		err = m.Steps(-steps)
	case "force":
		if len(args) < 2 {
			return errors.New(usage)
		}
		version, convErr := strconv.Atoi(args[1])
		if convErr != nil {
			return errors.New("force needs a version number")
		}
		err = m.Force(version)
	case "version":
	default:
		return errors.New(usage)
	}
	if err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return err
	}

	version, dirty, err := m.Version()
	if errors.Is(err, migrate.ErrNilVersion) {
		fmt.Println("no migrations applied")
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Printf("version %d, dirty %t\n", version, dirty)

	return nil
}
