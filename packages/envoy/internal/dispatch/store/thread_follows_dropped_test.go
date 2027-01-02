//go:build testhooks

package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const threadFollowsDroppedVersion = 20270102035500

func TestNothingOfTheDatabaseNamesTheTableOfThreadFollows(t *testing.T) {
	t.Parallel()
	before := openMigratedTestStore(t, migrationBefore(t, threadFollowsDroppedVersion))
	for name, want := range map[string]struct {
		store *Store
		named bool
	}{"before the migration": {before, true}, "now": {openTestStore(t), false}} {
		named := readText(t, want.store, `select coalesce(string_agg(found.name, ', ' order by found.name), '') from (
			select 'relation ' || c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
			 where n.nspname = 'public' and c.relname like '%comment\_thread\_follow%'
			union all
			select 'function ' || p.proname from pg_proc p join pg_namespace n on n.oid = p.pronamespace
			 where n.nspname = 'public' and position('comment_thread_follow' in p.proname || p.prosrc || pg_get_function_arguments(p.oid)) <> 0
		) found (name)`)
		if (named != "") != want.named {
			t.Errorf("%s the database names the table in %q, want such a name: %t", name, named, want.named)
		}
	}
}

func TestTheTableOfThreadFollowsGoesWhileTheKeyFillRuns(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	before := migrationBefore(t, threadFollowsDroppedVersion)
	db := openMigratedTestStore(t, before)
	seedContentProjects(t, db)
	fill := holdKeyFillOf(t, db, RowSecurityClasses, rowSecurityKeyFills())
	migrateAbove(t, db, before, threadFollowsDroppedVersion)
	fill.release()
	if err := testwait.Receive(t, "the key fill", fill.ended); err != nil {
		t.Errorf("the key fill beside the drop ends with %v", err)
	}
	for _, when := range []struct{ name, statement string }{
		{"beside the drop", ""},
		{"behind a restore", `update key_fills set next_block = 0, stale = 0, done_at = null`},
	} {
		if when.statement != "" {
			changeRow(t, db, when.statement)
			fillRowSecurityKeys(t, db)
		}
		if left, err := keyFillsLeft(ctx, db.Pool); err != nil || len(left) != 0 {
			t.Errorf("%s the key fill leaves %q (%v), want nothing", when.name, left, err)
		}
	}
}
