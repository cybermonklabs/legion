package events

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// handoverFacts is the issue row's status_seq, legion_label_seq and legion_label_by, null as 0
// and "".
type handoverFacts struct {
	statusSeq, labelSeq int
	labelBy             string
}

func handoverFactsOf(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key string) handoverFacts {
	t.Helper()
	var statusSeq, labelSeq *int64
	var labelBy *string
	if err := q.QueryRow(ctx, `select status_seq, legion_label_seq, legion_label_by from issues where key = $1`, key).
		Scan(&statusSeq, &labelSeq, &labelBy); err != nil {
		t.Fatalf("read %s's handover facts: %v", key, err)
	}
	var facts handoverFacts
	if statusSeq != nil {
		facts.statusSeq = int(*statusSeq)
	}
	if labelSeq != nil {
		facts.labelSeq = int(*labelSeq)
	}
	if labelBy != nil {
		facts.labelBy = *labelBy
	}
	return facts
}

// issueWrite is one write of PP-1 as the issue write path makes it: the row's status and labels,
// and the event whose payload holds the row after the write and names the fields it moved.
type issueWrite struct {
	typ     string
	by      string
	status  string
	labels  []string
	changed []string
}

func (w issueWrite) apply(t *testing.T, ctx context.Context, tx pgx.Tx, broker *Broker) model.Event {
	t.Helper()
	if w.typ == "issue.created" || w.typ == "issue.updated" || w.typ == "issue.closed" {
		if _, err := tx.Exec(ctx, `update issues set status = $2, labels = $3 where key = $1`, "PP-1", w.status, w.labels); err != nil {
			t.Fatalf("write PP-1's status and labels: %v", err)
		}
	}
	payload := map[string]any{"key": "PP-1", "status": w.status, "labels": w.labels}
	if w.changed != nil {
		payload["changed"] = w.changed
	}
	if w.typ == "comment.created" {
		payload = map[string]any{"id": "comment-1", "body": "Read the export again."}
	}
	appended, err := broker.Append(ctx, tx, model.Event{IssueKey: new("PP-1"), Type: w.typ, Actor: model.Actor{Kind: w.by, ID: w.by + "-1"}, Payload: payload})
	if err != nil {
		t.Fatalf("append %s on PP-1: %v", w.typ, err)
	}
	return appended
}

func committedWrite(t *testing.T, database *store.Store, broker *Broker, w issueWrite) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin PP-1's write: %v", err)
	}
	defer tx.Rollback(ctx)
	appended := w.apply(t, ctx, tx, broker)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit PP-1's write: %v", err)
	}
	return appended
}

// The three facts change in the transaction that commits the status or label change and its
// event, and only then: a comment, an edit of another field, a reorder of the labels and a rolled
// back write leave them as they were.
func TestTheHandoverFactsChangeWithTheStatusOrLabelChangeAndItsEventAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	broker := NewBroker()
	legion := []string{"legion"}

	created := committedWrite(t, database, broker, issueWrite{typ: "issue.created", by: "user", status: "triage", labels: []string{}, changed: []string{"status", "title"}})
	if got, want := handoverFactsOf(t, ctx, database.Pool, "PP-1"), (handoverFacts{statusSeq: created.Seq}); got != want {
		t.Fatalf("after PP-1's creation in triage with no label, its facts = %+v, want %+v", got, want)
	}

	// A person adds the label. Inside the write's transaction the row holds the new facts; outside
	// it, until it commits, the old ones.
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the label's write: %v", err)
	}
	labelled := issueWrite{typ: "issue.updated", by: "user", status: "triage", labels: legion, changed: []string{"labels"}}.apply(t, ctx, tx, broker)
	owed := handoverFacts{statusSeq: created.Seq, labelSeq: labelled.Seq, labelBy: "user"}
	if got := handoverFactsOf(t, ctx, tx, "PP-1"); got != owed {
		_ = tx.Rollback(ctx)
		t.Fatalf("inside the label's write, PP-1's facts = %+v, want %+v", got, owed)
	}
	if got, want := handoverFactsOf(t, ctx, database.Pool, "PP-1"), (handoverFacts{statusSeq: created.Seq}); got != want {
		_ = tx.Rollback(ctx)
		t.Fatalf("outside the label's open write, PP-1's facts = %+v, want the committed %+v", got, want)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the label's write: %v", err)
	}
	if got := handoverFactsOf(t, ctx, database.Pool, "PP-1"); got != owed {
		t.Fatalf("after the label's write, PP-1's facts = %+v, want %+v", got, owed)
	}

	for _, unmoved := range []issueWrite{
		{typ: "comment.created", by: "user"},
		{typ: "issue.updated", by: "user", status: "triage", labels: legion, changed: []string{"title"}},
		{typ: "issue.updated", by: "system", status: "triage", labels: legion, changed: []string{"rank"}},
		{typ: "issue.updated", by: "session", status: "triage", labels: []string{"docs", "legion"}, changed: []string{"labels"}},
	} {
		committedWrite(t, database, broker, unmoved)
		if got := handoverFactsOf(t, ctx, database.Pool, "PP-1"); got != owed {
			t.Fatalf("after a %s by a %s moving %v, PP-1's facts = %+v, want them unchanged, %+v", unmoved.typ, unmoved.by, unmoved.changed, got, owed)
		}
	}

	rolledBack, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rolled back write: %v", err)
	}
	issueWrite{typ: "issue.updated", by: "user", status: "todo", labels: legion, changed: []string{"status"}}.apply(t, ctx, rolledBack, broker)
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatalf("roll back the status write: %v", err)
	}
	if got := handoverFactsOf(t, ctx, database.Pool, "PP-1"); got != owed {
		t.Fatalf("after a rolled back status write, PP-1's facts = %+v, want them unchanged, %+v", got, owed)
	}

	moved := committedWrite(t, database, broker, issueWrite{typ: "issue.updated", by: "session", status: "todo", labels: legion, changed: []string{"status"}})
	answered := handoverFacts{statusSeq: moved.Seq, labelSeq: labelled.Seq, labelBy: "user"}
	if got := handoverFactsOf(t, ctx, database.Pool, "PP-1"); got != answered {
		t.Fatalf("after a status move, PP-1's facts = %+v, want %+v", got, answered)
	}

	committedWrite(t, database, broker, issueWrite{typ: "issue.updated", by: "user", status: "todo", labels: []string{}, changed: []string{"labels"}})
	if got, want := handoverFactsOf(t, ctx, database.Pool, "PP-1"), (handoverFacts{statusSeq: moved.Seq}); got != want {
		t.Fatalf("after the label's removal, PP-1's facts = %+v, want %+v", got, want)
	}

	both := committedWrite(t, database, broker, issueWrite{typ: "issue.updated", by: "session", status: "triage", labels: legion, changed: []string{"status", "labels"}})
	if got, want := handoverFactsOf(t, ctx, database.Pool, "PP-1"), (handoverFacts{statusSeq: both.Seq, labelSeq: both.Seq, labelBy: "session"}); got != want {
		t.Fatalf("after a session's write of triage and the label in one event, PP-1's facts = %+v, want %+v", got, want)
	}

	closed := committedWrite(t, database, broker, issueWrite{typ: "issue.closed", by: "user", status: "done", labels: legion, changed: []string{"status"}})
	if got, want := handoverFactsOf(t, ctx, database.Pool, "PP-1"), (handoverFacts{statusSeq: closed.Seq, labelSeq: both.Seq, labelBy: "session"}); got != want {
		t.Fatalf("after PP-1's close, its facts = %+v, want %+v", got, want)
	}
	if got, want := handoverFactsOf(t, ctx, database.Pool, "PP-2"), (handoverFacts{}); got != want {
		t.Fatalf("PP-2, which no event touched, holds the facts %+v, want none", got)
	}
}
