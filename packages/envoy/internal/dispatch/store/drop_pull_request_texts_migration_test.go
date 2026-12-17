package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// dropPullRequestTextsVersion drops pull_request_texts, which no release reads or writes, with the
// functions of its key trigger (20261130131127_attribution_reading), the two row-security wrappers
// only its policies call, and the database guard 20261130131125 ran once.
const dropPullRequestTextsVersion = 20261217060357

// pullRequestTextsObjects is what dropPullRequestTextsVersion drops by name: the table, whose
// indexes, trigger, foreign key and policies go with it, and the six functions nothing else calls.
// lookup is the catalog function that resolves each name: to_regclass or to_regprocedure.
var pullRequestTextsObjects = []struct{ lookup, name string }{
	{"to_regclass", "public.pull_request_texts"},
	{"to_regprocedure", "public.pull_request_texts_keys()"},
	{"to_regprocedure", "public.attribution_reading()"},
	{"to_regprocedure", "public.attribution_keys(text,text,text,text,text[])"},
	{"to_regprocedure", "public.dispatch_rule_pull_request_texts(text,integer)"},
	{"to_regprocedure", "public.dispatch_limited_rule_pull_request_texts(text,integer)"},
	{"to_regprocedure", "public.attribution_database_refusal()"},
}

// pullRequestTextsReferrersQuery lists, for the function $1 named $2, every object of schema public
// that refers to it: anything pg_depend records as depending on it (a policy, a default, a view, a
// trigger, an SQL-standard body), a trigger that runs it or names it, a policy expression or a
// column default that calls it, and a function whose source text names it, which pg_depend does not
// record for a body kept as a string. Each line is the referrer as pg_describe_object prints it.
const pullRequestTextsReferrersQuery = `
	with f as (select $1::text::regprocedure::oid as oid, '\m' || $2::text || '\M' as word)
	select pg_catalog.pg_describe_object(d.classid, d.objid, d.objsubid)
	from pg_catalog.pg_depend d, f
	where d.refclassid = 'pg_catalog.pg_proc'::regclass and d.refobjid = f.oid
	union
	select pg_catalog.pg_describe_object('pg_catalog.pg_trigger'::regclass, t.oid, 0)
	from pg_catalog.pg_trigger t join pg_catalog.pg_class c on c.oid = t.tgrelid, f
	where c.relnamespace = 'public'::regnamespace and not t.tgisinternal
		and (t.tgfoid = f.oid or pg_catalog.pg_get_triggerdef(t.oid) ~ f.word)
	union
	select pg_catalog.pg_describe_object('pg_catalog.pg_policy'::regclass, p.oid, 0)
	from pg_catalog.pg_policy p join pg_catalog.pg_class c on c.oid = p.polrelid, f
	where c.relnamespace = 'public'::regnamespace
		and (coalesce(pg_catalog.pg_get_expr(p.polqual, p.polrelid), '') || ' ' ||
			coalesce(pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid), '')) ~ f.word
	union
	select pg_catalog.pg_describe_object('pg_catalog.pg_attrdef'::regclass, a.oid, 0)
	from pg_catalog.pg_attrdef a join pg_catalog.pg_class c on c.oid = a.adrelid, f
	where c.relnamespace = 'public'::regnamespace and pg_catalog.pg_get_expr(a.adbin, a.adrelid) ~ f.word
	union
	select pg_catalog.pg_describe_object('pg_catalog.pg_proc'::regclass, p.oid, 0)
	from pg_catalog.pg_proc p, f
	where p.pronamespace = 'public'::regnamespace and p.oid <> f.oid and p.prosrc ~ f.word
	order by 1`

// pullRequestTextsOwnReferrers is every referrer pullRequestTextsReferrersQuery may find at the
// version before the drop, since the drop removes it too: the table's trigger and three policies,
// and the dropped functions that name each other.
var pullRequestTextsOwnReferrers = []string{
	"trigger pull_request_texts_keys on table pull_request_texts",
	"policy viewer on table pull_request_texts",
	"policy limited_reader on table pull_request_texts",
	"policy other_roles on table pull_request_texts",
	"function pull_request_texts_keys()",
	"function attribution_reading()",
}

// TestMigrationDropsThePullRequestTextsAndWhatOnlyTheyUsed runs the shipped files over a store at
// the version before the drop that holds a pull request's head row and its texts row. Before the
// drop, every name of pullRequestTextsObjects resolves, and nothing of schema public refers to a
// dropped function but the dropped objects themselves (pullRequestTextsOwnReferrers), so the
// release before this one loses nothing it calls. After the drop, schema public holds none of
// pullRequestTextsObjects, and the head row stays.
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

	for _, object := range pullRequestTextsObjects[1:] {
		name, _, _ := strings.Cut(strings.TrimPrefix(object.name, "public."), "(")
		rows, err := store.Pool.Query(ctx, pullRequestTextsReferrersQuery, object.name, name)
		if err != nil {
			t.Fatalf("read what refers to %s at %d: %v", object.name, dropPullRequestTextsVersion-1, err)
		}
		referrers, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read what refers to %s at %d: %v", object.name, dropPullRequestTextsVersion-1, err)
		}
		for _, referrer := range referrers {
			if !slices.Contains(pullRequestTextsOwnReferrers, referrer) {
				t.Errorf("at %d %s refers to %s, which %d drops; it is no object the drop removes, so the release before this one would lose what it calls", dropPullRequestTextsVersion-1, referrer, object.name, dropPullRequestTextsVersion)
			}
		}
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
