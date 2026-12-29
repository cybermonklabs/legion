package codegraphsched

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestSourceRevisionAndListJobRollbackTogether(t *testing.T) {
	f := setup(t)
	tx, err := f.db.BeginTx(f.ctx, pgx.TxOptions{})
	requireOK(t, err)
	defer tx.Rollback(f.ctx)
	admin := NewAdminTx(tx, f.clock)
	if err := admin.AddSource(f.ctx, Source{Repo: testRepo, DefaultBranch: "main~1", Test: true}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("revision syntax accepted as a literal branch: %v", err)
	}
	requireOK(t, admin.AddSource(f.ctx, Source{Repo: testRepo, DefaultBranch: "main", Test: true}))
	inside, err := admin.ListSources(f.ctx, true)
	requireOK(t, err)
	if inside.Revision != 1 || len(inside.Sources) != 1 {
		t.Fatalf("transaction did not see its source and revision: %+v", inside)
	}
	outside, err := f.admin.ListSources(f.ctx, true)
	requireOK(t, err)
	if outside.Revision != 0 || len(outside.Sources) != 0 {
		t.Fatalf("source or revision visible before commit: %+v", outside)
	}
	requireOK(t, tx.Rollback(f.ctx))
	f.tick()
	if len(f.ports.created) != 0 {
		t.Fatalf("rolled-back list job reached the manager: %+v", f.ports.created)
	}
}
