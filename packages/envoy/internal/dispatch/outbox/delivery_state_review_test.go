package outbox

import (
	"encoding/json"
	"io/fs"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestDeliveryStateRollbackMetadataKeepsNewerCompletion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	activateStateOnly(t, database)
	box := holding(t, Deps{Store: database})
	if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: published,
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
				Payload: model.Message{ID: "fallback-third", IssueKey: new("T-2"), Body: "another owner"},
			})
			publishedEvent := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-2"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.Message{ID: "fallback-published", IssueKey: new("T-2"), Body: "already delivered"},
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
			if delay, waiting := box.nextRetry(t.Context(), false, false); !waiting || delay < 50*time.Minute || delay > time.Hour {
				t.Fatalf("legacy retry = %v, waiting=%t", delay, waiting)
			}
			var oldest *time.Time
			if err := database.Pool.QueryRow(t.Context(), readOldestUnsentSQL).Scan(&oldest); err != nil || oldest == nil || !oldest.Equal(at) {
				t.Fatalf("legacy oldest = %v, want %v: %v", oldest, at, err)
			}
			var blocker int64
			var failure *string
			if err := database.Pool.QueryRow(t.Context(), model.MentionCopyHolderSQL, second, "notifications.agent.next").Scan(&blocker, &failure); err != nil || blocker != first {
				t.Fatalf("legacy mention blocker = %d, want %d: %v", blocker, first, err)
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
	if holds, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: published,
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
		if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: released}}, box.instance, graphWrite{}); err != nil {
			t.Fatal(err)
		}
	}
	var after string
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text from event_delivery_queue where id = $1`, id).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if committedEvent(t, database, id) != before || deliveryVersion(t, database, id) != state || after != queue {
		t.Fatalf("compatibility no-op wrote an event, state or queue: queue %s -> %s", queue, after)
	}
	if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: owedAgain,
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
	activateStateOnly(t, database)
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
		if _, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graphWrite{}); err != nil {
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
		if holds, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graphWrite{}); err != nil || holds {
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
	if _, err := recordBatch(t.Context(), current.deps, []outcome{{id: ids[4], state: published}}, current.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	version := deliveryVersion(t, database, ids[4])
	if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: ids[4], state: released,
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
	activateStateOnly(t, database)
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
			_, err := recordBatch(ctx, deps, []outcome{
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

func TestDeliveryStateReconciliationAllowsSchemaRollbackAndReapply(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	activateStateOnly(t, database)
	box := holding(t, Deps{Store: database})
	delay := time.Hour
	if _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: backedOff, attempts: 3,
		delay: &delay, failure: "rollback", reached: []string{"notifications.agent.rollback"},
		refused:   []refusedDestination{{subject: "notifications.agent.refused", err: invalidDirectSubject}},
		owedKnown: true, owed: []string{}, owedSeq: 1}}, box.instance, graphWrite{}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_rollout set legacy_writes = true`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update events e set
		published_at = s.published_at, attempt_count = s.attempt_count, next_attempt_at = s.next_attempt_at,
		published_destinations = s.published_destinations, publish_error = s.publish_error,
		refused_destinations = s.refused_destinations, owed_keys = s.owed_keys, owed_seq = s.owed_seq
		from event_delivery_state s where e.id = s.id and
		(e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations, e.publish_error,
		 e.refused_destinations, e.owed_keys, e.owed_seq) is distinct from
		(s.published_at, s.attempt_count, s.next_attempt_at, s.published_destinations, s.publish_error,
		 s.refused_destinations, s.owed_keys, s.owed_seq)`); err != nil {
		t.Fatal(err)
	}
	before := committedEvent(t, database, id)
	for _, file := range []string{"20261229093646_outbox_task_reconciliations.down.sql", "20261229085820_event_delivery_record.down.sql", "20261229085819_event_delivery_state.down.sql"} {
		body, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), string(body))
			return err
		}); err != nil {
			t.Fatalf("rollback %s: %v", file, err)
		}
	}
	var versions int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from schema_migrations
		where version in (20261229085819, 20261229085820, 20261229093646)`).Scan(&versions); err != nil || versions != 0 {
		t.Fatalf("rollback kept %d migration records: %v", versions, err)
	}
	for _, file := range []string{"20261229085819_event_delivery_state.up.sql", "20261229085820_event_delivery_record.up.sql", "20261229093646_outbox_task_reconciliations.up.sql"} {
		body, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), string(body)); err != nil {
			t.Fatalf("reapply %s: %v", file, err)
		}
	}
	if _, err := events.SeedDeliveryState(t.Context(), database, events.NewHorizon(database.Pool), 32); err != nil {
		t.Fatal(err)
	}
	if committedEvent(t, database, id) != before {
		t.Fatal("schema rollback and reapply changed the event")
	}
	var reached []string
	if err := database.Pool.QueryRow(t.Context(), `select published_destinations from event_delivery_state where id = $1`, id).Scan(&reached); err != nil || !slices.Equal(reached, []string{"notifications.agent.rollback"}) {
		t.Fatalf("reapplied state reached=%v: %v", reached, err)
	}
}

func TestDeliveryStateModeChangeDuringMirrorRollsBackAndRetries(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	box := holding(t, Deps{Store: database})
	before, version := committedEvent(t, database, id), deliveryVersion(t, database, id)
	if _, err := database.Pool.Exec(t.Context(), `create function change_delivery_mode() returns trigger language plpgsql as $$
		begin update event_delivery_rollout set legacy_writes = false; return null; end $$;
		create trigger change_delivery_mode after update on event_delivery_state
		for each row execute function change_delivery_mode()`); err != nil {
		t.Fatal(err)
	}
	result := outcome{id: id, state: published, reached: []string{"notifications.agent.mode-change"}}
	if _, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graphWrite{}); !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Fatalf("mode changed inside mirror returned %v, want SQLSTATE 55000", err)
	}
	if committedEvent(t, database, id) != before || deliveryVersion(t, database, id) != version {
		t.Fatal("refused mirroring record changed event or state")
	}
	var legacy bool
	if err := database.Pool.QueryRow(t.Context(), `select legacy_writes from event_delivery_rollout`).Scan(&legacy); err != nil || !legacy {
		t.Fatalf("failed record kept its mode change: legacy=%t %v", legacy, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `drop trigger change_delivery_mode on event_delivery_state`); err != nil {
		t.Fatal(err)
	}
	if holds, err := recordBatch(t.Context(), box.deps, []outcome{result}, box.instance, graphWrite{}); err != nil || !holds {
		t.Fatalf("clean mirror retry holds=%t: %v", holds, err)
	}
	var equal bool
	if err := database.Pool.QueryRow(t.Context(), `select e.published_at is not null and
		(e.published_at, e.published_destinations) is not distinct from (s.published_at, s.published_destinations)
		from events e join event_delivery_state s using (id) where e.id = $1`, id).Scan(&equal); err != nil || !equal {
		t.Fatalf("clean mirror retry disagreed: equal=%t %v", equal, err)
	}
}

func TestDeliveryStateControllerWakeLocksIDsBeforeUpdating(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var ids []int64
	rows, err := database.Pool.Query(t.Context(), `insert into events (project_key, seq, type, actor, payload, notify, next_attempt_at)
		select 'TT', n, 'controller.feed', '{"kind":"system","id":"test"}', '{}', false, now() + interval '1 hour'
		from generate_series(1, 2) n returning id`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err = pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	activateStateOnly(t, database)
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

func TestDeliveryStateRollbackLocksBeforeComparingInWriterOrder(t *testing.T) {
	t.Parallel()
	for _, heldTable := range []string{"events", "event_delivery_rollout"} {
		t.Run(heldTable, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			id := seedUnpublishedEvents(t, database, events.NewBroker(), 1)[0]
			for _, name := range []string{
				"20261229093646_outbox_task_reconciliations.down.sql",
				"20261229085820_event_delivery_record.down.sql",
			} {
				down, err := fs.ReadFile(store.Migrations(), "migrations/"+name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(t.Context(), string(down)); err != nil {
					t.Fatal(err)
				}
			}
			if heldTable == "event_delivery_rollout" {
				if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set
					published_destinations = array['notifications.agent.unreconciled'] where id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			down, err := fs.ReadFile(store.Migrations(), "migrations/20261229085819_event_delivery_state.down.sql")
			if err != nil {
				t.Fatal(err)
			}
			held := beginRecordHold(t, t.Context(), database, heldTable)
			if _, err := held.tx.Exec(t.Context(), "lock table "+heldTable+" in access share mode"); err != nil {
				t.Fatal(err)
			}
			separate := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			})
			var pid uint32
			if err := separate.Pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() {
				ctx := poolguard.ForConcurrentWorker(t.Context())
				finished <- pgx.BeginFunc(ctx, separate.Pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, string(down))
					return err
				})
			}()
			if result, early := storetest.WaitForQueuedBehind(t, held.tx, pid, finished); early {
				t.Fatalf("rollback compared or removed schema before its lock: %v", result)
			}
			if heldTable == "events" {
				if _, err := held.tx.Exec(t.Context(), `lock table event_delivery_rollout in access share mode nowait`); err != nil {
					t.Fatalf("rollback locked rollout before waiting for the event writer: %v", err)
				}
			} else {
				var locked int
				if err := held.tx.QueryRow(t.Context(), `select count(*) from pg_locks where pid = $1 and granted
					and mode = 'AccessExclusiveLock' and relation in ('events'::regclass, 'event_delivery_state'::regclass)`, pid).Scan(&locked); err != nil || locked != 2 {
					t.Fatalf("rollback held %d of event/state locks before its comparison, want 2: %v", locked, err)
				}
			}
			held.release()
			err = testwait.Receive(t, "rollback after the writer's lock ends", finished)
			if heldTable == "event_delivery_rollout" {
				if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
					t.Fatalf("unreconciled rollback returned %v, want SQLSTATE 55000", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
