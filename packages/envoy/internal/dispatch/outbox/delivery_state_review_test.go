package outbox

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestDeliveryStateRollbackMetadataKeepsNewerCompletion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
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

func TestDeliveryStateNoOpKeepsEventAndQueueVersions(t *testing.T) {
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

func TestDeliveryStateReconciliationAllowsSchemaRollbackAndReapply(t *testing.T) {
	t.Parallel()
	database := storetest.OpenWithReadRole(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	id := seedUnpublishedEvents(t, database, broker, 1)[0]
	box := holding(t, Deps{Store: database})
	delay := time.Hour
	if _, _, err := recordBatch(t.Context(), box.deps, []outcome{{id: id, state: backedOff, attempts: 3,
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
	readerReads := func() (columns int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from pg_attribute a
			where a.attrelid = 'public.events'::regclass and a.attname in ('xmin', 'ctid')
			  and has_column_privilege('dispatch_reader', a.attrelid, a.attnum, 'SELECT')`).Scan(&columns); err != nil {
			t.Fatal(err)
		}
		return columns
	}
	if columns := readerReads(); columns != 2 {
		t.Fatalf("setup: the schema gives dispatch_reader %d of an event's xmin and ctid, want both", columns)
	}
	for _, file := range []string{deliveryStateOnlyDown, "20261230085001_delivery_trigger_owners.down.sql", "20261230085000_delivery_trigger_functions_closed.down.sql", "20261230035500_dispatch_reader_event_row_version.down.sql", "20261229085820_event_delivery_record.down.sql", "20261229085819_event_delivery_state.down.sql"} {
		body, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if err := storetest.RunScript(t.Context(), database.Pool, string(body)); err != nil {
			t.Fatalf("rollback %s: %v", file, err)
		}
	}
	var versions int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from schema_migrations
		where version in (20261229085819, 20261229085820, 20261229191607, 20261230035500, 20261230085000, 20261230085001, 20270101062520)`).Scan(&versions); err != nil || versions != 0 {
		t.Fatalf("rollback kept %d migration records, which would skip the insert-schedule repair, the reader's grant, the functions' rights or the end of the mirror on upgrade: %v", versions, err)
	}
	if columns := readerReads(); columns != 0 {
		t.Fatalf("rollback left dispatch_reader the read of %d of an event's xmin and ctid", columns)
	}
	for _, file := range []string{"20261229085819_event_delivery_state.up.sql", "20261229085820_event_delivery_record.up.sql", deliveryInsertScheduleMigration, "20261230035500_dispatch_reader_event_row_version.up.sql", "20261230085000_delivery_trigger_functions_closed.up.sql", "20261230085001_delivery_trigger_owners.up.sql"} {
		body, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if err := storetest.RunScript(t.Context(), database.Pool, string(body)); err != nil {
			t.Fatalf("reapply %s: %v", file, err)
		}
	}
	if columns := readerReads(); columns != 2 {
		t.Fatalf("the reapplied schema gives dispatch_reader %d of an event's xmin and ctid, want both", columns)
	}
	if err := facts.CopyDeliveryState(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("reapply the end of the mirror: %v", err)
	}
	if committedEvent(t, database, id) != before {
		t.Fatal("schema rollback and reapply changed the event")
	}
	var reached []string
	if err := database.Pool.QueryRow(t.Context(), `select published_destinations from event_delivery_state where id = $1`, id).Scan(&reached); err != nil || !slices.Equal(reached, []string{"notifications.agent.rollback"}) {
		t.Fatalf("reapplied state reached=%v: %v", reached, err)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	var readsBefore, readsAfter int64
	const eventReads = `select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)
		from pg_stat_xact_user_tables where relname = 'events'`
	if err := tx.QueryRow(t.Context(), eventReads).Scan(&readsBefore); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('T-1', 1000, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), eventReads).Scan(&readsAfter); err != nil {
		t.Fatal(err)
	}
	if read := readsAfter - readsBefore; read != 0 {
		t.Errorf("reapply omitted the insert-schedule repair: the append to the issue with its row read %d events, want none", read)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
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

func TestDeliveryStateRollbackLocksBeforeComparingInWriterOrder(t *testing.T) {
	t.Parallel()
	for _, rollback := range []struct {
		file  string
		first []string
	}{
		{file: deliveryStateOnlyDown},
		{file: "20261229085819_event_delivery_state.down.sql", first: []string{deliveryStateOnlyDown, "20261229085820_event_delivery_record.down.sql"}},
	} {
		for _, heldTable := range []string{"events", "event_delivery_rollout"} {
			t.Run(rollback.file+" behind "+heldTable, func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				seedIssue(t, database, "T-1", nil)
				id := seedUnpublishedEvents(t, database, events.NewBroker(), 1)[0]
				for _, file := range rollback.first {
					body, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
					if err != nil {
						t.Fatal(err)
					}
					if err := storetest.RunScript(t.Context(), database.Pool, string(body)); err != nil {
						t.Fatalf("rollback %s: %v", file, err)
					}
				}
				if heldTable == "event_delivery_rollout" {
					if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set
						published_destinations = array['notifications.agent.unreconciled'] where id = $1`, id); err != nil {
						t.Fatal(err)
					}
				}
				down, err := fs.ReadFile(store.Migrations(), "migrations/"+rollback.file)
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
					finished <- storetest.RunScript(poolguard.ForConcurrentWorker(t.Context()), separate.Pool, string(down))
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
}

const (
	deliveryInsertScheduleMigration = "20261229191607_event_delivery_insert_schedule.up.sql"
	deliveryStateOnlyDown           = "20270101062520_event_delivery_state_only.down.sql"
)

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

func deliveryTriggerDefinition(t *testing.T, file, name string) string {
	t.Helper()
	body, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	start := strings.Index(text, "function "+name+"()")
	if start < 0 {
		t.Fatalf("%s has no definition of %s", file, name)
	}
	text = text[start:]
	end := strings.Index(text, "\n$$;")
	if end < 0 {
		t.Fatalf("%s has no terminator for %s", file, name)
	}
	return "create or replace " + text[:end+4]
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
		}, appended: []model.Event{comment}, calls: new(1), queued: 1},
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

func TestDeliveryStateInsertScheduleMigrationPassesAnOpenEventWriter(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	for _, name := range []string{"event_delivery_changed", "event_delivery_from_legacy"} {
		if _, err := database.Pool.Exec(t.Context(), deliveryTriggerDefinition(t, "20261229085819_event_delivery_state.up.sql", name)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from schema_migrations where version = 20261229191607`); err != nil {
		t.Fatal(err)
	}
	writer, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(t.Context())
	const insert = `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('T-1', $1, 'issue.updated', '{"kind":"system","id":"test"}', '{}', false) returning id`
	var before, after int64
	if err := writer.QueryRow(t.Context(), insert, 1).Scan(&before); err != nil {
		t.Fatal(err)
	}
	separate := storetest.SecondProcess(t, database)
	if err := separate.Migrate(testwait.Context(t)); err != nil {
		t.Fatalf("function replacement took a table lock behind the open event writer: %v", err)
	}
	if err := writer.QueryRow(t.Context(), insert, 2).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{before, after} {
		assertInsertedDeliverySchedule(t, database, id, 1, 0)
	}
}
