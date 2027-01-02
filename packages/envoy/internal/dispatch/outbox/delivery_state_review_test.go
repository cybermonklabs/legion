package outbox

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
<<<<<<< HEAD
	"github.com/sjawhar/envoy/internal/dispatch/outbox/copyrule"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
=======
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

<<<<<<< HEAD
func TestDeliveryStateRollbackMetadataKeepsNewerCompletion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	activateStateOnly(t, database)
	box := holding(t, Deps{Store: database})
	if _, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: published,
		reached: []string{"notifications.agent.rollback"}, owedKnown: true, owed: []string{}, owedSeq: 1}},
		box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	version := deliveryVersion(t, database, id)
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_rollout set legacy_writes = true`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update events set payload = payload || '{"rollback_metadata":true}' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	var complete bool
	var reached []string
	var queued int
	if err := database.Pool.QueryRow(t.Context(), `select s.published_at is not null, s.published_destinations,
		(select count(*) from event_delivery_queue where id = s.id)
		from event_delivery_state s where id = $1`, id).Scan(&complete, &reached, &queued); err != nil {
		t.Fatal(err)
	}
	if !complete || !slices.Equal(reached, []string{"notifications.agent.rollback"}) || queued != 0 || deliveryVersion(t, database, id) != version {
		t.Fatalf("metadata update lost authoritative completion: complete=%t reached=%v queued=%d", complete, reached, queued)
	}
}

func TestDeliveryStateFallbackReadsMixedRowsInBothPlanModes(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["plan_cache_mode"] = mode
			})
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			seedSecondIssue(t, database, "T-2")
			seeded := seedUnpublishedEvents(t, database, broker, 2)
			first, second := seeded[0], seeded[1]
			third := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-2"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: "fallback-third", IssueKey: new("T-2"), Body: "another owner"}},
			})
			publishedEvent := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-2"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: "fallback-published", IssueKey: new("T-2"), Body: "already delivered"}},
			})
			at := time.Now().Add(-10 * time.Minute).UTC().Truncate(time.Microsecond)
			if _, err := database.Pool.Exec(t.Context(), `update events set created_at = $2 where id = $1`, first, at); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() + interval '1 hour',
				published_destinations = array['notifications.agent.partial'] where id = $1`, first); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(t.Context(), `update events set published_at = now() - interval '2 minutes',
				published_destinations = array['notifications.agent.legacy'] where id = $1`, publishedEvent.ID); err != nil {
				t.Fatal(err)
			}
			missing := []int64{first, publishedEvent.ID}
			leaveDeliveryRowsUnseeded(t, database, missing)
			box := holding(t, Deps{Store: database})
			pending, stopped, _, err := readBatch(t.Context(), box.deps, box.instance)
			if err != nil || stopped || !slices.Equal(pendingIDs(pending), []int64{first, second, third.ID}) {
				t.Fatalf("mixed claim = %v, stopped=%t, %v", pendingIDs(pending), stopped, err)
			}
			if pending[0].due || !pending[1].due || !pending[2].due {
				t.Fatalf("mixed claim due = %t/%t/%t", pending[0].due, pending[1].due, pending[2].due)
			}
			if delay, waiting := box.nextRetry(t.Context(), false); !waiting || delay < 50*time.Minute || delay > time.Hour {
				t.Fatalf("legacy retry = %v, waiting=%t", delay, waiting)
			}
			var oldest *time.Time
			if err := database.Pool.QueryRow(t.Context(), readOldestUnsentSQL).Scan(&oldest); err != nil || oldest == nil || !oldest.Equal(at) {
				t.Fatalf("legacy oldest = %v, want %v: %v", oldest, at, err)
			}
			blocker, err := copyrule.Holder(t.Context(), database.Pool, second, "notifications.agent.next", nil)
			if err != nil || blocker == nil || blocker.EventID != first {
				t.Fatalf("legacy mention blocker = %+v, want event %d: %v", blocker, first, err)
			}
			position, err := sessionanswers.PositionAt(t.Context(), database.Pool, *model.ServerViewer, publishedEvent.ID, at.Add(-time.Hour))
			if err != nil || !position.Unsettled.Equal(at) {
				t.Fatalf("legacy answers unsettled = %v, want %v: %v", position.Unsettled, at, err)
			}
			if _, err := database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
				t.Fatal(err)
			}
			var partial, complete int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from event_recipients where event_id = $1 and addressee = 'partial'),
				(select count(*) from event_recipients where event_id = $2 and addressee = 'legacy')`,
				first, publishedEvent.ID).Scan(&partial, &complete); err != nil || partial != 1 || complete != 1 {
				t.Fatalf("legacy catch-up partial=%d published=%d: %v", partial, complete, err)
			}
			if _, err := database.Pool.Exec(t.Context(), `update events set published_at = now() - interval '1 minute'
				where id = any($1::bigint[])`, []int64{first, second, third.ID}); err != nil {
				t.Fatal(err)
			}
			leaveDeliveryRowsUnseeded(t, database, missing)
			if _, err := database.Pool.Exec(t.Context(), `delete from event_recipients_catch_up`); err != nil {
				t.Fatal(err)
			}
			position, err = sessionanswers.PositionAt(t.Context(), database.Pool, *model.ServerViewer, publishedEvent.ID, at.Add(-time.Hour))
			if err != nil || !position.Unsettled.Equal(at) {
				t.Fatalf("uncursored legacy publication = %v, want %v: %v", position.Unsettled, at, err)
			}
		})
	}
}

func TestDeliveryStateUnfinishedRolloutExecutesLegacyClaimArm(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["plan_cache_mode"] = mode
			})
			seedIssue(t, database, "T-1", nil)
			ids := seedUnpublishedEvents(t, database, events.NewBroker(), 2)
			leaveDeliveryRowsUnseeded(t, database, ids[:1])
			box := holding(t, Deps{Store: database})
			for _, seeded := range []bool{false, true} {
				if seeded {
					if complete, err := events.SeedDeliveryState(t.Context(), database, events.NewHorizon(database.Pool), 32); err != nil || !complete {
						t.Fatalf("finish the two-event rollout: complete=%t, %v", complete, err)
					}
				}
				pending, stopped, err := readRows(t.Context(), box.deps, box.instance, []string{})
				if err != nil || stopped || !slices.Equal(pendingIDs(pending), ids) {
					t.Fatalf("seeded=%t: claimed %v, stopped=%t, %v; want %v", seeded, pendingIDs(pending), stopped, err, ids)
				}
				var body []byte
				if err := database.Pool.QueryRow(t.Context(), `explain (analyze, buffers, format json)
					select id from event_delivery_outstanding order by id`).Scan(&body); err != nil {
					t.Fatal(err)
				}
				var plans []struct {
					Plan planNode `json:"Plan"`
				}
				if err := json.Unmarshal(body, &plans); err != nil || len(plans) != 1 {
					t.Fatalf("decode outstanding plan: %v\n%s", err, body)
				}
				legacyExecuted := false
				plans[0].Plan.walk(func(node planNode) {
					legacyExecuted = legacyExecuted || node.Relation == "events"
				})
				if legacyExecuted == seeded {
					t.Fatalf("seeded=%t: legacy events arm executed=%t, want %t:\n%s", seeded, legacyExecuted, !seeded, body)
				}
			}
		})
	}
}

func leaveDeliveryRowsUnseeded(t *testing.T, database *store.Store, ids []int64) {
	t.Helper()
	for _, statement := range []string{
		`delete from event_delivery_queue where id = any($1::bigint[])`,
		`delete from event_delivery_publications where id = any($1::bigint[])`,
		`delete from event_delivery_state where id = any($1::bigint[])`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, ids); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_rollout set seeded = false,
		cursor_id = 0, through_id = (select max(id) from events)`); err != nil {
		t.Fatal(err)
	}
}

func TestDeliveryStateSettlesALegacyRowWithoutState(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	if _, err := database.Pool.Exec(t.Context(), `update events set published_destinations = array['notifications.agent.earlier'],
		owed_keys = '{}', owed_seq = 1 where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	leaveDeliveryRowsUnseeded(t, database, []int64{id})
	box := holding(t, Deps{Store: database})
	if holds, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: published,
		reached: []string{"notifications.agent.later"}}}, box.instance, graphWrite{}); err != nil || !holds {
		t.Fatalf("legacy settlement holds=%t: %v", holds, err)
	}
	var equal, complete bool
	var reached, owed []string
	if err := database.Pool.QueryRow(t.Context(), `select
		(e.published_at, e.published_destinations, e.owed_keys) is not distinct from
		(s.published_at, s.published_destinations, s.owed_keys), s.published_at is not null,
		s.published_destinations, s.owed_keys from events e join event_delivery_state s using (id) where e.id = $1`,
		id).Scan(&equal, &complete, &reached, &owed); err != nil {
		t.Fatal(err)
	}
	if !equal || !complete || !slices.Equal(reached, []string{"notifications.agent.earlier", "notifications.agent.later"}) || owed == nil || len(owed) != 0 {
		t.Fatalf("legacy settlement equal=%t complete=%t reached=%v owed=%#v", equal, complete, reached, owed)
	}
}

func TestDeliveryStateCompatibilityNoOpKeepsEventAndQueueVersions(t *testing.T) {
=======
func TestDeliveryStateNoOpKeepsEventAndQueueVersions(t *testing.T) {
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	box := holding(t, Deps{Store: database})
	before := committedEvent(t, database, id)
	state := deliveryVersion(t, database, id)
	var queue string
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text from event_delivery_queue where id = $1`, id).Scan(&queue); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: released}}, box.instance, graphWrite{}); err != nil {
			t.Fatal(err)
		}
	}
	var after string
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text from event_delivery_queue where id = $1`, id).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if committedEvent(t, database, id) != before || deliveryVersion(t, database, id) != state || after != queue {
		t.Fatalf("a no-op wrote an event, state or queue: queue %s -> %s", queue, after)
	}
	if _, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: owedAgain,
		owedKnown: true, owed: []string{"notifications.agent.changed"}, owedSeq: 1}}, box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	var owed []string
	if err := database.Pool.QueryRow(t.Context(), `select owed_keys from event_delivery_state where id = $1`, id).Scan(&owed); err != nil ||
		!slices.Equal(owed, []string{"notifications.agent.changed"}) || deliveryVersion(t, database, id) == state {
		t.Fatalf("changed owed snapshot did not change state: owed=%v %v", owed, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text from event_delivery_queue where id = $1`, id).Scan(&after); err != nil || after != queue {
		t.Fatalf("changed owed snapshot rewrote an unchanged queue tuple: %s -> %s: %v", queue, after, err)
	}
}

func TestDeliveryStateOnlyAdditionalOutcomes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	ids := seedUnpublishedEvents(t, database, broker, 5)
	box := holding(t, Deps{Store: database})
	before := make([][3]string, len(ids))
	for i, id := range ids {
		before[i] = committedEvent(t, database, id)
	}
	until := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Microsecond)
	delay := time.Hour
	for _, result := range []outcome{
		{id: ids[0], state: blocked, delay: &delay, until: &until},
		{id: ids[1], state: owedAgain, owedKnown: true, owed: []string{"notifications.agent.changed"}, owedSeq: 5},
	} {
		if _, _, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graphWrite{}); err != nil {
			t.Fatal(err)
		}
	}
	var next time.Time
	var attempts, sequence int
	var owed []string
	if err := database.Pool.QueryRow(t.Context(), `select next_attempt_at, attempt_count from event_delivery_state where id = $1`, ids[0]).Scan(&next, &attempts); err != nil || !next.Equal(until) || attempts != 0 {
		t.Fatalf("blocked next=%v attempts=%d: %v", next, attempts, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select owed_keys, owed_seq from event_delivery_state where id = $1`, ids[1]).Scan(&owed, &sequence); err != nil || !slices.Equal(owed, []string{"notifications.agent.changed"}) || sequence != 5 {
		t.Fatalf("changed owed=%v seq=%d: %v", owed, sequence, err)
	}
	current := holding(t, Deps{Store: database})
	for _, result := range []outcome{
		{id: ids[2], state: released, refused: []refusedDestination{{subject: "notifications.agent.refused", err: invalidDirectSubject}}},
		{id: ids[3], state: released, recipients: []eventRecipient{{Kind: model.RecipientKindSession, Addressee: "late-recipient", Reason: model.RecipientReasonPublished}}},
	} {
		if holds, _, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graphWrite{}); err != nil || holds {
			t.Fatalf("without-hold record holds=%t: %v", holds, err)
		}
	}
	var refusal string
	var recipients int
	if err := database.Pool.QueryRow(t.Context(), `select refused_destinations->>'notifications.agent.refused'
		from event_delivery_state where id = $1`, ids[2]).Scan(&refusal); err != nil || refusal != invalidDirectSubject {
		t.Fatalf("refusal-only state=%q: %v", refusal, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_recipients
		where event_id = $1 and addressee = 'late-recipient'`, ids[3]).Scan(&recipients); err != nil || recipients != 1 {
		t.Fatalf("recipient-only rows=%d: %v", recipients, err)
	}
	if _, _, err := recordBatch(t.Context(), current.deps, []outcome{{id: ids[4], state: published}}, current.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	version := deliveryVersion(t, database, ids[4])
	if _, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: ids[4], state: released,
		reached:    []string{"notifications.agent.too-late"},
		recipients: []eventRecipient{{Kind: model.RecipientKindSession, Addressee: "too-late", Reason: model.RecipientReasonPublished}}}},
		box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_recipients
		where event_id = $1 and addressee = 'too-late'`, ids[4]).Scan(&recipients); err != nil || recipients != 0 || deliveryVersion(t, database, ids[4]) != version {
		t.Fatalf("post-publication ack added recipients=%d or changed state: %v", recipients, err)
	}
	for i, id := range ids {
		if committedEvent(t, database, id) != before[i] {
			t.Fatalf("additional outcome changed committed event %d", id)
		}
	}
}

func TestDeliveryStateOverlappingRecordsLockIDsInOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	ids := seedUnpublishedEvents(t, database, broker, 2)
	box := holding(t, Deps{Store: database})
	lower := beginRecordHold(t, t.Context(), database, "lower delivery state")
	upper := beginRecordHold(t, t.Context(), database, "upper delivery state")
	if _, err := lower.tx.Exec(t.Context(), `select from event_delivery_state where id = $1 for no key update`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := upper.tx.Exec(t.Context(), `select from event_delivery_state where id = $1 for no key update`, ids[1]); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 2)
	var backends []uint32
	for _, order := range [][]int64{{ids[1], ids[0]}, {ids[0], ids[1]}} {
		separate := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		})
		var pid uint32
		if err := separate.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		backends = append(backends, pid)
		deps := box.deps
		deps.Store, deps.lanes = separate, newLanes(func() {})
		go func() {
			ctx := poolguard.ForConcurrentWorker(t.Context())
			_, _, err := recordBatch(ctx, deps, []outcome{
				{id: order[0], state: published}, {id: order[1], state: published},
			}, box.instance, graphWrite{})
			finished <- err
		}()
	}
	storetest.WaitForEachQueuedBehind(t, lower.tx, backends[0], backends[1])
	if waits := holdsTheRecordWaitsOn(t, t.Context(), database, []*recordHold{upper}); len(waits) != 0 {
		t.Fatal("an opposite-order record locked the upper state before the lower state")
	}
	lower.release()
	testwait.Eventually(t, "the first record to wait on the upper state", func() bool {
		return len(holdsTheRecordWaitsOn(t, t.Context(), database, []*recordHold{upper})) != 0
	})
	upper.release()
	for range 2 {
		if err := testwait.Receive(t, "both overlapping records to finish", finished); err != nil {
			t.Fatal(err)
		}
	}
	var complete int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery_state
		where id = any($1::bigint[]) and published_at is not null`, ids).Scan(&complete); err != nil || complete != 2 {
		t.Fatalf("overlapping records completed %d events: %v", complete, err)
	}
}

func TestDeliveryStateControllerWakeLocksIDsBeforeUpdating(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var ids []int64
	rows, err := database.Pool.Query(t.Context(), `with written as (
			insert into events (project_key, seq, type, actor, payload, notify)
			select 'TT', n, 'controller.feed', '{"kind":"system","id":"test"}', '{}', false
			from generate_series(1, 2) n
			returning id
		), delivered as (
			insert into event_delivery_state (id, next_attempt_at) select id, now() + interval '1 hour' from written
		)
		select id from written`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state
		set next_attempt_at = now() + interval '2 hours' where id = $1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	held := beginRecordHold(t, t.Context(), database, "lower controller delivery")
	if _, err := held.tx.Exec(t.Context(), `select from event_delivery_state where id = $1 for no key update`, ids[0]); err != nil {
		t.Fatal(err)
	}
	separate := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		for _, setting := range []string{"enable_indexscan", "enable_indexonlyscan", "enable_bitmapscan", "enable_mergejoin"} {
			config.ConnConfig.RuntimeParams[setting] = "off"
		}
	})
	var pid uint32
	if err := separate.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{}, 1)
	go func() {
		New(Deps{Store: separate}).makeControllerFeedsDue(poolguard.ForConcurrentWorker(t.Context()), []string{"TT"})
		finished <- struct{}{}
	}()
	if _, early := storetest.WaitForQueuedBehind(t, held.tx, pid, finished); early {
		t.Fatal("controller wake finished before the lower state lock was released")
	}
	if _, err := held.tx.Exec(t.Context(), `select from event_delivery_state where id = $1 for no key update nowait`, ids[1]); err != nil {
		t.Fatalf("controller wake locked the higher state before the lower state: %v", err)
	}
	held.release()
	testwait.Receive(t, "the controller wake to finish in id order", finished)
	var due int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery_state
		where id = any($1::bigint[]) and next_attempt_at <= now()`, ids).Scan(&due); err != nil || due != 2 {
		t.Fatalf("controller wake made %d rows due: %v", due, err)
	}
}

func TestDeliveryStateInsertSchedulesEachStateShape(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	for seq, row := range []struct {
		name        string
		kind        string
		actor       string
		payload     string
		retry       bool
		published   bool
		queued      int
		publication int
	}{
		{name: "ordinary", kind: "issue.updated", actor: "system", payload: "{}", queued: 1},
		{name: "future retry", kind: "issue.updated", actor: "system", payload: "{}", retry: true, queued: 1},
		{name: "controller feed", kind: "controller.feed", actor: "system", payload: "{}", queued: 1},
		{name: "pending", kind: "message.created", actor: "system", payload: `{"pending":true}`},
		{name: "published user", kind: "comment.created", actor: "user", payload: "{}", published: true, publication: 1},
		{name: "published system", kind: "comment.created", actor: "system", payload: "{}", published: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := new("T-1")
			var project *string
			if row.kind == "controller.feed" {
				issue, project = nil, new("TT")
			}
			var id int64
			if err := database.Pool.QueryRow(t.Context(), `
				with written as (
					insert into events (issue_key, project_key, seq, type, actor, payload, notify)
					values ($1, $2, $3, $4, jsonb_build_object('kind', $5::text, 'id', 'test'), $6::jsonb, false)
					returning id
				), delivered as (
					insert into event_delivery_state (id, published_at, next_attempt_at)
					select id, case when $7::boolean then now() end, case when $8::boolean then now() + interval '1 hour' end
					from written
				)
				select id from written`, issue, project, seq+1, row.kind, row.actor, row.payload, row.published, row.retry).Scan(&id); err != nil {
				t.Fatal(err)
			}
			assertInsertedDeliverySchedule(t, database, id, row.queued, row.publication)
			var published, retry bool
			if err := database.Pool.QueryRow(t.Context(), `select published_at is not null, next_attempt_at is not null
				from event_delivery_state where id = $1`, id).Scan(&published, &retry); err != nil || published != row.published || retry != row.retry {
				t.Fatalf("the event's state is published=%t with a retry=%t, %v; want the inserted %t and %t", published, retry, err, row.published, row.retry)
			}
			before := deliveryScheduleVersion(t, database.Pool, id)
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `select event_delivery_schedule($1)`, id)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if after := deliveryScheduleVersion(t, database.Pool, id); after != before {
				t.Fatalf("queue-expression drift or redundant scheduling rewrote queue/publication rows: before=%v after=%v", before, after)
			}
		})
	}
}

func assertInsertedDeliverySchedule(t *testing.T, database *store.Store, id int64, wantQueue, wantPublication int) {
	t.Helper()
	var queueEqual, publicationEqual bool
	var queued, publications int
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from event_delivery_queue where id = e.id),
		coalesce((select (q.owner, q.feed, q.created_at, q.next_attempt_at) is not distinct from
			(coalesce(e.issue_key, e.artifact_id::text, e.project_key), e.type = 'controller.feed', e.created_at, s.next_attempt_at)
			from event_delivery_queue q where q.id = e.id), true),
		(select count(*) from event_delivery_publications where id = e.id),
		coalesce((select (p.published_at, p.created_at) is not distinct from (s.published_at, e.created_at)
			from event_delivery_publications p where p.id = e.id), true)
		from events e join event_delivery_state s using (id) where e.id = $1`, id).Scan(
		&queued, &queueEqual, &publications, &publicationEqual); err != nil {
		t.Fatalf("insert shortcut lost the state or schedule of event %d: %v", id, err)
	}
	if queued != wantQueue || !queueEqual || publications != wantPublication || !publicationEqual {
		t.Fatalf("insert shortcut or copied queue expressions changed event %d: queue=%d/%d equal=%t publications=%d/%d equal=%t",
			id, queued, wantQueue, queueEqual, publications, wantPublication, publicationEqual)
	}
}

func deliveryScheduleVersion(t *testing.T, reader store.Queryer, id int64) [2]string {
	t.Helper()
	var version [2]string
	if err := reader.QueryRow(t.Context(), `select
		coalesce((select jsonb_build_array(q.xmin::text, to_jsonb(q))::text from event_delivery_queue q where id = $1), 'missing'),
		coalesce((select jsonb_build_array(p.xmin::text, to_jsonb(p))::text from event_delivery_publications p where id = $1), 'missing')`,
		id).Scan(&version[0], &version[1]); err != nil {
		t.Fatal(err)
	}
	return version
}

func TestDeliveryStateInsertKeepsPreexistingPublishedStateAuthoritative(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `select nextval('events_id_seq')`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into event_delivery_state (id, published_at, attempt_count, published_destinations)
		values ($1, now(), 3, array['notifications.agent.already'])`, id); err != nil {
		t.Fatal(err)
	}
	var before, after string
	const state = `select jsonb_build_array(s.xmin::text, to_jsonb(s))::text from event_delivery_state s where id = $1`
	if err := database.Pool.QueryRow(t.Context(), state, id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into events (id, issue_key, seq, type, actor, payload, notify)
		values ($1, 'T-1', 1, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false)`, id); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), state, id).Scan(&after); err != nil {
		t.Fatal(err)
	}
	var queued int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery_queue where id = $1`, id).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if after != before || queued != 0 {
		t.Fatalf("unconditional insert return ignored conflicting published state: before=%s after=%s queued=%d", before, after, queued)
	}
}

func TestDeliveryStateAppendSchedulesItsEventOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	if _, err := database.Pool.Exec(t.Context(), `select nextval('events_id_seq')`); err != nil {
		t.Fatal(err)
	}
	issue, alice := model.Event{IssueKey: new("T-1")}, model.Actor{Kind: "user", ID: "alice"}
	comment := issue
	comment.Type, comment.Actor = "comment.created", alice
	comment.Payload = model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-4000-8000-000000000001", Body: "Queued once."}}
	pending := model.SubscriptionRemoveRequested.New(issue, alice, model.SubscriptionRemovedEventPayload{SessionID: "session-asked", Pending: true})
	withdrawn := model.MessageWithdrawn.New(issue, alice, model.MessageWithdrawnEventPayload{})
	for _, row := range []struct {
		name     string
		before   []string
		appended []model.Event
		calls    *int
		queued   int
	}{
		{name: "an append", appended: []model.Event{comment}, calls: new(0), queued: 1},
		{name: "a run of appends in one statement", appended: []model.Event{comment, comment, comment}, calls: new(0), queued: 1},
		{name: "an insert that names no delivery state", calls: new(0), queued: 1},
		{name: "an append over a state row with another retry time", before: []string{
			`insert into event_delivery_state (id, next_attempt_at) select last_value + 1, now() + interval '1 hour' from events_id_seq`,
		}, appended: []model.Event{comment}, calls: new(0), queued: 1},
		{name: "an append over the state and queue rows of an earlier event", before: []string{
			`insert into event_delivery_state (id) select last_value + 1 from events_id_seq`,
			`insert into event_delivery_queue (id, owner, feed, created_at) select last_value + 1, 'T-9', true, now() - interval '1 day' from events_id_seq`,
		}, appended: []model.Event{comment}, calls: new(1), queued: 1},
		{name: "a pending append", appended: []model.Event{pending}},
		{name: "an append stored as published", appended: []model.Event{withdrawn}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			for _, statement := range append([]string{`set local track_functions = 'pl'`}, row.before...) {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			schedules := func() (calls int) {
				t.Helper()
				if err := tx.QueryRow(t.Context(), `select coalesce(sum(calls), 0)::int from pg_stat_xact_user_functions
					where schemaname = 'public' and funcname = 'event_delivery_schedule'`).Scan(&calls); err != nil {
					t.Fatal(err)
				}
				return calls
			}
			before := schedules()
			var ids []int64
			if row.appended == nil {
				var id int64
				if err := tx.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
					values ('T-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', '{}', true) returning id`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			} else if err := store.RunWrite(t.Context(), tx, func(batch *store.WriteBatch) error {
				return events.NewBroker().OwnerAppends(batch).QueueRun(row.appended, func(event model.Event) { ids = append(ids, event.ID) })
			}); err != nil {
				t.Fatal(err)
			}
			if calls := schedules() - before; row.calls != nil && calls != *row.calls {
				t.Errorf("the append of %d events ran event_delivery_schedule %d times, want %d", len(ids), calls, *row.calls)
			}
			for _, id := range ids {
				var stated bool
				var queued, publications int
				if err := tx.QueryRow(t.Context(), `select exists (select from event_delivery_state where id = $1),
					(select count(*) from event_delivery_queue where id = $1),
					(select count(*) from event_delivery_publications where id = $1)`, id).Scan(&stated, &queued, &publications); err != nil {
					t.Fatal(err)
				}
				if !stated || queued != row.queued || publications != 0 {
					t.Errorf("event %d has a state row: %t, %d queue rows and %d publications, want a state row, %d and none", id, stated, queued, publications, row.queued)
				}
				left := deliveryScheduleVersion(t, tx, id)
				if _, err := tx.Exec(t.Context(), `select event_delivery_schedule($1)`, id); err != nil {
					t.Fatal(err)
				}
				if scheduled := deliveryScheduleVersion(t, tx, id); scheduled != left {
					t.Errorf("the append left event %d the queue and publication rows %v, where a schedule of it writes %v", id, left, scheduled)
				}
			}
		})
	}
}

func TestDeliveryStateInsertShortcutKeepsPayloadUpdatesScheduled(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('T-1', 1, 'issue.updated', '{"kind":"system","id":"test"}', '{"pending":true}', false) returning id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	version := deliveryVersion(t, database, id)
	for _, pending := range []bool{true, false, true} {
		if _, err := database.Pool.Exec(t.Context(), `update events set payload = jsonb_build_object('pending', $2::boolean) where id = $1`, id, pending); err != nil {
			t.Fatal(err)
		}
		var queue int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from event_delivery_queue where id = $1`, id).Scan(&queue); err != nil {
			t.Fatal(err)
		}
		wantQueue := 1
		if pending {
			wantQueue = 0
		}
		if queue != wantQueue || deliveryVersion(t, database, id) != version {
			t.Fatalf("insert shortcut escaped into payload updates: pending=%t queue=%d/%d", pending, queue, wantQueue)
		}
	}
}
