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

// storedRowCopies lends copies of the seeded database. Each part takes one and leaves it as it was, so that the parts run
// beside each other although a change holds locks on what the others read.
type storedRowCopies struct {
	// t is the test that the copies end with, since a part that makes one gives it to the next.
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

// run is a part of t that runs beside the others.
func (c *storedRowCopies) run(t *testing.T, name string, part func(t *testing.T, database *Store)) {
	t.Run(name, func(t *testing.T) {
		t.Parallel()
		database := c.take()
		defer func() { c.free <- database }()
		part(t, database)
	})
}
