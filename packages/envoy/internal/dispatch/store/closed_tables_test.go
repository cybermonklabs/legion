//go:build testhooks

package store

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func namesIn(sentences []string, names ...string) (held []string) {
	for _, name := range names {
		if slices.ContainsFunc(sentences, func(sentence string) bool {
			return slices.Contains(strings.FieldsFunc(sentence, func(r rune) bool { return r == ' ' || r == ',' }), name)
		}) {
			held = append(held, name)
		}
	}
	return held
}

// closeTheLaterTables gives each table that ClosedLater keeps open, or only those named, the policy and the rights that its
// class has in the end, and both roles of a request the same rights, as the runner does after each file that changes one.
func closeTheLaterTables(t *testing.T, database *Store, only ...string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		if RowSecurityClasses[name].ClosedLater == "" || len(only) != 0 && !slices.Contains(only, name) {
			continue
		}
		policy, err := rowSecurityPolicySQL(RowSecurityClasses, name)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, `drop policy if exists `+everyRowPolicy+` on public.`+pgx.Identifier{name}.Sanitize())
		changeRow(t, database, policy)
	}
	changeRow(t, database, `select public.dispatch_equal_request_roles()`)
}

// TestTheSwitchRefusesWhileNoPolicyJudgesATableThatRequestsReach closes the tables one after the other. Row security goes
// on once the last is closed, whether or not its entry still says why it stood open. The switch asks the catalogue, so it
// also names what no entry knows: a new table, and a partition that was detached from its table. Each reason stands once.
func TestTheSwitchRefusesWhileNoPolicyJudgesATableThatRequestsReach(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `revoke all on all tables in schema public from dispatch_app`)
	changeRow(t, database, `create table public.probe_later (id bigint primary key); create table public.probe_server (id bigint primary key);
		create table public.probe_used (id bigint primary key); create table public.probe_column (id bigint primary key, name text);
		create table public.probe_open (id bigint primary key); create table public.probe_open_unused (id bigint primary key);
		create table public.probe_content (id bigint primary key); create table public.probe_unclassed (id bigint primary key);
		create view public.probe_open_view with (security_invoker = true) as select id from public.probe_open;
		create view public.probe_owner_view as select id from public.probe_open;
		create materialized view public.probe_open_copy as select id from public.probe_open`)
	changeRow(t, database, `create table public.probe_parts (id bigint) partition by list (id); alter table public.probe_parts enable row level security;
		create table public.probe_detached partition of public.probe_parts for values in (1); alter table public.probe_parts detach partition public.probe_detached`)
	changeRow(t, database, `grant select, insert, update, delete on public.probe_later, public.probe_server, public.probe_used, public.probe_open, public.probe_content,
			public.probe_unclassed, public.probe_parts, public.probe_detached to dispatch_app;
		grant select on public.probe_open_copy, public.probe_open_view, public.probe_owner_view to dispatch_app`)
	changeRow(t, database, `revoke all on public.probe_column, public.probe_open_unused from dispatch_app; grant select (name) on public.probe_column to dispatch_app`)
	classes := RowSecurityList{
		"probe_later":       {Class: RowSecurityServer, Requests: true, ClosedLater: "a handler counts in it"},
		"probe_server":      {Class: RowSecurityServer},
		"probe_column":      {Class: RowSecurityServer},
		"probe_used":        {Class: RowSecurityServer, Requests: true},
		"probe_dropped":     {Class: RowSecurityServer},
		"probe_content":     {Class: RowSecurityLink},
		"probe_parts":       {Class: RowSecurityLink},
		"probe_open":        {Class: RowSecurityOpen},
		"probe_open_copy":   {Class: RowSecurityOpen, View: true},
		"probe_open_unused": {Class: RowSecurityOpen},
		"probe_open_view":   {Class: RowSecurityOpen, View: true},
		"probe_owner_view":  {Class: RowSecurityOwned, View: true},
		"issues":            {Class: RowSecurityProject},
	}
	probes := append(slices.Collect(maps.Keys(classes)), "probe_detached", "probe_unclassed")
	slices.Sort(probes)
	groups := [][]string{
		{"probe_column", "probe_server"}, {"probe_content", "probe_owner_view"}, {"probe_detached", "probe_unclassed"}, {"probe_later"},
		{"probe_open", "probe_open_copy", "probe_open_view"},
	}
	open := slices.Sorted(slices.Values(slices.Concat(groups...)))

	decided := maps.Clone(classes)
	decided["probe_open"] = RowSecurityTable{Class: RowSecurityNone}
	decided["probe_open_copy"] = RowSecurityTable{Class: RowSecurityNone, View: true}
	decided["probe_open_view"] = RowSecurityTable{Class: RowSecurityOwned, View: true}
	missing, err := missingConditions(t.Context(), database.Pool, []rowSecurityCondition{tablesLeftOpen(decided)})
	if err != nil {
		t.Fatal(err)
	}
	if named, want := namesIn(missing, probes...), slices.DeleteFunc(slices.Clone(open), func(name string) bool { return slices.Contains(groups[4], name) }); !slices.Equal(named, want) {
		t.Errorf("once the classes are decided the switch refuses for %q (%q), want %q", named, missing, want)
	}
	for _, closing := range []string{
		`revoke select (name) on public.probe_column from dispatch_app`,
		`alter table public.probe_content enable row level security`,
		`alter table public.probe_parts attach partition public.probe_detached for values in (1)`,
		`revoke select, insert, update, delete on public.probe_later from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_open from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_open_copy from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_open_view from dispatch_app`,
		`alter view public.probe_owner_view set (security_invoker = true)`,
		`revoke select, insert, update, delete on public.probe_server from dispatch_app`,
		`revoke select, insert, update, delete on public.probe_unclassed from dispatch_app`,
	} {
		_, missing, err := database.turnRowSecurityOn(t.Context(), []rowSecurityCondition{tablesLeftOpen(classes)})
		if err != nil {
			t.Fatalf("turn row security on with %q open: %v", open, err)
		}
		if named := namesIn(missing, probes...); !slices.Equal(named, open) {
			t.Errorf("the switch refuses for %q (%q), want %q", named, missing, open)
		}
		if slices.Contains(open, "probe_later") && !slices.ContainsFunc(missing, func(sentence string) bool { return strings.HasSuffix(sentence, "a handler counts in it") }) {
			t.Errorf("the refusal %q does not say why probe_later is open", missing)
		}
		var want, said []string
		for _, group := range groups {
			if left := slices.DeleteFunc(slices.Clone(group), func(name string) bool { return !slices.Contains(open, name) }); len(left) != 0 {
				want = append(want, strings.Join(left, " "))
			}
		}
		for _, sentence := range missing {
			said = append(said, strings.Join(namesIn([]string{sentence}, probes...), " "))
		}
		if slices.Sort(want); !slices.Equal(slices.Sorted(slices.Values(said)), want) {
			t.Errorf("the reasons of the refusal %q name %q, want each reason once, for %q", missing, said, want)
		}
		requireSwitch(t, database, "after a refusal", "off")
		changeRow(t, database, closing)
		open = open[1:]
	}
	if _, missing, err := database.turnRowSecurityOn(t.Context(), []rowSecurityCondition{tablesLeftOpen(classes)}); err != nil || len(missing) != 0 {
		t.Errorf("turning row security on with every such table closed is refused: %q, %v", missing, err)
	}
	requireSwitch(t, database, "with every such table closed", "on")
}

// TestTheReleasedSwitchNamesWhatTheReleaseLeavesOpen asks through the conditions of the release. A table whose rows belong
// to a project or a person has a policy or is named, and so is each that an entry leaves open. Each table has an entry.
func TestTheReleasedSwitchNamesWhatTheReleaseLeavesOpen(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	missing, err := missingConditions(t.Context(), database.Pool, rowSecurityConditions)
	if err != nil {
		t.Fatal(err)
	}
	if len(namesIn(missing, "check_ins")) != 0 {
		t.Errorf("the released switch still names check_ins: %q", missing)
	}
	policed := readNames(t, database.Pool, `select relname::text from pg_catalog.pg_class where relnamespace = 'public'::regnamespace and relrowsecurity`)
	for name, table := range RowSecurityClasses {
		owned := slices.Contains([]RowSecurityClass{RowSecurityProject, RowSecurityOwned, RowSecurityLink}, table.Class) && !table.View
		named := len(namesIn(missing, name)) != 0
		switch {
		case table.ClosedLater != "" && !named:
			t.Errorf("the entry of %s says that it stands open because %s, and the switch does not name it: close it with a policy and no rights, or take ClosedLater out", name, table.ClosedLater)
		case owned && !named && !slices.Contains(policed, name):
			t.Errorf("no policy judges the rows of %s, and the switch does not name it", name)
		case table.Class == RowSecurityNone && named:
			t.Errorf("the switch names %s, whose rows name nobody's item", name)
		}
	}
	changeRow(t, database, `create table public.probe_unclassed (id bigint primary key)`)
	after, err := missingConditions(t.Context(), database.Pool, rowSecurityConditions)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(missing)+1 || len(namesIn(after, "probe_unclassed")) != 1 {
		t.Errorf("a table without an entry changes the refusal from %q to %q, want one more reason, which names it alone", missing, after)
	}
}

// TestAProjectsPartOfTheMeaningVectorsStandsOpenAsTheirTableDoes: a server makes a project's partition while it runs, so no
// entry names it. The switch names it with its table, and both roles of a request read it.
func TestAProjectsPartOfTheMeaningVectorsStandsOpenAsTheirTableDoes(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	partition := readNames(t, database.Pool, `select public.meaning_vectors_partition_name('SEEDA')`)[0]
	missing, err := missingConditions(t.Context(), database.Pool, rowSecurityConditions)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(missing, func(sentence string) bool {
		return len(namesIn([]string{sentence}, "meaning_vectors", partition)) == 2
	}) {
		t.Errorf("no reason of the switch names %s beside meaning_vectors: %q", partition, missing)
	}
	for _, role := range []string{RequestRole, OpenRole} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local role `+role); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `select from `+pgx.Identifier{"public", partition}.Sanitize())
			return err
		}); err != nil {
			t.Errorf("%s cannot read %s: %v", role, partition, err)
		}
	}
}

// TestBothRolesOfARequestUseTheQueuesThatHandlersName sends what the check for near copies reads and what the delete of a
// document takes away.
func TestBothRolesOfARequestUseTheQueuesThatHandlersName(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `delete from search_items_queue`)
	changeRow(t, database, `insert into search_items_queue (kind, item_id) values ('issue', 'QUEUED-1')`)
	for _, role := range []string{RequestRole, OpenRole} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local role `+role); err != nil {
				return err
			}
			var queued bool
			if err := tx.QueryRow(t.Context(), `select exists (select 1 from search_items_queue q where q.kind = 'issue' and q.item_id = 'QUEUED-1')`).Scan(&queued); err != nil {
				return err
			}
			if !queued {
				t.Errorf("%s does not see the queued issue", role)
			}
			_, err := tx.Exec(t.Context(), `delete from public.artifact_version_pass_owed where artifact_id = $1`, "5c000000-0000-4000-8000-000000000001")
			return err
		}); err != nil {
			t.Errorf("%s cannot send what a handler sends: %v", role, err)
		}
	}
}
