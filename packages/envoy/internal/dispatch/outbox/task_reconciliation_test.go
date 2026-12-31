package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestHiddenSourceCreatesOneGenuineTargetReconciliationAndRetriesItsReceipt(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{model.ProjectPublic, model.ProjectPrivate} {
		t.Run(visibility, func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			seedRecordProjects(t, scene.database)
			if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = case key when 'AA' then 'private' else $1 end where key in ('AA', 'BB')`, visibility); err != nil {
				t.Fatal(err)
			}
			source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "session", ID: "hidden-source-session"}, Payload: report.TaskChanged{Task: "hidden-source-task"}})
			activateStateOnly(t, scene.database)
			scene.outbox.deps.TaskPlanDependents = eachSource(func(_ context.Context, _ store.Queryer, issue string) ([]string, error) {
				if issue != "AA-1" {
					return nil, fmt.Errorf("unexpected recursive dependency read for %s", issue)
				}
				return []string{"BB-1", "BB-1"}, nil
			})
			scene.outbox.deps.prior.startTurn(source.ID)
			scene.scan(t).await(t)
			var target model.Event
			var actor, payload []byte
			if err := scene.database.Pool.QueryRow(t.Context(), `
				select e.id, e.issue_key, i.project_key, e.seq, e.type, e.actor, e.payload, e.created_at, e.notify
				from outbox_task_reconciliations r join events e on e.id = r.target_event_id
				join issues i on i.key = e.issue_key where r.source_event_id = $1 and r.target_issue = 'BB-1'
			`, source.ID).Scan(&target.ID, &target.IssueKey, &target.Project, &target.Seq, &target.Type, &actor, &payload, &target.CreatedAt, &target.Notify); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(actor, &target.Actor); err != nil {
				t.Fatal(err)
			}
			target.Payload = storedPayload(Deps{}, target, payload)
			change, err := model.WorkflowTaskDependencyChanged.Payload(target)
			if err != nil {
				t.Fatal(err)
			}
			if target.ID == source.ID || target.Seq != 1 || target.IssueKey == nil || *target.IssueKey != "BB-1" || target.Type != report.TaskDependencyChangedEvent || target.Notify || !events.Quiet(target) || target.Actor != (model.Actor{Kind: "system", ID: "dispatch-outbox"}) || !change.Pending {
				t.Fatalf("target is not genuine quiet stored reconciliation work: %+v", target)
			}
			if strings.Contains(string(actor)+string(payload), "AA") || strings.Contains(string(actor)+string(payload), "hidden-source") {
				t.Fatalf("stored target work exposes its source: actor=%s payload=%s", actor, payload)
			}
			var seq int
			var newest int64
			if err := scene.database.Pool.QueryRow(t.Context(), `select last_seq, last_event_id from issues join issue_last_event using (key) where key = 'BB-1'`).Scan(&seq, &newest); err != nil || seq != target.Seq || newest != target.ID {
				t.Fatalf("target history did not advance: seq=%d newest=%d, %v", seq, newest, err)
			}
			item, subjects, err := Envelope(target, "")
			if err != nil || !slices.Equal(subjects, []string{inlineBB1Wake}) {
				t.Fatalf("target wire = %+v, subjects=%v, %v", item, subjects, err)
			}
			if item.Topic != inlineBB1Wake || item.IssuedAt != target.CreatedAt.UnixMilli() || item.EventID != fmt.Sprintf("dispatch-%d", target.ID) || item.SourceEventID != fmt.Sprint(target.ID) || item.TraceID != item.EventID || item.DedupeKey != item.EventID+":dependency:BB-1" {
				t.Fatalf("wire receipt is not target-owned: %+v", item)
			}
			wantSubject := inlineBB1Wake
			if visibility == model.ProjectPrivate {
				wantSubject = "private.BB." + inlineBB1Wake
			}
			item.Topic = wantSubject
			privateRecordDependencyWake(t, item.Topic, item)
			for _, text := range []string{item.EventID, item.SourceEventID, item.TraceID, item.DedupeKey, item.Payload, item.PayloadSummary} {
				if strings.Contains(text, "AA") || strings.Contains(text, "hidden-source") {
					t.Fatalf("target wire exposes source metadata: %+v", item)
				}
			}
			storedWakeIDs := func() []string {
				var ids []string
				for _, message := range streamMessages(t, scene.conn) {
					if strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
						ids = append(ids, message.Header.Get(natsgo.MsgIdHdr))
					}
				}
				return ids
			}
			sentWakes := func() int {
				_, singles := scene.publisher.snapshot()
				count := 0
				for _, sent := range singles {
					if sent.EventID == item.EventID {
						count++
					}
				}
				return count
			}
			firstIDs := storedWakeIDs()
			if len(firstIDs) != 1 || firstIDs[0] == "" || sentWakes() != 1 {
				t.Fatalf("first target wake stored ids %v over %d sends, want one identified copy", firstIDs, sentWakes())
			}
			flipped := model.ProjectPrivate
			if visibility == model.ProjectPrivate {
				flipped = model.ProjectPublic
			}
			for resend, projectVisibility := range []string{visibility, flipped} {
				if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = $1 where key = 'BB'`, projectVisibility); err != nil {
					t.Fatal(err)
				}
				if _, err := scene.database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = null, next_attempt_at = null, published_destinations = '{}' where id = $1`, target.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := scene.database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = null, next_attempt_at = null where id = $1`, source.ID); err != nil {
					t.Fatal(err)
				}
				scene.outbox.deps.prior.startTurn(target.ID)
				scene.scan(t).await(t)
				if sent := sentWakes(); sent != resend+2 {
					t.Fatalf("lost completion with a %s target made %d sends in all, want %d", projectVisibility, sent, resend+2)
				}
				if ids := storedWakeIDs(); !slices.Equal(ids, firstIDs) {
					t.Fatalf("resend with a %s target stored ids %v, want the first copy alone under %v", projectVisibility, ids, firstIDs)
				}
			}
			var count int
			if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from outbox_task_reconciliations where source_event_id = $1`, source.ID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("retry minted %d associations, %v", count, err)
			}
			stored := 0
			for _, message := range streamMessages(t, scene.conn) {
				if !strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
					continue
				}
				stored++
				if message.Subject != wantSubject || !reflect.DeepEqual(recordEnvelope(t, message.Data), item) {
					t.Fatalf("retry changed target receipt/time or emitted a source-derived wake: %s %s", message.Subject, message.Data)
				}
			}
			if stored != 1 {
				t.Fatalf("target reconciliation stored %d wire copies, want one", stored)
			}
		})
	}
}

func privateRecordDependencyWake(t *testing.T, subject string, item contracts.Envelope) {
	t.Helper()
	var wake report.TaskDependencyWake
	if err := json.Unmarshal([]byte(item.Payload), &wake); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(report.NewTaskDependencyWake(wake.ID, wake.IssueKey, wake.Project))
	if err != nil {
		t.Fatal(err)
	}
	expected := "notifications.dispatch.issue." + wake.Project + "." + wake.IssueKey + "." + report.TaskDependencyChangedEvent
	if strings.HasPrefix(subject, "private.") {
		expected = "private." + wake.Project + "." + expected
	}
	if wake.ID == 0 || wake.IssueKey == "" || wake.Project == "" || item.Payload != string(want) || item.TraceID != item.EventID ||
		subject != expected ||
		item.Topic != subject || item.SourceEventID != strconv.FormatInt(wake.ID, 10) ||
		item.EventID != "dispatch-"+strconv.FormatInt(wake.ID, 10) ||
		item.DedupeKey != item.EventID+":dependency:"+wake.IssueKey {
		t.Fatalf("dependency wake on %s carries a record or lost its identity: %+v", subject, item)
	}
}

const inlineBB1Wake = "notifications.dispatch.issue.BB.BB-1.workflow.task.dependency_changed"

func recordInlineBB1Wake(t *testing.T, database *store.Store, sourceID int64) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into outbox_task_reconciliations (source_event_id, target_issue, legacy_subject)
		values ($1, 'BB-1', $2)`, sourceID, inlineBB1Wake); err != nil {
		t.Fatal(err)
	}
}

func readBB1Pair(t *testing.T, database *store.Store, sourceID int64) (targetID int64, inline string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(target_event_id), 0), coalesce(max(legacy_subject), '')
		from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-1'`, sourceID).Scan(&targetID, &inline); err != nil {
		t.Fatal(err)
	}
	return targetID, inline
}

func countBB1Events(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = 'BB-1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestTargetReconciliationAssociationRollsBackWithItsEvent(t *testing.T) {
	t.Parallel()
	for _, inline := range []bool{false, true} {
		t.Run(fmt.Sprintf("recorded inline wake %t", inline), func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			seedRecordProjects(t, scene.database)
			source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
			want := ""
			if inline {
				recordInlineBB1Wake(t, scene.database, source.ID)
				want = inlineBB1Wake
			}
			stop := errors.New("roll back target work")
			err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
				written, err := appendTaskReconciliation(t.Context(), tx, scene.broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
				if err != nil {
					return err
				}
				if written.ID == 0 {
					return errors.New("the pair got no target event")
				}
				return stop
			})
			if !errors.Is(err, stop) {
				t.Fatal(err)
			}
			var seq int
			if err := scene.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = 'BB-1'`).Scan(&seq); err != nil {
				t.Fatal(err)
			}
			if mapped, recorded := readBB1Pair(t, scene.database, source.ID); mapped != 0 || recorded != want || seq != 0 || countBB1Events(t, scene.database) != 0 {
				t.Fatalf("rollback kept target work, moved its sequence or lost the recorded wake: mapped=%d recorded=%q seq=%d", mapped, recorded, seq)
			}
		})
	}
}

func TestAnUnansweredInlinePairOfAHiddenSourceBecomesOneScheduledTargetEvent(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA'`); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	recordInlineBB1Wake(t, scene.database, source.ID)
	var written [2]model.Event
	for attempt := range written {
		if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
			var err error
			written[attempt], err = appendTaskReconciliation(t.Context(), tx, events.NewBroker(), source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if written[0].ID == 0 || written[1].ID != 0 || countBB1Events(t, scene.database) != 1 {
		t.Fatalf("two attempts appended events %d and %d, want one event from the first alone", written[0].ID, written[1].ID)
	}
	if mapped, inline := readBB1Pair(t, scene.database, source.ID); mapped != written[0].ID || inline != "" {
		t.Fatalf("the recorded pair names event %d and inline wake %q, want event %d alone", mapped, inline, written[0].ID)
	}
	assertTaskQueueInvariant(t, scene.database)
}

func TestRestartedPublishersAppendOneTargetEventForAnUnrecordedPair(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA'`); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	var mapped bool
	if err := scene.database.Pool.QueryRow(t.Context(), `select exists (select from outbox_task_reconciliations where source_event_id = $1)`, source.ID).Scan(&mapped); err != nil || mapped {
		t.Fatalf("setup already associated source: %t %v", mapped, err)
	}
	for range 2 {
		restarted := events.NewBroker()
		if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
			_, err := appendTaskReconciliation(t.Context(), tx, restarted, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
			return err
		}); err != nil {
			t.Fatalf("restarted publisher could not resolve its unrecorded pair: %v", err)
		}
	}
	var count int
	if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from outbox_task_reconciliations where source_event_id = $1 and target_event_id is not null`, source.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("restart created %d target events, want one: %v", count, err)
	}
}

func TestTwoPublishersAssociateOneTargetEvent(t *testing.T) {
	t.Parallel()
	for _, inline := range []bool{false, true} {
		t.Run(fmt.Sprintf("recorded inline wake %t", inline), func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			seedRecordProjects(t, scene.database)
			source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
			if inline {
				recordInlineBB1Wake(t, scene.database, source.ID)
			}
			start := make(chan struct{})
			answers := make(chan error, 2)
			var workers sync.WaitGroup
			for range 2 {
				workers.Go(func() {
					ctx := poolguard.ForConcurrentWorker(t.Context())
					<-start
					answers <- pgx.BeginFunc(ctx, scene.database.Pool, func(tx pgx.Tx) error {
						_, err := appendTaskReconciliation(ctx, tx, events.NewBroker(), source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
						return err
					})
				})
			}
			close(start)
			busy := 0
			for range 2 {
				err := testwait.Receive(t, "both target association transactions", answers)
				switch {
				case errors.Is(err, errTaskWakePairBusy), errors.Is(err, errTaskWakeSourceBusy):
					busy++
				case err != nil:
					t.Fatal(err)
				}
			}
			if busy == 2 {
				t.Fatal("both racing publishers found the pair busy")
			}
			for range busy {
				if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
					_, err := appendTaskReconciliation(t.Context(), tx, events.NewBroker(), source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
					return err
				}); err != nil {
					t.Fatalf("retry of the pair that was busy: %v", err)
				}
			}
			workers.Wait()
			var mappings, targets, seq int
			if err := scene.database.Pool.QueryRow(t.Context(), `select
				(select count(*) from outbox_task_reconciliations where source_event_id = $1 and target_event_id is not null),
				(select count(*) from events where issue_key = 'BB-1' and type = $2),
				last_seq from issues where key = 'BB-1'`, source.ID, report.TaskDependencyChangedEvent).Scan(&mappings, &targets, &seq); err != nil || mappings != 1 || targets != 1 || seq != 1 {
				t.Fatalf("racing publishers created mappings=%d targets=%d seq=%d: %v", mappings, targets, seq, err)
			}
		})
	}
}

func TestOnlyItsExactPublishedWakeSparesAHiddenInlinePairATargetEvent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, published, refused string
		complete                 bool
	}{
		{name: "completed canonical", published: inlineBB1Wake, complete: true},
		{name: "completed private canonical", published: "private.BB." + inlineBB1Wake, complete: true},
		{name: "ordinary event receipt", published: "notifications.dispatch.issue.BB.BB-1.workflow.task.changed"},
		{name: "other target", published: "notifications.dispatch.issue.AA.AA-1.workflow.task.dependency_changed"},
		{name: "refused wake", refused: inlineBB1Wake},
		{name: "closed without receipt"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newPrivateRecordScene(t)
			seedRecordProjects(t, scene.database)
			source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
			if _, err := scene.database.Pool.Exec(t.Context(), `update events set published_at = now(),
				published_destinations = case when $2 = '' then '{}'::text[] else array[$2::text] end,
				refused_destinations = case when $3 = '' then '{}'::jsonb else jsonb_build_object($3::text, 'refused') end where id = $1`,
				source.ID, row.published, row.refused); err != nil {
				t.Fatal(err)
			}
			target := taskDependentIssue{project: "BB", issue: "BB-1"}
			if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
				_, err := retainLegacyTaskWake(t.Context(), tx, source.ID, target)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
					_, err := appendTaskReconciliation(t.Context(), tx, events.NewBroker(), source.ID, target)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			mapped, inline := readBB1Pair(t, scene.database, source.ID)
			targets := countBB1Events(t, scene.database)
			if row.complete && (targets != 0 || mapped != 0 || inline != inlineBB1Wake) {
				t.Fatalf("a published wake got %d target events; its pair names event %d and inline wake %q", targets, mapped, inline)
			}
			if !row.complete && (targets != 1 || mapped == 0 || inline != "") {
				t.Fatalf("a wake with no receipt got %d target events, want one; its pair names event %d and inline wake %q", targets, mapped, inline)
			}
		})
	}
}

func TestAHiddenRetryAfterARestartMapsTheRecordedInlinePair(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key in ('AA', 'BB')`); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	item, _, err := Envelope(source, "")
	if err != nil {
		t.Fatal(err)
	}
	event := &batchEvent{pendingEvent: pendingEvent{event: source}, item: item}
	target := taskDependentIssue{project: "BB", issue: "BB-1"}
	destinations, err := taskWakeDestinations(t.Context(), scene.outbox.deps, event, []taskDependentIssue{target})
	if err != nil || len(destinations) != 1 {
		t.Fatalf("readable pair has %d destinations: %v", len(destinations), err)
	}
	var legacy string
	if err := scene.database.Pool.QueryRow(t.Context(), `select legacy_subject from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-1'`, source.ID).Scan(&legacy); err != nil || legacy != destinations[0].subject {
		t.Fatalf("destination exposed before its durable mode: %q %v", legacy, err)
	}
	if again, err := taskWakeDestinations(t.Context(), scene.outbox.deps, event, nil); err != nil || len(again) != 1 || again[0].subject != legacy {
		t.Fatalf("a retry without its target in the plan dropped the recorded wake: %+v %v", again, err)
	}
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA'`); err != nil {
		t.Fatal(err)
	}
	restarted := scene.outbox.deps
	restarted.Broker, restarted.prior = events.NewBroker(), nil
	if destinations, err = taskWakeDestinations(t.Context(), restarted, event, nil); err != nil || len(destinations) != 1 ||
		destinations[0].subject != legacy || destinations[0].envelope.EventID != item.EventID {
		t.Fatalf("while the previous build may still publish, the hidden retry's destinations are %+v, want the recorded wake: %v", destinations, err)
	}
	if mapped, inline := readBB1Pair(t, scene.database, source.ID); mapped != 0 || inline != legacy || countBB1Events(t, scene.database) != 0 {
		t.Fatalf("while the previous build may still publish, the pair names event %d and inline wake %q, want the inline wake alone", mapped, inline)
	}
	activateStateOnly(t, scene.database)
	for _, targets := range [][]taskDependentIssue{nil, {target}} {
		if destinations, err = taskWakeDestinations(t.Context(), restarted, event, targets); err != nil || len(destinations) != 0 {
			t.Fatalf("hidden retry kept a destination of the source event: %+v %v", destinations, err)
		}
		if mapped, inline := readBB1Pair(t, scene.database, source.ID); mapped == 0 || inline != "" || countBB1Events(t, scene.database) != 1 {
			t.Fatalf("hidden retry left the recorded pair with event %d and inline wake %q, want one target event", mapped, inline)
		}
	}
}

func TestHiddenTargetSetChangesKeepEveryCommittedTargetReceipt(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	if _, err := scene.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'AA';
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('BB-2', 'BB', 2, 'second target', 'open', '{"kind":"user","id":"alice"}', 'b')`); err != nil {
		t.Fatal(err)
	}
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	activateStateOnly(t, scene.database)
	item, _, err := Envelope(source, "")
	if err != nil {
		t.Fatal(err)
	}
	event := &batchEvent{pendingEvent: pendingEvent{event: source}, item: item}
	for _, targets := range [][]taskDependentIssue{
		{{project: "BB", issue: "BB-1"}, {project: "BB", issue: "BB-1"}},
		{{project: "BB", issue: "BB-2"}},
		{{project: "BB", issue: "BB-1"}},
	} {
		if destinations, err := taskWakeDestinations(t.Context(), scene.outbox.deps, event, targets); err != nil || len(destinations) != 0 {
			t.Fatalf("hidden target set emitted inline destinations: %+v %v", destinations, err)
		}
	}
	var targets, pending int
	if err := scene.database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where e.published_at is null)
		from outbox_task_reconciliations r join event_delivery e on e.id = r.target_event_id where r.source_event_id = $1`, source.ID).Scan(&targets, &pending); err != nil || targets != 2 || pending != 2 {
		t.Fatalf("target churn lost or recreated work: targets=%d pending=%d %v", targets, pending, err)
	}
}

func TestOnlyMappedPendingReconciliationsReachTheNewPublisher(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	var target model.Event
	if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
		var err error
		target, err = appendTaskReconciliation(t.Context(), tx, scene.broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	unmapped := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("BB-1"), Type: report.TaskDependencyChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "dispatch-outbox"}, Payload: model.WorkflowTaskDependencyChangedEventPayload{Pending: true}})
	if _, err := scene.database.Pool.Exec(t.Context(), `update events set published_at = now() where id not in ($1, $2)`, target.ID, unmapped.ID); err != nil {
		t.Fatal(err)
	}
	var oldVisible int
	if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from events where id = any($1::bigint[])
		and published_at is null and (payload->>'pending') is distinct from 'true'`, []int64{target.ID, unmapped.ID}).Scan(&oldVisible); err != nil || oldVisible != 0 {
		t.Fatalf("old publisher can see %d pending target rows: %v", oldVisible, err)
	}
	pending, stopped, err := readRows(t.Context(), scene.outbox.deps, scene.outbox.instance, []string{})
	if err != nil || stopped || len(pending) != 1 || pending[0].event.ID != target.ID {
		t.Fatalf("new publisher read %+v stopped=%t: %v", pending, stopped, err)
	}
	scene.scan(t).await(t)
	if readEventRow(t, scene.database, target.ID).publishedAt == nil || readEventRow(t, scene.database, unmapped.ID).publishedAt != nil {
		t.Fatal("mapped target was not published alone")
	}
	if source, wakes, own := taskDependencySource(target, nil); source != "" || wakes || own {
		t.Fatalf("target reconciliation recursively wakes %s: wakes=%t own=%t", source, wakes, own)
	}
	item, subjects, err := Envelope(target, "")
	if err != nil || len(subjects) != 1 || subjects[0] != contracts.DispatchIssueSubject("BB", "BB-1", report.TaskDependencyChangedEvent) || item.EventID != events.EnvelopeEventID(target.ID) {
		t.Fatalf("mapped target owner copies = %v %+v: %v", subjects, item, err)
	}
	if slices.ContainsFunc(pending, func(row pendingEvent) bool { return row.event.ID == unmapped.ID }) {
		t.Fatal("unmapped pending event entered an owner window")
	}
}

func TestEventLogResetRemovesPairIdentity(t *testing.T) {
	t.Parallel()
	scene := newPrivateRecordScene(t)
	seedRecordProjects(t, scene.database)
	source := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("AA-1"), Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "system", ID: "source"}, Payload: report.TaskChanged{Task: "work"}})
	if err := pgx.BeginFunc(t.Context(), scene.database.Pool, func(tx pgx.Tx) error {
		_, err := appendTaskReconciliation(t.Context(), tx, scene.broker, source.ID, taskDependentIssue{project: "BB", issue: "BB-1"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatal(err)
	}
	var pairs int
	if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from outbox_task_reconciliations`).Scan(&pairs); err != nil || pairs != 0 {
		t.Fatalf("event reset retained %d pair identities: %v", pairs, err)
	}
}

func TestHiddenSourceTargetRetryPreservesItsReceiptWithoutLeakingToTheTargetReader(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{model.ProjectPublic, model.ProjectPrivate} {
		t.Run(visibility, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			subject := contracts.DispatchIssueSubject("AA", "AA-1", report.TaskDependencyChangedEvent)
			if visibility == model.ProjectPrivate {
				subject = contracts.PrivateSubject("AA", subject)
			}
			full := recordGrant()
			denied := full
			denied.PublishDeny = append(slices.Clone(full.PublishDeny), subject)
			hub := newPrivateRecordHub(t, denied)
			targetReader := privateRecordReceipts(t, hub.readerA, "notifications.dispatch.>", "private.AA.notifications.>")
			sourceReader := privateRecordReceipts(t, hub.readerB, "private.BB.notifications.>")
			database, broker := storetest.Open(t), events.NewBroker()
			seedRecordProjects(t, database)
			if _, err := database.Pool.Exec(ctx, `update projects set visibility = $1 where key = 'AA'`, visibility); err != nil {
				t.Fatal(err)
			}
			source := appendEvent(t, database, broker, model.Event{IssueKey: new("BB-1"), Type: report.TaskChangedEvent,
				Actor: model.Actor{Kind: "session", ID: "hidden-BB-source"}, Payload: report.TaskChanged{Task: "secret-BB-task"}})
			activateStateOnly(t, database)
			dependents := eachSource(func(_ context.Context, _ store.Queryer, issue string) ([]string, error) {
				if issue != "BB-1" {
					return nil, fmt.Errorf("recursive source lookup for %s", issue)
				}
				return []string{"AA-1", "AA-1"}, nil
			})
			holding(t, Deps{Store: database, Publisher: hub.publisher(t), Broker: broker, TaskPlanDependents: dependents}).scan(ctx, unfenced{})
			var target model.Event
			if err := database.Pool.QueryRow(ctx, `select e.id, e.created_at from outbox_task_reconciliations r
				join events e on e.id = r.target_event_id where r.source_event_id = $1 and r.target_issue = 'AA-1'`, source.ID).Scan(&target.ID, &target.CreatedAt); err != nil {
				t.Fatal(err)
			}
			if target.ID == source.ID {
				t.Fatal("target reconciliation reused its hidden source event")
			}
			if row := readTaskWakeDelivery(t, database, target.ID); row.publishedAt != nil || row.attempts != 1 {
				t.Fatalf("denied target reconciliation was not left owed: %+v", row)
			}
			for _, message := range streamMessages(t, hub.admin) {
				if strings.HasPrefix(message.Subject, "notifications.dispatch.") || strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
					t.Fatalf("denied target leaked through %s: %s", message.Subject, message.Data)
				}
			}
			hub.regrant(t, full)
			if _, err := database.Pool.Exec(ctx, `update event_delivery_state set next_attempt_at = now() - interval '1 second' where id = $1`, target.ID); err != nil {
				t.Fatal(err)
			}
			holding(t, Deps{Store: database, Publisher: hub.publisher(t), Broker: events.NewBroker(), TaskPlanDependents: dependents}).scan(ctx, unfenced{})
			const targetBarrier = "private.AA.notifications.dispatch.project.AA.target_barrier"
			const sourceBarrier = "private.BB.notifications.dispatch.project.BB.source_barrier"
			for _, barrier := range []string{targetBarrier, sourceBarrier} {
				if err := hub.admin.Publish(barrier, []byte("barrier")); err != nil {
					t.Fatal(err)
				}
			}
			flushSubscriber(t, hub.admin)
			targetMessages := readPrivateRecordBarrier(t, targetReader, targetBarrier)
			if len(targetMessages) != 1 {
				t.Fatalf("target reader received %d frames, want one target wake", len(targetMessages))
			}
			message := targetMessages[0]
			item := recordEnvelope(t, message.Data)
			if message.Subject != subject || item.EventID != events.EnvelopeEventID(target.ID) || item.IssuedAt != target.CreatedAt.UnixMilli() ||
				strings.Contains(string(message.Data), "BB") || strings.Contains(string(message.Data), "hidden") || strings.Contains(string(message.Data), "secret") {
				t.Fatalf("target reader received source identity or changed receipt/time on %s: %s", message.Subject, message.Data)
			}
			privateRecordDependencyWake(t, message.Subject, item)
			sourceMessages := readPrivateRecordBarrier(t, sourceReader, sourceBarrier)
			if len(sourceMessages) != 1 {
				t.Fatalf("source reader received %d frames, want its ordinary source alone", len(sourceMessages))
			}
			for _, message := range sourceMessages {
				if strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) || sourceEventID(t, recordEnvelope(t, message.Data)) != source.ID {
					t.Fatalf("source reader received a target copy on %s: %s", message.Subject, message.Data)
				}
			}
			if row := readTaskWakeDelivery(t, database, target.ID); row.publishedAt == nil || !slices.Equal(row.destinations, []string{subject}) {
				t.Fatalf("target reconciliation did not retain one canonical completion: %+v", row)
			}
			var count int
			if err := database.Pool.QueryRow(ctx, `select count(*) from outbox_task_reconciliations where source_event_id = $1`, source.ID).Scan(&count); err != nil || count != 1 {
				t.Fatalf("restart minted %d target associations: %v", count, err)
			}
		})
	}
}

func eachSource(read func(context.Context, store.Queryer, string) ([]string, error)) func(context.Context, store.Queryer, []string) (map[string][]string, error) {
	return func(ctx context.Context, q store.Queryer, sources []string) (map[string][]string, error) {
		found := make(map[string][]string, len(sources))
		for _, source := range sources {
			issues, err := read(ctx, q, source)
			if err != nil {
				return nil, err
			}
			found[source] = issues
		}
		return found, nil
	}
}
