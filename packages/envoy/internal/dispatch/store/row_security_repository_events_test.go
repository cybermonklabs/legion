package store

import (
	"context"
	"errors"
	"fmt"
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

	copiedEvents = `select (payload ->> 'case') || ' ' || type from events where payload ? 'case' order by ((payload ->> 'case') || ' ' || type) collate "C"`

	// unfillCopiedEvents leaves the events that follow a row as an earlier build stored them. A batch's event keeps its mark.
	unfillCopiedEvents = `set local session_replication_role = replica;
		update events set target_project_keys = '{}', source_rule_required = null, words_unread = null where payload ? 'case' and type <> '` + batchEvent + `';
		set local session_replication_role = origin`
)

// eachCopy is what copiedEvents reads of the named cases, one event of each type for each case.
func eachCopy(cases ...string) []string { return eachOf(copiedEventTypes, cases) }

// eachCopyAndBatch is eachCopy with the batch's event of each case.
func eachCopyAndBatch(cases ...string) []string {
	return eachOf(append(slices.Clone(copiedEventTypes), batchEvent), cases)
}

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

func copiedEventRule(t *testing.T, classes RowSecurityList, viewer RowSecurityViewer) string {
	t.Helper()
	predicate, err := RowSecurityPredicate(classes, "events", "", viewer)
	if err != nil {
		t.Fatal(err)
	}
	return predicate
}

func eventPolicy(rule string) string {
	return "alter policy " + RowSecurityPolicyName + " on public.events using (" + rule + ")"
}

func TestAnEventIsReadWithTheRowThatItCopies(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/closed", 10, "VISA-1", false)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	storePullRequest(t, database, "acme/closed", 12, "", false)
	storePullRequest(t, database, "acme/default", 13, "", false)
	storePullRequest(t, database, "acme/default", 14, "", true)
	storeCopiedEvents(t, database, "claimed", "VISA", "acme/closed", 10)
	storeCopiedEvents(t, database, "hidden", "VISA", "acme/free", 11)
	storeCopiedEvents(t, database, "closed", "VISA", "acme/closed", 12)
	storeCopiedEvents(t, database, "opened", "VISA", "acme/default", 13)
	storeCopiedEvents(t, database, "unread", "VISA", "acme/default", 14)
	storeCopiedEvents(t, database, "elsewhere", "HIDE", "acme/closed", 10)

	requireRepositoryRows(t, database, openOutsider, "as stored", "", copiedEvents, eachCopy("claimed", "opened")...)
	requireRepositoryRows(t, database, limitedOutsider, "as stored", "", copiedEvents, eachCopy("claimed")...)
	requireRepositoryRows(t, database, openMember, "as stored", "", copiedEvents, eachCopy("claimed", "closed", "elsewhere", "hidden", "opened", "unread")...)
	requireRepositoryRows(t, database, everyReader, "as stored", "", copiedEvents, eachCopyAndBatch("claimed", "closed", "elsewhere", "hidden", "opened", "unread")...)
	requireRepositoryRows(t, database, limitedMember, "as stored", "", copiedEvents)
	requireRepositoryRows(t, database, noReader, "as stored", "", copiedEvents)

	former := eventPolicy(copiedEventRule(t, repositoryRowRegistry, requestRowViewer))
	requireRepositoryRows(t, database, openOutsider, "without the source rule", former, copiedEvents, eachCopy("claimed", "closed", "opened", "unread")...)
	requireRepositoryRows(t, database, limitedOutsider, "without the source rule", former, copiedEvents, eachCopy("claimed", "closed", "opened", "unread")...)
	requireRepositoryRows(t, database, openOutsider, "with neither the source rule nor the targets of the row", unfillCopiedEvents+"; "+former,
		copiedEvents, eachCopy("claimed", "closed", "hidden", "opened", "unread")...)
	// Only beside a private project is the batch's event held back from whoever does not see every project.
	requireRepositoryRows(t, database, openOutsider, "while no project is private", `update projects set visibility = 'public'`, copiedEvents,
		eachCopyAndBatch("claimed", "closed", "elsewhere", "hidden", "opened", "unread")...)
}

func TestTheSourceRuleIsAddedToTheRuleOfEveryEvent(t *testing.T) {
	t.Parallel()
	before := cloneRowSecurityClasses(repositoryRowRegistry)
	events := before["events"]
	// The viewer of this stage holds the mark of an event for every project itself.
	events.EveryProjectReader = false
	before["events"] = events
	former, rule := copiedEventRule(t, before, requestRowViewer), copiedEventRule(t, RowSecurityClasses, requestRowViewer)
	const types = `"type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', ` +
		`'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')`
	if added, found := strings.CutPrefix(rule, former+" and case when "+types+" then "); !found || !strings.HasSuffix(added, " else true end") {
		t.Errorf("the rule of an event is\n\t%s\nwant the former rule\n\t%s\nand the source rule for six types", rule, former)
	}
	for name, missing := range map[string]func(*RowSecurityViewer){
		"closed":       func(viewer *RowSecurityViewer) { viewer.ClosedRepositories = "" },
		"hidden-named": func(viewer *RowSecurityViewer) { viewer.HiddenNamedRepositories = "" },
	} {
		viewer := receiverOf("'{VISA}'::text[]")
		missing(&viewer)
		if predicate, err := RowSecurityPredicate(RowSecurityClasses, "events", "t", viewer); err == nil || predicate != "" {
			t.Errorf("without the %s repositories an event has the rule %q (%v), want a refusal", name, predicate, err)
		}
	}
}

func TestTwoProjectsEventsOfOneDeployAreReadByTheirProjects(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `update issues set repo = 'acme/closed' where key = 'VISA-1'`)
	changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify)
		select project, 1, 'deploy.written', '{"kind":"system","id":"test"}', jsonb_build_object('id', id, 'repo', repo), false
		from deploys, unnest(array['VISA', 'HIDE']) opens(project) where repo = 'acme/closed'`)
	const written = `select project_key from events where type = 'deploy.written' order by 1`
	requireRepositoryRows(t, database, openOutsider, "the deploy", "", `select repo from deploys where repo = 'acme/closed'`, "acme/closed")
	requireRepositoryRows(t, database, openOutsider, "as stored", "", written, "VISA")
	requireRepositoryRows(t, database, openMember, "as stored", "", written, "HIDE", "VISA")

	targets, err := RowSecurityTargetPredicate(RowSecurityClasses, "events", "", requestRowViewer)
	if err != nil {
		t.Fatal(err)
	}
	column := func(name string) string { return pgx.Identifier{name}.Sanitize() }
	inPlace := eventPolicy(targets + " and " + sourceRulePredicate(RowSecurityClasses["events"], "events", column, requestRowViewer))
	requireRepositoryRows(t, database, openOutsider, "with the source rule in place of the project's", inPlace, written, "HIDE", "VISA")
}

func TestAnEventFollowsTheRowThatItCopies(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	storeCopiedEvents(t, database, "moved", "VISA", "acme/free", 11)
	claim := func(issue string) {
		t.Helper()
		changeRow(t, database, `update delivery_pull_requests set attribution_title_keys = array[$1] where repo = 'acme/free' and number = 11`, issue)
		settleItems(t, database)
	}
	requireRepositoryRows(t, database, limitedOutsider, "while the pull request names HIDE-1", "", copiedEvents)
	claim("VISA-1")
	requireRepositoryRows(t, database, limitedOutsider, "once the pull request names VISA-1", "", copiedEvents, eachCopy("moved")...)
	claim("HIDE-1")
	requireRepositoryRows(t, database, openOutsider, "once the pull request names HIDE-1 again", "", copiedEvents)

	sources := []string{"deploys", "pull_request_items"}
	for _, source := range sources {
		changeRow(t, database, "alter table "+source+" disable trigger zz_row_security_propagate")
	}
	claim("VISA-1")
	requireRepositoryRows(t, database, limitedOutsider, "with no propagation from what the events copy", "", copiedEvents)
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
	}{
		{"before any walk", nil, false, "{}"},
		{"during the first walk", []string{began + `('events', now())`}, true, "{HIDE}"},
		{"between the walks", []string{ended + `('events', now(), now())`}, false, "{}"},
		{"during the second walk", []string{ended + `('events', now(), now())`, began + `('events_source_rule', now())`}, true, "{HIDE}"},
		{"after both walks", []string{ended + `('events', now(), now()), ('events_source_rule', now(), now())`}, true, "{HIDE} f f"},
	} {
		for _, first := range []struct{ name, types, unfill, write string }{
			{"a deploy", "deploy.%", `update deploys set target_project_keys = null, source_rule_required = null, words_unread = null`,
				keyFillTableSetting("deploys") + `; update deploys set target_project_keys = target_project_keys`},
			{"an item", "issue.%", `delete from pull_request_item_heads; delete from pull_request_items`, `select public.fill_pull_request_item_claims('acme/free', 11)`},
		} {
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
				if after, keys := read(); (after != before) != state.written || keys != state.keys {
					t.Errorf("%s, the first keys of %s write its events: %t, want %t, and leave them %q, want %q", state.name, first.name, after != before, state.written, keys, state.keys)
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
		keys  = `select string_agg(type || ' ' || array_to_string(target_project_keys, ',') || ' ' || coalesce(source_rule_required::text, 'none'), '; ' order by type)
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

func TestTheEventOfABatchIsForAReaderOfEveryProjectAlone(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/default", 11, "VISA-1", false)
	storePullRequest(t, database, "acme/default", 12, "HIDE-1", false)
	changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify)
		select project, row_number() over (), $1, '{"kind":"system","id":"test"}', jsonb_build_object('repo', 'acme/default', 'group', gen_random_uuid(),
			'case', name, 'members', jsonb_build_array(jsonb_build_object('number', number))), false
		from (values ('VISA', 'readable whole', 11), ('VISA', 'hidden member', 12), ('HIDE', 'readable whole elsewhere', 11)) stored(project, name, number)`, batchEvent)
	const batches = `select payload ->> 'case' from events where type = '` + batchEvent + `' order by 1`
	for _, reader := range []repositoryReader{openOutsider, limitedOutsider, openMember, limitedMember, noReader} {
		requireRepositoryRows(t, database, reader, "as stored", "", batches)
	}
	requireRepositoryRows(t, database, everyReader, "as stored", "", batches, "hidden member", "readable whole", "readable whole elsewhere")
	const unmarked = `set local session_replication_role = replica; update events set target_project_keys = '{}' where type = '` + batchEvent + `'; set local session_replication_role = origin`
	requireRepositoryRows(t, database, openOutsider, "without the marker", unmarked, batches, "hidden member", "readable whole")

	contentWant(t, database, `select distinct concat_ws(' ', target_project_keys, source_rule_required, words_unread) from events where type = '`+batchEvent+`'`, "{*}")
	for _, stored := range []struct{ held, progress string }{
		{"target_project_keys = null, target_owner_required = null, target_parties = null, copied_project_keys = null", "events"},
		{"target_project_keys = '{}'", "events_source_rule"},
	} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `set local session_replication_role = replica;
				update events set `+stored.held+` where type = '`+batchEvent+`';
				delete from key_fills where table_name = '`+stored.progress+`'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		fillRowSecurityKeys(t, database)
		requireRowSecurityExpectedKeys(t, database, []string{"events"})
		if held := readText(t, database, `select distinct target_project_keys::text from events where type = '`+batchEvent+`'`); held != "{*}" {
			t.Errorf("the fill %s leaves the events of batches stored with %s at %s, want {*}", stored.progress, stored.held, held)
		}
	}
}

func TestALendingOfNoPullRequestTakesTheSourceRuleAlone(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify)
		select 'VISA', row_number() over (), 'merge_window.stack_lending_changed', '{"kind":"system","id":"test"}', jsonb_build_object('repo', repo, 'lending', '[]'::jsonb), false
		from unnest(array['acme/closed', 'acme/default']) named(repo)`)
	requireRepositoryRows(t, database, openOutsider, "as stored", "", `select payload ->> 'repo' from events where type = 'merge_window.stack_lending_changed' order by 1`, "acme/default")
}

func TestAnEventKeepsItsKeysOnceItsRowIsGone(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/closed", 10, "VISA-1", false)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	storeCopiedEvents(t, database, "claimed", "VISA", "acme/closed", 10)
	storeCopiedEvents(t, database, "hidden", "VISA", "acme/free", 11)
	const (
		gone = `set local session_replication_role = replica;
			delete from deploys; delete from pull_request_heads; delete from delivery_pull_requests; delete from pull_request_items;
			set local session_replication_role = origin; `
		restamped = `update events set target_project_keys = '{VISA}', source_rule_required = true, words_unread = false where payload ? 'case' and type <> '` + batchEvent + `'`
	)
	for _, reader := range []repositoryReader{openOutsider, limitedOutsider} {
		requireRepositoryRows(t, database, reader, "once the rows are gone", gone+restamped, copiedEvents, eachCopy("claimed")...)
	}
	requireRepositoryRows(t, database, openMember, "once the rows are gone", gone+restamped, copiedEvents, eachCopy("claimed", "hidden")...)

	expected, err := RowSecurityExpectedKeys(RowSecurityClasses, "events")
	if err != nil {
		t.Fatal(err)
	}
	const held = `(t.target_project_keys, t.target_owner_required, t.target_parties, t.source_rule_required, t.words_unread)`
	const want = `(k.key_target_project_keys, k.key_target_owner_required, k.key_target_parties, k.key_source_rule_required, k.key_words_unread)`
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	var differing int
	if err := tx.QueryRow(t.Context(), `select count(*) from events t cross join lateral (`+expected+`) k where t.payload ? 'case' and `+held+` is distinct from `+want).Scan(&differing); err != nil {
		t.Fatal(err)
	}
	if differing != 0 {
		t.Errorf("the keys expected of %d events differ from the ones that they keep", differing)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	// An event that held no keys when its row went has nothing to keep, and no project names acme/free.
	requireRepositoryRows(t, database, openOutsider, "where the event held no keys", unfillCopiedEvents+"; "+gone+restamped, copiedEvents, eachCopy("hidden")...)
}

func TestAnEventWithoutItsSourceRuleAdmitsAnOpenViewerAlone(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/closed", 10, "VISA-1", false)
	storeCopiedEvents(t, database, "claimed", "VISA", "acme/closed", 10)
	const public = `update projects set visibility = 'public'; `
	requireRepositoryRows(t, database, limitedOutsider, "filled while no project is private", public, copiedEvents, eachCopy("claimed")...)
	requireRepositoryRows(t, database, openOutsider, "unfilled while no project is private", public+unfillCopiedEvents, copiedEvents, eachCopyAndBatch("claimed")...)
	requireRepositoryRows(t, database, limitedOutsider, "unfilled while no project is private", public+unfillCopiedEvents, copiedEvents)
	requireRepositoryRows(t, database, openOutsider, "unfilled beside a private project", unfillCopiedEvents, copiedEvents)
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

func TestOnlyACopiedEventRunsTheRepositoryFunctions(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/closed", 12, "", false)
	storeCopiedEvents(t, database, "closed", "VISA", "acme/closed", 12)
	changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'VISA-1', 100 + n, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false from generate_series(1, 3) n`)
	runs := func(condition string) (read, functions, ran float64) {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', 'VISA', true), set_config('dispatch.viewer_open', 'true', true)`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		if err := tx.QueryRow(t.Context(), `explain (analyze, verbose, format json) select id from events where `+condition).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		for _, node := range nodes {
			output := strings.Join(node.Output, " ")
			if strings.Contains(output, viewerClosedRepositories) || strings.Contains(output, viewerHiddenNamedRepositories) {
				functions, ran = functions+1, ran+node.Loops
			}
		}
		return nodes[0].Rows, functions, ran
	}
	if read, functions, ran := runs(`type = 'issue.updated'`); read != 3 || functions != 2 || ran != 0 {
		t.Errorf("a list of 3 ordinary events reads %v, plans %v repository functions and runs them %v times, want 3, 2 and none", read, functions, ran)
	}
	if read, functions, ran := runs(`type = 'issue.deployed'`); read != 0 || functions != 2 || ran == 0 {
		t.Errorf("a list of a copied event reads %v, plans %v repository functions and runs them %v times, want 0, 2 and some", read, functions, ran)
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
	for _, source := range sources {
		if searches[source] != 2 {
			t.Errorf("a changed row of %s searches the log %d times in one statement, want 2", source, searches[source])
		}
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

func copiedEventFill(t *testing.T) keyFill {
	t.Helper()
	fills := rowSecurityKeyFills()
	at := slices.IndexFunc(fills, func(fill keyFill) bool { return fill.progress == "events_source_rule" })
	if at < 0 {
		t.Fatal("no fill gives the stored events their source rule")
	}
	for place, fill := range fills {
		if place > at && strings.HasSuffix(fill.progress, "_source_rule") {
			t.Errorf("the fill of the events runs before %s, whose rows some of them copy", fill.progress)
		}
	}
	return fills[at]
}

func TestTheFillOfCopiedEventsTakesThemAloneAndResumes(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	storePullRequest(t, database, "acme/free", 11, "HIDE-1", false)
	unfill := func(name, copies string) {
		t.Helper()
		storeCopiedEvents(t, database, name, "VISA", "acme/free", 11)
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), strings.Replace(unfillCopiedEvents, "payload ? 'case'", copies, 1))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	fillRowSecurityKeys(t, database)
	changeRow(t, database, `delete from key_fills where table_name = 'events_source_rule'`)
	// The ordinary events between the two groups fill more blocks than one batch reads.
	unfill("early", "payload ->> 'case' = 'early'")
	changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'VISA-1', 100 + n, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false from generate_series(1, 6000) n`)
	unfill("later", "payload ->> 'case' = 'later'")
	ordinary := func() (rows string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select md5(string_agg(ctid::text || xmin::text || coalesce(source_rule_required::text, '-'), ',' order by id)) from events where type = 'issue.updated'`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	const (
		copies  = `payload ? 'case' and type <> '` + batchEvent + `'`
		lacking = `select count(*)::text from events where ` + copies + ` and source_rule_required is null`
	)
	before := ordinary()
	contentWant(t, database, lacking, "12")

	fill := copiedEventFill(t)
	stopped := errors.New("stop after the first committed batch")
	fill.around = func(_ context.Context, batch func() (bool, error)) (bool, error) {
		done, err := batch()
		if err == nil && readKeyFill(t, database, fill.progress).filled != 0 {
			return false, stopped
		}
		return done, err
	}
	if err := database.fillTable(t.Context(), discardLog, RowSecurityClasses, fill); !errors.Is(err, stopped) {
		t.Fatalf("the interrupted fill ends with %v, want %v", err, stopped)
	}
	if record := readKeyFill(t, database, fill.progress); record.done || record.filled != 6 {
		t.Fatalf("the interrupted fill records %+v, want the 6 early events and not done", record)
	}
	contentWant(t, database, `select (started_at is not null)::text from key_fills where table_name = 'events_source_rule'`, "true")
	if done, err := database.KeyFillsDone(t.Context()); err != nil || done {
		t.Fatalf("before the events' fill has ended KeyFillsDone=%t (%v), want false", done, err)
	}
	fillRowSecurityKeys(t, database)
	if record := readKeyFill(t, database, fill.progress); !record.done || record.filled != 12 {
		t.Errorf("the resumed fill records %+v, want done with all 12 events", record)
	}
	contentWant(t, database, lacking, "0")
	contentWant(t, database, `select distinct concat_ws(' ', target_project_keys, source_rule_required, words_unread) from events where `+copies, "{HIDE} f f")
	if after := ordinary(); after != before {
		t.Error("the fill writes an event that copies no row about a repository")
	}
}

func TestTheRowsThatTakeAnEventsTargetsKeepNoMarkerOfTheirOwn(t *testing.T) {
	t.Parallel()
	marked := RowSecurityClasses.reachableMarkers()
	if !slices.Contains(marked["events"], EveryProjectTarget) {
		t.Error("an event that copies a pull request with unread claims does not keep its '*'")
	}
	otherSources := map[string][]string{"outbox_role_copy_expiries": nil, "word_questions": nil, "outbox_role_undelivered_notes": {"artifacts"}}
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
