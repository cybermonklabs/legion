package store

import (
	"net/url"
	"testing"

	"github.com/jackc/pgx/v5"
)

func inRolledBack(t *testing.T, database *Store, do func(tx pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	do(tx)
}

func ownerExec(t *testing.T, tx pgx.Tx, statement string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

type storedRowCopies struct {
	t      *testing.T
	admin  url.URL
	seeded string
	free   chan *Store
	unmade chan struct{}
}

func (c *storedRowCopies) take() *Store {
	select {
	case database := <-c.free:
		return database
	default:
	}
	select {
	case database := <-c.free:
		return database
	case <-c.unmade:
		return openTemplateCopy(c.t, c.admin, c.seeded)
	}
}

func (c *storedRowCopies) run(t *testing.T, name string, part func(t *testing.T, database *Store)) {
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		database := c.take()
		defer func() { c.free <- database }()
		part(t, database)
	})
}
