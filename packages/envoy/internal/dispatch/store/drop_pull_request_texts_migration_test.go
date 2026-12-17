package store

import (
	"context"
	"slices"
	"testing"
)

// dropPullRequestTextsVersion drops pull_request_texts, which no release reads or writes, with the
// functions of its key trigger (20261130131127_attribution_reading) and the two row-security
// wrappers only its policies call.
const dropPullRequestTextsVersion = 20261217060357

// pullRequestTextsObjects is what dropPullRequestTextsVersion drops by name: the table, whose
// indexes, trigger, foreign key and policies go with it, and the five functions nothing else calls.
// lookup is the catalog function that resolves each name: to_regclass or to_regprocedure.
var pullRequestTextsObjects = []struct{ lookup, name string }{
	{"to_regclass", "public.pull_request_texts"},
	{"to_regprocedure", "public.pull_request_texts_keys()"},
	{"to_regprocedure", "public.attribution_reading()"},
	{"to_regprocedure", "public.attribution_keys(text,text,text,text,text[])"},
	{"to_regprocedure", "public.dispatch_rule_pull_request_texts(text,integer)"},
	{"to_regprocedure", "public.dispatch_limited_rule_pull_request_texts(text,integer)"},
}

// TestMigrationDropsThePullRequestTextsAndWhatOnlyTheyUsed runs the shipped files over a store at
// the version before the drop that holds a pull request's head row and its texts row: after the
// drop, schema public holds none of pullRequestTextsObjects, and the head row stays.
func TestMigrationDropsThePullRequestTextsAndWhatOnlyTheyUsed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, dropPullRequestTextsVersion-1)
	held := func() []string {
		t.Helper()
		var names []string
		for _, object := range pullRequestTextsObjects {
			query := `select to_regclass($1) is not null`
			if object.lookup == "to_regprocedure" {
				query = `select to_regprocedure($1) is not null`
			}
			var present bool
			if err := store.Pool.QueryRow(ctx, query, object.name).Scan(&present); err != nil {
				t.Fatalf("read %s(%q): %v", object.lookup, object.name, err)
			}
			if present {
				names = append(names, object.name)
			}
		}
		return names
	}

	// The negative control of the check below, inside this one run: every name resolves at the
	// schema the release before this one carried, so its absence after the migration is the
	// migration's doing and not a name that never resolved.
	var all []string
	for _, object := range pullRequestTextsObjects {
		all = append(all, object.name)
	}
	if before := held(); !slices.Equal(before, all) {
		t.Fatalf("at %d schema public holds %q of the objects %d drops, want every one of %q", dropPullRequestTextsVersion-1, before, dropPullRequestTextsVersion, all)
	}

	storeHeadAndTexts(t, store, 7)
	if err := store.migrate(ctx, migrationsThrough(t, dropPullRequestTextsVersion)); err != nil {
		t.Fatalf("migrate to %d: %v", dropPullRequestTextsVersion, err)
	}

	if after := held(); len(after) > 0 {
		t.Errorf("after %d schema public still holds %q, want none of them", dropPullRequestTextsVersion, after)
	}
	var heads int
	if err := store.Pool.QueryRow(ctx, `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 7`).Scan(&heads); err != nil {
		t.Fatalf("read the head row after %d: %v", dropPullRequestTextsVersion, err)
	}
	if heads != 1 {
		t.Errorf("after %d pull_request_heads holds %d rows of acme/widgets#7, want the 1 stored before the drop", dropPullRequestTextsVersion, heads)
	}
}
