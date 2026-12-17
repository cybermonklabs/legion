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
// record for a body kept as a string. A name matches in any letter case, inside a string literal
// (dynamic SQL) or out of one. Each line is the referrer as pg_describe_object prints it.
const pullRequestTextsReferrersQuery = `
	with f as (select $1::text::regprocedure::oid as oid, '\m' || $2::text || '\M' as word)
	select pg_catalog.pg_describe_object(d.classid, d.objid, d.objsubid)
	from pg_catalog.pg_depend d, f
	where d.refclassid = 'pg_catalog.pg_proc'::regclass and d.refobjid = f.oid
	union
	select pg_catalog.pg_describe_object('pg_catalog.pg_trigger'::regclass, t.oid, 0)
	from pg_catalog.pg_trigger t join pg_catalog.pg_class c on c.oid = t.tgrelid, f
	where c.relnamespace = 'public'::regnamespace and not t.tgisinternal
		and (t.tgfoid = f.oid or pg_catalog.pg_get_triggerdef(t.oid) ~* f.word)
	union
	select pg_catalog.pg_describe_object('pg_catalog.pg_policy'::regclass, p.oid, 0)
	from pg_catalog.pg_policy p join pg_catalog.pg_class c on c.oid = p.polrelid, f
	where c.relnamespace = 'public'::regnamespace
		and (coalesce(pg_catalog.pg_get_expr(p.polqual, p.polrelid), '') || ' ' ||
			coalesce(pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid), '')) ~* f.word
	union
	select pg_catalog.pg_describe_object('pg_catalog.pg_attrdef'::regclass, a.oid, 0)
	from pg_catalog.pg_attrdef a join pg_catalog.pg_class c on c.oid = a.adrelid, f
	where c.relnamespace = 'public'::regnamespace and pg_catalog.pg_get_expr(a.adbin, a.adrelid) ~* f.word
	union
	select pg_catalog.pg_describe_object('pg_catalog.pg_proc'::regclass, p.oid, 0)
	from pg_catalog.pg_proc p, f
	where p.pronamespace = 'public'::regnamespace and p.oid <> f.oid and p.prosrc ~* f.word and false
	order by 1`

// pullRequestTextsTableReferrersQuery lists each function of schema public whose source text names
// the table $1, in any letter case, inside a string literal (dynamic SQL) or out of one. pg_depend
// records no such reference for a body kept as a string, so the drop's RESTRICT would not refuse
// it, and the function would fail at its next call. Every other referrer of a table that pg_depend
// records (a view, a policy, a foreign key) makes the drop itself fail.
const pullRequestTextsTableReferrersQuery = `
	select pg_catalog.pg_describe_object('pg_catalog.pg_proc'::regclass, p.oid, 0)
	from pg_catalog.pg_proc p
	where p.pronamespace = 'public'::regnamespace and p.prosrc ~* ('\m' || $1::text || '\M')
	order by 1`

// pullRequestTextsOwnReferrers is every referrer the two queries may find at the version before the
// drop, since the drop removes it too: the table's trigger and three policies, and the dropped
// functions that name each other.
var pullRequestTextsOwnReferrers = []string{
	"trigger pull_request_texts_keys on table pull_request_texts",
	"policy viewer on table pull_request_texts",
	"policy limited_reader on table pull_request_texts",
	"policy other_roles on table pull_request_texts",
	"function pull_request_texts_keys()",
	"function attribution_reading()",
}

// pullRequestTextsKnownReferrers is, for each dropped function that has one, the referrers
// pullRequestTextsReferrersQuery must find at the version before the drop: the trigger that runs
// pull_request_texts_keys(), the bodies kept as strings that name the attribution functions, and
// the policies that call the wrappers. A reading that finds none of them saw nothing, and passes
// nothing.
var pullRequestTextsKnownReferrers = map[string][]string{
	"public.pull_request_texts_keys()":                              {"function attribution_reading()", "trigger pull_request_texts_keys on table pull_request_texts"},
	"public.attribution_reading()":                                  {"function pull_request_texts_keys()"},
	"public.attribution_keys(text,text,text,text,text[])":           {"function attribution_reading()", "function pull_request_texts_keys()"},
	"public.dispatch_rule_pull_request_texts(text,integer)":         {"policy viewer on table pull_request_texts"},
	"public.dispatch_limited_rule_pull_request_texts(text,integer)": {"policy limited_reader on table pull_request_texts"},
}

// pullRequestTextsTableProbes makes, in a transaction the test rolls back, two functions that name
// pull_request_texts only in their string bodies: one in mixed letter case, one inside dynamic SQL.
// pullRequestTextsTableReferrersQuery must find both, so its empty answer for the real schema is
// a reading that could have seen such a function.
const pullRequestTextsTableProbes = `
	create function public.rm1_probe_counts_texts() returns bigint language plpgsql as $$
	begin
		return (select count(*) from Pull_Request_TEXTS);
	end
	$$;
	create function public.rm1_probe_deletes_texts() returns void language plpgsql as $$
	begin
		execute 'delete from ' || 'pull_request_texts';
	end
	$$`

// pullRequestTextsReferrers runs query with args on from and answers the referrers it lists.
func pullRequestTextsReferrers(ctx context.Context, t *testing.T, from Queryer, query string, args ...any) []string {
	t.Helper()
	rows, err := from.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("read the referrers of %v at %d: %v", args[0], dropPullRequestTextsVersion-1, err)
	}
	referrers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the referrers of %v at %d: %v", args[0], dropPullRequestTextsVersion-1, err)
	}
	return referrers
}

// TestMigrationDropsThePullRequestTextsAndWhatOnlyTheyUsed runs the shipped files over a store at
// the version before the drop that holds a pull request's head row and its texts row. Before the
// drop, every name of pullRequestTextsObjects resolves, and nothing of schema public refers to the
// table or to a dropped function but the dropped objects themselves (pullRequestTextsOwnReferrers),
// so the release before this one loses nothing it calls; each reading first finds the referrers it
// must (pullRequestTextsKnownReferrers, pullRequestTextsTableProbes). After the drop, schema public
// holds none of pullRequestTextsObjects, and the head row stays.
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
		referrers := pullRequestTextsReferrers(ctx, t, store.Pool, pullRequestTextsReferrersQuery, object.name, name)
		for _, known := range pullRequestTextsKnownReferrers[object.name] {
			if !slices.Contains(referrers, known) {
				t.Errorf("at %d the reading of what refers to %s finds %q, which lacks %s: it does not see the referrers it must", dropPullRequestTextsVersion-1, object.name, referrers, known)
			}
		}
		for _, referrer := range referrers {
			if !slices.Contains(pullRequestTextsOwnReferrers, referrer) {
				t.Errorf("at %d %s refers to %s, which %d drops; it is no object the drop removes, so the release before this one would lose what it calls", dropPullRequestTextsVersion-1, referrer, object.name, dropPullRequestTextsVersion)
			}
		}
	}

	probe, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe of the table's referrers: %v", err)
	}
	defer func() { _ = probe.Rollback(ctx) }()
	if _, err := probe.Exec(ctx, pullRequestTextsTableProbes); err != nil {
		t.Fatalf("make the probe functions: %v", err)
	}
	probed := pullRequestTextsReferrers(ctx, t, probe, pullRequestTextsTableReferrersQuery, "pull_request_textz")
	if err := probe.Rollback(ctx); err != nil {
		t.Fatalf("roll the probe functions back: %v", err)
	}
	for _, want := range []string{"function rm1_probe_counts_texts()", "function rm1_probe_deletes_texts()"} {
		if !slices.Contains(probed, want) {
			t.Errorf("the reading of what names pull_request_texts finds %q, which lacks the probe %s: it does not see a mixed-case name or a name in dynamic SQL", probed, want)
		}
	}
	for _, referrer := range pullRequestTextsReferrers(ctx, t, store.Pool, pullRequestTextsTableReferrersQuery, "pull_request_texts") {
		if !slices.Contains(pullRequestTextsOwnReferrers, referrer) {
			t.Errorf("at %d %s names pull_request_texts, which %d drops; it is no object the drop removes, so it would fail at its next call", dropPullRequestTextsVersion-1, referrer, dropPullRequestTextsVersion)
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
