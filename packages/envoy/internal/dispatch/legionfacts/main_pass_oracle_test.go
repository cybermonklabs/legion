package legionfacts

// This file holds main's pass under test. testdata/main-6fe28d84-pass.json is what main's own
// code, commit 6fe28d84 of cybermonklabs/legion, wrote and sent over legiontest.SeedOneTree's
// history and legiontest.WriteOneTreeCases' cases: every issue_facts and issue_filings row after
// its whole read and after its narrow pass (TestAPassWritesMainsFactsAndFilings), and every
// statement its narrow pass sent, each occurrence of it (TestAPassKeepsMainsOtherStatements). It
// is recorded in a copy of that commit, not in a workspace, into which only this file as 4a18e3d0
// holds it, legion/legiontest/legiontest.go as fa1a7917 holds it, and the nine statements of
// ../legion/metrics/testdata/main-6fe28d84/ (main's own text of the reads this head rewrote,
// rewrittenReads) are copied, so no production file of 6fe28d84 changes:
//
//	d=$(mktemp -d "$TMPDIR/main-6fe28d84.XXXXXX") && git archive 6fe28d84 | tar -x -C "$d"
//	git show fa1a7917:packages/envoy/internal/dispatch/legion/legiontest/legiontest.go >"$d/packages/envoy/internal/dispatch/legion/legiontest/legiontest.go"
//	git show 4a18e3d0:packages/envoy/internal/dispatch/legionfacts/main_pass_oracle_test.go >"$d/packages/envoy/internal/dispatch/legionfacts/main_pass_oracle_test.go"
//	mkdir -p "$d/packages/envoy/internal/dispatch/legion/metrics/testdata/main-6fe28d84"
//	cp packages/envoy/internal/dispatch/legion/metrics/testdata/main-6fe28d84/*.sql "$d/packages/envoy/internal/dispatch/legion/metrics/testdata/main-6fe28d84/"
//	(cd "$d/packages/envoy" && DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" LEGIONFACTS_RECORD_MAIN_PASS=1 GOWORK=off \
//		go test -count=1 -run '^(TestAPassWritesMainsFactsAndFilings|TestAPassKeepsMainsOtherStatements)$' ./internal/dispatch/legionfacts/)
//
// run from the root of a checkout with main's history, and the file that wrote under
// "$d/packages/envoy/internal/dispatch/legionfacts/testdata/" copied here. This file is copied as
// 4a18e3d0 holds it because this head's version names store's statement-timeout helpers
// (TestAPassKeepsMainsOtherStatements), which 6fe28d84 lacks; its recording half is the same.
// Two recordings write the same bytes.
//
// Three statements of the rest are not 6fe28d84's: the file holds legionProjects' read (scope.go's
// legionProjectsQuery), the server registry's read (processes.Live) and ReadRepos' read (facts.go's
// reposStatement) as this head sends them, each in the place of 6fe28d84's text, which a recording
// writes and which is replaced again after it. The registry reads keyword registration from
// server_process_keyword_spec_vectors (missing reads as 0), whether it registered a row in
// server_process_excerpts_owed_by_document, and the version form it reads from
// server_process_version_forms (missing reads as 0). These registrations have their own tables so
// their migrations take no lock on server_processes.
// None of the three is one of the nine rewritten reads, so the comparison counts each among the
// rest.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// recordMainPass is the variable that, set to 1, makes both tests write their part of mainPassFile
// rather than compare with it. It is set only in the copy of main's commit the header names.
const recordMainPass = "LEGIONFACTS_RECORD_MAIN_PASS"

// mainPassCommit is the commit of cybermonklabs/legion whose pass mainPassFile holds.
const mainPassCommit = "6fe28d84"

// mainPassFile is main's pass, recorded as the header says (mainPass).
var mainPassFile = filepath.Join("testdata", "main-6fe28d84-pass.json")

// mainStatementsDir holds main's statements of the nine reads of a narrow pass this head rewrote
// (rewrittenReads), as main sends them at 6fe28d84, letter for letter, one file each:
// read_session_issues.sql is legion's readSessionIssues' narrow shape (legion/phase_work.go:125-127,
// its raw string with sessionWrote after it), read_role_events.sql is metrics' roleEventsStatement,
// readRoleEvents' (legion/metrics/population.go:589-594), read_ask_turns.sql is readAskTurns'
// (population.go:692-698), which main sends with askTurnEventTypes as $2, read_status_marks.sql is
// readStatusMarks' (population.go:651-656), read_observations.sql is readObservations'
// (population.go:898-903), issues_plans.sql is workflowstore's IssuesPlans'
// (workflowstore/read.go:422-434, with the constants and PlanTuplesOf's term written in),
// session_issues.sql is legionfacts' sessionIssues' (legionfacts/feeds.go:494-518),
// read_event_page.sql is readEventPage's (feeds.go:253-265) and title_before.sql is
// titleBeforeQuery (feeds.go:366-374). A recording fails unless main's narrow pass sends each read
// that its copy of this file lists exactly as the read's file holds it.
var mainStatementsDir = filepath.Join("..", "legion", "metrics", "testdata", "main-6fe28d84")

// rewrittenRead is one read of a narrow pass whose statement this head rewrote: the function that
// sends it (read), main's text of it (mainFile, in mainStatementsDir) and this head's text in its
// place (head), normalized (normalizedSQL).
type rewrittenRead struct {
	read, mainFile, head string
}

// rewrittenReads is the nine reads, main's file of each beside this head's text of the same read.
// sessionIssues sends all three arms in one statement even when the retitled-sessions argument is
// empty, so none of this head's texts is optional.
var rewrittenReads = []rewrittenRead{
	{"legion's readSessionIssues", "read_session_issues.sql",
		`select issue_key, session_id from issue_sessions where issue_key = any($1::text[])`},
	{"metrics' readRoleEvents (legion.FirstSessionEvents)", "read_role_events.sql",
		`select issue_key, session_id, first_at from issue_sessions where issue_key = any($1::text[])`},
	{"metrics' readAskTurns", "read_ask_turns.sql",
		`select issue_key, created_at, type, coalesce(payload->>'id', ''), coalesce(actor->>'id', ''), coalesce(actor->>'kind', '') from events where issue_key = any($1::text[]) and type in ('ask.opened', 'ask.handed_back', 'ask.answered', 'ask.resolved') order by created_at, id`},
	{"metrics' readStatusMarks", "read_status_marks.sql",
		`select issue_key, created_at, payload->>'status' from events where issue_key = any($1::text[]) and type like 'issue.%' and payload->>'status' is not null order by created_at, id`},
	{"metrics' readObservations", "read_observations.sql",
		`select issue_key, field, value::text, observed_at from legion_observations where project = $1 and issue_key = any($2) order by issue_key, field, observed_at`},
	{"workflowstore's IssuesPlans", "issues_plans.sql", normalizedSQL(`
		select t.seq, t.to_id, n.id, n.attributes, n.made_at,
			case when v.kind = 'tasks' then v.to_id::jsonb end,
			case when v.kind = 'version' then v.to_id::bigint end,
			v.at, null::bigint
		from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id
			and v.kind in ('tasks', 'version') and v.to_kind = 'value' and v.asserted
		where t.to_kind = 'issue' and t.to_id = any($1) and t.kind = 'part_of'
			and t.from_kind = 'plan' and t.asserted
		union all
		select null, k.key, null, null, null, null, null, null, (select count(*)
		from workflow_tuples part, lateral (select 1 from workflow_tuples v
			where v.from_kind = part.from_kind and v.from_id = part.from_id and v.to_kind = 'value'
			union all
			select 1 from workflow_tuples r
			where r.from_kind = part.from_kind and r.from_id = part.from_id and r.to_kind <> 'value') tuples
		where part.to_kind = 'issue' and part.to_id = k.key and part.kind = 'part_of'
			and part.from_kind = 'plan' and part.asserted)
		from unnest($1::text[]) k (key)
	`)},
	{"legionfacts' sessionIssues", "session_issues.sql", normalizedSQL(`
		select false as filed, issue.project_key, issue.key, '' as session, '' as role, '' as filer, 0::bigint as id
		from issue_sessions pair
		cross join lateral (
			select issue.project_key, issue.key from issues issue where issue.key = pair.issue_key limit 1
		) issue
		cross join lateral (
			select from issue_facts fact where fact.project_key = issue.project_key and fact.issue_key = issue.key limit 1
		) fact
		where pair.session_id = any($3::text[])
		union
		select false, issue.project_key, issue.key, '', '', '', 0
		from issues issue
		where issue.key = any($2::text[])
		union all
		select true, coalesce(filing.project_key, ''), event.issue_key, event.actor ->> 'id',
		       coalesce(filing.filer_role, ''), coalesce(filing.filer_issue, ''), event.id
		from events event
		left join lateral (
			select filing.project_key, filing.filer_role, filing.filer_issue
			from issue_filings filing where filing.issue_key = event.issue_key limit 1
		) filing on true
		where event.actor ->> 'id' = any($1::text[])
		  and event.type = 'issue.created'
		  and event.actor ->> 'kind' = 'session'
		  and event.issue_key is not null
		order by filed, key, id
	`)},
	{"legionfacts' readEventPage", "read_event_page.sql", normalizedSQL(`
		select event.id, event.created_at, coalesce(issue.project_key, ''), coalesce(event.issue_key, ''),
		       coalesce(event.payload -> 'changed' @> '["parent"]', false),
		       coalesce(event.payload -> 'changed' @> '["repo"]', false),
		       case when event.actor ->> 'kind' = 'session' then coalesce(event.actor ->> 'id', '') else '' end,
		       case when event.actor ->> 'kind' = 'session'
		            then coalesce(event.actor -> 'origin' ->> 'session_title', '') else '' end
		from events event
		left join issues issue on issue.key = event.issue_key
		where event.id > $1 and event.id not in (select unnest($2::bigint[]))
		order by event.id
		limit $3
	`)},
	{"legionfacts' retitledSessions", "title_before.sql", normalizedSQL(`
		select session.id, (
			select event.actor -> 'origin' ->> 'session_title'
			from events event
			where event.actor ->> 'kind' = 'session' and event.actor ->> 'id' = session.id
			  and (event.id <= $2 or event.id in (select unnest($3::bigint[]))) and coalesce(event.actor -> 'origin' ->> 'session_title', '') <> ''
			order by event.created_at desc, event.id
			limit 1)
		from unnest($1::text[]) as session(id)
	`)},
}

// addedRead is one statement this head's narrow pass sends that main's never sent: the function
// that sends it, its text, normalized (normalizedSQL), how many times the narrow pass sends it and
// why. A statement whose text is long and built of parts is known by how its text, normalized,
// starts and ends (ends), and every other by its whole text.
type addedRead struct {
	read, head string
	ends       string
	times      int
	why        string
}

// is whether statement, normalized, is this read's.
func (r addedRead) is(statement string) bool {
	if r.ends == "" {
		return statement == r.head
	}
	return strings.HasPrefix(statement, r.head) && strings.HasSuffix(statement, r.ends)
}

// addedReads is the statements this head adds to a narrow pass. The narrow pass of the test is the
// process's first computation after the whole read, which keeps no input (computeProjectWork), so
// it holds no observation of any issue and reads the newest id of legion_observations once, the
// id its kept marks cover from then on, where a computation that holds marks reads the rows
// written after it instead (metrics' readObservationsSince). In place of the reads of the whole
// project main's narrow pass made (narrowedReads) it reads the links of the trees of its keys, the
// issues of the trees of the set it states and the daemon's report of those issues, each once, and
// the first page of the pass reads the Legion settings' mark beside the projects (readPage).
var addedReads = []addedRead{
	{read: "metrics' readObservationsSince, the newest id", head: normalizedSQL(`select coalesce(max(observation.id), 0) from legion_observations observation`), times: 1,
		why: "one computation, whose process holds no mark"},
	{read: "metrics.TreeLinksOf", head: "with recursive climbed (key, parent_key, created_at, closed_at, above, seeded) as (",
		ends: "select key, coalesce(above, '') from scope order by key", times: 1,
		why: "the links of the trees of the page's keys, where main read metrics.TreeLinks' links of the whole project"},
	{read: "metrics' readScopeIssues", head: "with recursive climbed (key, parent_key, created_at, closed_at, above, seeded) as (",
		ends: "select key, parent_key, created_at, closed_at from parents order by key", times: 1,
		why: "the issues of the trees of the set the pass states, where main read every issue of the project (readIssues)"},
	{read: "legion.ReadCurrentOf, through metrics' readReported", head: normalizedSQL(`
		select issue_key, field, nullif(value, 'null'::jsonb), observed_at, coalesce(changed_at, observed_at)
		from legion_current
		where project = $1 and issue_key = any($3::text[]) and (value <> 'null'::jsonb or field = $2)`), times: 1,
		why: "the daemon's report of the issues the computation holds, where main read every issue's (legion.ReadCurrent)"},
	{read: "legionfacts' readSettingsMark", head: normalizedSQL(`select coalesce(array_agg(project order by project), '{}'), max(updated_at) from legion_settings`), times: 1,
		why: "the first page of the pass, which carries the work no feed names"},
	{read: "legionfacts' resetSinceRead", head: normalizedSQL(newestIDsQuery), times: 1,
		why: "the page's write, which compares the log that stands with the one its horizon is of"},
	{read: "delivery.ChangeMover.Move", head: "select case when not exists (select from delivery_changes_pending) then 0",
		ends: "then delivery_changes_drain($1) end", times: 1,
		why: "the move of the pass's changes into the change log, which waits for no other write's lock where main's waited"},
}

// narrowedRead is one statement main's narrow pass sent that this head's sends no more, since one of
// this head's stands in its place (addedReads): the function main sent it from, main's text of it, normalized, and how many times main's narrow pass sent it.
type narrowedRead struct {
	read, main string
	times      int
}

// narrowedReads is the reads of the whole project main's narrow pass made, as the recording holds
// them (mainPassFile): the daemon's report of every issue of the project, read by metrics.TreeLinks
// and by metrics' readReported, and every issue of the project, read by metrics.TreeLinks and by
// metrics' readIssues. Beside them stands main's move of the pass's changes into the change log.
var narrowedReads = []narrowedRead{
	{"legion.ReadCurrent, through metrics.TreeLinks and metrics' readReported", normalizedSQL(`
		select issue_key, field, nullif(value, 'null'::jsonb), observed_at
		from legion_current
		where project = $1 and (value <> 'null'::jsonb or field = $2)`), 2},
	{"metrics.TreeLinks' issues", normalizedSQL(`select key, coalesce(parent_key, '') from issues where project_key = $1`), 1},
	{"metrics' readIssues", normalizedSQL(`select key, parent_key, created_at, closed_at from issues where project_key = $1 order by key`), 1},
	{"delivery.DrainPending", "select delivery_changes_drain($1)", 1},
}

// oneTreeNow is the moment SeedOneTree's history ends and the whole read runs at. The narrow pass
// runs narrowAfter on, after an event a minute before it. One clock and one build (testBuild) for
// every run, so a recording and a comparison compute each row at the same moments.
var oneTreeNow = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

const narrowAfter = 2 * time.Minute

// The trees of SeedOneTree's history in its order (Fixture.Roots), and the place of each issue of
// a tree after its root, in the order Seed writes them: root, implemented, reviewed, open, instant
// and untouched child. The first four trees are the ones the sampler saw, the next three it never
// saw, then Spec.PlannedTree's and Spec.CheckedTree's.
const (
	firstTree        = 0
	secondUnseenTree = 5
	thirdUnseenTree  = 6
	plannedTree      = 7

	reviewedChild  = 2
	openChild      = 3
	untouchedChild = 5
)

// treeIssue is the issue at place of the tree at index of SeedOneTree's history.
func treeIssue(fixture legiontest.Fixture, tree, place int) string {
	return fixture.Keys[slices.Index(fixture.Keys, fixture.Roots[tree])+place]
}

// mainPass is mainPassFile: the commit it was recorded at, every issue_facts and issue_filings row
// after each pass (TestAPassWritesMainsFactsAndFilings), and every statement the narrow pass sent,
// each occurrence of it, sorted (TestAPassKeepsMainsOtherStatements), each normalized
// (normalizedSQL).
type mainPass struct {
	Commit     string       `json:"commit"`
	Passes     []passTables `json:"passes"`
	Statements []string     `json:"statements"`
}

// passTables is every row of issue_facts and of issue_filings after one pass, each with every
// column as jsonb renders it (to_jsonb), in key order.
type passTables struct {
	Pass    string            `json:"pass"`
	Facts   []json.RawMessage `json:"issue_facts"`
	Filings []json.RawMessage `json:"issue_filings"`
}

// newOneTree is a loop over SeedOneTree's history with WriteOneTreeCases' cases, on a database of
// its own, whose first pass runs at oneTreeNow, of testBuild (newOneTreeAs).
func newOneTree(t *testing.T) (*consumer, legiontest.OneTreeCases) {
	t.Helper()
	return newOneTreeAs(t, testBuild)
}

// newOneTreeAs is newOneTree's loop of build. It fails the test unless the history is one tree of
// at least 54 issues, as a whole read of the project places its issues (metrics.ReadProject and
// TreeRoot, which main's commit holds too, so the file still records there).
func newOneTreeAs(t *testing.T, build string) (*consumer, legiontest.OneTreeCases) {
	t.Helper()
	database := storetest.Open(t)
	fixture := legiontest.SeedOneTree(t, database.Pool, oneTreeNow)
	cases := legiontest.WriteOneTreeCases(t, database.Pool, fixture)
	whole, err := metrics.ReadProject(t.Context(), database.Pool, fixture.Project, oneTreeNow)
	if err != nil {
		t.Fatalf("read %s whole: %v", fixture.Project, err)
	}
	root, inTree := fixture.Roots[0], 0
	for _, key := range fixture.Keys {
		if whole.TreeRoot(key) == root {
			inTree++
		}
	}
	if inTree < 54 {
		t.Fatalf("%d issues of %s stand in the tree of %s, want SeedOneTree's one tree of at least 54", inTree, fixture.Project, root)
	}
	t.Logf("%s's history: %d issues, %d of them in the one tree of %s", fixture.Project, len(fixture.Keys), inTree, root)
	return startConsumer(history{database: database, fixture: fixture, now: oneTreeNow}, build, oneTreeNow), cases
}

// narrowPass moves the loop's clock narrowAfter on, writes an event of the implementer of the
// cases' Child a minute before it, and runs a pass on it. It fails the test unless the pass changed
// Child's row and read the project narrowly: a whole read moves the project's record to its own
// moment (markComputedWhole), so the record still names the moment of the read before it.
func narrowPass(t *testing.T, run *consumer, cases legiontest.OneTreeCases) {
	t.Helper()
	computed := run.computedAt(t)
	run.at = run.at.Add(narrowAfter)
	run.writeEvent(t, cases.Child, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
	if changed := run.pass(t); !slices.Contains(changed, cases.Child) {
		t.Fatalf("the pass after an event on %s changed %v, which does not hold it, so it computed nothing to compare", cases.Child, changed)
	}
	if after := run.computedAt(t); !after.Equal(computed) {
		t.Fatalf("the pass after an event on %s read %s whole (its record moved from %s to %s), so it is no narrow pass",
			cases.Child, run.fixture.Project, computed.UTC(), after.UTC())
	}
}

// computedAt is the moment of the project's record of its last whole read.
func (c *consumer) computedAt(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := c.database.Pool.QueryRow(t.Context(), `select computed_at from issue_facts_computed where project_key = $1`,
		c.fixture.Project).Scan(&at); err != nil {
		t.Fatalf("read the record of %s's whole read: %v", c.fixture.Project, err)
	}
	return at
}

// tablesAfter reads every row of issue_facts and of issue_filings after the pass named pass, each
// with every column as jsonb renders it, in key order under the C collation, in a transaction
// whose time zone is UTC, so a row reads the same whatever the server's collation and zone.
func (c *consumer) tablesAfter(t *testing.T, pass string) passTables {
	t.Helper()
	ctx := t.Context()
	tables := passTables{Pass: pass}
	read := func(tx pgx.Tx, statement string) ([]json.RawMessage, error) {
		rows, err := tx.Query(ctx, statement)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		found := []json.RawMessage{}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				return nil, err
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, []byte(row)); err != nil {
				return nil, err
			}
			found = append(found, compact.Bytes())
		}
		return found, rows.Err()
	}
	if err := pgx.BeginFunc(ctx, c.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local time zone 'UTC'`); err != nil {
			return err
		}
		var err error
		if tables.Facts, err = read(tx, `select to_jsonb(f)::text from issue_facts f order by f.project_key collate "C", f.issue_key collate "C"`); err != nil {
			return fmt.Errorf("read issue_facts: %w", err)
		}
		if tables.Filings, err = read(tx, `select to_jsonb(f)::text from issue_filings f order by f.issue_key collate "C"`); err != nil {
			return fmt.Errorf("read issue_filings: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the rows after the %s pass: %v", pass, err)
	}
	return tables
}

// onePasses runs the consumer's own pass twice on SeedOneTree's history with WriteOneTreeCases'
// cases, after change, where one is given, has changed the database: first the whole read, as the
// first pass of a build reads a project (computeProjectWork's ComputeProject), then the narrow
// pass after an event on the cases' Child (narrowPass, computeKeys). It answers every row of
// issue_facts and of issue_filings after each, and fails the test where the whole read changed no
// row.
func onePasses(t *testing.T, change func(t *testing.T, run *consumer)) []passTables {
	t.Helper()
	run, cases := newOneTree(t)
	if change != nil {
		change(t, run)
	}
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of %s changed no row, so it computed nothing to compare", run.fixture.Project)
	}
	whole := run.tablesAfter(t, "whole")
	narrowPass(t, run, cases)
	return []passTables{whole, run.tablesAfter(t, "narrow")}
}

// TestAPassWritesMainsFactsAndFilings (R2, ca-same): on SeedOneTree's history with
// WriteOneTreeCases' cases, the consumer's own pass, at one clock and one build, writes main's
// rows: after the whole read, and after the narrow pass that an event on a child drives, every
// column of every issue_facts row and of every issue_filings row equals what main's pass wrote at
// 6fe28d84 (mainPassFile). No column is left out: updated_at, the one column a write stamps, takes
// the pass's own clock (Row.UpdatedAt) and not the database's, and no other column holds a clock.
// A pass that computes nothing fails it (onePasses, narrowPass).
//
// Its controls each change one row before the passes, on a database of its own, that one of the
// four rewritten reads answers and that a fact holds, and each must make the comparison fail:
//
//   - (a) the delete of the pair of issue_sessions that is the only phase work of an open child
//     (its implementer's session);
//   - (b) the delete of a status mark between two marks (an open child's move to `backlog` between
//     its move to `todo` and its move back to `in_progress`);
//   - (c) the delete of an ask turn's end (a person's answer to a reviewer's ask);
//   - (d) an event of a Legion role's session on an issue with no phase work (the tester's, on a
//     follow-up a person filed), whose pair makes it phase work.
//
// The controls run only when the test compares. Control (a) deletes a row of issue_sessions, which
// main's schema does not hold, so it fails with that error until this change's table exists.
func TestAPassWritesMainsFactsAndFilings(t *testing.T) {
	record := os.Getenv(recordMainPass) == "1"
	if !record {
		t.Parallel()
	}
	got := onePasses(t, nil)
	for _, tables := range got {
		if len(tables.Facts) == 0 || len(tables.Filings) == 0 {
			t.Fatalf("after the %s pass the tables hold %d facts rows and %d filings, so the pass wrote nothing to compare",
				tables.Pass, len(tables.Facts), len(tables.Filings))
		}
		t.Logf("after the %s pass: %d issue_facts rows, %d issue_filings rows", tables.Pass, len(tables.Facts), len(tables.Filings))
	}
	if record {
		recordMainPassPart(t, func(pass *mainPass) { pass.Passes = got })
		return
	}
	want := readMainPass(t).Passes
	if difference := passesDifference(got, want); difference != "" {
		t.Errorf("this head's passes write rows main's passes did not write (%s):\n%s", mainPassFile, difference)
	}

	for _, control := range []struct {
		name   string
		change func(t *testing.T, run *consumer)
	}{
		{"(a) a pair that is an issue's only phase work", func(t *testing.T, run *consumer) {
			issue := treeIssue(run.fixture, secondUnseenTree, openChild)
			requireOneRow(t, run, "delete the pair of "+issue+"'s implementer",
				`delete from issue_sessions where issue_key = $1 and session_id = ($2::jsonb)->>'id'`,
				issue, legiontest.SessionActor("implementer", issue))
		}},
		{"(b) a status mark between two marks", func(t *testing.T, run *consumer) {
			issue := treeIssue(run.fixture, plannedTree, openChild)
			requireOneRow(t, run, "delete "+issue+"'s move to backlog",
				`delete from events where issue_key = $1 and type = 'issue.updated' and payload->>'status' = 'backlog'`, issue)
		}},
		{"(c) an ask turn", func(t *testing.T, run *consumer) {
			issue := treeIssue(run.fixture, thirdUnseenTree, reviewedChild)
			requireOneRow(t, run, "delete the answer to "+issue+"'s ask",
				`delete from events where issue_key = $1 and type = 'ask.answered'`, issue)
		}},
		{"(d) a pair of a Legion role of an issue with no phase work", func(t *testing.T, run *consumer) {
			issue := treeIssue(run.fixture, firstTree, untouchedChild)
			if !slices.Contains(run.fixture.NoPhaseWork, issue) {
				t.Fatalf("%s carries phase work, and this control needs an issue with none", issue)
			}
			run.writeEvent(t, issue, "tester", "comment.created", `{}`, oneTreeNow.Add(-5*time.Hour))
		}},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			difference := passesDifference(onePasses(t, control.change), want)
			if difference == "" {
				t.Fatalf("after the control's change the passes still write main's rows, so the comparison cannot see that change")
			}
			t.Logf("the control's change makes the comparison fail:\n%s", difference)
		})
	}
}

// requireOneRow runs one statement of a control's change and fails the test unless it changed one
// row, so a control that found nothing to change is never taken for one that changed it.
func requireOneRow(t *testing.T, run *consumer, what, statement string, args ...any) {
	t.Helper()
	tag, err := run.database.Pool.Exec(t.Context(), statement, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("%s: changed %d rows, want 1", what, tag.RowsAffected())
	}
}

type passStatementRecorder struct {
	storetest.StatementRecorder
}

func (r *passStatementRecorder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *passStatementRecorder) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: data.SQL})
}

func (r *passStatementRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// TestAPassKeepsMainsOtherStatements (R1, the other reads of a pass keep main's statements): the
// narrow pass on SeedOneTree's history with WriteOneTreeCases' cases, on a traced pool
// (storetest.Traced), sends every statement main's narrow pass sent at 6fe28d84, as often as main
// sent it, but the nine rewritten reads (rewrittenReads), whose text it sends in place of main's,
// the statements it sends no more (narrowedReads), and the reads this head adds
// (addedReads), each as often as its row says, plus SaveStatementTimeout,
// LiftDefaultStatementTimeout and RestoreStatementTimeout once each, which ExecLockWait sends
// around the cursor lock in two round trips: [save, lift], then [lock, restore], and no other.
// Each statement is normalized
// (normalizedSQL). Each rewritten read must be sent in this head's text as many times as
// mainPassFile holds main's text of it, and in main's text never (rewrittenDifference); a file
// that holds no statement of one of them is no recording of every statement main's pass sent, and
// fails the test rather than be counted. Each narrowed read must be held by the recording as often
// as its row says and sent never. The rest, what the pass sent less this head's nine texts and its
// added reads, and the file's statements less main's nine and the narrowed reads, with those three
// settings added once each, must be equal as multisets. A recording writes every statement main's
// pass sent, and fails unless main's pass sent each rewritten read exactly as its file holds it.
//
// Its controls must each make the comparison fail: the recorded rest with one token of one of its
// statements changed, for each rewritten read the pass's statements with one more of it, and for
// each narrowed read the pass's statements with main's text of it.
func TestAPassKeepsMainsOtherStatements(t *testing.T) {
	record := os.Getenv(recordMainPass) == "1"
	if !record {
		t.Parallel()
	}
	mains := map[string]string{}
	for _, read := range rewrittenReads {
		text, err := os.ReadFile(filepath.Join(mainStatementsDir, read.mainFile))
		if err != nil {
			t.Fatalf("read main's statement: %v", err)
		}
		mains[read.mainFile] = string(text)
	}
	run, cases := newOneTree(t)
	run.pass(t)
	recorder := &passStatementRecorder{}
	run.usePool(storetest.Traced(t, run.database.Pool, recorder, nil))
	narrowPass(t, run, cases)
	sent := recorder.Statements()
	normalized := make([]string, len(sent))
	for index, statement := range sent {
		normalized[index] = normalizedSQL(statement)
	}

	if record {
		for _, read := range rewrittenReads {
			if !slices.Contains(sent, mains[read.mainFile]) {
				t.Fatalf("main's narrow pass sent no statement exactly as %s holds it, so the file is not main's text of %s", read.mainFile, read.read)
			}
		}
		statements := slices.Sorted(slices.Values(normalized))
		recordMainPassPart(t, func(pass *mainPass) { pass.Statements = statements })
		for _, read := range rewrittenReads {
			t.Logf("main's narrow pass sent its text of %s (%s) %d times", read.read, read.mainFile, occurrences(statements, normalizedSQL(mains[read.mainFile])))
		}
		t.Logf("main's narrow pass sent %d statements", len(statements))
		return
	}
	recorded := readMainPass(t).Statements
	if difference := rewrittenDifference(normalized, recorded, mains); difference != "" {
		t.Errorf("the narrow pass does not send each rewritten read as often as main's narrow pass sent it (%s):\n%s", mainPassFile, difference)
	}
	heads, taken := make([]string, 0, len(rewrittenReads)), make([]string, 0, len(rewrittenReads))
	for _, read := range rewrittenReads {
		heads, taken = append(heads, read.head), append(taken, normalizedSQL(mains[read.mainFile]))
		t.Logf("%s: this head's statement sent %d times, main's %d times in %s", read.read,
			occurrences(normalized, read.head), occurrences(recorded, normalizedSQL(mains[read.mainFile])), mainPassFile)
	}
	for _, added := range addedReads {
		sent, held := 0, 0
		for _, statement := range normalized {
			if added.is(statement) {
				sent++
			}
		}
		for _, statement := range recorded {
			if added.is(statement) {
				held++
			}
		}
		if sent != added.times {
			t.Errorf("%s: sent %d times, want %d (%s): %s", added.read, sent, added.times, added.why, added.head)
		}
		if held != 0 {
			t.Errorf("%s: %s holds it, so it is no read this head adds", added.read, mainPassFile)
		}
	}
	for _, narrowed := range narrowedReads {
		if held := occurrences(recorded, narrowed.main); held != narrowed.times {
			t.Errorf("%s: %s holds main's text of it %d times, want %d, so it is no recording of main's narrow pass: %s",
				narrowed.read, mainPassFile, held, narrowed.times, narrowed.main)
		}
		if sent := narrowedDifference(normalized, narrowed); sent != "" {
			t.Error(sent)
		}
		taken = append(taken, narrowed.main)
	}
	rest := slices.DeleteFunc(statementsWithout(normalized, heads), func(statement string) bool {
		return slices.ContainsFunc(addedReads, func(added addedRead) bool { return added.is(statement) })
	})
	want := statementsWithout(recorded, taken)
	if len(want) == 0 {
		t.Fatalf("%s holds no statement besides the rewritten reads, so the control has none to change", mainPassFile)
	}
	want = append(want,
		normalizedSQL(store.SaveStatementTimeout),
		normalizedSQL(store.LiftDefaultStatementTimeout),
		normalizedSQL(store.RestoreStatementTimeout),
	)
	if difference := statementsDifference(rest, want); difference != "" {
		t.Errorf("besides the rewritten reads, the narrow pass sends statements main's narrow pass did not, or not as often (%s):\n%s",
			mainPassFile, difference)
	}

	perturbed := slices.Clone(want)
	tokens := strings.Fields(perturbed[0])
	tokens[len(tokens)-1] += "_perturbed"
	perturbed[0] = strings.Join(tokens, " ")
	if statementsDifference(rest, perturbed) == "" {
		t.Errorf("the comparison finds the pass's statements equal to the recorded ones with a token of %q changed, so it compares nothing", want[0])
	}
	for _, read := range rewrittenReads {
		if rewrittenDifference(append(slices.Clone(normalized), read.head), recorded, mains) == "" {
			t.Errorf("the comparison finds the pass's statements with one more of %s's as often as main sent it, so it does not count that read", read.read)
		}
	}
	for _, narrowed := range narrowedReads {
		if narrowedDifference(append(slices.Clone(normalized), narrowed.main), narrowed) == "" {
			t.Errorf("the comparison finds the pass's statements with main's text of %s sent no more, so it does not count that read", narrowed.read)
		}
	}
}

// narrowedDifference is "" where sent holds no statement of main's text of narrowed, and else a
// line naming how many times it does.
func narrowedDifference(sent []string, narrowed narrowedRead) string {
	if still := occurrences(sent, narrowed.main); still != 0 {
		return fmt.Sprintf("%s: main's statement still sent %d times: %s", narrowed.read, still, narrowed.main)
	}
	return ""
}

// rewrittenDifference is how often sent holds each rewritten read against how often recorded holds
// main's text of it, "" where every count agrees: this head's text sent as many times as recorded
// holds main's, and main's text not sent at all. A read recorded holds no statement of is named as
// well, since its count of zero is no recording of main's pass to compare a head with.
func rewrittenDifference(sent, recorded []string, mains map[string]string) string {
	var lines []string
	for _, read := range rewrittenReads {
		main := normalizedSQL(mains[read.mainFile])
		was := occurrences(recorded, main)
		if was == 0 {
			lines = append(lines, fmt.Sprintf("%s: the recording holds no statement of main's text of it (%s), so it is no recording of every statement main's pass sent",
				read.read, read.mainFile))
			continue
		}
		if head := occurrences(sent, read.head); head != was {
			lines = append(lines, fmt.Sprintf("%s: sent %d times, main sent it %d times: %s", read.read, head, was, read.head))
		}
		if still := occurrences(sent, main); still != 0 {
			lines = append(lines, fmt.Sprintf("%s: main's text of it (%s) still sent %d times: %s", read.read, read.mainFile, still, main))
		}
	}
	return strings.Join(lines, "\n")
}

// occurrences is how many of statements are statement.
func occurrences(statements []string, statement string) int {
	count := 0
	for _, one := range statements {
		if one == statement {
			count++
		}
	}
	return count
}

// normalizedSQL is a statement with each run of whitespace one space and none at either end.
func normalizedSQL(statement string) string {
	return strings.Join(strings.Fields(statement), " ")
}

// statementsWithout is statements, sorted, with every occurrence of each of taken left out.
func statementsWithout(statements, taken []string) []string {
	rest := []string{}
	for _, statement := range statements {
		if !slices.Contains(taken, statement) {
			rest = append(rest, statement)
		}
	}
	slices.Sort(rest)
	return rest
}

// statementsDifference is how got and want differ as multisets of statements, "" where they do
// not: each statement one holds more often than the other, with both counts.
func statementsDifference(got, want []string) string {
	count := func(statements []string) map[string]int {
		counted := map[string]int{}
		for _, statement := range statements {
			counted[statement]++
		}
		return counted
	}
	gotCounts, wantCounts := count(got), count(want)
	keys := map[string]bool{}
	for statement := range gotCounts {
		keys[statement] = true
	}
	for statement := range wantCounts {
		keys[statement] = true
	}
	var lines []string
	for _, statement := range slices.Sorted(maps.Keys(keys)) {
		if gotCounts[statement] != wantCounts[statement] {
			lines = append(lines, fmt.Sprintf("sent %d times, main sent %d: %s", gotCounts[statement], wantCounts[statement], statement))
		}
	}
	return strings.Join(lines, "\n")
}

// passesDifference is how the rows after got's passes differ from want's, "" where they do not:
// a missing or an extra pass, and each pass's missing, extra and changed rows (rowsDifference).
func passesDifference(got, want []passTables) string {
	var lines []string
	if len(got) != len(want) {
		lines = append(lines, fmt.Sprintf("%d passes, main's file holds %d", len(got), len(want)))
	}
	for index := range min(len(got), len(want)) {
		if got[index].Pass != want[index].Pass {
			lines = append(lines, fmt.Sprintf("pass %d is the %s pass, main's file's is the %s pass", index, got[index].Pass, want[index].Pass))
			continue
		}
		lines = append(lines, rowsDifference(got[index].Pass+" pass, issue_facts", got[index].Facts, want[index].Facts)...)
		lines = append(lines, rowsDifference(got[index].Pass+" pass, issue_filings", got[index].Filings, want[index].Filings)...)
	}
	return strings.Join(lines, "\n")
}

var ownerColumns = []string{"copied_owner_required", "copied_parties", "copied_project_keys", "target_owner_required", "target_parties", "target_project_keys"}

// rowsDifference is how the rows got and want differ, each row known by its project and issue: a
// row one holds and the other does not, and each column of a row both hold where the two differ. A
// column that main's row lacks may stand in got where it says whose row it is.
func rowsDifference(what string, got, want []json.RawMessage) []string {
	byKey := func(rows []json.RawMessage) (map[string]map[string]json.RawMessage, []string, error) {
		keyed := map[string]map[string]json.RawMessage{}
		var order []string
		for _, row := range rows {
			var columns map[string]json.RawMessage
			if err := json.Unmarshal(row, &columns); err != nil {
				return nil, nil, fmt.Errorf("%s: a row that is no JSON object: %s", what, row)
			}
			var project, issue string
			_ = json.Unmarshal(columns["project_key"], &project)
			_ = json.Unmarshal(columns["issue_key"], &issue)
			key := project + "/" + issue
			keyed[key] = columns
			order = append(order, key)
		}
		return keyed, order, nil
	}
	gotRows, gotOrder, err := byKey(got)
	if err != nil {
		return []string{err.Error()}
	}
	wantRows, wantOrder, err := byKey(want)
	if err != nil {
		return []string{err.Error()}
	}
	var lines []string
	for _, key := range wantOrder {
		if _, held := gotRows[key]; !held {
			lines = append(lines, fmt.Sprintf("%s: no row of %s, which main wrote", what, key))
		}
	}
	for _, key := range gotOrder {
		columns, held := wantRows[key]
		if !held {
			lines = append(lines, fmt.Sprintf("%s: a row of %s, which main did not write", what, key))
			continue
		}
		for _, column := range slices.Sorted(maps.Keys(columns)) {
			if value, held := gotRows[key][column]; !held || !bytes.Equal(value, columns[column]) {
				lines = append(lines, fmt.Sprintf("%s: %s's %s is %s, main's is %s", what, key, column, value, columns[column]))
			}
		}
		for column, value := range gotRows[key] {
			if _, held := columns[column]; !held && !slices.Contains(ownerColumns, column) {
				lines = append(lines, fmt.Sprintf("%s: %s has the column %s (%s), which main's row lacks", what, key, column, value))
			}
		}
	}
	if len(lines) == 0 && !slices.Equal(gotOrder, wantOrder) {
		lines = append(lines, fmt.Sprintf("%s: the rows come in the order %v, main's in %v", what, gotOrder, wantOrder))
	}
	return lines
}

// readMainPass is mainPassFile, which the test fails without.
func readMainPass(t *testing.T) mainPass {
	t.Helper()
	raw, err := os.ReadFile(mainPassFile)
	if err != nil {
		t.Fatalf("read main's pass (record it as this file's header says): %v", err)
	}
	var pass mainPass
	if err := json.Unmarshal(raw, &pass); err != nil {
		t.Fatalf("decode %s: %v", mainPassFile, err)
	}
	if pass.Commit != mainPassCommit {
		t.Fatalf("%s was recorded at %q, want %s", mainPassFile, pass.Commit, mainPassCommit)
	}
	return pass
}

// recordMainPassPart writes one test's part of mainPassFile, set, over what the file already
// holds, so the two tests of a recording each write their own part of one file whichever runs
// first.
func recordMainPassPart(t *testing.T, set func(pass *mainPass)) {
	t.Helper()
	var pass mainPass
	raw, err := os.ReadFile(mainPassFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		t.Fatalf("read %s: %v", mainPassFile, err)
	default:
		if err := json.Unmarshal(raw, &pass); err != nil {
			t.Fatalf("decode %s: %v", mainPassFile, err)
		}
	}
	set(&pass)
	pass.Commit = mainPassCommit
	encoded, err := encodeMainPass(pass)
	if err != nil {
		t.Fatalf("encode %s: %v", mainPassFile, err)
	}
	if err := os.MkdirAll(filepath.Dir(mainPassFile), 0o755); err != nil {
		t.Fatalf("make %s: %v", filepath.Dir(mainPassFile), err)
	}
	if err := os.WriteFile(mainPassFile, encoded, 0o644); err != nil {
		t.Fatalf("write %s: %v", mainPassFile, err)
	}
	t.Logf("recorded %s at %s", mainPassFile, mainPassCommit)
}

// encodeMainPass is pass as mainPassFile holds it: indented, with each row and each statement on a
// line of its own and nothing escaped for HTML, so a change of one row is a change of one line.
func encodeMainPass(pass mainPass) ([]byte, error) {
	var out bytes.Buffer
	value := func(v any) error {
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(v); err != nil {
			return err
		}
		out.Write(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))
		return nil
	}
	list := func(indent string, items []any) error {
		if len(items) == 0 {
			out.WriteString("[]")
			return nil
		}
		out.WriteString("[\n")
		for index, item := range items {
			out.WriteString(indent + "  ")
			if err := value(item); err != nil {
				return err
			}
			if index < len(items)-1 {
				out.WriteString(",")
			}
			out.WriteString("\n")
		}
		out.WriteString(indent + "]")
		return nil
	}
	rows := func(raw []json.RawMessage) []any {
		items := make([]any, len(raw))
		for index, row := range raw {
			items[index] = row
		}
		return items
	}
	out.WriteString("{\n  \"commit\": ")
	if err := value(pass.Commit); err != nil {
		return nil, err
	}
	out.WriteString(",\n  \"passes\": ")
	if len(pass.Passes) == 0 {
		out.WriteString("[]")
	} else {
		out.WriteString("[\n")
		for index, tables := range pass.Passes {
			out.WriteString("    {\n      \"pass\": ")
			if err := value(tables.Pass); err != nil {
				return nil, err
			}
			out.WriteString(",\n      \"issue_facts\": ")
			if err := list("      ", rows(tables.Facts)); err != nil {
				return nil, err
			}
			out.WriteString(",\n      \"issue_filings\": ")
			if err := list("      ", rows(tables.Filings)); err != nil {
				return nil, err
			}
			out.WriteString("\n    }")
			if index < len(pass.Passes)-1 {
				out.WriteString(",")
			}
			out.WriteString("\n")
		}
		out.WriteString("  ]")
	}
	out.WriteString(",\n  \"statements\": ")
	statements := make([]any, len(pass.Statements))
	for index, statement := range pass.Statements {
		statements[index] = statement
	}
	if err := list("  ", statements); err != nil {
		return nil, err
	}
	out.WriteString("\n}\n")
	return out.Bytes(), nil
}
