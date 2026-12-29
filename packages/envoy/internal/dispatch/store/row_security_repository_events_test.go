package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

var copiedEventTypes = []string{
	"deploy.recorded", "deploy.written", "issue.deployed", "issue.pull_request_attribution_changed", "issue.pull_request_closed",
	"merge_window.stack_lending_changed",
}

const (
	// batchEvent copies a row too, but one that lists too many pull requests to follow them.
	batchEvent = "merge_bot.group_recorded"

	// unfillCopiedEvents leaves the events that follow a row as an earlier build stored them. A batch's event keeps its mark.
	unfillCopiedEvents = `set local session_replication_role = replica;
		update events set target_project_keys = '{}', source_rule_required = null, words_unread = null where payload ? 'case' and type <> '` + batchEvent + `';
		set local session_replication_role = origin`
)

func eachOf(types, cases []string) []string {
	var events []string
	for _, name := range cases {
		for _, kind := range types {
			events = append(events, name+" "+kind)
		}
	}
	slices.Sort(events)
	return events
}

// storeCopiedEvents stores a deploy about a pull request, and then one event of each type that copies the deploy or the
// pull request, and the event of a batch that lists it. Each event stands on project, or on its first issue.
func storeCopiedEvents(t *testing.T, database *Store, name, project, repo string, number int) {
	t.Helper()
	commit := fmt.Sprintf("%040x", number)
	changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ($1, $2, $3, now(), 'route', '{}')`, repo, name, commit)
	changeRow(t, database, `insert into events (project_key, issue_key, seq, type, actor, payload, notify)
		select case when not on_issue then $1::text end, case when on_issue then $1::text || '-1' end,
			(select coalesce(max(seq), 0) from events) + row_number() over (), type, '{"kind":"system","id":"test"}',
			copied || jsonb_build_object('case', $2::text, 'repo', $3::text), false
		from (values
			('deploy.written', false, (select jsonb_build_object('id', id) from deploys where program = $2)),
			('deploy.recorded', true, jsonb_build_object('program', $2::text, 'commit', $5::text, 'deployed_at', now(), 'source', 'route')),
			('merge_bot.group_recorded', false, jsonb_build_object('group', gen_random_uuid(), 'members', jsonb_build_array(jsonb_build_object('number', $4::int)))),
			('issue.deployed', true, jsonb_build_object('number', $4::int)),
			('issue.pull_request_attribution_changed', true, jsonb_build_object('number', $4::int)),
			('issue.pull_request_closed', true, jsonb_build_object('number', $4::int)),
			('merge_window.stack_lending_changed', false, jsonb_build_object('lending', jsonb_build_array(jsonb_build_object('lower', $4::int, 'lender', $4::int))))
		) stored(type, on_issue, copied)`, project, name, repo, number, commit)
}

func TestAnEventStoredBeforeItsRowTakesItsKeysWhenTheRowComes(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	head := fmt.Sprintf("%040x", 11)
	const deploy = `insert into deploys (id, repo, program, commit_sha, deployed_at, source, recorded_by) values (9001, 'acme/free', 'late', '%s', now(), 'route', '{}')`
	for _, late := range []struct{ kind, payload, row string }{
		{"deploy.written", `{"id":9001}`, fmt.Sprintf(deploy, head)},
		{"deploy.recorded", `{"program":"late","commit":"` + head + `"}`, fmt.Sprintf(deploy, head)},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		held := func() (keys string) {
			t.Helper()
			if err := tx.QueryRow(t.Context(), `select concat_ws(' ', target_project_keys, source_rule_required, words_unread) from events where type = $1`, late.kind).Scan(&keys); err != nil {
				t.Fatal(err)
			}
			return keys
		}
		if _, err := tx.Exec(t.Context(), `insert into events (project_key, seq, type, actor, payload, notify)
			values ('VISA', 1, $1, '{"kind":"system","id":"test"}', $2::jsonb || '{"repo":"acme/free"}', false)`, late.kind, late.payload); err != nil {
			t.Fatal(err)
		}
		if keys := held(); keys != "{} t t" {
			t.Errorf("before its row %s holds %q, want the source rule and unread words", late.kind, keys)
		}
		if _, err := tx.Exec(t.Context(), late.row); err != nil {
			t.Fatal(err)
		}
		if keys := held(); keys != "{HIDE} f f" {
			t.Errorf("after its row %s holds %q, want the keys of the row", late.kind, keys)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('VISA-1', 1, 'issue.deployed', '{"kind":"system","id":"test"}', '{"repo":"acme/free","number":21}', false)`)
	const deployed = `select concat_ws(' ', target_project_keys, source_rule_required, words_unread) from events where type = 'issue.deployed'`
	contentWant(t, database, deployed, "{} t t")
	storePullRequest(t, database, "acme/free", 21, "HIDE-1", false)
	contentWant(t, database, deployed, "{HIDE} f f")
}

// TestAnEventFollowsTheItemThatItsSpellingNames stores two pull requests of each number and commit. One .git comes off the
// repository that an event names, so the longest spelling names the second of them.
func TestAnEventFollowsTheItemThatItsSpellingNames(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("its pull request comes later: %t", late), func(t *testing.T) {
			t.Parallel()
			database := openRepositories(t)
			storePullRequests := func() {
				t.Helper()
				for _, stored := range []struct {
					repository string
					number     int
					issue      string
				}{{"Acme/Free", 21, "HIDE-1"}, {"acme/free.git.git", 21, "VISA-1"}, {"acme/free", 22, "VISA-1"}, {"Acme/Free.git.git", 22, "HIDE-1"}} {
					changeRow(t, database, `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source)
						values ($1, $2, $3, 'work', 'open', $4, 'branch')`, stored.repository, stored.number, fmt.Sprintf("%040x", stored.number), stored.issue)
				}
				settleItems(t, database)
			}
			if !late {
				storePullRequests()
			}
			spellings := []struct {
				repository string
				number     int
				hidden     bool
			}{
				{"acme/free", 21, true}, {"acme/free.git", 21, true}, {"acme/free.git.git", 21, false},
				{"acme/free", 22, false}, {"acme/free.git", 22, false}, {"acme/free.git.git", 22, true},
			}
			for index, spelled := range spellings {
				storeCopiedEvents(t, database, fmt.Sprintf("spelled-%d", index), "VISA", spelled.repository, spelled.number)
			}
			if late {
				storePullRequests()
			}
			for index, spelled := range spellings {
				var hidden, want []string
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(type), '{}') from events
					where payload ->> 'case' = $1 and 'HIDE' = any(target_project_keys)`, fmt.Sprintf("spelled-%d", index)).Scan(&hidden); err != nil {
					t.Fatal(err)
				}
				if spelled.hidden {
					want = copiedEventTypes
				}
				slices.Sort(hidden)
				if !slices.Equal(hidden, want) {
					t.Errorf("the events of %s#%d that target HIDE are %q, want %q", spelled.repository, spelled.number, hidden, want)
				}
			}
		})
	}
}

// TestTheFirstKeysOfARowWaitForTheWalkThatFillsItsEvents: an earlier release can have ended the first walk over the events,
// which then lack their source rule alone. During a walk the events are written even so, since a batch of the walk can hold
// one of them and have missed the new row.
func TestTheFirstKeysOfARowWaitForTheWalkThatFillsItsEvents(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	storeCopiedEvents(t, database, "held", "VISA", "acme/free", 11)
	const began, ended = `insert into key_fills (table_name, started_at) values `, `insert into key_fills (table_name, started_at, done_at) values `
	for _, state := range []struct {
		name    string
		fills   []string
		written bool
		keys    string
		ruled   bool
	}{
		{"before any walk", nil, false, "{}", false},
		{"during the first walk", []string{began + `('events', now())`}, true, "{HIDE}", false},
		{"between the walks", []string{ended + `('events', now(), now())`}, false, "{}", false},
		{"during the second walk", []string{ended + `('events', now(), now())`, began + `('events_source_rule', now())`}, true, "{HIDE}", false},
		{"after both walks", []string{ended + `('events', now(), now()), ('events_source_rule', now(), now())`}, true, "{HIDE}", true},
	} {
		for _, first := range []struct{ name, types, unfill, write, rule string }{
			{"a deploy", "deploy.%", `update deploys set target_project_keys = null, source_rule_required = null, words_unread = null`,
				keyFillTableSetting("deploys") + `; update deploys set target_project_keys = target_project_keys`, "f f"},
			{"an item", "issue.%", `delete from pull_request_item_heads; delete from pull_request_items`, `select public.fill_pull_request_item_claims('acme/free', 11)`, "t t"},
		} {
			want := state.keys
			if state.ruled {
				want += " " + first.rule
			}
			inRolledBack(t, database, func(tx pgx.Tx) {
				read := func() (versions, keys string) {
					t.Helper()
					if err := tx.QueryRow(t.Context(), `select string_agg(ctid::text, ' ' order by id),
						string_agg(distinct concat_ws(' ', target_project_keys, source_rule_required, words_unread), ', ')
						from events where payload ->> 'case' = 'held' and type like $1`, first.types).Scan(&versions, &keys); err != nil {
						t.Fatal(err)
					}
					return versions, keys
				}
				ownerExec(t, tx, unfillCopiedEvents)
				ownerExec(t, tx, `set local session_replication_role = replica; `+first.unfill+`; set local session_replication_role = origin; delete from key_fills`)
				for _, fill := range state.fills {
					ownerExec(t, tx, fill)
				}
				before, _ := read()
				ownerExec(t, tx, first.write)
				if after, keys := read(); (after != before) != state.written || keys != want {
					t.Errorf("%s, the first keys of %s write its events: %t, want %t, and leave them %q, want %q", state.name, first.name, after != before, state.written, keys, want)
				}
			})
		}
	}
}

// TestAnUpdateLeavesAnEventWithoutItsSourceRuleAsItWas: an earlier release stored the event with its other keys. Until the
// walk for the source rule has ended, an update keeps every key as it was, unless it changes what the keys come from.
func TestAnUpdateLeavesAnEventWithoutItsSourceRuleAsItWas(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	storeCopiedEvents(t, database, "earlier", "VISA", "acme/free", 11)
	var function string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef('public.events_row_security_stamp()'::regprocedure)`).Scan(&function); err != nil {
		t.Fatal(err)
	}
	late := strings.Replace(function, "tg_name = 'zz_row_security_stamp_unfilled'", "false", 1)
	if late == function {
		t.Fatal("the stamp of the events has no early exit")
	}
	const (
		ended = `insert into key_fills (table_name, started_at, done_at) values ('events_source_rule', now(), now())
			on conflict (table_name) do update set started_at = excluded.started_at, done_at = excluded.done_at`
		keys = `select string_agg(type || ' ' || array_to_string(target_project_keys, ',') || ' ' || coalesce(source_rule_required::text, 'none'), '; ' order by type)
			from events where payload ? 'case' and type like 'deploy.%'`
	)
	for _, update := range []struct{ name, before, statement, want string }{
		{"an update of another column", "", `update events set notify = not notify`, "deploy.recorded  none; deploy.written  none"},
		{"control: without the early exit", late, `update events set notify = not notify`, "deploy.recorded HIDE none; deploy.written HIDE none"},
		{"an update of what the keys come from", "", `update events set payload = payload || '{"again": true}'`, "deploy.recorded HIDE none; deploy.written HIDE none"},
		{"once the walk has ended", ended, `update events set notify = not notify`, "deploy.recorded HIDE false; deploy.written HIDE false"},
	} {
		t.Run(update.name, func(t *testing.T) {
			inRolledBack(t, database, func(tx pgx.Tx) {
				ownerExec(t, tx, unfillCopiedEvents)
				if update.before != "" {
					ownerExec(t, tx, update.before)
				}
				ownerExec(t, tx, update.statement+` where payload ? 'case' and type like 'deploy.%'`)
				var got string
				if err := tx.QueryRow(t.Context(), keys).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != update.want {
					t.Errorf("the events hold %q, want %q", got, update.want)
				}
			})
		})
	}
}

// TestACopiedEventThatNamesNoRepositoryIsForAReaderOfEveryProjectAlone: the rule of a repository would pass such an event
// wherever its lists are empty.
func TestACopiedEventThatNamesNoRepositoryIsForAReaderOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const nameless = `select type || ' ' || target_project_keys::text from events where payload ? 'case' and payload ->> 'case' = $1 order by type collate "C"`
	for name, repository := range map[string]string{"nameless": `'{}'`, "named": `'{"repo":"acme/free"}'`} {
		changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify)
			select 'SEEDA', (select coalesce(max(seq), 0) from events) + row_number() over (), type, '{"kind":"system","id":"test"}',
				jsonb_build_object('case', $1::text, 'number', 7, 'id', 7, 'program', 'web', 'commit', 'c', 'lending', '[]'::jsonb) || `+repository+`, false
			from unnest($2::text[]) kinds(type)`, name, copiedEventTypes)
	}
	for name, keys := range map[string]string{"nameless": "{*}", "named": "{}"} {
		rows, err := database.Pool.Query(t.Context(), nameless, name)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if want := eachOf([]string{keys}, copiedEventTypes); !slices.Equal(held, want) {
			t.Errorf("the %s events hold the targets\n\t%q\nwant\n\t%q", name, held, want)
		}
	}
}

func TestAnAnonymousViewerReadsACopiedEventOnlyWithBothKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	viewer := RowSecurityViewer{Projects: "'{VISA}'::text[]", Open: "false", Parties: "'{}'::text[]", Anonymous: true}
	const rows = `(select name, type, '{"repo":"acme/free"}'::jsonb as payload, 'VISA' as subject_project, null::text as owner, null::text[] as parties,
			targets::text[] as target_project_keys, false as target_owner_required, '{}'::text[] as target_parties, required as source_rule_required, unread as words_unread
		from (values
			('claimed', 'deploy.written', '{VISA}', false, false),
			('hidden', 'deploy.written', '{HIDE}', false, false),
			('null source rule', 'deploy.written', '{VISA}', null::boolean, false),
			('null words', 'deploy.written', '{VISA}', false, null::boolean),
			('ordinary', 'issue.updated', '{}', null, null),
			('source rule', 'deploy.written', '{VISA}', true, false)
		) kept(name, type, targets, required, unread)) t`
	rule, err := RowSecurityPredicate(RowSecurityClasses, "events", "t", viewer)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rule, "public.") {
		t.Errorf("the rule of an event calls a function that an anonymous viewer may not run: %s", rule)
	}
	nullPasses := strings.NewReplacer(`"source_rule_required" is false`, `"source_rule_required" is not true`, `"words_unread" is false`, `"words_unread" is not true`).Replace(rule)
	for _, read := range []struct {
		what, rule string
		want       []string
	}{
		{"by its rule", rule, []string{"claimed", "ordinary"}},
		{"where a null key passes", nullPasses, []string{"claimed", "null source rule", "null words", "ordinary"}},
	} {
		var got []string
		if err := database.Pool.QueryRow(t.Context(), `select array(select t.name from `+rows+` where `+read.rule+` order by t.name)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("%s an anonymous viewer reads %q, want %q", read.what, got, read.want)
		}
	}
}

// copiedStatements is a transaction in which CopyKeys finds every row current, so it writes none and goes no further
// down. sent holds what it asked.
type copiedStatements struct {
	pgx.Tx
	sent []copiedStatement
}

type copiedStatement struct {
	sql  string
	args []any
}

func (s *copiedStatements) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	s.sent = append(s.sent, copiedStatement{sql, args})
	return s.Tx.QueryRow(ctx, "select 0::bigint")
}

func TestAChangedRowSearchesForTheEventsThatCopyIt(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, owner) values ('LONG', 'Long', 'carol', 'carol')`)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into events (project_key, seq, type, actor, payload, notify)
			select 'LONG', row_number() over (), type, '{"kind":"system","id":"test"}',
				jsonb_build_object('repo', 'acme/free', 'id', n, 'program', 'web', 'commit', lpad(to_hex(n), 40, '0'), 'group', gen_random_uuid(), 'number', n,
					'lending', jsonb_build_array(jsonb_build_object('lower', n, 'lender', n + 1))), false
			from generate_series(1000, 1999) n, unnest($1::text[] || array['issue.updated', 'comment.created', 'message.created']) kinds(type)`, copiedEventTypes)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `analyze events`)
	planner := newPropagationPlanner(t, database)
	sources := []string{"deploys", "pull_request_items"}
	unsearched := func() (failing []string, plans string, searches map[string]int) {
		t.Helper()
		planned, searches := map[string]bool{}, map[string]int{}
		for _, lookup := range installedPropagationLookups(t, database) {
			if lookup.child != "events" || !slices.Contains(sources, lookup.source) {
				continue
			}
			planned[lookup.source] = true
			statement := propagationRow.ReplaceAllString(lookup.sql, "($$1).*")
			if !lookup.update {
				statement = "select" + strings.TrimPrefix(statement, "perform")
			}
			plan := explaintest.GenericPlan(t, t.Context(), planner.session, "event_lookup", statement,
				[]string{"public." + lookup.source}, []string{"null"})
			indexes := 0
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Index != "" {
					indexes++
				}
			}
			searches[lookup.source] = max(searches[lookup.source], indexes)
			if problems := unsearchedRepositoryRows(t, plan, lookup.alias); len(problems) != 0 {
				failing = append(failing, lookup.source)
				plans += lookup.String() + "\n" + strings.Join(problems, "\n") + "\n"
			}
		}
		for _, source := range sources {
			if !planned[source] {
				t.Errorf("no change of a row of %s looks for the events that copy it", source)
			}
		}
		slices.Sort(failing)
		return slices.Compact(failing), plans, searches
	}
	failing, plans, searches := unsearched()
	if len(failing) != 0 {
		t.Errorf("a changed row of %v reads the log without searching an index:\n%s", failing, plans)
	}
	if want := map[string]int{"deploys": 2, "pull_request_items": 2}; !maps.Equal(searches, want) {
		t.Errorf("a changed row searches the log %v times in one statement, want %v", searches, want)
	}
	for _, copied := range []struct {
		table string
		row   map[string]any
	}{
		{"pull_request_items", map[string]any{"repo": "acme/free", "number": 1500}},
		{"deploys", map[string]any{"id": 1500, "repo": "acme/free", "program": "web", "commit_sha": fmt.Sprintf("%040x", 1500)}},
	} {
		asked := &copiedStatements{}
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			asked.Tx = tx
			return RowSecurityClasses.copyKeysInTx(t.Context(), asked, copied.table, copied.row)
		}); err != nil {
			t.Fatal(err)
		}
		searched := false
		for _, statement := range asked.sent {
			if !strings.Contains(statement.sql, "update public.events held set") {
				continue
			}
			searched = true
			plan := explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool, statement.sql, []string{"set local enable_seqscan = off"}, statement.args...)
			for _, node := range explaintest.Nodes(t, plan) {
				whole := strings.HasPrefix(node.Index, "events_") && node.IndexCond == ""
				if whole || node.Relation == "events" && (node.Type == "Seq Scan" || node.Type == "Tid Range Scan") {
					t.Errorf("CopyKeys of %s reads events that do not copy the row:\n%s", copied.table, explaintest.Outline(t, plan))
				}
			}
		}
		if !searched {
			t.Errorf("CopyKeys of %s passes nothing to the events", copied.table)
		}
	}

	pullRequests := []string{"pull_request_items"}
	for name, failing := range map[string][]string{
		"events_repository_copy": sources,
		"events_stack_lending":   pullRequests,
	} {
		var definition string
		if err := database.Pool.QueryRow(t.Context(), `select pg_get_indexdef(('public.' || $1)::regclass)`, name).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, "drop index "+name)
		if found, _, _ := unsearched(); !slices.Equal(found, failing) {
			t.Errorf("without %s the check finds the changes of %v, want %v", name, found, failing)
		}
		changeRow(t, database, definition)
	}
}

func TestTheRowsThatTakeAnEventsTargetsKeepNoMarkerOfTheirOwn(t *testing.T) {
	t.Parallel()
	marked := RowSecurityClasses.reachableMarkers()
	if !slices.Contains(marked["events"], EveryProjectTarget) {
		t.Error("an event that copies a pull request with unread claims does not keep its '*'")
	}
	otherSources := map[string][]string{"outbox_role_copy_expiries": nil, "word_questions": nil}
	for name, table := range RowSecurityClasses {
		if name == "events" || !slices.ContainsFunc(table.edges(), func(edge RowSecurityParent) bool { return edge.Table == "events" && edge.Second }) {
			continue
		}
		var others []string
		for _, edge := range table.Targets {
			if edge.Table != "events" && !slices.Contains(others, edge.Table) {
				others = append(others, edge.Table)
			}
		}
		if want, known := otherSources[name]; !known || !slices.Equal(others, want) {
			t.Errorf("%s takes targets from an event and from %v, which the EveryProjectStops of events does not say", name, others)
		}
		if slices.Contains(marked[name], EveryProjectTarget) {
			t.Errorf("%s keeps a '*' although events stop it", name)
		}
		delete(otherSources, name)
	}
	for name := range otherSources {
		t.Errorf("%s takes no event's targets, which the EveryProjectStops of events says", name)
	}
}
