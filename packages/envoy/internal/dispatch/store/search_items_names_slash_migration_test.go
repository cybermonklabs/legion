package store

import (
	"context"
	"testing"
)

const searchItemsNamesSplitAtSlashVersion = 20261228214409

// A name the release before wrote with a '/' kept reads after the migration as this build writes
// it (SearchNameOfIssue, SearchNameOfDocument), and a row whose name holds no '/' is not written.
func TestTheSlashMigrationWritesStoredNamesAsThisBuildDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, searchItemsNamesSplitAtSlashVersion-1)
	const plans, notes = "8e0f6f52-5d3c-4b47-9a8e-9c1d4b2a7f01", "8e0f6f52-5d3c-4b47-9a8e-9c1d4b2a7f02"
	rows := []struct {
		kind, id, stored, want string
	}{
		{"issue", "INFRA-3577", `infra 3577 write "the spec" for dispatch/legion/envoy`,
			SearchNameOfIssue("INFRA-3577", `Write "The Spec" for Dispatch/Legion/Envoy`)},
		{"issue", "ACME-2", "acme 2 cmd/dispatch / main go //", SearchNameOfIssue("ACME-2", "cmd/dispatch / main.go //")},
		{"document", plans, "plans/rollout plans rollout", SearchNameOfDocument("plans/rollout.md", "plans-rollout-md")},
		{"document", notes, "notes/today plan", SearchNameOfDocument("notes/today.md", "plan")},
		{"issue", "ACME-3", "acme 3 no slash here", "acme 3 no slash here"},
		{"comment", "8e0f6f52-5d3c-4b47-9a8e-9c1d4b2a7f03", "", ""},
	}
	for _, row := range rows {
		execFixture(t, ctx, database, "write the "+row.kind+" "+row.id+" as the release before did", `
			insert into search_items (kind, id, written_at, node_kind, node_id, name, text, search)
			values ($1, $2, now(), $1, $2, $3, 'cmd/dispatch text', to_tsvector('english', 'cmd/dispatch text'))`,
			row.kind, row.id, row.stored)
	}
	untouched := func() string {
		var version string
		if err := database.Pool.QueryRow(ctx, `select xmin::text from search_items where kind = 'issue' and id = 'ACME-3'`).Scan(&version); err != nil {
			t.Fatalf("read the row version of ACME-3: %v", err)
		}
		return version
	}
	before := untouched()
	if err := database.migrate(ctx, migrationsThrough(t, searchItemsNamesSplitAtSlashVersion)); err != nil {
		t.Fatalf("apply the migration: %v", err)
	}
	for _, row := range rows {
		var name string
		if err := database.Pool.QueryRow(ctx, `select name from search_items where kind = $1 and id = $2`, row.kind, row.id).Scan(&name); err != nil {
			t.Fatalf("read the name of %s %s: %v", row.kind, row.id, err)
		}
		if name != row.want {
			t.Errorf("%s %s stored %q is named %q after the migration, want %q", row.kind, row.id, row.stored, name, row.want)
		}
	}
	if after := untouched(); after != before {
		t.Errorf("ACME-3, whose name holds no '/', was written again (xmin %s, then %s); want it left alone", before, after)
	}
}
