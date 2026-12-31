package outbox

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
)

var (
	backlogBodyBytes = flag.Int("backlog-body-bytes", 0,
		"the p95 of octet_length(payload ->> 'body') over production's comment.created events")
	backlogNATSRTT = flag.Duration("backlog-nats-rtt", -1,
		"the role-claim key-read RTT to simulate; record whether observed or assumed")
	backlogPostgresRTT = flag.Duration("backlog-postgres-rtt", -1,
		"the p95 of one `select 1` from production's Dispatch to its database")
	backlogNATSProvenance = flag.String("backlog-nats-provenance", "",
		"source of the role-claim RTT, explicitly observed or assumed")
	backlogMaxBodyBytes = flag.Int("backlog-max-body-bytes", 0,
		"the measured maximum comment body bytes for the peak-page cases")
	backlogRequestWorkers = flag.Int("backlog-request-workers", 0,
		"concurrent request workers in the repeated-miss load measurement")
	backlogPoolSize = flag.Int("backlog-pool-size", 0,
		"actual production shared-pool size for the repeated-miss measurement")
)

func farHolders(t testing.TB, rtt time.Duration, holders map[string]string) (*testnats.Proxy, *roleresolution.Buckets) {
	t.Helper()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	direct, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect directly to seed role holders: %v", err)
	}
	t.Cleanup(direct.Close)
	seedRoleHolders(t, direct, holders)
	proxy := testnats.StartProxy(t, url, testnats.ProxyLatency(rtt))
	client, err := envoybustest.Connect([]string{proxy.URL()})
	if err != nil {
		t.Fatalf("connect the outbox's client through the proxy: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return proxy, roleresolution.NewBuckets(client, roleresolution.Windows{Now: roleRigNow})
}

type farConn struct {
	net.Conn
	rtt time.Duration
}

func (c farConn) Write(p []byte) (int, error) {
	time.Sleep(c.rtt)
	return c.Conn.Write(p)
}

func farStore(t testing.TB, database *store.Store, rtt time.Duration) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return farConn{Conn: conn, rtt: rtt}, nil
		}
	})
}

func measureBacklog(b *testing.B, database *store.Store, deps Deps, want map[string]int64) {
	b.Helper()
	var plan []string
	if err := pgx.BeginFunc(b.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(b.Context(), "set local cursor_tuple_fraction = 1"); err != nil {
			return err
		}
		rows, err := tx.Query(b.Context(),
			"explain (analyze, buffers) declare "+owedCursor+" no scroll cursor for "+owedCountSQL, model.RecordEventTypes)
		if err != nil {
			return err
		}
		plan, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		b.Fatalf("explain the count's cursor: %v", err)
	}
	b.Log(strings.Join(plan, "\n"))

	began := time.Now()
	if err := readOwed(b.Context(), deps, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		oldest, err := reader.oldest(ctx)
		if err == nil && oldest == nil {
			err = fmt.Errorf("the read found nothing owed")
		}
		return err
	}); err != nil {
		b.Fatalf("read the oldest: %v", err)
	}
	oldest := time.Since(began)

	var slowest time.Duration
	for b.Loop() {
		readBegan := time.Now()
		got := unsentCounts(b, deps)
		took := time.Since(readBegan)
		if !maps.Equal(got, want) {
			b.Fatalf("the read counted %v, want %v", got, want)
		}
		b.Logf("a whole read took %s", took)
		slowest = max(slowest, took)
	}
	b.ReportMetric(float64(oldest.Milliseconds()), "ms/oldest")
	b.ReportMetric(float64(slowest.Milliseconds()), "ms/slowest")
}

// BenchmarkTheBacklogReadOf100000MixedEvents measures marked and unmarked reads with forty roles
// per page, person and session authors, pending mentions and task dependencies.
func BenchmarkTheBacklogReadOf100000MixedEvents(b *testing.B) {
	requireBacklogInputs(b)
	for _, marked := range []bool{true, false} {
		b.Run(fmt.Sprintf("marked=%v", marked), func(b *testing.B) {
			database := storetest.Open(b)
			seedMixedCountBacklog(b, database, marked)
			_, buckets := farHolders(b, *backlogNATSRTT, mixedHolders())
			measureBacklog(b, database, Deps{
				Store: farStore(b, database, *backlogPostgresRTT), RoleClaims: buckets, Sessions: buckets,
				TaskPlanDependents: workflowstore.DependentTaskPlanIssueKeysOfSources,
			}, map[string]int64{
				sendOwnerTopic: 100000, sendRoleForward: 90000,
				sendIntent: 79000, sendTaskDependency: 1000,
			})
		})
	}
}

const (
	drainPoll  = 20 * time.Millisecond
	drainStall = 2 * time.Minute
)

type backlogDrain struct {
	took, slowestRead, longestGap time.Duration
	reads                         int
}

// BenchmarkTheBacklogReadBesideADrain publishes 100,000 mixed events to a real stream twice, with
// the backlog served from its first cold read on and with no backlog reader. A mention's delivery
// settles with no listener behind it, so its send costs the relay's write alone.
func BenchmarkTheBacklogReadBesideADrain(b *testing.B) {
	requireBacklogInputs(b)
	for _, marked := range []bool{true, false} {
		b.Run(fmt.Sprintf("marked=%v", marked), func(b *testing.B) {
			var read, alone backlogDrain
			for b.Loop() {
				read = drainMixedBacklog(b, marked, true)
				alone = drainMixedBacklog(b, marked, false)
			}
			b.Logf("%d reads, the slowest %s; the longest stretch without a sample %s, a %s window without one: %v; drained in %s beside the reads and %s without them",
				read.reads, read.slowestRead, read.longestGap, oldestUnsentStale, read.longestGap >= oldestUnsentStale, read.took, alone.took)
			b.ReportMetric(0, "ns/op")
			b.ReportMetric(float64(read.reads), "reads")
			b.ReportMetric(read.slowestRead.Seconds(), "slowest_read_seconds")
			b.ReportMetric(read.longestGap.Seconds(), "longest_gap_seconds")
			b.ReportMetric(read.took.Seconds(), "drain_with_reads_seconds")
			b.ReportMetric(alone.took.Seconds(), "drain_without_reads_seconds")
		})
	}
}

func drainMixedBacklog(b *testing.B, marked, reading bool) backlogDrain {
	b.Helper()
	const unsent = 100000
	base := storetest.Open(b)
	seedMixedCountBacklog(b, base, marked)
	proxy, buckets := farHolders(b, *backlogNATSRTT, mixedHolders())
	client, err := envoybustest.Connect([]string{proxy.URL()})
	if err != nil {
		b.Fatalf("connect the publisher through the proxy: %v", err)
	}
	b.Cleanup(func() { envoybustest.Close(b, client) })
	database := farStore(b, base, *backlogPostgresRTT)
	if err := database.Pool.OpenRelay(); err != nil {
		b.Fatalf("open the relay's pool: %v", err)
	}
	pool, err := database.Pool.Outbox()
	if err != nil {
		b.Fatalf("open the outbox's pool: %v", err)
	}
	published, eventsPublished := publishedCounter()
	deps := Deps{
		Store: &store.Store{Pool: pool}, UnsentReads: database.Pool, IntentStore: database,
		Publisher: client, Broker: events.NewBroker(), Listen: database.Pool.Listener,
		RoleClaims: buckets, Sessions: buckets, Intents: settleMentionSent(database),
		TaskPlanDependents: workflowstore.DependentTaskPlanIssueKeysOfSources,
		EventsPublished:    eventsPublished,
	}
	registry := metrics.New()
	if reading {
		deps.Metrics = registry
	}

	var drain backlogDrain
	var count, sample float64
	began := time.Now()
	progressed, sampled := began, began
	defer runOn(b, New(deps))()
	for count < unsent {
		time.Sleep(drainPoll)
		now := time.Now()
		if got := metricValue(b, published, EventsPublishedMetric); got > count {
			count, progressed = got, now
		}
		if now.Sub(progressed) > drainStall {
			var left int
			var failure string
			if err := base.Pool.QueryRow(b.Context(), `select count(*), coalesce(min(publish_error), '') from event_delivery
				where published_at is null`).Scan(&left, &failure); err != nil {
				b.Fatal(err)
			}
			b.Fatalf("the drain published nothing for %s with %d events left: %s", drainStall, left, failure)
		}
		if !reading {
			continue
		}
		if failures := metricValue(b, registry, UnsentReadFailuresMetric); failures != 0 {
			b.Fatalf("%v reads failed or passed their budget of %s, after %v events were published", failures, owedCountBudget, count)
		}
		served := metricValue(b, registry, UnsentReadAtMetric)
		if served == 0 {
			if sample != 0 {
				b.Fatalf("the backlog's sample disappeared after %v events were published", count)
			}
			continue
		}
		now = time.Now()
		drain.longestGap = max(drain.longestGap, now.Sub(sampled))
		sampled = now
		if served == sample {
			continue
		}
		sample = served
		took := now.Sub(time.UnixMilli(int64(math.Round(served * 1000))))
		b.Logf("a read answered in %s, after %v events were published", took, count)
		if took > owedCountBudget+drainPoll {
			b.Fatalf("a read took %s, past its budget of %s", took, owedCountBudget)
		}
		drain.reads++
		drain.slowestRead = max(drain.slowestRead, took)
	}
	drain.took = time.Since(began)
	if reading && drain.reads == 0 {
		b.Fatalf("no read answered in the %s of the drain", drain.took)
	}
	var left int
	if err := base.Pool.QueryRow(b.Context(), `select (select count(*) from event_delivery where published_at is null) +
		(select count(*) from delivery_intents where state = 'pending')`).Scan(&left); err != nil {
		b.Fatal(err)
	}
	if left != 0 {
		b.Fatalf("the drain left %d events and deliveries unsent", left)
	}
	return drain
}

func settleMentionSent(database *store.Store) model.RelayFunc {
	return func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, _ model.Fence) (model.IntentOutcome, error) {
		if err := turn.Await(ctx); err != nil {
			return model.IntentOutcome{}, err
		}
		turn.Release(true)
		if _, err := database.Pool.Exec(store.OnRelayPool(ctx), `
			with settled as (
				update delivery_intents set state = $2, settled_at = now() where id = $1 and state = 'pending'
				returning post_id, target, attempt
			)
			update comment_deliveries d set state = $3 from settled s
			where d.comment_id = s.post_id and d.target = s.target and d.attempt = s.attempt`,
			intent.ID, model.IntentSent, model.DeliveryStateSent); err != nil {
			return model.IntentOutcome{}, err
		}
		return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
	}
}

func seedMixedBacklog(b *testing.B, database *store.Store, issues, each int, marked bool) {
	b.Helper()
	statements := []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		fmt.Sprintf(`insert into issues (key, project_key, number, title, created_by, rank)
			values ('TT-%[1]d', 'TT', %[1]d, 'Parent', '{"kind":"user","id":"alice"}', 'U')`, issues+1),
		fmt.Sprintf(`insert into issues (key, project_key, number, title, route, parent_key, created_by, rank, last_seq)
			select 'TT-' || n, 'TT', n, 'Load', 'role:reader-' || n, 'TT-%d', '{"kind":"user","id":"alice"}', 'U', %d
			from generate_series(1, %d) n`, issues+1, each, issues),
		`set local session_replication_role = replica`,
		fmt.Sprintf(`with filler as materialized (
				select string_agg(md5(i::text), '' order by i) as body from generate_series(1, %[3]d) i
			)
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'TT-' || n, seq,
			       case when seq < 80 then 'comment.created' when seq = %[2]d then 'issue.updated' else 'child.status' end,
			       actor,
			       case when seq < 80 then jsonb_build_object(
			                'id', md5('TT-' || n || '-' || seq)::uuid, 'issue_key', 'TT-' || n,
			                'author', actor, 'body', substr((select body from filler), seq, %[4]d),
			                'mentions', jsonb_build_array(jsonb_build_object(
			                    'target', 'session:mentioned-' || n, 'delivery', 'steer', 'session_id', 'mentioned-' || n)))
			            when seq = %[2]d then jsonb_build_object('changed', jsonb_build_array('status'))
			            else jsonb_build_object('key', 'TT-child', 'status', 'done') end,
			       true
			from (
				select n, seq,
				       case when seq < 40 then '{"kind":"user","id":"alice"}'::jsonb
				            else jsonb_build_object('kind', 'session', 'id', case when seq > 90 then 'holder-' || n else 'writer-' || n end) end as actor
				from generate_series(1, %[1]d) n, generate_series(1, %[2]d) seq
				order by (n-1)/40, seq, n
			) load
			order by (n-1)/40, seq, n`, issues, each, (*backlogBodyBytes+each)/32+1, *backlogBodyBytes),
		bulkDeliverySeed[0], bulkDeliverySeed[1],
		`insert into comments (id, issue_key, author, body)
			select (payload ->> 'id')::uuid, issue_key, actor, 'Load.' from events where type = 'comment.created'`,
		`insert into comment_mentions (comment_id, target, delivery)
			select (payload ->> 'id')::uuid, payload #>> '{mentions,0,target}', 'steer' from events where type = 'comment.created'`,
		fmt.Sprintf(`insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at, claimed_at)
			select comment_id, target, 1, delivery, substr(target, 9), 'pending', staged.at, staged.at
			from comment_mentions, (select now() + interval '%d seconds' as at) staged`, int(stagedAhead.Seconds())),
		`insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq,
				addressee, reason, delivery, dedupe_id)
			select 'comment', d.comment_id, d.target, d.attempt, e.id, 'issue:' || e.issue_key, e.seq,
			       d.session_id, 'mention', d.delivery, d.comment_id::text || ':' || d.target || ':' || d.delivery
			from events e join comment_deliveries d on d.comment_id = (e.payload ->> 'id')::uuid
			where e.type = 'comment.created'`,
	}
	if marked {
		statements = append(statements,
			`insert into event_recipients_written (event_id) select id from events`,
			`insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select e.id, 'role', substring(i.route from 6), 'route', 1,
			       e.type = 'comment.created' and e.actor ->> 'kind' = 'user', true, e.created_at
			from events e join issues i on i.key = e.issue_key`)
	}
	statements = append(statements, `analyze issues, events, event_delivery_state, event_delivery_queue, comments, comment_mentions,
		comment_deliveries, delivery_intents, event_recipients, event_recipients_written`)
	tx, err := database.Pool.Begin(b.Context())
	if err != nil {
		b.Fatalf("begin the backlog's seed: %v", err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range statements {
		if _, err := tx.Exec(b.Context(), statement); err != nil {
			b.Fatalf("seed the backlog: %v", err)
		}
	}
	if err := tx.Commit(b.Context()); err != nil {
		b.Fatalf("commit the backlog's seed: %v", err)
	}
}

func requireBacklogInputs(b *testing.B) {
	b.Helper()
	if *backlogBodyBytes <= 0 || *backlogNATSRTT < 0 || *backlogPostgresRTT < 0 || *backlogNATSProvenance == "" {
		b.Fatal("give body bytes, both RTTs and -backlog-nats-provenance; distinguish observed and assumed inputs")
	}
	b.Logf("body_bytes=%d postgres_rtt=%s role_claim_rtt=%s role_claim_provenance=%s",
		*backlogBodyBytes, *backlogPostgresRTT, *backlogNATSRTT, *backlogNATSProvenance)
}

type timedClaims struct {
	roleresolution.ClaimStore
	given []time.Duration
}

func (c *timedClaims) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	given := time.Duration(math.MaxInt64)
	if deadline, bounded := ctx.Deadline(); bounded {
		given = time.Until(deadline)
	}
	c.given = append(c.given, given)
	return c.ClaimStore.RoleClaim(ctx, role)
}

// The holder of a role whose NATS server fell silent is waited for no longer than the backlog's own
// budget. Where that holder decides what an event owes, since a session wrote it, the read serves
// nothing and counts one failure, and the first read the server answers serves every kind again. A
// loaded machine can spend a short budget before the read asks for the holder, so the budget doubles
// until one read has asked.
func TestAStuckHolderEndsTheBacklogReadAtItsDeadline(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", new("role:reviewer"))
	appendEvent(t, database, events.NewBroker(), model.Event{
		IssueKey: new("T-1"), Type: "child.status", Actor: model.Actor{Kind: "session", ID: "ses_writer"},
		Payload: model.ChildStatusEventPayload{ChildKey: "T-child", From: "todo", To: "done"},
	})
	proxy, buckets := farHolders(t, 0, map[string]string{"reviewer": roleHolder})
	claims := &timedClaims{ClaimStore: buckets}
	deps := Deps{Store: database, RoleClaims: claims, Sessions: buckets}
	requireUnsent(t, deps, "with the holder answered", map[string]int64{sendOwnerTopic: 1, sendRoleForward: 1})

	read, registry := servedBacklog(ampleBudget)
	at := read.clock.Now()
	read.readAt(t.Context(), deps, at)
	requireBacklogSample(t, registry, "with the holder answered", true, 0)

	proxy.FreezeServerReplies()
	t.Cleanup(proxy.Restore)
	claims.given = nil
	failures := 0.0
	for read.budget = 250 * time.Millisecond; ; read.budget *= 2 {
		read.readAt(t.Context(), deps, at)
		failures++
		requireBacklogSample(t, registry, "with the holder silent", false, failures)
		if len(claims.given) != 0 {
			break
		}
	}
	if given := claims.given[0]; given > read.budget {
		t.Fatalf("the holder's read was given %s, want no more than the backlog's budget of %s", given, read.budget)
	}

	proxy.Restore()
	read.budget = ampleBudget
	read.readAt(t.Context(), deps, at)
	requireBacklogSample(t, registry, "once the holder answers again", true, failures)
}
