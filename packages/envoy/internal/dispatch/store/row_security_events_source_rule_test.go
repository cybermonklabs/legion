//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const copiedEvents = `select (payload ->> 'case') || ' ' || type from events where payload ? 'case' order by ((payload ->> 'case') || ' ' || type) collate "C"`

func eachCopy(cases ...string) []string { return eachOf(copiedEventTypes, cases) }

func eachCopyAndBatch(cases ...string) []string {
	return eachOf(append(slices.Clone(copiedEventTypes), batchEvent), cases)
}

type repositoryReader struct {
	name, sees string
	open       bool
}

var (
	openOutsider    = repositoryReader{"an open viewer outside HIDE", "VISA", true}
	limitedOutsider = repositoryReader{"a limited member of VISA", "VISA", false}
	openMember      = repositoryReader{"an open member of HIDE", "HIDE,VISA", true}
	everyReader     = repositoryReader{"an open member of every project", "ASIDE,HIDE,VISA", true}
	limitedMember   = repositoryReader{"a limited member of HIDE", "HIDE", false}
	noReader        = repositoryReader{name: "a connection without a viewer"}
)

func readRepositoryRows(t *testing.T, database *Store, reader repositoryReader, before, query string) []string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if before != "" {
		if _, err := tx.Exec(t.Context(), before); err != nil {
			t.Fatalf("%s: %v", before, err)
		}
	}
	if reader.sees != "" {
		if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_sees', $1, true), set_config('dispatch.viewer_open', $2, true)`,
			reader.sees, fmt.Sprint(reader.open)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func requireRepositoryRows(t *testing.T, database *Store, reader repositoryReader, when, before, query string, want ...string) {
	t.Helper()
	if read := readRepositoryRows(t, database, reader, before, query); !slices.Equal(read, want) {
		t.Errorf("%s: %s reads %q, want %q", when, reader.name, read, want)
	}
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

func openRepositoriesBesideAside(t *testing.T) *Store {
	t.Helper()
	database := openRepositories(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, owner, visibility) values ('ASIDE', 'Aside', 'carol', 'carol', 'private')`)
	return database
}

// TestAnEventIsReadWithTheRowThatItCopies holds that an event which copies a deploy, a pull request or a lending is read by
// whoever reads that row and the event's own project.
func TestAnEventIsReadWithTheRowThatItCopies(t *testing.T) {
	t.Parallel()
	database := openRepositoriesBesideAside(t)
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

	former := eventPolicy(copiedEventRule(t, releasedRegistry, requestRowViewer))
	requireRepositoryRows(t, database, openOutsider, "without the source rule", former, copiedEvents, eachCopy("claimed", "closed", "opened", "unread")...)
	requireRepositoryRows(t, database, limitedOutsider, "without the source rule", former, copiedEvents, eachCopy("claimed", "closed", "opened", "unread")...)
	requireRepositoryRows(t, database, openOutsider, "with neither the source rule nor the targets of the row", unfillCopiedEvents+"; "+former,
		copiedEvents, eachCopy("claimed", "closed", "hidden", "opened", "unread")...)
	requireRepositoryRows(t, database, openOutsider, "while no project is private", `update projects set visibility = 'public'`, copiedEvents,
		eachCopyAndBatch("claimed", "closed", "elsewhere", "hidden", "opened", "unread")...)
}

func TestTheSourceRuleIsAddedToTheRuleOfEveryEvent(t *testing.T) {
	t.Parallel()
	former, rule := copiedEventRule(t, contentFinalRegistry(), requestRowViewer), copiedEventRule(t, RowSecurityClasses, requestRowViewer)
	const types = `"type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', ` +
		`'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed')`
	if added, found := strings.CutPrefix(rule, former+" and case when "+types+" then "); !found || !strings.HasSuffix(added, " else true end") {
		t.Errorf("the rule of an event is\n\t%s\nwant the former rule\n\t%s\nand the source rule for six types", rule, former)
	}
	for _, table := range []string{"deploys", "events", "merge_window_stack_lending", "pull_request_heads"} {
		for name, missing := range map[string]func(*RowSecurityViewer){
			"closed":       func(viewer *RowSecurityViewer) { viewer.ClosedRepositories = "" },
			"hidden-named": func(viewer *RowSecurityViewer) { viewer.HiddenNamedRepositories = "" },
		} {
			viewer := requestRowViewer
			missing(&viewer)
			if predicate, err := RowSecurityPredicate(RowSecurityClasses, table, "t", viewer); err == nil || predicate != "" {
				t.Errorf("without the %s repositories %s has the rule %q (%v), want a refusal", name, table, predicate, err)
			}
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
	requireRepositoryRows(t, database, openOutsider, "as stored", "", written, "VISA")
	requireRepositoryRows(t, database, openMember, "as stored", "", written, "HIDE", "VISA")

	column := func(name string) string { return pgx.Identifier{name}.Sanitize() }
	events := RowSecurityClasses["events"]
	inPlace := eventPolicy(rowSecurityTargetPredicate(events, column, requestRowViewer) + " and " + sourceRulePredicate(events, column, requestRowViewer))
	requireRepositoryRows(t, database, openOutsider, "with the source rule in place of the project's", inPlace, written, "HIDE", "VISA")
}

func TestALendingOfNoPullRequestTakesTheSourceRuleAlone(t *testing.T) {
	t.Parallel()
	database := openRepositories(t)
	changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify)
		select 'VISA', row_number() over (), 'merge_window.stack_lending_changed', '{"kind":"system","id":"test"}', jsonb_build_object('repo', repo, 'lending', '[]'::jsonb), false
		from unnest(array['acme/closed', 'acme/default']) named(repo)`)
	requireRepositoryRows(t, database, openOutsider, "as stored", "", `select payload ->> 'repo' from events where type = 'merge_window.stack_lending_changed' order by 1`, "acme/default")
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
	column := func(name string) string { return pgx.Identifier{name}.Sanitize() }
	if added := sourceRulePredicate(RowSecurityClasses["events"], column, viewer); strings.Contains(added, "public.") {
		t.Errorf("the source rule calls a function that an anonymous viewer may not run: %s", added)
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

// TestTheNewestEventOfAnAgentIsOneThatItsReaderReads holds that the function which finds the newest event of an agent leaves
// out a copy that the reader's rule closes, and that each other event key function names only types that copy no row.
func TestTheNewestEventOfAnAgentIsOneThatItsReaderReads(t *testing.T) {
	t.Parallel()
	database := openRepositoriesBesideAside(t)
	storePullRequest(t, database, "acme/closed", 12, "", false)
	changeRow(t, database, `insert into agent_sessions (id) values ('finder')`)
	changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, created_at, notify) values
		('VISA-1', 9001, 'issue.updated', '{"kind":"session","id":"finder"}', '{}', now() - interval '1 hour', false),
		('VISA-1', 9002, 'issue.pull_request_attribution_changed', '{"kind":"session","id":"finder"}', '{"repo":"acme/closed","number":12}', now(), false)`)
	const newest = `select e.type from public.dispatch_session_last_event_keys(array['finder']) k join events e on e.id = k.id`
	requireRepositoryRows(t, database, openOutsider, "as stored", "", newest, "issue.updated")
	requireRepositoryRows(t, database, openMember, "as stored", "", newest, "issue.pull_request_attribution_changed")
	former, err := eventKeyFunctionsSQL(beforeDirectPosts(releasedRegistry), eventKeysOfAnyType())
	if err != nil {
		t.Fatal(err)
	}
	requireRepositoryRows(t, database, openOutsider, "with the function's former rule", strings.ReplaceAll(former, "create function ", "create or replace function "), newest)

	if any := eventKeysOfAnyType(); len(any) != 1 || any[0].function != "dispatch_session_last_event_keys" {
		t.Errorf("%d functions find events of every type, want dispatch_session_last_event_keys alone", len(any))
	}
	for _, read := range eventKeyReads {
		for _, copied := range append(slices.Clone(copiedEventTypes), batchEvent) {
			if strings.Contains(read.body, "'"+copied+"'") {
				t.Errorf("%s finds events of the type %s, which copy a row of a repository, so its rule needs the source rule", read.function, copied)
			}
		}
	}
}
