package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const issueHandoverFactsVersion = 20261227215723

// fillFacts is an issue row's status_seq, legion_label_seq and legion_label_by, "null" where null.
type fillFacts struct{ status, label, by string }

func (f fillFacts) String() string {
	return fmt.Sprintf("status_seq %s, legion_label_seq %s, legion_label_by %s", f.status, f.label, f.by)
}

func readFillFacts(t *testing.T, ctx context.Context, store *Store, key string) fillFacts {
	t.Helper()
	var statusSeq, labelSeq *int64
	var labelBy *string
	if err := store.Pool.QueryRow(ctx, `select f.status_seq, f.legion_label_seq, f.legion_label_by from issues i
		left join issue_handover_facts f on f.issue_key = i.key where i.key = $1`, key).
		Scan(&statusSeq, &labelSeq, &labelBy); err != nil {
		t.Fatalf("read %s's handover facts: %v", key, err)
	}
	return fillFacts{pointed(statusSeq), pointed(labelSeq), pointed(labelBy)}
}

// seededEvent is one stored event of an issue as the issue write path stores it: a payload that
// holds the issue after the write and names what it moved. A nil labels member leaves the key out.
type seededEvent struct {
	seq     int
	typ     string
	by      string
	status  string
	labels  []string
	noLabel bool
	changed []string
}

type seededIssue struct {
	key    string
	status string
	labels []string
	events []seededEvent
}

func seedHandoverIssues(t *testing.T, ctx context.Context, store *Store, project string, issues []seededIssue) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, next_number) values ($1, 'The fill', 'alice', 100)`, project); err != nil {
		t.Fatalf("write the project: %v", err)
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var rows, events [][]any
	for number, issue := range issues {
		last := 0
		for _, event := range issue.events {
			payload := map[string]any{"key": issue.key, "status": event.status}
			if !event.noLabel {
				payload["labels"] = event.labels
			}
			if event.changed != nil {
				payload["changed"] = event.changed
			}
			if event.typ == "comment.created" {
				payload = map[string]any{"id": fmt.Sprintf("comment-%d", event.seq), "body": "A comment."}
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			events = append(events, []any{issue.key, event.seq, event.typ, fmt.Sprintf(`{"kind":%q,"id":"%s-1"}`, event.by, event.by), string(encoded), false,
				at.Add(time.Duration(number)*time.Hour + time.Duration(event.seq)*time.Minute)})
			last = max(last, event.seq)
		}
		labels := issue.labels
		if labels == nil {
			labels = []string{}
		}
		rows = append(rows, []any{issue.key, project, number + 1, issue.key, issue.status, labels, `{"kind":"user","id":"alice"}`, fmt.Sprintf("R%03d", number), last})
	}
	for _, write := range []struct {
		table   string
		columns []string
		rows    [][]any
	}{
		{"issues", []string{"key", "project_key", "number", "title", "status", "labels", "created_by", "rank", "last_seq"}, rows},
		{"events", []string{"issue_key", "seq", "type", "actor", "payload", "notify", "created_at"}, events},
	} {
		if len(write.rows) == 0 {
			continue
		}
		if _, err := store.Pool.CopyFrom(ctx, pgx.Identifier{write.table}, write.columns, pgx.CopyFromRows(write.rows)); err != nil {
			t.Fatalf("copy the %s rows: %v", write.table, err)
		}
	}
}

var legionOnly = []string{"legion"}

func created(by, status string, labels ...string) seededEvent {
	return seededEvent{seq: 1, typ: "issue.created", by: by, status: status, labels: append([]string{}, labels...), changed: []string{"status", "title"}}
}

func moved(seq int, by, status string, labels []string, changed ...string) seededEvent {
	return seededEvent{seq: seq, typ: "issue.updated", by: by, status: status, labels: labels, changed: changed}
}

// handoverFillCases is each history the fill reads and the facts it must leave: filled where the
// history is whole, and where it is not, status_seq null and the label facts as the migration
// left them, `unknown` on an issue that carries legion (never a person).
var handoverFillCases = []struct {
	issue seededIssue
	want  fillFacts
}{
	{seededIssue{"FILL-01", "triage", legionOnly, []seededEvent{created("user", "triage"), moved(2, "user", "triage", legionOnly, "labels"),
		{seq: 3, typ: "comment.created", by: "user"}}}, fillFacts{"1", "2", "user"}},
	{seededIssue{"FILL-02", "triage", legionOnly, []seededEvent{created("user", "triage", "legion")}}, fillFacts{"1", "1", "user"}},
	{seededIssue{"FILL-03", "triage", legionOnly, []seededEvent{created("user", "triage"), moved(2, "user", "triage", legionOnly, "labels"),
		moved(3, "session", "todo", legionOnly, "status"), moved(4, "user", "triage", legionOnly, "status")}}, fillFacts{"4", "2", "user"}},
	{seededIssue{"FILL-04", "triage", []string{"legion", "docs"}, []seededEvent{created("user", "triage"), moved(2, "session", "triage", legionOnly, "labels"),
		moved(3, "user", "triage", []string{"legion", "docs"}, "labels")}}, fillFacts{"1", "2", "session"}},
	{seededIssue{"FILL-05", "triage", []string{"Legion"}, []seededEvent{created("user", "triage", "legion"), moved(2, "user", "triage", []string{}, "labels"),
		moved(3, "user", "triage", []string{"Legion"}, "labels")}}, fillFacts{"1", "3", "user"}},
	// No issue.created: the history is not whole, so neither fact is known.
	{seededIssue{"FILL-06", "triage", legionOnly, []seededEvent{moved(2, "user", "triage", legionOnly, "labels")}}, fillFacts{"null", "null", "unknown"}},
	// A payload with no labels member: the status is known, the label is not.
	{seededIssue{"FILL-07", "triage", legionOnly, []seededEvent{{seq: 1, typ: "issue.created", by: "user", status: "triage", noLabel: true},
		moved(2, "user", "triage", legionOnly, "labels")}}, fillFacts{"1", "null", "unknown"}},
	// A label the row carries that no event added.
	{seededIssue{"FILL-08", "triage", legionOnly, []seededEvent{created("user", "triage")}}, fillFacts{"1", "null", "unknown"}},
	// A status the row holds that no event wrote.
	{seededIssue{"FILL-09", "backlog", legionOnly, []seededEvent{created("user", "triage", "legion")}}, fillFacts{"null", "1", "user"}},
	{seededIssue{"FILL-10", "triage", legionOnly, nil}, fillFacts{"null", "null", "unknown"}},
	{seededIssue{"FILL-11", "triage", nil, []seededEvent{created("user", "triage", "legion"), moved(2, "user", "triage", []string{}, "labels")}},
		fillFacts{"1", "null", "null"}},
}

// migratedFacts is what the migration leaves on an issue stored before it: status_seq null, and
// legion_label_by `unknown` where the issue carries legion, the label known absent where not.
func migratedFacts(labels []string) fillFacts {
	for _, label := range labels {
		if strings.EqualFold(label, "legion") {
			return fillFacts{"null", "null", "unknown"}
		}
	}
	return fillFacts{"null", "null", "null"}
}

func handoverFillStore(t *testing.T, ctx context.Context, issues []seededIssue) *Store {
	t.Helper()
	store := openMigratedTestStore(t, migrationBefore(t, issueHandoverFactsVersion))
	seedHandoverIssues(t, ctx, store, "FILL", issues)
	if err := store.migrate(ctx, migrationsThrough(t, issueHandoverFactsVersion)); err != nil {
		t.Fatalf("apply %d: %v", issueHandoverFactsVersion, err)
	}
	var owed bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from issue_handover_facts_fill where issue_key is null)`).Scan(&owed); err != nil || !owed {
		t.Fatalf("after the migration over stored issues, the fill is owed from its start = %t (%v), want true", owed, err)
	}
	return store
}

func TestTheHandoverFactsFillFillsWholeHistoriesAndLeavesTheRestUnknown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var issues []seededIssue
	for _, tc := range handoverFillCases {
		issues = append(issues, tc.issue)
	}
	store := handoverFillStore(t, ctx, issues)
	for _, tc := range handoverFillCases {
		if got, want := readFillFacts(t, ctx, store, tc.issue.key), migratedFacts(tc.issue.labels); got != want {
			t.Fatalf("before the fill, %s holds %s, want %s, as the migration leaves it", tc.issue.key, got, want)
		}
	}
	store.IssueHandoverFactsFillRows = 3
	if _, err := store.FillIssueHandoverFacts(ctx); err != nil {
		t.Fatalf("fill: %v", err)
	}
	for _, tc := range handoverFillCases {
		if got := readFillFacts(t, ctx, store, tc.issue.key); got != tc.want {
			t.Errorf("after the fill, %s holds %s, want %s", tc.issue.key, got, tc.want)
		}
	}
	var owed bool
	if err := store.Pool.QueryRow(ctx, `select exists (select from issue_handover_facts_fill)`).Scan(&owed); err != nil || owed {
		t.Fatalf("after the fill, its row remains = %t (%v), want it deleted", owed, err)
	}
	if filled, err := store.FillIssueHandoverFacts(ctx); err != nil || filled != 0 {
		t.Fatalf("a second fill = %d, %v; want 0 issues and no error once the row is gone", filled, err)
	}
}

// A fact the trigger wrote after the migration, from an edit made before the fill reached the
// issue, is kept: the fill fills only what is null.
func TestTheHandoverFactsFillKeepsWhatAnEditWroteAfterTheMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := handoverFillStore(t, ctx, []seededIssue{
		// The history lacks its issue.created, so the fill alone leaves the label unknown.
		{"FILL-20", "triage", nil, []seededEvent{moved(2, "user", "triage", []string{}, "title")}},
		{"FILL-21", "triage", legionOnly, []seededEvent{created("user", "triage"), moved(2, "user", "triage", legionOnly, "labels")}},
	})
	writeIssueAsAWriterDoes(t, ctx, store, "FILL-20", 3, "user", "triage", legionOnly, "labels")
	writeIssueAsAWriterDoes(t, ctx, store, "FILL-21", 3, "session", "todo", legionOnly, "status")
	if _, err := store.FillIssueHandoverFacts(ctx); err != nil {
		t.Fatalf("fill: %v", err)
	}
	for key, want := range map[string]fillFacts{"FILL-20": {"null", "3", "user"}, "FILL-21": {"3", "2", "user"}} {
		if got := readFillFacts(t, ctx, store, key); got != want {
			t.Errorf("after an edit and then the fill, %s holds %s, want %s", key, got, want)
		}
	}
}

// writeIssueAsAWriterDoes writes an issue's status and labels and appends its issue.updated in
// the same statement, the shape of the event every release's issue write appends (api's
// writeIssueAttempt: the payload holds the issue after the write and names what it changed).
func writeIssueAsAWriterDoes(t *testing.T, ctx context.Context, store *Store, key string, seq int, by, status string, labels []string, changed ...string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{"key": key, "status": status, "labels": labels, "changed": changed})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, `
		with written as (update issues set status = $3, labels = $4, last_seq = $2 where key = $1)
		insert into events (issue_key, seq, type, actor, payload, notify) values ($1, $2, 'issue.updated', jsonb_build_object('kind', $5::text, 'id', $5::text || '-1'), $6::jsonb, false)`,
		key, seq, status, labels, by, string(payload)); err != nil {
		t.Fatalf("write %s at %d: %v", key, seq, err)
	}
}

// A Dispatch downgrade runs the down file by hand (store/README.md), which drops the facts, the
// trigger and the fill's row and forgets the version. The release before writes on with nothing
// keeping the facts. A re-upgrade adds them again null, unknown, and owes the fill again, which
// fills them from the whole history, the earlier release's writes included: no fact from before
// the downgrade survives it to be trusted stale.
func TestTheHandoverFactsAfterADowngradeAndAReupgradeAreRefilledNeverStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := handoverFillStore(t, ctx, []seededIssue{
		{"FILL-40", "triage", legionOnly, []seededEvent{created("user", "triage"), moved(2, "user", "triage", legionOnly, "labels")}},
	})
	if _, err := store.FillIssueHandoverFacts(ctx); err != nil {
		t.Fatalf("fill: %v", err)
	}
	if got, want := readFillFacts(t, ctx, store, "FILL-40"), (fillFacts{"1", "2", "user"}); got != want {
		t.Fatalf("before the downgrade, FILL-40 holds %s, want %s", got, want)
	}

	down, err := migrationFiles.ReadFile(fmt.Sprintf("migrations/%d_issues_handover_facts.down.sql", issueHandoverFactsVersion))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Pool.Exec(ctx, string(down)); err != nil {
		t.Fatalf("run the down file: %v", err)
	}
	var left int
	if err := store.Pool.QueryRow(ctx, `
		select (select count(*) from pg_class where relnamespace = 'public'::regnamespace
		          and relname in ('issue_handover_facts', 'issue_handover_facts_fill'))
		     + (select count(*) from pg_trigger where tgname = 'issue_handover_facts')
		     + (select count(*) from schema_migrations where version = $1)`, issueHandoverFactsVersion).Scan(&left); err != nil || left != 0 {
		t.Fatalf("after the down file, %d of the two tables, the trigger and the version row remain (%v), want none", left, err)
	}
	// The release before: a session sets todo, and the person puts the issue back in triage.
	writeIssueAsAWriterDoes(t, ctx, store, "FILL-40", 3, "session", "todo", legionOnly, "status")
	writeIssueAsAWriterDoes(t, ctx, store, "FILL-40", 4, "user", "triage", legionOnly, "status")

	if err := store.migrate(ctx, migrationsThrough(t, issueHandoverFactsVersion)); err != nil {
		t.Fatalf("upgrade again: %v", err)
	}
	if got, want := readFillFacts(t, ctx, store, "FILL-40"), migratedFacts(legionOnly); got != want {
		t.Fatalf("after the re-upgrade and before its fill, FILL-40 holds %s, want %s, unknown", got, want)
	}
	if _, err := store.FillIssueHandoverFacts(ctx); err != nil {
		t.Fatalf("fill again: %v", err)
	}
	if got, want := readFillFacts(t, ctx, store, "FILL-40"), (fillFacts{"4", "2", "user"}); got != want {
		t.Fatalf("after the re-upgrade's fill, FILL-40 holds %s, want %s: the person's move back to triage at 4 under the release before answers the label at 2", got, want)
	}
}

const handoverFactsFillScaleEnv = "DISPATCH_HANDOVER_FILL_SCALE"

// handoverFactsFillScaleBound is what this migration and its fill may take of the first new pod's
// boot, which runs every pending migration and release pass before the pod serves: production
// runs no migrate step, and the app container's startup probe gives that boot 1,800 s from the
// container's start (envoy-infra's dispatch_kube.go, answersProbe(8766, 10, 180)). The rest of the
// 1,800 s is left to the release's other migrations and passes.
const handoverFactsFillScaleBound = 1200 * time.Second

// handoverFactsFillBatchHoldBound is the longest one batch of IssueHandoverFactsFillBatch issues may
// hold its issues at production's volume: well under the 500 ms a write may wait on a lock a
// migration or its fill holds for a moment, leaving room for a batch that runs slower beside the
// previous build's writes.
const handoverFactsFillBatchHoldBound = 250 * time.Millisecond

// handoverFactsFillScaleSeed writes 13,000 issues in 20 projects and about 3,000,000 of their
// events, production's size on 2026-12-27 (about 2.9M events, 13k issues): each issue has 10 to
// 890 events, skewed toward few, 40% of them issue.updated with a payload of about 1 KB and 60%
// comments; a third of the issues carry legion. It writes as a replica (no trigger runs) and leaves
// each issue's row as its newest issue.* event left it, the shape the fill fills.
var handoverFactsFillScaleSeed = []string{
	`set session_replication_role = replica`,
	`insert into projects (key, name, default_assignee, next_number)
	 select 'SC' || p, 'Scale ' || p, 'alice', 100000 from generate_series(1, 20) p`,
	`create temporary table scale_issues as
	 select n, 'SC' || (n % 20 + 1) || '-' || n as key, 'SC' || (n % 20 + 1) as project,
	        10 + floor(880 * power(((n::bigint * 7919) % 1000) / 1000.0, 3))::int as events
	   from generate_series(1, 13000) n`,
	`insert into issues (key, project_key, number, title, status, labels, created_by, rank, last_seq)
	 select key, project, n, 'Scale issue ' || n, 'triage', '{}', '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'), events
	   from scale_issues`,
	`insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
	 select i.key, s,
	        case when s = 1 then 'issue.created' when s % 10 < 4 then 'issue.updated' else 'comment.created' end,
	        case when s % 2 = 0 then '{"kind":"user","id":"alice"}'::jsonb else '{"kind":"session","id":"s-1"}'::jsonb end,
	        case when s = 1 or s % 10 < 4 then jsonb_build_object(
	               'key', i.key, 'title', 'Scale issue ' || i.n,
	               'status', case when s = 1 then 'triage' else (array['triage', 'backlog', 'todo', 'in_progress', 'done'])[1 + ((i.n + s / 4) % 5)] end,
	               'labels', case when i.n % 3 = 0 and s >= 2 + i.n % 7 then '["legion"]'::jsonb else '[]'::jsonb end,
	               'changed', '["status"]'::jsonb,
	               'description', repeat('x', 700))
	             else jsonb_build_object('id', md5(i.key || s), 'body', repeat('y', 300)) end,
	        false, timestamptz '2026-01-01' + make_interval(secs => i.n * 1000 + s), now()
	   from scale_issues i cross join lateral generate_series(1, i.events) s`,
	`update issues i set status = e.payload ->> 'status', labels = array(select jsonb_array_elements_text(e.payload -> 'labels'))
	   from (select distinct on (issue_key) issue_key, payload from events
	          where type in ('issue.created', 'issue.updated', 'issue.closed') order by issue_key, seq desc) e
	  where e.issue_key = i.key`,
	`reset session_replication_role`,
	`analyze issues`,
	`analyze events`,
}

// handoverFactsFillMeasuredBatches are the batch sizes the production-volume measurement fills
// at, each from the migration's state. A batch holds its issues' row locks until it commits, so
// each write of one of them, from either build, waits up to that batch's time:
// IssueHandoverFactsFillBatch is chosen from these holds.
var handoverFactsFillMeasuredBatches = []int{500, 250, 100, 50}

// handoverFactsFillReset puts the facts back as 20261227215723 leaves them, before its fill.
var handoverFactsFillReset = []string{
	`delete from issue_handover_facts`,
	`insert into issue_handover_facts (issue_key, legion_label_by)
	 select key, 'unknown' from issues where exists (select from unnest(labels) as label where lower(label collate "C") = 'legion')`,
	`delete from issue_handover_facts_fill`,
	`insert into issue_handover_facts_fill (singleton) values (true)`,
}

// fillHandoverFactsTimed resets the facts and fills them in batches of size, and returns what it
// wrote, its batches, its time and each batch's time, sorted.
func fillHandoverFactsTimed(t *testing.T, ctx context.Context, store *Store, size int) (filled, batches int64, took time.Duration, holds []time.Duration) {
	t.Helper()
	for _, statement := range handoverFactsFillReset {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("reset the facts (%.60s): %v", statement, err)
		}
	}
	filling := time.Now()
	for {
		batch := time.Now()
		written, finished, err := store.fillIssueHandoverFactsBatch(ctx, size)
		if err != nil {
			t.Fatalf("fill batch %d of %d issues: %v", batches+1, size, err)
		}
		if finished {
			break
		}
		holds = append(holds, time.Since(batch))
		filled += written
		batches++
	}
	slices.Sort(holds)
	return filled, batches, time.Since(filling), holds
}

// TestTheHandoverFactsFillFitsTheMigrateStepAtProductionVolume measures the migration and its fill
// over production's volume and logs each one's time, the plan of one batch, and each measured
// batch size's batch times. It fails where the two together take more than
// handoverFactsFillScaleBound.
func TestTheHandoverFactsFillFitsTheMigrateStepAtProductionVolume(t *testing.T) {
	if os.Getenv(handoverFactsFillScaleEnv) != "1" {
		t.Skipf("a measurement of minutes, run only with %s=1", handoverFactsFillScaleEnv)
	}
	ctx := context.Background()
	store := openMigratedTestStore(t, migrationBefore(t, issueHandoverFactsVersion))
	seeding := time.Now()
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range handoverFactsFillScaleSeed {
		if _, err := conn.Exec(ctx, statement); err != nil {
			conn.Release()
			t.Fatalf("seed (%.60s): %v", statement, err)
		}
	}
	conn.Release()
	var issues, events, stateEvents int64
	if err := store.Pool.QueryRow(ctx, `select (select count(*) from issues), (select count(*) from events),
		(select count(*) from events where type in ('issue.created', 'issue.updated', 'issue.closed'))`).Scan(&issues, &events, &stateEvents); err != nil {
		t.Fatal(err)
	}
	t.Logf("seeded %d issues and %d events (%d of them issue.*) in %s", issues, events, stateEvents, time.Since(seeding).Round(time.Millisecond))
	if events < 2_900_000 || issues < 13_000 {
		t.Fatalf("seeded %d issues and %d events, want at least 13000 and 2900000", issues, events)
	}

	migrating := time.Now()
	if err := store.migrate(ctx, migrationsThrough(t, issueHandoverFactsVersion)); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	migrated := time.Since(migrating)

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, lockIssueHandoverFactsFillBatch, nil, IssueHandoverFactsFillBatch)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	// The batch's keys go in as a literal array, so that the EXPLAIN binds no parameter.
	explained := strings.Replace(fillIssueHandoverFactsBatch, "$1::text[]", "'{"+strings.Join(keys, ",")+"}'::text[]", 1)
	plan, err := tx.Query(ctx, `explain (analyze, buffers, format text) `+explained)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(plan, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback(ctx)
	t.Logf("the plan of the first batch of %d issues:\n%s", len(keys), strings.Join(lines, "\n"))

	for _, size := range handoverFactsFillMeasuredBatches {
		filled, batches, took, holds := fillHandoverFactsTimed(t, ctx, store, size)
		t.Logf("batches of %d issues: %d batches, %d issues written, %s in all; each batch held its issues for a median %s, 95th percentile %s, longest %s",
			size, batches, filled, took.Round(time.Millisecond), holds[len(holds)/2].Round(time.Millisecond),
			holds[len(holds)*95/100].Round(time.Millisecond), holds[len(holds)-1].Round(time.Millisecond))
	}

	filled, batches, fill, holds := fillHandoverFactsTimed(t, ctx, store, IssueHandoverFactsFillBatch)
	slowest := holds[len(holds)-1]
	var known int64
	if err := store.Pool.QueryRow(ctx, `select count(*) from issue_handover_facts where status_seq is not null`).Scan(&known); err != nil {
		t.Fatal(err)
	}
	t.Logf("the migration took %s; the fill took %s in %d batches of up to %d issues (slowest %s) and wrote %d issues, %d of %d with a known status_seq; together %s of the %s bound",
		migrated.Round(time.Millisecond), fill.Round(time.Millisecond), batches, IssueHandoverFactsFillBatch, slowest.Round(time.Millisecond),
		filled, known, issues, (migrated + fill).Round(time.Millisecond), handoverFactsFillScaleBound)
	if known != issues {
		t.Errorf("after the fill, %d of %d issues hold a known status_seq, want each: every seeded history is whole", known, issues)
	}
	if migrated+fill > handoverFactsFillScaleBound {
		t.Fatalf("the migration and its fill took %s, more than the %s bound", migrated+fill, handoverFactsFillScaleBound)
	}
	if slowest > handoverFactsFillBatchHoldBound {
		t.Errorf("a batch of %d issues held its issues %s, more than the %s bound", IssueHandoverFactsFillBatch, slowest, handoverFactsFillBatchHoldBound)
	}

	appends := time.Now()
	if _, err := store.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select i.key, i.last_seq + 1, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('key', i.key, 'status', 'triage', 'labels', '["legion"]'::jsonb, 'changed', '["status", "labels"]'::jsonb), false
		  from issues i`); err != nil {
		t.Fatalf("append one issue.updated on each issue: %v", err)
	}
	t.Logf("one statement appending an issue.updated on each of %d issues, each running the trigger, took %s", issues, time.Since(appends).Round(time.Millisecond))
}

// A batch waits for a write already holding one of its issues; once the write commits, the batch
// goes on and keeps the facts the write's trigger wrote.
func TestTheHandoverFactsFillWaitsForAWriteOfAnIssueOfItsBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := handoverFillStore(t, ctx, []seededIssue{
		{"FILL-30", "triage", nil, []seededEvent{created("user", "triage")}},
	})
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `
		with written as (update issues set labels = '{legion}', last_seq = 2 where key = 'FILL-30')
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('FILL-30', 2, 'issue.updated', '{"kind":"user","id":"user-1"}', '{"key":"FILL-30","status":"triage","labels":["legion"],"changed":["labels"]}', false)`); err != nil {
		t.Fatalf("open the write: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := store.FillIssueHandoverFacts(ctx)
		done <- err
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		var waiting bool
		if err := store.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where wait_event_type = 'Lock' and query like '%for no key update%' and datname = current_database())`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the fill finished (%v) while a write held FILL-30, want it to wait", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the fill never waited on the write holding FILL-30")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("fill: %v", err)
	}
	if got, want := readFillFacts(t, ctx, store, "FILL-30"), (fillFacts{"1", "2", "user"}); got != want {
		t.Fatalf("after the write committed and the fill went on, FILL-30 holds %s, want %s", got, want)
	}
}

// An attempt that dies mid-batch commits nothing of its batch; the next run resumes from the
// cursor the last committed batch left.
func TestTheHandoverFactsFillResumesFromItsCursorAfterAnAttemptDies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var issues []seededIssue
	for _, tc := range handoverFillCases {
		issues = append(issues, tc.issue)
	}
	store := handoverFillStore(t, ctx, issues)
	store.IssueHandoverFactsFillRows = 4
	if _, finished, err := store.fillIssueHandoverFactsBatch(ctx, 4); err != nil || finished {
		t.Fatalf("the first batch = finished %t, %v; want one batch committed", finished, err)
	}
	var cursor *string
	if err := store.Pool.QueryRow(ctx, `select issue_key from issue_handover_facts_fill`).Scan(&cursor); err != nil || cursor == nil || *cursor != "FILL-04" {
		t.Fatalf("after one batch of 4, the cursor = %s (%v), want FILL-04", pointed(cursor), err)
	}
	if _, err := store.Pool.Exec(ctx, `
		create function refuse_handover_fill_cursor() returns trigger language plpgsql as $$ begin raise exception 'the attempt died'; end $$;
		create trigger refuse_handover_fill_cursor before update on issue_handover_facts_fill for each row execute function refuse_handover_fill_cursor()`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FillIssueHandoverFacts(ctx); err == nil || !strings.Contains(err.Error(), "the attempt died") {
		t.Fatalf("the dying attempt = %v, want its cursor write to fail it", err)
	}
	if got := readFillFacts(t, ctx, store, "FILL-05"); got != migratedFacts([]string{"Legion"}) {
		t.Fatalf("after the attempt died in the batch after FILL-04, FILL-05 holds %s, want nothing of that batch committed", got)
	}
	if _, err := store.Pool.Exec(ctx, `drop trigger refuse_handover_fill_cursor on issue_handover_facts_fill; drop function refuse_handover_fill_cursor()`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FillIssueHandoverFacts(ctx); err != nil {
		t.Fatalf("the next run: %v", err)
	}
	for _, tc := range handoverFillCases {
		if got := readFillFacts(t, ctx, store, tc.issue.key); got != tc.want {
			t.Errorf("after the run that resumed, %s holds %s, want %s", tc.issue.key, got, tc.want)
		}
	}
}
