package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const longPullRequests = 2000

// longPullRequestHistory holds the pull requests of one repository and as many that are read through it, and a few whose
// repository has a second spelling, or whose commit two of them share. Each table that a stamp reads holds rows, since the
// indexes of an empty one all cost the planner the same.
const longPullRequestHistory = `
	insert into pull_request_heads (repo, number, head_sha, head_ref, state, attribution_source, read_via)
		select 'acme/free', n, to_hex(n), 'work', 'open', 'none', null from generate_series(1000, 2999) n
		union all select 'acme/mirror', n, to_hex(n + 20000), 'work', 'open', 'none', 'acme/free' from generate_series(1000, 2999) n
		union all values ('Acme/Free', 1000, 'spelled', 'work', 'open', 'none', null), ('acme/source', 7, 'through', 'work', 'open', 'none', 'acme/free'),
			('acme/decoy', 8, 'decoy', 'work', 'open', 'none', 'acme/free'), ('acme/apart', 8, 'apart', 'work', 'open', 'none', null);
	insert into pull_request_former_heads (repo, number, head_sha)
		select 'acme/free', n, to_hex(n + 10000) from generate_series(1000, 2999) n
		union all values ('acme/free', 1001, 'shared'), ('acme/free', 1002, 'shared'), ('acme/source', 7, 'through-before'), ('acme/apart', 8, 'through-before');
	insert into delivery_pull_requests (repo, number, title, url, author, created_at)
		select 'acme/free', n, 'work', 'pull', 'octocat', now() from generate_series(1000, 2999) n union all values ('Acme/Free', 1000, 'work', 'pull', 'octocat', now());
	insert into pull_request_items (repo, number) select 'acme/free', n from generate_series(1000, 2999) n;
	insert into pull_request_items (repo, number) values ('acme/free', 1), ('acme/free', 999999999), ('acme/free', 1000000000), ('acme/free', 2147483647);
	insert into pull_request_item_heads (repo, number, head_sha, read_via)
		select lower(h.repo), h.number, h.head_sha, coalesce(h.read_via, '') from pull_request_heads h
		union select lower(f.repo), f.number, f.head_sha, coalesce(h.read_via, '') from pull_request_former_heads f join pull_request_heads h on h.repo = f.repo and h.number = f.number;
	insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url)
		select 'acme/free', n, 'pr_checks', to_hex(n), now(), now(), 'run' from generate_series(1000, 2999) n union all values ('Acme/Free', 1000, 'pr_checks', 'spelled', now(), now(), 'run');
	insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha, ended_at)
		select 'acme/free', gen_random_uuid(), gen_random_uuid(), 'b', '[]', '[]', to_hex(n), now() from generate_series(1000, 2999) n`

func openLongPullRequestHistory(t *testing.T) *Store {
	t.Helper()
	database := openRepositories(t)
	tables := []string{"pull_request_heads", "pull_request_former_heads", "delivery_pull_requests", "pull_request_items", "pull_request_item_heads", "delivery_runs", "merge_bot_stagings"}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		statements := longPullRequestHistory
		for _, table := range tables {
			statements = "alter table " + table + " disable trigger user;" + statements + ";alter table " + table + " enable trigger user"
		}
		_, err := tx.Exec(t.Context(), statements)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, "analyze "+strings.Join(tables, ", "))
	return database
}

type stampLookup struct {
	name, child string
	edge        RowSecurityParent
	// plain is the condition of edge without what lets an index find the rows.
	plain string
	rows  []string
}

func targetOf(t *testing.T, child, table, holds string) RowSecurityParent {
	t.Helper()
	for _, edge := range RowSecurityClasses[child].Targets {
		if edge.Table == table && strings.Contains(edge.On, holds) {
			return edge
		}
	}
	t.Fatalf("%s has no target %s that holds %q", child, table, holds)
	return RowSecurityParent{}
}

func stampLookups(t *testing.T) []stampLookup {
	t.Helper()
	const (
		ofRepository = "lower(p.repo) = lower(t.repo) and "
		// An expression over the commit is what no index holds.
		ofCommit = "p.head_sha || '' = t.head_sha"
	)
	refs := func(kind string) []string {
		var rows []string
		for _, ref := range []string{"1000", "1001", "1", "999999999", "1000000000", "2147483647", "01000", " 1000", "1000 ", "+1000", "-1000", "1e3", "1000.0", "", "abc", "2147483648", "9223372036854775808", "99999999999999999999"} {
			for _, repo := range []string{"acme/free", "ACME/Free", "acme/none"} {
				rows = append(rows, `{"kind": "`+kind+`", "repo": "`+repo+`", "ref": "`+ref+`"}`)
			}
		}
		return append(rows, `{"kind": "`+kind+`", "repo": "acme/free"}`, `{"kind": "`+kind+`", "ref": "1000"}`, `{"kind": "settings", "repo": "acme/free", "ref": "1000"}`)
	}
	commits := []string{
		`{"repo": "acme/free", "head_sha": "3e8"}`, `{"repo": "ACME/free", "head_sha": "spelled"}`, `{"repo": "acme/free", "head_sha": "shared"}`, `{"repo": "acme/free", "head_sha": "2af8"}`,
		`{"repo": "acme/free", "head_sha": "through"}`, `{"repo": "acme/free", "head_sha": "through-before"}`, `{"repo": "acme/source", "head_sha": "through-before"}`,
		`{"repo": "acme/free", "head_sha": "of nobody"}`, `{"repo": "acme/none", "head_sha": "3e8"}`, `{"repo": "acme/free"}`,
	}
	return []stampLookup{
		{
			name: "a logged pull request", child: "delivery_changes", edge: targetOf(t, "delivery_changes", "pull_request_items", ""),
			plain: "t.kind = 'pull_request' and " + ofRepository + "p.number::text = t.ref", rows: refs("pull_request"),
		},
		{
			name: "a logged run", child: "delivery_changes", edge: targetOf(t, "delivery_changes", "delivery_runs", ""),
			plain: "t.kind in ('run', 'run_job') and " + ofRepository + "p.run_id::text = t.ref", rows: refs("run"),
		},
		{
			name: "a commit", child: "ci_check_runs", edge: itemHeadsOf,
			plain: "(lower(p.repo) = lower(t.repo) or lower(p.read_via) = lower(t.repo)) and " + ofCommit, rows: commits,
		},
		{
			name: "the members of a tree check", child: "merge_bot_tree_checks", edge: itemOf(treeCheckMembersOf),
			plain: ofRepository + `exists (select from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
				where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)`,
			rows: []string{
				`{"repo": "ACME/free", "members": [{"number": 1000}, {"number": "1002"}, {"number": 8.5}, {"number": null}, 1003, null, [1004]]}`,
				`{"repo": "acme/free", "members": [{"number": 99999999999999999999}, {"number": 4294968296}]}`, `{"repo": "acme/free", "members": {"number": 1000}}`,
				`{"repo": "acme/free", "members": []}`, `{"repo": "acme/free"}`,
			},
		},
		{
			name: "the pull requests of a list", child: "merge_bot_stagings", edge: targetOf(t, "merge_bot_stagings", "pull_request_items", "jsonb_array_elements"),
			plain: ofRepository + "exists (select from jsonb_array_elements(" + stagingPullRequests + ") listed(number) where listed.number::text = p.number::text)",
			rows: []string{
				`{"repo": "ACME/free", "members": [{"number": 1000, "lower": 1002}, {"number": "1003"}, {"number": {"number": 1007}}, {"number": null}, "1008", {"none": 1009}, null]}`,
				`{"repo": "acme/free", "members": [{"number": 4294968296}, {"number": 1000.0}]}`, `{"repo": "acme/free", "members": []}`,
				`{"repo": "acme/free", "members": [{"number": 1}, {"number": 999999999}, {"number": 1000000000}, {"number": 2147483647}]}`,
				`{"repo": "acme/free", "members": [{"number": "1000000000"}, {"number": 1000000000.0}, {"number": 2147483648}, {"number": 0}, {"number": -1}]}`,
			},
		},
	}
}

// stampRead is the read that a stamp sends for edge, over a row of its table in $1.
func stampRead(edge RowSecurityParent) string {
	return "select 1 from public." + edge.Table + " p where " + ofRow(edge.On, func(column string) string { return "($1)." + column }) +
		" order by p." + strings.Join(RowSecurityClasses[edge.Table].KeyOrder, ", p.") + " for key share"
}

func withCondition(edge RowSecurityParent, on string) RowSecurityParent {
	edge.On = on
	return edge
}

func TestEveryStampSearchesForThePullRequestsThatItsRowIsAbout(t *testing.T) {
	t.Parallel()
	database := openLongPullRequestHistory(t)
	planner := newPropagationPlanner(t, database)
	unsearched := func(child string, edge RowSecurityParent) []string {
		t.Helper()
		plan := explaintest.GenericPlan(t, t.Context(), planner.session, "stamp_read", stampRead(edge),
			[]string{"public." + child}, []string{"null"}, "set local enable_seqscan = off")
		return unsearchedRepositoryRows(t, plan, "p")
	}
	read := 0
	for _, child := range repositoryRowRelations(t) {
		for _, edge := range RowSecurityClasses[child].Targets {
			if !edge.Second {
				continue
			}
			read++
			if problems := unsearched(child, edge); len(problems) != 0 {
				t.Errorf("the stamp of %s reads %s without searching an index for %s:\n%s", child, edge.Table, edge.On, strings.Join(problems, "\n"))
			}
		}
	}
	if read == 0 {
		t.Error("no relation of a repository's rows takes keys from another")
	}
	for _, lookup := range stampLookups(t) {
		if len(unsearched(lookup.child, withCondition(lookup.edge, lookup.plain))) == 0 {
			t.Errorf("the check passes the plain condition of %s, which no index serves: %s", lookup.name, lookup.plain)
		}
	}
}

func TestASearchedStampReadsTheRowsOfItsPlainCondition(t *testing.T) {
	t.Parallel()
	database := openLongPullRequestHistory(t)
	session := newPropagationPlanner(t, database).session
	for _, lookup := range stampLookups(t) {
		found := func(on, row string) []string {
			t.Helper()
			rows, err := database.Pool.Query(t.Context(), "select concat_ws('#', p."+strings.Join(RowSecurityClasses[lookup.edge.Table].KeyOrder, ", p.")+
				") from (select (jsonb_populate_record(null::public."+lookup.child+", $1)).*) t, public."+lookup.edge.Table+" p where "+on+" order by 1", json.RawMessage(row))
			if err != nil {
				t.Fatal(err)
			}
			keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("%s for %s: %v", lookup.name, row, err)
			}
			return keys
		}
		held := 0
		for _, row := range lookup.rows {
			searched, plain := found(lookup.edge.On, row), found(lookup.plain, row)
			held += len(plain)
			if !slices.Equal(searched, plain) {
				t.Errorf("%s: the row %s finds %v, want %v", lookup.name, row, searched, plain)
			}
		}
		if held == 0 {
			t.Errorf("%s: no row names a stored one", lookup.name)
		}

		reads := func(on string) (rows float64) {
			t.Helper()
			plan := explaintest.AnalyzedGenericPlan(t, t.Context(), session, "stamp_read", stampRead(withCondition(lookup.edge, on)), []string{"public." + lookup.child},
				[]string{"jsonb_populate_record(null::public." + lookup.child + ", '" + lookup.rows[0] + "')"}, "set local enable_seqscan = off")
			for _, scan := range explaintest.ScanReads(t, plan) {
				rows += scan.RowsRead
			}
			return rows
		}
		if got := reads(lookup.edge.On); got > 20 {
			t.Errorf("%s: the stamp reads %.0f rows of a repository with %d pull requests, want at most 20", lookup.name, got, longPullRequests)
		}
		if got := reads(lookup.plain); got < longPullRequests {
			t.Errorf("%s: the plain condition reads %.0f rows, want each of the %d pull requests, or the count shows nothing", lookup.name, got, longPullRequests)
		}
	}
}

func TestAChangedPullRequestOrRunSearchesForWhatNamesItsNumber(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `alter table delivery_changes disable trigger user;
		alter table ci_merged_head_runs disable trigger user;
		insert into delivery_changes (kind, repo, ref) select (array['pull_request', 'run', 'run_job'])[1 + n % 3], 'acme/free', n::text from generate_series(1000, 2999) n;
		insert into ci_merged_head_runs (repo, head_sha, check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source)
			select 'acme/free', to_hex(n), 'unit', 'unit', n, 'completed', 'success', 'run', '1', 'now', n, 'read' from generate_series(1000, 2999) n;
		alter table delivery_changes enable trigger user;
		alter table ci_merged_head_runs enable trigger user;
		analyze delivery_changes, ci_merged_head_runs`)
	planner := newPropagationPlanner(t, database)
	unsearched := func(child string) (found []string) {
		t.Helper()
		planned := 0
		for _, lookup := range installedPropagationLookups(t, database) {
			if lookup.child != child || !RowSecurityClasses[lookup.source].SourceRule {
				continue
			}
			planned++
			plan := explaintest.GenericPlan(t, t.Context(), planner.session, "named_lookup", propagationRow.ReplaceAllString(lookup.sql, "($$1).*"),
				[]string{"public." + lookup.source}, []string{"null"}, "set local enable_seqscan = off")
			if problems := unsearchedRepositoryRows(t, plan, lookup.alias); len(problems) != 0 {
				found = append(found, lookup.String()+"\n"+strings.Join(problems, "\n"))
			}
		}
		if planned == 0 {
			t.Errorf("no change of a pull request or a run looks for its rows of %s", child)
		}
		return found
	}
	for child, index := range map[string]string{"delivery_changes": "delivery_changes_ref", "ci_merged_head_runs": "ci_merged_head_runs_pull_request"} {
		if found := unsearched(child); len(found) != 0 {
			t.Errorf("a changed pull request or run reads %s without searching an index:\n%s", child, strings.Join(found, "\n"))
		}
		changeRow(t, database, "drop index "+index)
		if len(unsearched(child)) == 0 {
			t.Errorf("the check passes %s without %s", child, index)
		}
	}
}

// oddRows are records of child whose words, numbers and documents have a shape that Dispatch does not write.
func oddRows(t *testing.T, database *Store, child string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select attname::text, format_type(atttypid, atttypmod) from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped`, child)
	if err != nil {
		t.Fatal(err)
	}
	columns := map[string]string{}
	var column, kind string
	if _, err := pgx.ForEachRow(rows, []any{&column, &kind}, func() error { columns[column] = kind; return nil }); err != nil {
		t.Fatal(err)
	}
	// The conditions of these tables ask first what a row is, and read the rest of the row where that holds.
	kinds := map[string]map[string][]string{
		"delivery_changes": {"kind": {"pull_request", "run", "issue_facts"}}, "deploys": {"source": {"delivery_run"}}, "events": {"type": storedrowstest.CopiedEventTypes},
	}[child]
	if kinds == nil {
		kinds = map[string][]string{"": {""}}
	}
	var odd []string
	for _, values := range []struct{ word, document string }{
		{"", `null`}, {"x", `"x"`}, {"007", `8`}, {"99999999999999999999", `[]`}, {"-8", `{}`}, {"8.5", `[8, "x", null, [8], {}]`},
		{"refs/heads/gh-readonly-queue/main/pr-99999999999999999999-x", `[{"number": "x", "lower": {"number": 8}, "entries": 8}, {"number": 1e30, "lower": null, "entries": "x"}, {"number": [8], "entries": [8, null]}]`},
		{"8", `{"id": "x", "group": "x", "number": "x", "repo": 8, "lending": "x", "commit": null}`}, {"8", `{"id": {}, "group": [], "number": 1e30, "repo": null, "lending": [8, {"lower": "x"}]}`},
	} {
		record := map[string]any{}
		for column, kind := range columns {
			switch kind {
			case "text":
				record[column] = values.word
			case "jsonb":
				record[column] = json.RawMessage(values.document)
			case "integer", "bigint":
				record[column] = 8
			}
		}
		for column, names := range kinds {
			for _, name := range names {
				if column != "" {
					record[column] = name
				}
				encoded, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				odd = append(odd, string(encoded))
			}
		}
	}
	return odd
}

func TestNoConditionOfARepositoryRowFailsOnAnOddRow(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	const parent = `{"repo": "acme/free", "number": 8, "run_id": 8, "head_sha": "x", "head_ref": "x", "read_via": "acme/free", "sha": "x"}`
	fails := func(child, table, condition string, rows []string) error {
		t.Helper()
		for _, row := range rows {
			var holds *bool
			if err := database.Pool.QueryRow(t.Context(), "select ("+condition+") from (select (jsonb_populate_record(null::public."+child+", $1)).*) t, (select (jsonb_populate_record(null::public."+
				table+", $2)).*) p", json.RawMessage(row), json.RawMessage(parent)).Scan(&holds); err != nil {
				return fmt.Errorf("%s: %w", row, err)
			}
		}
		return nil
	}
	lookups := 0
	for _, child := range append(repositoryRowRelations(t), "events") {
		rows := oddRows(t, database, child)
		for _, edge := range RowSecurityClasses[child].Targets {
			if !RowSecurityClasses[edge.Table].SourceRule {
				continue
			}
			if err := fails(child, edge.Table, edge.On, rows); err != nil {
				t.Errorf("a write of %s fails where it takes %s by %s: %v", child, edge.Table, edge.On, err)
			}
			if edge.Lookup == "" {
				continue
			}
			lookups++
			if err := fails(child, edge.Table, edge.Lookup, rows); err != nil {
				t.Errorf("a change of %s fails on a row of %s by %s: %v", edge.Table, child, edge.Lookup, err)
			}
		}
	}
	if lookups == 0 {
		t.Error("no edge of a repository's rows has a lookup")
	}
	if fails("delivery_changes", "delivery_runs", "t.ref::bigint = p.run_id", oddRows(t, database, "delivery_changes")) == nil {
		t.Error("the check passes a condition that casts a word that is no number")
	}
}

func TestListedPullRequestNumbersAcceptOnlyCanonicalPositiveInt32(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, tc := range []struct {
		name, number string
		want         int
	}{
		{"minimum", "1", 1},
		{"nine-digits", "999999999", 999999999},
		{"ten-digits", "1000000000", 1000000000},
		{"maximum", "2147483647", 2147483647},
		{"overflow", "2147483648", 0},
		{"very-long", strings.Repeat("9", 1024), 0},
		{"zero", "0", 0},
		{"negative", "-1", 0},
		{"string", `"1000000000"`, 0},
		{"plus", `"+1000000000"`, 0},
		{"leading-zero", `"01000000000"`, 0},
		{"leading-space", `" 1000000000"`, 0},
		{"trailing-space", `"1000000000 "`, 0},
		{"fraction", "1000000000.0", 0},
		{"exponent-text", `"1e9"`, 0},
		{"null", "null", 0},
		{"object", `{"number":1000000000}`, 0},
		{"array", "[1000000000]", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got *int
			if err := database.Pool.QueryRow(t.Context(), "select "+listedPullRequestNumber+
				" from (select $1::jsonb as number) listed", json.RawMessage(tc.number)).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if tc.want == 0 {
				if got != nil {
					t.Errorf("listed %s names %d, want no pull request", tc.number, *got)
				}
			} else if got == nil || *got != tc.want {
				t.Errorf("listed %s does not name pull request %d", tc.number, tc.want)
			}
		})
	}
	t.Run("delivery-ref", func(t *testing.T) {
		for _, tc := range []struct{ name, ref, want string }{
			{"ten-digits", "1000000000", `{"run": [], "pull_request": [1000000000]}`},
			{"maximum", "2147483647", `{"run": [], "pull_request": [2147483647]}`},
			{"overflow", "2147483648", `{"run": [], "pull_request": []}`},
			{"very-long", strings.Repeat("9", 1024), `{"run": [], "pull_request": []}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				inRolledBack(t, database, func(tx pgx.Tx) {
					ownerExec(t, tx, `set local plan_cache_mode = force_custom_plan`)
					var got string
					if err := tx.QueryRow(t.Context(), "select jsonb_object_agg(t.kind, "+RowSecurityClasses["delivery_changes"].PullRequests+
						")::text from (select kinds.kind, $1::text as ref from (values ('pull_request'), ('run')) kinds(kind)) t", tc.ref).Scan(&got); err != nil {
						t.Fatal(err)
					}
					if got != tc.want {
						t.Errorf("the ref %s names the pull requests %s by kind, want %s", tc.ref, got, tc.want)
					}
				})
			})
		}
	})
}
