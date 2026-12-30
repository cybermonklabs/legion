package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	launchServerCommit     = "6cd87d86a1963d2cdb59dd6123519aabec83340e"
	launchReaderSum        = "e0ceab8f7da7085a1d4f753eb4e6fce8bfdfda7d289f27d3c21a9c1c0aa8bfe9"
	launchMigrationVersion = 20261225214125
	launchMigrationSum     = "9fd035425204670d5abc4a0b7c021a495fe7ddb5083c3561b7ca4814a917e860"

	launchTrigger  = "workflow_run_launch_team_lifecycle"
	launchForm     = "newest-event-at-or-below/1"
	launchMultiple = 3
	launchFirstID  = 10_000

	launchEligible = "eligible"
	launchRefused  = "refused"
	launchNoTeam   = "no team"
)

// launchReader is the SQL text of requireUnstoppedTaskLaunch at launchServerCommit
// (internal/dispatch/api/workflow_tasks.go), byte for byte: the server gives a worker a launch only
// where it answers true. Its Go code is out of this module's reach, and launchReaderSum holds the
// text to that commit's.
const launchReader = `
		with lifecycle as (
			select id, seq, stops_work from workflow_task_issue_lifecycle where issue_key = $4
			union all
			select id, seq, true from events where issue_key = $4 and
				(type = 'issue.stopped' or type = 'issue.closed' and payload #>> '{close,disposition}' = 'cancelled')
		)
		select (team.closed_at is not null or coalesce((select not stops_work from lifecycle order by seq desc limit 1), true))
			and (l.launch is null or (l.team_lifecycle_event_id is not null
				and not exists (select 1 from lifecycle where stops_work and id > l.team_lifecycle_event_id)))
		from issues team left join workflow_run_launches l on l.issue_key = $1 and l.run_id = $2 and l.launch = $3
		where team.key = $4`

// launchCase is one issue's launches and what happened around them. The steps are the team's, in
// order: work, stop and resume append its events, bind makes a launch, whose boundary the server's
// own trigger computes, old gives the newest launch a number that was drawn and that no event
// holds, and below gives it one below every event. A step after "own " is the launch's own issue's.
// want is the reader's answer for each launch.
type launchCase struct {
	name  string
	team  string
	steps string
	want  []string
}

var launchCases = []launchCase{
	{name: "an event of the team, with a later event", steps: "work,resume,bind,work", want: []string{launchEligible}},
	{name: "a stop after the launch, then a resume", steps: "work,bind,stop,resume", want: []string{launchRefused}},
	{name: "a stop and a resume before the launch", steps: "work,stop,resume,bind,work", want: []string{launchEligible}},
	{name: "null, bound while the team was stopped", steps: "work,stop,bind,resume", want: []string{launchRefused}},
	{name: "0, bound before the team had an event", steps: "bind,work", want: []string{launchEligible}},
	{name: "0, with a stop and a resume after it", steps: "bind,stop,resume", want: []string{launchRefused}},
	{name: "an old number without an event, with a stop before it", steps: "work,stop,resume,bind,old,work", want: []string{launchEligible}},
	{name: "an old number without an event, with a stop after it", steps: "work,bind,old,stop,resume", want: []string{launchRefused}},
	{name: "an old number before the team's first event", steps: "bind,old,stop,resume", want: []string{launchRefused}},
	{name: "a number below every event", steps: "work,bind,below,work", want: []string{launchEligible}},
	{name: "a number below every event, with a stop after it", steps: "work,bind,below,stop,resume", want: []string{launchRefused}},
	{name: "a team outside, whose launch's own issue stopped", team: "OUT-1", steps: "work,bind,own stop,own resume,work", want: []string{launchEligible}},
	{name: "a team outside, stopped between two launches", team: "OUT-2", steps: "work,bind,stop,resume,bind,work", want: []string{launchRefused, launchEligible}},
	{name: "a team outside that the database does not hold", team: "GONE-1", steps: "bind,old", want: []string{launchNoTeam}},
	{name: "an old number above every event", steps: "work,stop,resume,bind,old", want: []string{launchEligible}},
}

type sourceLaunch struct {
	name, issue, run string
	number           int
	boundary         *int64
	want             string
}

type sourceEvent struct {
	id    int64
	owner string
	seq   int
}

type launchSource struct {
	launches []sourceLaunch
	events   []sourceEvent
	spans    map[string]int
}

func (s launchSource) replicaOf(t *testing.T, key string, r int) string {
	t.Helper()
	project, number, _ := strings.Cut(key, "-")
	n, err := strconv.Atoi(number)
	if err != nil || s.spans[project] == 0 {
		t.Fatalf("%q is no issue key of the source", key)
	}
	return fmt.Sprintf("%s-%d", project, n+r*s.spans[project])
}

// boundaryOf says what a launch's boundary means in replica r: the replica of the newest event of
// the source at or below it.
func (s launchSource) boundaryOf(t *testing.T, launch sourceLaunch, r int) string {
	t.Helper()
	switch {
	case launch.boundary == nil:
		return "none"
	case r == 0:
		return "number " + strconv.FormatInt(*launch.boundary, 10)
	case *launch.boundary == 0:
		return "number 0"
	}
	var newest *sourceEvent
	for i := range s.events {
		if s.events[i].id <= *launch.boundary {
			newest = &s.events[i]
		}
	}
	if newest == nil {
		return "number 0"
	}
	return fmt.Sprintf("event %d of %s", newest.seq, s.replicaOf(t, newest.owner, r))
}

func launchExec(t *testing.T, db *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%v\n%s", err, sql)
	}
}

// ruleTaskTables gives the tables that name a launch's team a rule where copyRules has none, so
// that a replica's attempt names the replica of its team.
var ruleTaskTables = sync.OnceFunc(func() {
	for table, rule := range map[string]copyTableRule{
		"workflow_task_slots":    {Table: copyRuleReplicate, IssueKeyCol: "issue_key"},
		"workflow_task_attempts": {Table: copyRuleReplicate, IssueKeyCol: "issue_key", IDCols: []string{"task"}},
	} {
		if _, ruled := copyRules[table]; !ruled {
			copyRules[table] = rule
		}
	}
})

// openLaunchSource writes launchCases into the newer server's own migrated database, whose trigger
// and view are launchServerCommit's by the checksum it recorded, and holds the reader's answers for
// the source to the cases'.
func openLaunchSource(t *testing.T) (*store.Store, launchSource) {
	t.Helper()
	ruleTaskTables()
	if sum := sha256.Sum256([]byte(launchReader)); hex.EncodeToString(sum[:]) != launchReaderSum {
		t.Fatalf("launchReader is not the text of requireUnstoppedTaskLaunch at %s: its sha256 is %x, want %s", launchServerCommit, sum, launchReaderSum)
	}
	db := openFillCompatibilityDatabase(t, "f860341")
	db.Pool.Reset()
	var applied string
	if err := db.Pool.QueryRow(t.Context(), `select applied_checksum from schema_migrations where version = $1`, launchMigrationVersion).Scan(&applied); err != nil || applied != launchMigrationSum {
		t.Fatalf("the database ran migration %d with the checksum %q (%v), want %s, the file's at %s", launchMigrationVersion, applied, err, launchMigrationSum, launchServerCommit)
	}
	launchExec(t, db, `select setval('events_id_seq', $1)`, launchFirstID)
	launchExec(t, db, `insert into projects (key, name, default_assignee) values ('CUT', 'Launches', 'fixture@example.invalid'), ('OUT', 'Teams', 'fixture@example.invalid')`)
	launchExec(t, db, `insert into issues (key, project_key, number, title, created_by, rank)
		select p.key || '-' || n, p.key, n, 'Harbour crane ' || n, '{"kind":"user","id":"fixture@example.invalid"}', lpad(n::text, 8, '0')
		from (values ('CUT', $1::integer), ('OUT', 2)) p (key, issues) cross join lateral generate_series(1, p.issues) n`, len(launchCases))

	var source launchSource
	for i, c := range launchCases {
		source.launches = append(source.launches, writeLaunchCase(t, db, c, i+1)...)
	}
	for i := range source.launches {
		launch := &source.launches[i]
		if err := db.Pool.QueryRow(t.Context(), `select team_lifecycle_event_id from workflow_run_launches
			where issue_key = $1 and run_id = $2::uuid and launch = $3`, launch.issue, launch.run, launch.number).Scan(&launch.boundary); err != nil {
			t.Fatalf("read the boundary of %s: %v", launch.name, err)
		}
	}
	rows, err := db.Pool.Query(t.Context(), `select id, issue_key, seq from events order by id`)
	if err != nil {
		t.Fatal(err)
	}
	if source.events, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (sourceEvent, error) {
		var e sourceEvent
		return e, row.Scan(&e.id, &e.owner, &e.seq)
	}); err != nil {
		t.Fatal(err)
	}
	source.spans = map[string]int{}
	rows, err = db.Pool.Query(t.Context(), `select p.key, `+copyProjectNP+` from projects p left join issues i on i.project_key = p.key group by p.key`)
	if err != nil {
		t.Fatal(err)
	}
	var project string
	var span int
	if _, err := pgx.ForEachRow(rows, []any{&project, &span}, func() error {
		source.spans[project] = span
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, failures := range launchFailures(t, db, source, 0) {
		t.Fatalf("premise: the source's launch of %q: %s", name, strings.Join(failures, "; "))
	}
	return db, source
}

func writeLaunchCase(t *testing.T, db *store.Store, c launchCase, n int) []sourceLaunch {
	t.Helper()
	issue, run := fmt.Sprintf("CUT-%d", n), fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
	team, task := issue, "{}"
	if c.team != "" {
		team, task = c.team, fmt.Sprintf(`{"team_issue": %q}`, c.team)
	}
	launchExec(t, db, `insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, 'build', 'build')`, issue)
	launchExec(t, db, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at)
		values ($1, $2::uuid, 'build', 'build', $2::uuid, 'CUT', 'plan', 1, $3::jsonb, '2026-12-01T01:02:03Z')`, issue, run, task)
	var launches []sourceLaunch
	for _, step := range strings.Split(c.steps, ",") {
		owner := team
		if own, ok := strings.CutPrefix(step, "own "); ok {
			owner, step = issue, own
		}
		switch step {
		case "work":
			appendLaunchEvent(t, db, owner, "comment.created", "")
		case "stop":
			appendLaunchEvent(t, db, owner, "issue.updated", "backlog")
		case "resume":
			appendLaunchEvent(t, db, owner, "issue.updated", "todo")
		case "bind":
			number := len(launches) + 1
			insertLaunch(t, db, issue, run, number)
			launches = append(launches, sourceLaunch{name: c.name, issue: issue, run: run, number: number, want: c.want[number-1]})
		case "old":
			launchExec(t, db, `update workflow_run_launches set team_lifecycle_event_id = nextval('events_id_seq') where issue_key = $1 and launch = $2`, issue, len(launches))
		case "below":
			launchExec(t, db, `update workflow_run_launches set team_lifecycle_event_id = 1 where issue_key = $1 and launch = $2`, issue, len(launches))
		default:
			t.Fatalf("the case %q names an unknown step %q", c.name, step)
		}
	}
	return launches
}

// appendLaunchEvent appends an event as the server does: it locks the issue's row, the insert draws
// the id and the same statement moves last_seq. A status makes it a person's status change, which
// workflow_task_issue_lifecycle reads.
func appendLaunchEvent(t *testing.T, db *store.Store, issue, kind, status string) int64 {
	t.Helper()
	var id int64
	if err := db.Pool.QueryRow(t.Context(), `
		with owner as (select key, last_seq from issues where key = $1 for no key update),
		appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select key, last_seq + 1, $2, '{"kind":"user","id":"fixture@example.invalid"}',
				case when $3 = '' then jsonb_build_object('key', key)
					else jsonb_build_object('key', key, 'status', $3::text, 'changed', jsonb_build_array('status')) end, false
			from owner
			returning id, seq)
		update issues set last_seq = appended.seq from appended where issues.key = $1
		returning appended.id`, issue, kind, status).Scan(&id); err != nil {
		t.Fatalf("append %s %q to %s: %v", kind, status, issue, err)
	}
	return id
}

func insertLaunch(t *testing.T, db *store.Store, issue, run string, number int) {
	t.Helper()
	launchExec(t, db, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ($1, $2::uuid, $3, 'build', 'implementer', 0, 1, 'ses_' || $1, md5($1 || ' ' || $3::bigint)::uuid)`, issue, run, number)
}

const launchBoundaryMeaning = `case when l.team_lifecycle_event_id is null then 'none'
	when e.id is null then 'number ' || l.team_lifecycle_event_id
	else 'event ' || e.seq || ' of ' || e.issue_key end`

// launchFailures reads each launch of replica 0, the source, to replica upto, and answers by case
// what its boundary means and what the server's reader answers where either is not the source's.
// The reader takes the team from the launch's own attempt, as the server does.
func launchFailures(t *testing.T, db *store.Store, source launchSource, upto int) map[string][]string {
	t.Helper()
	failures := map[string][]string{}
	for r := range upto + 1 {
		meaning := launchBoundaryMeaning
		if r == 0 {
			meaning = `coalesce('number ' || l.team_lifecycle_event_id, 'none')`
		}
		for _, launch := range source.launches {
			key := launch.issue
			if r > 0 {
				key = source.replicaOf(t, launch.issue, r)
			}
			failed := func(format string, args ...any) {
				failures[launch.name] = append(failures[launch.name], fmt.Sprintf("replica %d, launch %d of %s: ", r, launch.number, key)+fmt.Sprintf(format, args...))
			}
			var boundary, team string
			err := db.Pool.QueryRow(t.Context(), `select `+meaning+`, coalesce(nullif(a.task ->> 'team_issue', ''), l.issue_key)
				from workflow_run_launches l join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id
				left join events e on e.id = l.team_lifecycle_event_id
				where l.issue_key = $1 and l.run_id = $2::uuid and l.launch = $3`, key, launch.run, launch.number).Scan(&boundary, &team)
			if errors.Is(err, pgx.ErrNoRows) {
				failed("no launch with its attempt")
				continue
			}
			if err != nil {
				t.Fatalf("read launch %d of %s: %v", launch.number, key, err)
			}
			if want := source.boundaryOf(t, launch, r); boundary != want {
				failed("the boundary is %s, want %s", boundary, want)
			}
			if answer := readLaunch(t, db, key, launch.run, launch.number, team); answer != launch.want {
				failed("the reader answers %s, want %s", answer, launch.want)
			}
		}
	}
	return failures
}

func readLaunch(t *testing.T, db *store.Store, issue, run string, number int, team string) string {
	t.Helper()
	var eligible bool
	err := db.Pool.QueryRow(t.Context(), launchReader, issue, run, number, team).Scan(&eligible)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return launchNoTeam
	case err != nil:
		t.Fatalf("read launch %d of %s for the team %s: %v", number, issue, team, err)
	case eligible:
		return launchEligible
	}
	return launchRefused
}

// multiplyLaunches multiplies the source as a copy of an image-migrated database is, resuming from
// what an earlier call recorded. It does not call copyDatabase, which refuses a schema whose every
// table has no rule yet.
func multiplyLaunches(t *testing.T, db *store.Store, opts copyOptions) error {
	t.Helper()
	ctx := t.Context()
	opts.ImageMigrated = true
	progress := copyProgress{pool: db.Pool, copyID: "launches"}
	if err := progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	rec, err := progress.savedRecord(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		now := time.Now().UTC()
		rec = &copyRecord{CopyID: progress.copyID, ImageMigrated: true, Multiple: launchMultiple, StartedAt: now,
			Clone: copyClone{RecoveryPoint: now}, Source: copySource{Kind: copySourceSeed}}
		if err := progress.mark(ctx, db.Pool, copyStepCensus, "", 0, rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := saveOwedQueues(ctx, db.Pool, progress, false); err != nil {
		t.Fatal(err)
	}
	return multiplyCopy(ctx, db, rec, opts, progress)
}

func stopLaunches(t *testing.T, db *store.Store, opts copyOptions) {
	t.Helper()
	if err := multiplyLaunches(t, db, opts); !errors.Is(err, errCopyStopped) {
		t.Fatalf("the multiply ended with %v, want it stopped after %d steps", err, opts.StopAfterSteps)
	}
}

func stopLaunchesAtThePause(t *testing.T, db *store.Store) {
	t.Helper()
	if err := (copyProgress{pool: db.Pool}).ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	launchExec(t, db, `alter table public.loadtest_copy_progress add constraint loadtest_stop check (step not in ('replicate', 'replicate shard'))`)
	if err := multiplyLaunches(t, db, copyOptions{}); err == nil || !strings.Contains(err.Error(), "loadtest_stop") {
		t.Fatalf("the multiply ended with %v, want it stopped at its first replicated table", err)
	}
	launchExec(t, db, `alter table public.loadtest_copy_progress drop constraint loadtest_stop`)
}

// launchSteps counts the steps of a multiply up to the end of the last of tables in replica r.
func launchSteps(t *testing.T, db *store.Store, r int, tables ...string) int {
	t.Helper()
	meta, err := loadCopyTableMeta(t.Context(), db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	order, _ := copyReplicatedTables(meta)
	last := 0
	for _, table := range tables {
		at := slices.Index(order, table)
		if at < 0 {
			t.Fatalf("the multiply writes no %s", table)
		}
		last = max(last, at)
	}
	return (r-1)*(len(order)+len(copyBulkWrites)) + last + 1
}

func launchTriggerMode(t *testing.T, db *store.Store) string {
	t.Helper()
	var mode string
	if err := db.Pool.QueryRow(t.Context(), `select tgenabled::text from pg_trigger where tgname = $1`, launchTrigger).Scan(&mode); err != nil {
		t.Fatalf("read the mode of %s: %v", launchTrigger, err)
	}
	return mode
}

// TestEachReplicaLaunchKeepsItsTeamsBoundary multiplies launchCases and holds each replica's
// boundary to the replica of the newest event of the source at or below the source's, and the
// server's answer for each replica to its answer for the source. No event at or below a boundary
// gives 0, since the server then answers for the source by the team's stops alone, each of which is
// above the boundary, and so it does for a replica at 0. The trigger that computes a boundary has
// the mode it had, and a launch made on the copy takes its team's newest event.
func TestEachReplicaLaunchKeepsItsTeamsBoundary(t *testing.T) {
	t.Parallel()
	db, source := openLaunchSource(t)
	launchExec(t, db, `alter table workflow_run_launches enable always trigger `+launchTrigger)
	if err := multiplyLaunches(t, db, copyOptions{}); err != nil {
		t.Fatalf("the multiply: %v", err)
	}
	failures := launchFailures(t, db, source, launchMultiple-1)
	for _, c := range launchCases {
		t.Run(c.name, func(t *testing.T) {
			for _, failure := range failures[c.name] {
				t.Error(failure)
			}
		})
	}
	if mode := launchTriggerMode(t, db); mode != "A" {
		t.Errorf("after the multiply %s has the mode %s, want A, the source's", launchTrigger, mode)
	}
	var made, marked int
	if err := db.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where record ->> 'event_boundaries' = $1)
		from public.loadtest_copy_progress
		where step in ('maps', 'pause triggers') or step = 'replicate' and split_part(table_name, '#', 1) = 'workflow_run_launches'`, launchForm).Scan(&made, &marked); err != nil {
		t.Fatal(err)
	}
	if made != 2+launchMultiple-1 || marked != made {
		t.Errorf("%d of the %d rows of the multiply's maps, pause and launches name the form of their boundaries, want each of %d", marked, made, 2+launchMultiple-1)
	}
	t.Run("a new launch on the copy", func(t *testing.T) {
		launch := source.launches[1]
		key := source.replicaOf(t, launch.issue, launchMultiple-1)
		newest := appendLaunchEvent(t, db, key, "comment.created", "")
		insertLaunch(t, db, key, launch.run, 2)
		var boundary *int64
		if err := db.Pool.QueryRow(t.Context(), `select team_lifecycle_event_id from workflow_run_launches where issue_key = $1 and launch = 2`, key).Scan(&boundary); err != nil {
			t.Fatal(err)
		}
		if boundary == nil || *boundary != newest {
			t.Errorf("a new launch of %s has the boundary %v, want its team's newest event %d", key, boundary, newest)
		}
		if answer := readLaunch(t, db, key, launch.run, 2, key); answer != launchEligible {
			t.Errorf("the reader answers %s for a new launch of %s, want %s", answer, key, launchEligible)
		}
	})
}

func launchRows(t *testing.T, db *store.Store) []string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select (to_jsonb(l) - 'team_lifecycle_event_id')::text || ' ' || `+launchBoundaryMeaning+`
		from workflow_run_launches l left join events e on e.id = l.team_lifecycle_event_id order by l.issue_key, l.run_id, l.launch`)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// TestAResumedMultiplyKeepsTheLaunchBoundaries stops a multiply as soon as its pause is committed,
// one after the first table of replica 1 and one right after replica 1's launches, resumes each, and
// holds the launches to those of a multiply that did not stop, each boundary by the event it names.
func TestAResumedMultiplyKeepsTheLaunchBoundaries(t *testing.T) {
	t.Parallel()
	whole, source := openLaunchSource(t)
	if err := multiplyLaunches(t, whole, copyOptions{}); err != nil {
		t.Fatalf("the multiply: %v", err)
	}
	want := launchRows(t, whole)
	if len(want) != launchMultiple*len(source.launches) {
		t.Fatalf("the multiply holds %d launches, want %d", len(want), launchMultiple*len(source.launches))
	}
	for _, stop := range []struct {
		name     string
		steps    func(*testing.T, *store.Store) int
		launches int
	}{
		{"stopped at the pause", func(*testing.T, *store.Store) int { return 0 }, 0},
		{"stopped after the pause", func(*testing.T, *store.Store) int { return 1 }, 0},
		{"stopped after the launches", func(t *testing.T, db *store.Store) int { return launchSteps(t, db, 1, "workflow_run_launches") }, 1},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			db, source := openLaunchSource(t)
			if steps := stop.steps(t, db); steps > 0 {
				stopLaunches(t, db, copyOptions{StopAfterSteps: steps})
			} else {
				stopLaunchesAtThePause(t, db)
			}
			var written int
			if err := db.Pool.QueryRow(t.Context(), `select count(*) from public.loadtest_copy_progress where step = 'replicate' and table_name = 'workflow_run_launches'`).Scan(&written); err != nil {
				t.Fatal(err)
			}
			if mode := launchTriggerMode(t, db); mode != "D" || written != stop.launches {
				t.Errorf("the stopped multiply left %s in the mode %s with the launches of %d replicas written, want D and %d", launchTrigger, mode, written, stop.launches)
			}
			if err := multiplyLaunches(t, db, copyOptions{}); err != nil {
				t.Fatalf("the resumed multiply: %v", err)
			}
			if got := launchRows(t, db); !slices.Equal(got, want) {
				t.Errorf("the resumed multiply's launches differ from a whole one's:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			for name, failures := range launchFailures(t, db, source, launchMultiple-1) {
				t.Errorf("%s: %s", name, strings.Join(failures, "; "))
			}
			if mode := launchTriggerMode(t, db); mode != "O" {
				t.Errorf("after the resumed multiply %s has the mode %s, want O, the source's", launchTrigger, mode)
			}
		})
	}
}

// TestAResumeRefusesAStepMadeWithoutTheBoundaries stops a multiply after replica 1's launches and
// writes a step's row as a multiply that keeps no boundaries does, its record empty, or as one that
// keeps them in another form: the resume refuses, names the step, and leaves the copy as it was.
// With each row as this multiply wrote it, the resume runs to its end.
func TestAResumeRefusesAStepMadeWithoutTheBoundaries(t *testing.T) {
	t.Parallel()
	db, _ := openLaunchSource(t)
	stopLaunches(t, db, copyOptions{StopAfterSteps: launchSteps(t, db, 1, "workflow_run_launches")})
	launchExec(t, db, `create table public.loadtest_kept_progress as table public.loadtest_copy_progress`)
	state := func(t *testing.T) string {
		t.Helper()
		var now string
		if err := db.Pool.QueryRow(t.Context(), `select concat_ws(' ',
			(select md5(string_agg(p::text, '|' order by p::text)) from public.loadtest_copy_progress p),
			(select md5(string_agg(l::text, '|' order by l::text)) from workflow_run_launches l),
			(select count(*) from events), (select count(*) from issues), (select last_value from events_id_seq),
			(select string_agg(tgname || tgenabled::text, ' ' order by tgname) from pg_trigger where tgenabled = 'D'))`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}
	const empty = `update public.loadtest_copy_progress set record = null where step = `
	for _, c := range []struct{ name, row, want string }{
		{"the maps", empty + `'maps'`, "step maps "},
		{"the pause", empty + `'pause triggers'`, "step pause triggers "},
		{"the launches", empty + `'replicate' and table_name = 'workflow_run_launches'`, "step replicate of workflow_run_launches, replica 1 "},
		{"a shard of the launches", `insert into public.loadtest_copy_progress (copy_id, step, table_name, replica) values ('launches', 'replicate shard', 'workflow_run_launches#4', 2)`,
			"step replicate shard of workflow_run_launches#4, replica 2 "},
		{"another form", `update public.loadtest_copy_progress set record = '{"event_boundaries": "another/1"}' where step = 'maps'`, "step maps "},
	} {
		t.Run(c.name, func(t *testing.T) {
			launchExec(t, db, c.row)
			before := state(t)
			err := multiplyLaunches(t, db, copyOptions{StopAfterSteps: 1})
			if err == nil || errors.Is(err, errCopyStopped) || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "copy the dump again from its start") {
				t.Errorf("the resume ended with %v, want a refusal that names the %sand asks for a fresh copy", err, c.want)
			}
			if after := state(t); after != before {
				t.Errorf("the refused resume changed the copy from\n%s\nto\n%s", before, after)
			}
			launchExec(t, db, `truncate public.loadtest_copy_progress`)
			launchExec(t, db, `insert into public.loadtest_copy_progress table public.loadtest_kept_progress`)
		})
	}
	if err := multiplyLaunches(t, db, copyOptions{}); err != nil {
		t.Errorf("the resume of this multiply's own steps ended with %v", err)
	}
}

// TestTheLaunchBoundaryNeedsThePauseAndTheMapping takes one half of the repair away between a
// multiply's pause and its launches, and holds launchFailures to finding each case that needs that
// half: without the pause the trigger dates a replica's launch by the events its team holds by then,
// which are none; a number left as it is stands below every replica event; and a map of references
// leaves an old number so. The trigger is on again only once a replica's issues are written, since a
// resume refuses to begin with it on.
func TestTheLaunchBoundaryNeedsThePauseAndTheMapping(t *testing.T) {
	t.Parallel()
	const mapping = `create or replace function loadtest_copy.evbound(bound bigint, rr integer) returns bigint language sql stable as `
	for _, half := range []struct {
		name, damage string
		wrong        map[string]string
		right        []string
	}{
		{"the mapping without the pause", `create function public.loadtest_unpause() returns trigger language plpgsql as $$
			begin alter table public.workflow_run_launches enable trigger ` + launchTrigger + `; return null; end $$;
			create trigger loadtest_unpause after insert on public.issues for each statement execute function public.loadtest_unpause()`, map[string]string{
			"an event of the team, with a later event": "the boundary is number 0, want event 2",
			"a stop and a resume before the launch":    "the reader answers refused",
			"null, bound while the team was stopped":   "the boundary is number 0, want none",
		}, nil},
		{"the pause without the mapping", mapping + `'select $1'`, map[string]string{
			"an event of the team, with a later event": "the boundary is event 2 of CUT-1,",
			"a stop and a resume before the launch":    "the reader answers refused",
		}, []string{"null, bound while the team was stopped"}},
		{"the pause with the map of references", mapping + `'select loadtest_copy.ev($1, $2)'`, map[string]string{
			"an old number without an event, with a stop before it": "the reader answers refused",
			"an old number above every event":                       "the reader answers refused",
		}, []string{"an event of the team, with a later event", "a stop after the launch, then a resume", "a stop and a resume before the launch"}},
	} {
		t.Run(half.name, func(t *testing.T) {
			t.Parallel()
			db, source := openLaunchSource(t)
			stopLaunches(t, db, copyOptions{StopAfterSteps: 1})
			launchExec(t, db, half.damage)
			stopLaunches(t, db, copyOptions{StopAfterSteps: launchSteps(t, db, launchMultiple-1, "events", "workflow_run_launches", "workflow_task_attempts") - 1})
			failures := launchFailures(t, db, source, launchMultiple-1)
			for name, want := range half.wrong {
				if !strings.Contains(strings.Join(failures[name], "; "), want) {
					t.Errorf("%s: %q, want a failure that says %q", name, failures[name], want)
				}
			}
			for _, name := range half.right {
				if len(failures[name]) > 0 {
					t.Errorf("%s: %q, want no failure", name, failures[name])
				}
			}
		})
	}
}

// TestASchemaWithoutTheBoundaryIsMultipliedAsBefore multiplies launches in the database of a server
// whose launches have neither the boundary nor its trigger: the multiply pauses the triggers it
// pauses without them, records its maps, its pause and its launches with nothing beside, resumes
// from them, and each replica holds its source's launch.
func TestASchemaWithoutTheBoundaryIsMultipliedAsBefore(t *testing.T) {
	t.Parallel()
	ruleTaskTables()
	db := openFillCompatibilityDatabase(t, "0840161")
	db.Pool.Reset()
	read := func(sql string, args ...any) []string {
		t.Helper()
		rows, err := db.Pool.Query(t.Context(), sql, args...)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	if held := read(`select attname::text from pg_attribute where attrelid = 'workflow_run_launches'::regclass and attname = 'team_lifecycle_event_id'
		union all select tgname::text from pg_trigger where tgname = $1`, launchTrigger); len(held) > 0 {
		t.Fatalf("premise: the database holds %v, want neither the boundary nor its trigger", held)
	}
	if names := launchNamesRefused(t, db); names != "" {
		t.Errorf("the copy refuses the schema of a server without the boundary for\n%s", names)
	}
	launchExec(t, db, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		select key, '00000000-0000-4000-8000-000000000001', 1, 'build', 'implementer', number, 1, 'ses_' || number, md5(key)::uuid from issues`)
	const launches = `select (to_jsonb(l) - 'issue_key' - 'session' - 'binding_id')::text from workflow_run_launches l order by 1`
	source := read(launches)
	var want []string
	for _, launch := range source {
		want = append(want, slices.Repeat([]string{launch}, launchMultiple)...)
	}
	const byName = ` order by (table_name || '.' || name) collate "C"`
	quiet := read(`select table_name || '.' || name from (`+copyQuietTriggersSQL+`) q`+byName, copyQuietTables,
		slices.Concat(copyVectorTriggers(), copyOwedTriggers, copyReviewPinTriggers, copyWrittenVersionTriggers))
	stopLaunches(t, db, copyOptions{StopAfterSteps: 1})
	if paused := read(`select table_name || '.' || name from loadtest_copy.paused_triggers` + byName); len(paused) == 0 || !slices.Equal(paused, quiet) {
		t.Errorf("the multiply pauses %v, want %v", paused, quiet)
	}
	if err := multiplyLaunches(t, db, copyOptions{}); err != nil {
		t.Fatalf("the multiply: %v", err)
	}
	if got := read(launches); len(source) == 0 || !slices.Equal(got, want) {
		t.Errorf("the multiply holds the launches\n%s\nwant each of the source's %d times\n%s", strings.Join(got, "\n"), launchMultiple, strings.Join(source, "\n"))
	}
	if records := read(`select coalesce(record::text, 'empty') from public.loadtest_copy_progress
		where step in ('maps', 'pause triggers') or step = 'replicate' and table_name = 'workflow_run_launches'`); !slices.Equal(records, slices.Repeat([]string{"empty"}, 2+launchMultiple-1)) {
		t.Errorf("the multiply records %v of its maps, pause and launches, want each of %d empty", records, 2+launchMultiple-1)
	}
}

// TestABoundaryWhoseTriggerIsGoneIsRefused holds the schema of a server whose launches have the
// boundary to its trigger: under another name the trigger would run unpaused and write over the
// boundary of each replica, so the copy refuses that schema and says the name it looked for.
func TestABoundaryWhoseTriggerIsGoneIsRefused(t *testing.T) {
	t.Parallel()
	ruleTaskTables()
	db := openFillCompatibilityDatabase(t, "f860341")
	db.Pool.Reset()
	if names := launchNamesRefused(t, db); names != "" {
		t.Errorf("the copy refuses the server's own schema for\n%s", names)
	}
	launchExec(t, db, `alter trigger `+launchTrigger+` on workflow_run_launches rename to launch_lifecycle_moved`)
	want := `copyBoundaryTriggers names the trigger "` + launchTrigger + `", which the schema does not hold`
	if names := launchNamesRefused(t, db); names != want {
		t.Errorf("the copy refuses the schema without %s for %q, want %q", launchTrigger, names, want)
	}
}

// launchNamesRefused is each name of the copy's lists that the image-migrated copy refuses the
// schema for, a line for each. The copy may refuse it for a table without a rule as well.
func launchNamesRefused(t *testing.T, db *store.Store) string {
	t.Helper()
	err := checkImageMigratedCopySchema(t.Context(), db.Pool, []string{"search_items"})
	if err == nil {
		return ""
	}
	return strings.Join(slices.DeleteFunc(strings.Split(err.Error(), "\n"), func(line string) bool {
		return !strings.Contains(line, "which the schema does not hold")
	}), "\n")
}

// TestTheReplicaEventsKeepTheSourcesOrder multiplies more events than a block holds in shards of one
// block, and holds back the shard with each replica's first event until every other one is
// committed: the ids of a replica's events still rise in the source's order, since the map draws
// them before a shard is written. It then reads the boundary's lookup on that map: by an index
// alone, and an error where the map lacks an event of the replica or is gone.
func TestTheReplicaEventsKeepTheSourcesOrder(t *testing.T) {
	t.Parallel()
	db, source := openLaunchSource(t)
	launchExec(t, db, `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'FILL-2', 1 + n, 'comment.created', '{"kind":"user","id":"fixture@example.invalid"}', jsonb_build_object('body', repeat('x', 200)), false
		from generate_series(1, 400) n order by n`)
	launchExec(t, db, `create function public.loadtest_first_shard_last() returns trigger language plpgsql as $$
		declare
			rr integer := (select m.r from loadtest_copy.event_map m where m.new_id = new.id);
			others integer := (select count(*) - 1 from loadtest_copy.shards s where s.use = 'replicate' and s.table_name = 'events');
		begin
			for i in 1..1500 loop
				if (select count(*) from public.loadtest_copy_progress p
					where p.step = 'replicate shard' and p.table_name like 'events#%' and p.replica = rr) >= others then
					return new;
				end if;
				perform pg_sleep(0.01);
			end loop;
			raise exception 'the other shards of replica % did not end', rr;
		end
		$$`)
	launchExec(t, db, `create trigger loadtest_first_shard_last before insert on public.events
		for each row when (new.issue_key like 'FILL-%' and new.seq = 1) execute function public.loadtest_first_shard_last()`)
	stopLaunches(t, db, copyOptions{RowShardBlocks: 1, WriteWorkers: 4,
		StopAfterSteps: launchSteps(t, db, launchMultiple-1, "events", "workflow_run_launches", "workflow_task_attempts")})

	for r := 1; r < launchMultiple; r++ {
		var shards []string
		if err := db.Pool.QueryRow(t.Context(), `select array_agg(table_name order by done_at) from public.loadtest_copy_progress
			where step = 'replicate shard' and table_name like 'events#%' and replica = $1`, r).Scan(&shards); err != nil {
			t.Fatal(err)
		}
		if len(shards) < 3 || shards[len(shards)-1] == fmt.Sprintf("events#%d", len(shards)-1) {
			t.Fatalf("replica %d's shards of events ended in the order %v, want 3 or more with one held back until the last in number ended", r, shards)
		}
		t.Logf("replica %d's shards of events ended in the order %v", r, shards)
	}
	var mapped, unordered, kept int
	if err := db.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where new_id <= before), count(*) filter (where kept)
		from (select m.new_id, lag(m.new_id) over (partition by m.r order by m.old_id) as before,
				exists (select from events o join events c on c.id = m.new_id and c.seq = o.seq and c.type = o.type where o.id = m.old_id) as kept
			from loadtest_copy.event_map m) x`).Scan(&mapped, &unordered, &kept); err != nil {
		t.Fatal(err)
	}
	if want := (launchMultiple - 1) * (len(source.events) + 400); mapped != want || unordered != 0 || kept != want {
		t.Errorf("the replicas hold %d events, %d of them at or below the one before in the source's order and %d at their source's seq and type; want %d, 0 and %d",
			mapped, unordered, kept, want, want)
	}
	for name, failures := range launchFailures(t, db, source, launchMultiple-1) {
		t.Errorf("%s: %s", name, strings.Join(failures, "; "))
	}

	inTx := func(t *testing.T, do func(context.Context, pgx.Tx)) {
		t.Helper()
		tx, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		do(t.Context(), tx)
	}
	t.Run("the lookup reads an index alone", func(t *testing.T) {
		inTx(t, func(ctx context.Context, tx pgx.Tx) {
			scans := func() (n [4]int64) {
				t.Helper()
				if err := tx.QueryRow(ctx, `select pg_stat_get_xact_numscans('public.events'::regclass), pg_stat_get_xact_numscans('loadtest_copy.event_map'::regclass),
					pg_stat_get_xact_numscans('public.events_pkey'::regclass), pg_stat_get_xact_numscans('loadtest_copy.event_map_pkey'::regclass)`).Scan(&n[0], &n[1], &n[2], &n[3]); err != nil {
					t.Fatal(err)
				}
				return n
			}
			before := scans()
			var launches int
			if err := tx.QueryRow(ctx, `select count(loadtest_copy.evbound($1::bigint + n, 1)) from generate_series(1, 100) n`, launchFirstID).Scan(&launches); err != nil {
				t.Fatal(err)
			}
			read := scans()
			for i := range read {
				read[i] -= before[i]
			}
			if want := [4]int64{0, 0, 100, 100}; launches != 100 || read != want {
				t.Errorf("%d of 100 lookups answered, and read events, the map, events_pkey and event_map_pkey %v times, want %v", launches, read, want)
			}
		})
	})
	for _, damage := range []struct{ name, sql, want string }{
		{"a map that lacks the replica's event", `delete from loadtest_copy.event_map where r = 2`, "the event map holds no event"},
		{"no map", `drop table loadtest_copy.event_map`, "does not exist"},
	} {
		t.Run(damage.name, func(t *testing.T) {
			inTx(t, func(ctx context.Context, tx pgx.Tx) {
				if _, err := tx.Exec(ctx, damage.sql); err != nil {
					t.Fatal(err)
				}
				var bound *int64
				err := tx.QueryRow(ctx, `select loadtest_copy.evbound($1, 2)`, *source.launches[0].boundary).Scan(&bound)
				var refused *pgconn.PgError
				if !errors.As(err, &refused) || !strings.Contains(refused.Message, damage.want) {
					t.Errorf("the lookup answered %v, %v; want an error that says %q", bound, err, damage.want)
				}
			})
		})
	}
}
