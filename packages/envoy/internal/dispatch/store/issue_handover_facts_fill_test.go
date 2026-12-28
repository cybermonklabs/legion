package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const issueHandoverFactsVersion = 20261228105740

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
