package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
)

// The reads of the reference graph rest on it (packages/envoy/ARCHITECTURE.md): a block's address
// names one document's block, since no two documents hold one address.
func TestNoTwoDocumentsHoldOneAddress(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the documents' owners: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `alter table artifacts drop constraint artifacts_ref_key_key cascade`); err != nil {
		t.Fatalf("drop the constraint for the control: %v", err)
	}
	for _, owner := range []struct{ name, columns, values string }{
		{"an issue", `issue_key, project_key`, `'CORE-1', 'CORE'`},
		{"a project", `project_key`, `'CORE'`},
		{"an agent's conversation", `session_id`, `'01a1058e-f14f'`},
	} {
		insert := `insert into artifacts (` + owner.columns + `, slug, name, kind, created_by)
			values (` + owner.values + `, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')`
		if _, err := store.Pool.Exec(ctx, insert); err != nil {
			t.Fatalf("store a document of %s: %v", owner.name, err)
		}
		_, err := store.Pool.Exec(ctx, insert)
		if state := ReadSQLState(err); !state.Is(pgerrcode.UniqueViolation) {
			t.Errorf("a second document of %s at the same address: %v, want a unique violation", owner.name, err)
		}
	}
}
