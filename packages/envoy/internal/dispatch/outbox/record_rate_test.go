package outbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	recordWrites = "insert on event_recipients"

	rateCommitPace = 230 * time.Millisecond

	sizeIssues      = 100
	sizeRounds      = 20
	olderIssues     = 10_000
	olderIssueDepth = 100
)

var olderEventsDelivery = []string{bulkDeliverySeed[0], `analyze event_delivery_state`}

type rateCase struct {
	name          string
	sleep         time.Duration
	commits, each int
}

//nolint:paralleltest // it times records, so no other test may load its database.
func TestOutboxRecordRate(t *testing.T) {
	for _, c := range []rateCase{
		{name: "10_commits_of_50_sleep_0ms", commits: 10, each: 50},
		{name: "10_commits_of_50_sleep_3ms", sleep: 3 * time.Millisecond, commits: 10, each: 50},
		{name: "10_commits_of_50_sleep_6.5ms", sleep: 6500 * time.Microsecond, commits: 10, each: 50},
		{name: "1_commit_of_342_sleep_6.5ms", sleep: 6500 * time.Microsecond, commits: 1, each: 342},
	} {
		t.Run(c.name, func(t *testing.T) { measureRecordRate(t, c) })
	}
}

//nolint:paralleltest // it times records, so no other test may load its database.
func TestOutboxRecordSize(t *testing.T) {
	database := storetest.Open(t)
	keepLegacyWrites(t, database)
	seedRateIssues(t, database, sizeIssues)
	measureRecordSize(t, database, "no older events")
	loadOlderEvents(t, database)
	measureRecordSize(t, database, fmt.Sprintf("%d older events", olderIssues*olderIssueDepth))
}

func measureRecordRate(t *testing.T, c rateCase) {
	t.Helper()
	database := storetest.Open(t)
	keepLegacyWrites(t, database)
	seedRateIssues(t, database, c.commits*c.each)
	slowRecords(t, database, c.sleep)
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect to NATS: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })

	times := newRecordTimes(c.commits * c.each)
	broker := events.NewBroker()
	outbox := wiredOutbox(t, times.trace(t, database), client, client, broker)
	atRest := restReading(t, outbox)
	stop := runOn(t, outbox)
	defer stop()
	atRest("the outbox to take the publisher hold, listen and wait")

	var appended []model.Event
	committed := map[int64]time.Time{}
	var firstCommit, lastCommit time.Time
	pace := time.NewTicker(rateCommitPace)
	defer pace.Stop()
	for commit := range c.commits {
		if commit > 0 {
			<-pace.C
		}
		written := appendEvents(t, database, broker, deploysOn(commit*c.each+1, c.each)...)
		lastCommit = time.Now()
		if commit == 0 {
			firstCommit = lastCommit
		}
		for _, event := range written {
			committed[event.ID] = lastCommit
		}
		appended = append(appended, written...)
	}
	testwait.Receive(t, "every event to be on record", times.done)
	atRest("the outbox to have nothing more to send")

	records := times.take()
	requireRecordedOnce(t, records, appended)
	bySubject, all := streamOrder(t, testnats.Connect(t, url))
	for _, event := range appended {
		for _, subject := range []string{
			contracts.LegacyDispatchIssueSubject(*event.IssueKey, event.Type),
			contracts.DispatchIssueSubject("TT", *event.IssueKey, event.Type),
		} {
			if !slices.Equal(bySubject[subject], []int64{event.ID}) {
				t.Errorf("%s holds events %v, want event %d once", subject, bySubject[subject], event.ID)
			}
		}
	}
	if want := 2 * len(appended); len(all) != want {
		t.Errorf("the stream holds %d messages, want %d: each event once on each of its two subjects", len(all), want)
	}

	var late, took []time.Duration
	var lastRecord time.Time
	largest := 0
	for _, record := range records {
		took = append(took, record.ended.Sub(record.began))
		largest = max(largest, len(record.published))
		for _, id := range record.published {
			late = append(late, record.ended.Sub(committed[id]))
			if record.ended.After(lastRecord) {
				lastRecord = record.ended
			}
		}
	}
	var sleeps int64
	if err := database.Pool.QueryRow(t.Context(),
		`select case when is_called then last_value else 0 end from slowed_records`).Scan(&sleeps); err != nil {
		t.Fatalf("count the slowed records: %v", err)
	}
	t.Logf("RECORD_RATE %s: %d record statements (%d slowed), at most %d events in one; on record after commit: p50 %s, p99 %s, max %s; first commit to last record %s (first to last commit %s); one record statement: p50 %s, max %s",
		c.name, len(records), sleeps, largest,
		quantile(late, 50), quantile(late, 99), quantile(late, 100),
		lastRecord.Sub(firstCommit), lastCommit.Sub(firstCommit),
		quantile(took, 50), quantile(took, 100))
}

func measureRecordSize(t *testing.T, database *store.Store, history string) {
	t.Helper()
	times := newRecordTimes(sizeRounds * sizeIssues)
	broker := events.NewBroker()
	outbox := holding(t, Deps{Store: times.trace(t, database), Publisher: &recordingPublisher{}, Broker: broker})
	ctx := testwait.Context(t)
	var took, rounds []time.Duration
	largest := 0
	for range sizeRounds {
		appended := appendEvents(t, database, broker, deploysOn(1, sizeIssues)...)
		outbox.scan(ctx, unfenced{})
		records := times.take()
		requireRecordedOnce(t, records, appended)
		if len(records) == 0 {
			t.Fatal("the scan recorded nothing")
		}
		began, ended := records[0].began, records[0].ended
		for _, record := range records {
			took = append(took, record.ended.Sub(record.began))
			largest = max(largest, len(record.published))
			if record.began.Before(began) {
				began = record.began
			}
			if record.ended.After(ended) {
				ended = record.ended
			}
		}
		rounds = append(rounds, ended.Sub(began))
	}
	t.Logf("RECORD_SIZE %s: %d rounds of %d issues with one event each in %d record statements, at most %d events in one; one record statement: p50 %s, max %s; all the records of a round: p50 %s, max %s",
		history, sizeRounds, sizeIssues, len(took), largest,
		quantile(took, 50), quantile(took, 100), quantile(rounds, 50), quantile(rounds, 100))
}

func seedRateIssues(t *testing.T, database *store.Store, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'TT-' || n, 'TT', n, 'Deployed', '{"kind":"user","id":"alice"}', 'U'
		from generate_series(1, $1::int) n
	`, count); err != nil {
		t.Fatalf("create issues: %v", err)
	}
}

func deploysOn(first, count int) []model.Event {
	written := make([]model.Event, count)
	for index := range written {
		written[index] = model.DeployRecorded.New(
			model.Event{IssueKey: new(fmt.Sprintf("TT-%d", first+index))},
			model.Actor{Kind: "system", ID: "delivery-timeline"},
			model.DeployRecordedEventPayload{
				Repo: "acme/widgets", Program: "widgets", Commit: strings.Repeat("a", 40),
				DeployedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Source: "route",
			})
	}
	return written
}

func slowRecords(t *testing.T, database *store.Store, sleep time.Duration) {
	t.Helper()
	for _, statement := range []string{
		`create sequence slowed_records`,
		`create function slow_record() returns trigger language plpgsql as $$
		begin
			perform nextval('slowed_records');
			perform pg_sleep(tg_argv[0]::float8);
			return null;
		end
		$$`,
		fmt.Sprintf(`create trigger slow_record after %s for each statement
			when (current_query() like '%s') execute function slow_record('%g')`, recordWrites, recordStatement, sleep.Seconds()),
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("slow the record statement: %v", err)
		}
	}
}

func loadOlderEvents(t *testing.T, database *store.Store) {
	t.Helper()
	began := time.Now()
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the load: %v", err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range append([]string{
		`set local statement_timeout = 0`,
		`set local session_replication_role = replica`,
		fmt.Sprintf(`insert into issues (key, project_key, number, title, created_by, rank, last_seq)
			select 'TT-' || n, 'TT', n, 'Older', '{"kind":"user","id":"alice"}', 'U', %d
			from generate_series(%d, %d) n`, olderIssueDepth, sizeIssues+1, sizeIssues+olderIssues),
		fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations)
			select older.key, i / %[1]d + 1, 'deploy.recorded', '{"kind":"system","id":"delivery-timeline"}'::jsonb,
			       jsonb_build_object('repo', 'acme/widgets', 'program', 'widgets', 'commit', repeat('a', 40),
			           'deployed_at', older.at, 'source', 'route'),
			       false, older.at, older.at + interval '1 second',
			       array['notifications.dispatch.issue.' || older.key || '.deploy.recorded',
			             'notifications.dispatch.issue.TT.' || older.key || '.deploy.recorded']
			from generate_series(0, %[2]d) i
			cross join lateral (select 'TT-' || (i %% %[1]d + %[3]d) as key,
				now() - interval '30 days' + i * interval '1 second' as at) older`,
			olderIssues, olderIssues*olderIssueDepth-1, sizeIssues+1),
		`analyze issues, events`,
	}, olderEventsDelivery...) {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("load the older events: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the load: %v", err)
	}
	t.Logf("RECORD_SIZE loaded %d older published events on %d issues in %s", olderIssues*olderIssueDepth, olderIssues, time.Since(began))
}

type recordTimes struct {
	done    chan struct{}
	mu      sync.Mutex
	left    int
	records []timedRecord
}

type timedRecord struct {
	published    []int64
	began, ended time.Time
}

type timedRecordKey struct{}

func newRecordTimes(events int) *recordTimes {
	return &recordTimes{done: make(chan struct{}), left: events}
}

func (r *recordTimes) trace(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = r })
}

func (r *recordTimes) take() []timedRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.records
	r.records = nil
	return taken
}

func (r *recordTimes) begin(ctx context.Context, sql string, args []any) context.Context {
	if !strings.Contains(sql, strings.Trim(recordStatement, "%")) {
		return ctx
	}
	record := timedRecord{}
	states := args[3].([]string)
	for index, id := range args[2].([]int64) {
		if states[index] == string(published) {
			record.published = append(record.published, id)
		}
	}
	record.began = time.Now()
	return context.WithValue(ctx, timedRecordKey{}, record)
}

func (r *recordTimes) end(ctx context.Context, err error) {
	record, ok := ctx.Value(timedRecordKey{}).(timedRecord)
	if !ok || err != nil {
		return
	}
	record.ended = time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record)
	before := r.left
	r.left -= len(record.published)
	if before > 0 && r.left <= 0 {
		close(r.done)
	}
}

func (r *recordTimes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return r.begin(ctx, data.SQL, data.Args)
}

func (r *recordTimes) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	r.end(ctx, data.Err)
}

func (r *recordTimes) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		ctx = r.begin(ctx, query.SQL, query.Arguments)
	}
	return ctx
}

func (*recordTimes) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *recordTimes) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	r.end(ctx, data.Err)
}

func requireRecordedOnce(t *testing.T, records []timedRecord, appended []model.Event) {
	t.Helper()
	recorded := map[int64]int{}
	for _, record := range records {
		for _, id := range record.published {
			recorded[id]++
		}
	}
	for _, event := range appended {
		if recorded[event.ID] != 1 {
			t.Errorf("event %d was recorded published %d times, want once", event.ID, recorded[event.ID])
		}
	}
}

func quantile(values []time.Duration, percent int) time.Duration {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[(len(sorted)*percent+99)/100-1]
}

func keepLegacyWrites(t *testing.T, database *store.Store) {
	t.Helper()
	var legacy bool
	if err := database.Pool.QueryRow(t.Context(), `select legacy_writes from event_delivery_rollout`).Scan(&legacy); err != nil {
		t.Fatalf("read legacy_writes: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update event_delivery_rollout set legacy_writes = true`); err != nil {
		t.Fatalf("keep the legacy writes on: %v", err)
	}
	t.Logf("legacy_writes was %t on the fresh database and is true for this measurement", legacy)
}
