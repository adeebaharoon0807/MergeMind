// Package repository is the only package that queries the database.
//
// Reads of tenant data take a Scope, so a query cannot be written without
// saying whose data it may see.
package repository

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

var (
	// ErrNotFound means the row does not exist or is outside the scope. The two
	// cases are deliberately indistinguishable.
	ErrNotFound = errors.New("not found")
	// ErrConflict means the row changed since it was read.
	ErrConflict = errors.New("conflicting update")
)

type Store struct {
	db *gorm.DB
}

func New(db *gorm.DB) *Store {
	return &Store{db: db}
}

// Transaction runs fn in one transaction. Changes and the tasks they cause
// must be written through the same transaction.
func (s *Store) Transaction(ctx context.Context, fn func(tx *Store) error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return fn(New(tx))
	})
}

// Scope limits a query to one tenant and, for users, to the repositories that
// user can access. The zero value matches nothing.
type Scope struct {
	installationID int64
	restricted     bool
	repositoryIDs  []int64
}

// InstallationScope covers a whole tenant. It is for system work such as
// webhook processing, never for user requests.
func InstallationScope(installationID int64) Scope {
	return Scope{installationID: installationID}
}

// RepositoryScope covers only the listed repositories of a tenant. An empty
// list matches nothing.
func RepositoryScope(installationID int64, repositoryIDs ...int64) Scope {
	return Scope{installationID: installationID, restricted: true, repositoryIDs: repositoryIDs}
}

// apply needs the repositories table to be part of the query.
func (sc Scope) apply(db *gorm.DB) *gorm.DB {
	db = db.Where("repositories.installation_id = ?", sc.installationID)
	if sc.restricted {
		if len(sc.repositoryIDs) == 0 {
			return db.Where("FALSE")
		}
		db = db.Where("repositories.id IN ?", sc.repositoryIDs)
	}

	return db
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}

	return err
}
