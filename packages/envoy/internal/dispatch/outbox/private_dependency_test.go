package outbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTaskDependencyWakesUsePrivateTargetsAndOneCanonicalIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ source, target, subject string }{
		{"public", "public", "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{"public", "private", "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{"private", "public", "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
		{"private", "private", "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"},
	} {
		t.Run(row.source+" to "+row.target, func(t *testing.T) {
			t.Parallel()
			for _, history := range []string{"new", "lost completion", "recorded public receipt"} {
				t.Run(history, func(t *testing.T) {
					t.Parallel()
					scene := newPrivateRecordScene(t)
					seedRecordProjects(t, scene.database)
					if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = case key when 'AA' then $1 else $2 end where key in ('AA', 'BB')`, row.source, row.target); err != nil {
						t.Fatal(err)
					}
					written := appendEvents(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
						Actor: model.Actor{Kind: "session", ID: "dependency-source"}, Payload: report.TaskChanged{Task: "work"}})[0]
					scene.outbox.deps.TaskPlanDependents = eachSource(func(_ context.Context, _ store.Queryer, source string) ([]string, error) {
						if source != "AA-1" {
							return nil, fmt.Errorf("unexpected source %s", source)
						}
						return []string{"BB-1"}, nil
					})
					const public = "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"
					source, err := envelope(written, "", nil)
					if err != nil {
						t.Fatal(err)
					}
					old, err := taskDependentDestination(source, written.ID, taskDependentIssue{project: "BB", issue: "BB-1", visibility: model.ProjectPublic, sourceVisibility: model.ProjectPublic})
					if err != nil {
						t.Fatal(err)
					}
					if history != "new" {
						if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
							_, err := retainLegacyTaskWake(t.Context(), tx, written.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
							return err
						}); err != nil {
							t.Fatal(err)
						}
						if err := scene.client.PublishStoredAs(t.Context(), public, *old.envelope, bus.StoredMsgID(*old.envelope)); err != nil {
							t.Fatal(err)
						}
					}
					if history == "recorded public receipt" {
						if _, err := scene.database.Pool.Exec(t.Context(), `update events set published_destinations = array[$2::text] where id = $1`, written.ID, public); err != nil {
							t.Fatal(err)
						}
					}
					scene.scan(t).await(t)
					unknown := row.source == model.ProjectPrivate && history == "lost completion"
					receiptID := written.ID
					if row.source == model.ProjectPrivate && history == "new" {
						if err := scene.database.Pool.QueryRow(t.Context(), `select target_event_id from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-1'`, written.ID).Scan(&receiptID); err != nil || receiptID == written.ID {
							t.Fatalf("hidden source did not create target-owned work: %d %v", receiptID, err)
						}
					}
					count := 0
					for _, message := range streamMessages(t, scene.conn) {
						if !strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
							continue
						}
						count++
						want := row.subject
						if history != "new" {
							want = public
						}
						item := recordEnvelope(t, message.Data)
						wantID := bus.StoredMsgID(*old.envelope)
						if row.source == model.ProjectPrivate && history == "new" {
							identity := item
							identity.Topic = public
							wantID = bus.StoredMsgID(identity)
						}
						if message.Subject != want || message.Header.Get(natsgo.MsgIdHdr) != wantID || item.SourceEventID != fmt.Sprint(receiptID) {
							t.Fatalf("wake = %s under %q receipt=%s; want %s under %q receipt=%d", message.Subject, message.Header.Get(natsgo.MsgIdHdr), item.SourceEventID, want, wantID, receiptID)
						}
						privateRecordDependencyWake(t, message.Subject, item)
					}
					if count != 1 {
						t.Fatalf("stored %d wakes, want once across retries", count)
					}
					receipt := readEventRow(t, scene.database, receiptID)
					if unknown {
						if receipt.publishedAt != nil {
							t.Fatalf("unresolved legacy wake was marked completed: %+v", receipt)
						}
						var replacements int
						if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from outbox_task_reconciliations where source_event_id = $1 and target_event_id is not null`, written.ID).Scan(&replacements); err != nil || replacements != 0 {
							t.Fatalf("unresolved legacy wake minted %d replacements: %v", replacements, err)
						}
					} else if receipt.publishedAt == nil || !slices.ContainsFunc(receipt.destinations, func(subject string) bool { return subjectnames.OldForm(subject) == public }) {
						t.Fatalf("wake was not completed under its stored receipt: %+v", receipt)
					}
				})
			}
		})
	}
}

func TestPrivateDependencyPublishDenialLeavesNoPublicWake(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	full := natsgrant.Dispatch(recordGrantMachine)
	denied := full
	denied.PublishDeny = append(slices.Clone(full.PublishDeny), "private.BB.notifications.dispatch.issue.>")
	hub := newPrivateRecordHub(t, denied)
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	writeRecordPair(t, newRecordAPICaller(t, database, broker, "BB"), "BB-1")
	client := hub.publisher(t)
	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})
	for _, message := range streamMessages(t, hub.admin) {
		if strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
			t.Fatalf("denied private wake reached %s", message.Subject)
		}
	}
	for _, record := range recordRowsOf(t, database, "BB-1") {
		if record.typ == model.PlanRecordedEventType {
			if row := readEventRow(t, database, record.id); row.publishedAt != nil || row.attempts != 1 {
				t.Fatalf("denied wake was not kept owed: %+v", row)
			}
		}
	}
	hub.regrant(t, full)
	client = hub.publisher(t)
	if _, err := database.Pool.Exec(ctx, `update events set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatal(err)
	}
	holding(t, Deps{Store: database, Publisher: client, Broker: broker}).scan(ctx, unfenced{})
	count := 0
	for _, message := range streamMessages(t, hub.admin) {
		if !strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
			continue
		}
		if message.Subject != "private.BB.notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed" {
			t.Fatalf("retry leaked on %s", message.Subject)
		}
		count++
	}
	if count != 1 {
		t.Fatalf("private wake stored %d times after restoring its grant", count)
	}
}

func TestTaskDependencyWakeRequiresBothStoredVisibilities(t *testing.T) {
	t.Parallel()
	for _, target := range []taskDependentIssue{
		{project: "BB", issue: "BB-1", visibility: "", sourceVisibility: "public"},
		{project: "BB", issue: "BB-1", visibility: "private", sourceVisibility: ""},
		{project: "BB", issue: "BB-1", visibility: "unknown", sourceVisibility: "public"},
	} {
		if _, err := taskDependentDestination(contracts.Envelope{}, 71, target); err == nil {
			t.Fatalf("missing visibility published a wake for %+v", target)
		}
	}
}
