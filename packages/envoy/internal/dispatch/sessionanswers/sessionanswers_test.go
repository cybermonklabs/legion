package sessionanswers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.MainEager, which makes the answers fixture's template (answersTemplate) before the
// tests, so the tests that clone it pay for none of its writes.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m, answersTemplate))
}

// A message the listener stored for a session that is not running (state 'queued') is a person's
// words the session owes an answer for exactly as a sent one is: it reaches that session when it
// runs again, so both delivery arms read the two states alike (INFRA-626). An attempt that
// failed, and one still pending, reach nobody and are left out.
func TestAQueuedDeliveryIsListedAsASentOneIs(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for state, want := range map[string]int{"sent": 1, "queued": 1, "failed": 0, "pending": 0} {
		t.Run(state, func(t *testing.T) {
			var messageID string
			if err := database.Pool.QueryRow(ctx, `
				insert into messages (author, body, target)
				values ('{"kind":"user","id":"alice"}', $1, 'session:reader-' || $2::text)
				returning id::text
			`, "A person wrote this ("+state+").", state).Scan(&messageID); err != nil {
				t.Fatalf("seed the message: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state)
				values ($1::uuid, 1, 'steer', 'reader-' || $2::text, $2)
			`, messageID, state); err != nil {
				t.Fatalf("seed the %s delivery: %v", state, err)
			}
			items, err := List(ctx, database.Pool, "reader-"+state, time.Now().Add(-time.Hour))
			if err != nil {
				t.Fatalf("list what reached the session: %v", err)
			}
			if len(items) != want {
				t.Fatalf("a %s delivery listed %d items, want %d: %#v", state, len(items), want, items)
			}
			if want == 1 && (items[0].Kind != "message" || items[0].ID != messageID) {
				t.Fatalf("a %s delivery listed %#v, want message %s", state, items[0], messageID)
			}
		})
	}
}

// Each statement of the read at a cut can use the same destination index as the present read, but
// with both bounds of the window: the read of the publication evidence (cutPublicationQuery) and
// the read of the items (cutQuery). Each takes the window's events from the candidate function of
// a read at a cut (cutCandidateFunction, plan D6's form F3), which reads the index as its owner,
// so its body is explained as the function runs it, bound to the window and the cut each
// statement gives it, and each statement must take from it the one event of both bounds, once.
// The evidence reads events alone, so where it leaves the items unknown, List answers
// ErrPublicationAtCutUnknown with no item lookups, even when the log is busy.
func TestTheCutAnswersReadBoundsPublicationEvidenceByTopicAndWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const session = "session-reader"
	topic := contracts.LegacyAgentSubject(session)
	cut := asof.CutAt(time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC))
	since := cut.Time().Add(-72 * time.Hour)
	// The target topic has rows just outside both bounds. The window itself contains many
	// other sessions' events. Only one unconfirmed event matches both index keys.
	if _, err := database.Pool.Exec(ctx, `
		insert into events (type, actor, payload, notify, created_at, published_destinations, seq)
		select 'message.created', '{"kind":"user","id":"alice"}', '{}', false,
		       case when n < 3000 then $1::timestamptz - interval '1 microsecond'
		            when n < 6000 then $2::timestamptz + interval '1 microsecond'
		            else $1::timestamptz end,
		       array[case when n < 6000 or n = 6000 then $3::text else $3 || '-other-' || n % 80 end], 0
		from generate_series(0, 17999) n
	`, since, cut.Time(), topic); err != nil {
		t.Fatalf("seed the window and surrounding events: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	const index = "events_person_words_destinations"
	for _, statement := range []struct {
		name, sql string
		args      []any
		// evidence is whether the statement is the read of the publication evidence, which
		// reads no relation but events.
		evidence bool
	}{
		{"cutPublicationQuery", cutPublicationQuery, []any{since, topic, cut.Time()}, true},
		{"cutQuery", cutQuery, []any{session, since, topic, cut.Time()}, false},
	} {
		bound, err := asof.Bind(statement.sql, cut)
		if err != nil {
			t.Fatal(err)
		}
		plan, _ := explaintest.AnalyzedPlan(t, ctx, database.Pool, bound, statement.args...)
		if scan := findFunctionScan(t, plan, cutCandidateFunction); scan == nil || scan.Loops != 1 || scan.Rows != 1 {
			t.Errorf("%s should take the one event of both bounds from %s once, got %+v:\n%s",
				statement.name, cutCandidateFunction, scan, explaintest.Outline(t, plan))
		}
		for _, node := range explaintest.Nodes(t, plan) {
			if statement.evidence && node.Relation != "" && node.Relation != "events" {
				t.Errorf("the publication evidence read %s (%g loops)", node.Relation, node.Loops)
			}
		}
	}
	body, _ := explaintest.AnalyzedPlan(t, ctx, database.Pool, functionBody(t, database, cutCandidateFunction), topic, since, cut.Time())
	scans := 0
	for _, node := range explaintest.Nodes(t, body) {
		if node.Index == index && node.Loops > 0 {
			scans++
			if node.Loops != 1 || node.Rows != 1 ||
				!strings.Contains(node.IndexCond, "published_destinations @>") ||
				!strings.Contains(node.IndexCond, "created_at >=") ||
				!strings.Contains(node.IndexCond, "created_at <=") {
				t.Errorf("%s's body did not read one matching row under both bounds: %+v", cutCandidateFunction, node)
			}
		}
	}
	if scans != 1 {
		t.Fatalf("%s's body should scan %s once, got %d:\n%s", cutCandidateFunction, index, scans, explaintest.Outline(t, body))
	}
	items, err := List(asof.WithCut(ctx, cut), database.Pool, session, since)
	if !errors.Is(err, ErrPublicationAtCutUnknown) || items != nil {
		t.Fatalf("the unconfirmed event should leave the items unknown, got %#v, %v", items, err)
	}

	// A resolution that is not a decline is not S1 evidence, even on the exact topic.
	if _, err := database.Pool.Exec(ctx, `
		update events set type = 'ask.resolved', payload = '{"resolution":{"kind":"retracted"}}'
		where created_at = $1 and published_destinations @> array[$2::text]
	`, since, topic); err != nil {
		t.Fatalf("replace the one qualifying event with a retraction: %v", err)
	}
	items, err = List(asof.WithCut(ctx, cut), database.Pool, session, since)
	if err != nil || items == nil || len(items) != 0 {
		t.Fatalf("the retraction and out-of-window events should give an empty list, got %#v, %v", items, err)
	}
}

// The read of a session's message deliveries (S2) is an index-only scan of
// message_deliveries_session_taken (20261114081435) over the window's range, the session's entries
// created since an hour before the window's start, never a read of every delivery the session ever
// received: through message_deliveries_session (0051), or through the window's own index by the
// session alone. It is explained twice: as the custom plan a statement's first runs get, and as
// the generic plan Postgres caches for it afterwards, which knows neither the session nor the
// window's start.
func TestTheReadOfASessionsMessageDeliveriesReadsItsWindowsRange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var messageID string
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'Broadcast.', 'session:session-0')
		returning id
	`).Scan(&messageID); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	// 4,000 deliveries over 20 sessions, one an hour back from now, as long-lived sessions'
	// histories of broadcast copies, on pages every one of which is all-visible, as autovacuum
	// keeps a production table's: Postgres costs an index-only scan by that share, and with none it
	// reads the same index through a bitmap heap scan. A VACUUM after a plain insert marks a page
	// only once every snapshot in the database sees the insert committed and its commit is flushed,
	// so a server with synchronous_commit off (the seed's commit not yet flushed when VACUUM reaches
	// its pages), or a snapshot older than the seed in this database, such as an autovacuum
	// worker's, leaves none marked. So the seed is written frozen: COPY FREEZE, which writes only
	// into a table its own transaction created or truncated, marks each page all-visible as it
	// fills it, whatever any snapshot or the WAL flush says. The VACUUM then truncates the empty
	// pages COPY's bulk extension leaves past the last row, as many as the server's buffer settings
	// make it, and ANALYZE gathers the statistics.
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer seed.Rollback(ctx)
	if _, err := seed.Exec(ctx, `truncate message_deliveries`); err != nil {
		t.Fatalf("truncate deliveries for the frozen copy: %v", err)
	}
	var now time.Time
	if err := seed.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the seed's now: %v", err)
	}
	var rows strings.Builder
	for n := 1; n <= 4000; n++ {
		fmt.Fprintf(&rows, "%s\t%d\tbtw\tsession-%d\tsent\t%s\n",
			messageID, n, n%20, now.Add(-time.Duration(n)*time.Hour).Format(time.RFC3339Nano))
	}
	if _, err := seed.Conn().PgConn().CopyFrom(ctx, strings.NewReader(rows.String()), `
		copy message_deliveries (message_id, attempt, delivery, session_id, state, created_at)
		from stdin (freeze)
	`); err != nil {
		t.Fatalf("seed deliveries: %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `vacuum analyze message_deliveries`); err != nil {
		t.Fatalf("vacuum deliveries: %v", err)
	}
	var pages, visible int
	if err := database.Pool.QueryRow(ctx, `
		select relpages, relallvisible from pg_class where oid = 'message_deliveries'::regclass
	`).Scan(&pages, &visible); err != nil {
		t.Fatalf("read the deliveries' visibility: %v", err)
	}
	if pages == 0 || visible != pages {
		t.Fatalf("the seed left %d of message_deliveries' %d pages all-visible, want every one", visible, pages)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	explain := func(statement string, args ...any) json.RawMessage {
		t.Helper()
		var plans []struct {
			Plan json.RawMessage `json:"Plan"`
		}
		if err := tx.QueryRow(ctx, "explain (format json) "+statement, args...).Scan(&plans); err != nil || len(plans) != 1 {
			t.Fatalf("explain %s: %v, want one plan", statement, err)
		}
		return plans[0].Plan
	}

	since := time.Now().Add(-72 * time.Hour)
	if custom := explain(query, "session-1", since, "notifications.agent.session-1"); !readsWindow(t, custom) {
		t.Errorf("the custom plan reads message deliveries other than by an index-only scan of message_deliveries_session_taken over the window's range:\n%s", custom)
	}
	if _, err := tx.Exec(ctx, "prepare session_answers (text, timestamptz, text) as "+query); err != nil {
		t.Fatalf("prepare the read: %v", err)
	}
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("force generic plans: %v", err)
	}
	if generic := explain(`execute session_answers('session-1', now() - interval '72 hours', 'notifications.agent.session-1')`); !readsWindow(t, generic) {
		t.Errorf("the generic plan reads message deliveries other than by an index-only scan of message_deliveries_session_taken over the window's range:\n%s", generic)
	}
}

// readsWindow reports whether an EXPLAIN (FORMAT JSON) plan node, or a node under it, reads
// message_deliveries exactly once, by an index-only scan of message_deliveries_session_taken,
// the window's own index, whose index condition holds both the session and the window's start:
// a condition on session_id alone is the same index read for every delivery the session ever
// received. The index's predicate is the arm's own `state in ('sent', 'queued')`, which Postgres
// drops from the scan, and it carries message_id, the one column the arm returns, so the read
// touches no heap page.
func readsWindow(t *testing.T, plan json.RawMessage) bool {
	t.Helper()
	reads, other := deliveryReads(t, plan)
	return reads == 1 && !other
}

// deliveryReads counts the nodes under plan that read message_deliveries by an index-only scan of
// the window's index over the window's range, and reports whether any node reads it another way.
func deliveryReads(t *testing.T, plan json.RawMessage) (int, bool) {
	t.Helper()
	var node struct {
		NodeType  string            `json:"Node Type"`
		Relation  string            `json:"Relation Name"`
		IndexName string            `json:"Index Name"`
		IndexCond string            `json:"Index Cond"`
		Plans     []json.RawMessage `json:"Plans"`
	}
	if err := json.Unmarshal(plan, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	if node.Relation == "message_deliveries" {
		if node.NodeType == "Index Only Scan" && node.IndexName == "message_deliveries_session_taken" &&
			strings.Contains(node.IndexCond, "(session_id = ") && strings.Contains(node.IndexCond, "(created_at >= ") {
			return 1, false
		}
		return 0, true
	}
	reads, other := 0, false
	for _, child := range node.Plans {
		childReads, childOther := deliveryReads(t, child)
		reads += childReads
		other = other || childOther
	}
	return reads, other
}
