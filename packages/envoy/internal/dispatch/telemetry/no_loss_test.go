package telemetry_test

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The tests of this file run on a store of two ClickHouse replicas and one Keeper
// (telemetrytest.Options.Replicas), the deployment's shape, which packages/envoy/scripts/
// telemetry-rig.sh --replicas 2 runs: TestTwoReplicaRig, the rig's own test; TestNoLoss and
// TestNoLossControls, k-no-loss of INFRA-979's Verification and its three negative controls; and
// TestNoLossCICases, k-no-loss's CI cases. Each prints each count it reads, which the rig prints.

// noLossSubject is the subject the runs publish a daemon's state messages on: deployment nl's.
const noLossSubject = "notifications.legion.nl.state"

// The batches k-no-loss publishes: while a server and then the reader are killed, with one
// replica stopped, and with both servers stopped.
const (
	killedBatch   = 1000
	oneDownBatch  = 100
	bothDownBatch = 50
)

// The kills of k-no-loss's first batch: the server the reader inserts into is killed after the
// publish of message killServerAt and started again after startServerAt, and the reader is killed
// after killReaderAt and started anew after startReaderAt. publishPause paces the publishes so
// the reader inserts all through the batch.
const (
	killServerAt  = 250
	startServerAt = 400
	killReaderAt  = 600
	startReaderAt = 650
	publishPause  = 20 * time.Millisecond
)

// insertHold is how long each insert of the first batch takes: a view of the test's own sleeps
// that long once for each block of its messages (telemetrytest.Store.HoldAcks, under the
// durable's own acknowledgement wait), so each kill comes while the reader inserts.
const insertHold = time.Second

// oneDownBound is k-no-loss's bound on a message published while one replica is down: stored
// within 60 seconds of its publish, read from the other replica.
const oneDownBound = time.Minute

// bothDownSpan is how long k-no-loss holds both servers down while its last batch waits.
const bothDownSpan = 5 * time.Minute

// catchUpBound bounds the wait for a server to hold a batch: one brought back fetches what the
// other stored while it was down, and the stream delivers again what the reader took and did not
// acknowledge once the durable's 60 s acknowledgement wait has passed; three minutes is a server
// or a stream that does not.
const catchUpBound = 3 * time.Minute

// twoReplicaStore is a store of two ClickHouse replicas and one Keeper, from the images the
// environment names, with every migration applied and its reader running.
func twoReplicaStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	options := telemetrytest.EnvOptions()
	options.Replicas = 2
	store := telemetrytest.Start(t, options)
	store.Migrate(t)
	if !reaches(store, telemetrytest.TypedTables["legion_state_events"].Lane) {
		t.Fatalf("the listener's stream does not capture %s, so no message of the run reaches events.legion_state_events", noLossSubject)
	}
	if servers := store.Servers(); len(servers) != 2 {
		t.Fatalf("the store runs the servers %v, want two replicas", servers)
	}
	return store
}

// noLossBatch is one batch of daemon state messages, each of one event: seq 1 to n of a store
// (stateId) of the batch's own, so a count over that store is the batch's alone.
type noLossBatch struct {
	name, run, state string
	n                int
}

func newBatch(name string, n int) noLossBatch {
	return noLossBatch{name: name, run: uuid.NewString(), state: uuid.NewString(), n: n}
}

// publish publishes message seq of b through the direct sender, as the listener's publish route
// stores a daemon's state message: a new envelope, no Nats-Msg-Id.
func (b noLossBatch) publish(t *testing.T, store *telemetrytest.Store, seq int) {
	t.Helper()
	payload := fmt.Sprintf(`{"project":"NL","run":%q,"stateId":%q,"firstSeq":%d,"seq":%d,"at":%q,"events":[{"seq":%d,"kind":"change","issue":"NL-%d","changes":[{"field":"phase","old":"admitted","new":"planning"}]}]}`,
		b.run, b.state, seq, seq, time.Now().UTC().Format(time.RFC3339Nano), seq, seq)
	telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "listener-publish", Topic: noLossSubject,
		Message: fmt.Sprintf("NL state event %d", seq), Source: "legion", DedupeKey: fmt.Sprintf("legion-outbox:%s:%d", b.state, seq),
		Payload: json.RawMessage(payload), Path: b.name + "/" + strconv.Itoa(seq)})
}

// publishAll publishes each message of b.
func (b noLossBatch) publishAll(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	for seq := 1; seq <= b.n; seq++ {
		b.publish(t, store, seq)
	}
}

// batchCounts is what one server holds of a batch: held, the messages events.bus holds at least
// once; copies, its rows of them; final, the rows of events.legion_state_events read with FINAL,
// and events, the events among those rows; and missing, the first messages events.bus lacks.
type batchCounts struct {
	held, copies, final, events int
	missing                     []int
}

// whole reports whether the server holds each of the n messages at least once and each of their
// events as one row.
func (c batchCounts) whole(n int) bool {
	return c.held == n && c.final == n && c.events == n
}

func (c batchCounts) String() string {
	text := fmt.Sprintf("%d messages in events.bus (%d copies), %d rows of legion_state_events read with FINAL for %d events", c.held, c.copies, c.final, c.events)
	if len(c.missing) > 0 {
		text += fmt.Sprintf("; events.bus lacks %v", c.missing)
	}
	return text
}

// counts reads what server holds of b.
func (b noLossBatch) counts(t *testing.T, store *telemetrytest.Store, server string) batchCounts {
	t.Helper()
	bus := strings.Fields(store.QueryOn(t, server, telemetrytest.Admin, "SELECT uniqExact(seq), count(), toString(groupUniqArray(seq)) FROM (SELECT JSONExtractUInt(JSONExtractString(body, 'payload'), 'seq') AS seq FROM events.bus WHERE stream = 'ENVOY_NOTIFICATIONS' AND subject = '"+noLossSubject+"' AND JSONExtractString(JSONExtractString(body, 'payload'), 'stateId') = '"+b.state+"')"))
	typed := strings.Fields(store.QueryOn(t, server, telemetrytest.Admin, "SELECT count(), uniqExact(seq) FROM events.legion_state_events FINAL WHERE state_id = '"+b.state+"'"))
	if len(bus) != 3 || len(typed) != 2 {
		t.Fatalf("%s's counts of %s on %s: events.bus answered %q and legion_state_events %q", b.name, b.state, server, bus, typed)
	}
	held := map[int]bool{}
	for _, seq := range strings.Split(strings.Trim(bus[2], "[]"), ",") {
		if n, err := strconv.Atoi(seq); err == nil {
			held[n] = true
		}
	}
	c := batchCounts{held: atoi(t, bus[0]), copies: atoi(t, bus[1]), final: atoi(t, typed[0]), events: atoi(t, typed[1])}
	for seq := 1; seq <= b.n && len(c.missing) < 20; seq++ {
		if !held[seq] {
			c.missing = append(c.missing, seq)
		}
	}
	return c
}

// awaitWhole waits until server holds each message of b at least once and each of its events as
// one row, for at most bound from began, and answers when it did, from began, and what it held.
func (b noLossBatch) awaitWhole(t *testing.T, store *telemetrytest.Store, server string, began time.Time, bound time.Duration) (time.Duration, batchCounts) {
	t.Helper()
	for {
		counts := b.counts(t, store, server)
		took := time.Since(began)
		if counts.whole(b.n) {
			return took, counts
		}
		if took > bound {
			t.Fatalf("%s: %s did not hold each of the %d messages and one row of each event within %s: it holds %s\nthe reader's log:\n%s",
				b.name, server, b.n, bound, counts, tail(store.ReaderLog(t), 40))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// insertingServer is the running server the reader inserted into last: the one whose query log
// holds its newest insert. A reader that inserted into none fails t: a kill would meet no insert.
func insertingServer(t *testing.T, store *telemetrytest.Store, running []string) string {
	t.Helper()
	newest, at := "", ""
	for _, server := range running {
		if err := store.ServerClient(t, server, telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
			t.Fatalf("flush the logs of %s: %v", server, err)
		}
		last := store.QueryOn(t, server, telemetrytest.Admin, "SELECT toString(max(event_time_microseconds)) FROM system.query_log WHERE user = '"+telemetrytest.Connect.User+"' AND query_kind = 'Insert' AND type = 'QueryFinish'")
		if !strings.HasPrefix(last, "1970-") && last > at {
			newest, at = server, last
		}
	}
	if newest == "" {
		t.Fatalf("the reader inserted into none of %v", running)
	}
	return newest
}

// other is the server of servers that is not server.
func other(servers []string, server string) string {
	for _, s := range servers {
		if s != server {
			return s
		}
	}
	return ""
}

// deliveries is how many deliveries the notification stream's durable has made, a message
// delivered again included.
func deliveries(t *testing.T, store *telemetrytest.Store) (delivered uint64, pending, ackPending int) {
	t.Helper()
	info, err := store.JS.ConsumerInfo(testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable)
	if err != nil {
		t.Fatalf("read durable %s: %v", testnatsstream.NotificationsDurable, err)
	}
	return info.Delivered.Consumer, int(info.NumPending), info.NumAckPending
}

// k-no-loss, on the two-replica rig with Legion's migrations applied and the reader on the
// configuration the schema ships, which inserts at the server's insert_quorum, 0, so one replica's
// write is the insert's (quorum 1; ClickHouse turns quorum writes off below 2), through one name
// that resolves to both replicas, as the deployment's headless Service does:
//
//   - 1,000 messages, while the server the reader inserts into is killed once and started again,
//     and the reader's process is killed once and started anew, each while it inserts (each insert
//     of the batch takes insertHold): each message is in events.bus at least once on each server,
//     and each event one row of legion_state_events read with FINAL;
//   - the server the reader inserts into stopped, 100 messages: each stored within 60 seconds of
//     its publish and read from the other replica; the stopped one, started again, holds them;
//   - both servers stopped, 50 messages, 5 minutes, both started again: each in events.bus on
//     each server, each event one row.
//
// The control of the first: keyed on nothing, the typed view counts each event of a message the
// stream delivered again after a kill once for each copy, two rows or more, so a read that kept
// each copy fails the one-row check; with no message delivered again the run fails, since the
// check could not have failed. TestNoLossControls holds the other two controls.
func TestNoLoss(t *testing.T) {
	store := twoReplicaStore(t)
	servers := store.Servers()

	killed := newBatch("k-no-loss kills", killedBatch)
	info, err := store.JS.ConsumerInfo(testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable)
	if err != nil {
		t.Fatal(err)
	}
	release := store.HoldAcks(t, []string{noLossSubject}, info.Config.AckWait, insertHold)
	deliveredBefore, _, _ := deliveries(t, store)
	var killedServer string
	for seq := 1; seq <= killed.n; seq++ {
		killed.publish(t, store, seq)
		switch seq {
		case killServerAt:
			killedServer = insertingServer(t, store, servers)
			store.KillServer(t, killedServer)
			t.Logf("k-no-loss: killed %s, which the reader inserted into, after message %d of %d", killedServer, seq, killed.n)
		case startServerAt:
			store.StartServer(t, killedServer)
			t.Logf("k-no-loss: started %s again after message %d", killedServer, seq)
		case killReaderAt:
			store.KillReader(t)
			t.Logf("k-no-loss: killed the reader's process after message %d", seq)
		case startReaderAt:
			store.StartReader(t)
			t.Logf("k-no-loss: started the reader anew after message %d", seq)
		}
		time.Sleep(publishPause)
	}
	release()
	store.Settle(t)
	deliveredAfter, _, _ := deliveries(t, store)
	t.Logf("k-no-loss: the durable made %d deliveries for the %d messages of the kills", deliveredAfter-deliveredBefore, killed.n)
	for _, server := range servers {
		_, counts := killed.awaitWhole(t, store, server, time.Now(), catchUpBound)
		t.Logf("k-no-loss: after the two kills %s holds %s", server, counts)
	}
	again := store.QueryOn(t, servers[0], telemetrytest.Admin, "SELECT count(), sum(copies) FROM (SELECT count() AS copies FROM ("+store.TypedView(t, "legion_state_events")+") WHERE state_id = '"+killed.state+"' GROUP BY seq HAVING copies > 1)")
	fields := strings.Fields(again)
	if len(fields) != 2 || atoi(t, fields[0]) == 0 {
		t.Errorf("control: no message of the kills was delivered again (%q), so the one-row check could not have failed: the kills met no insert", again)
	} else {
		t.Logf("control: keyed on nothing, the typed view counts the %s events whose messages the stream delivered again after a kill as %s rows, two or more each, which the one-row check fails", fields[0], fields[1])
	}

	oneDown := newBatch("k-no-loss one replica down", oneDownBatch)
	down := insertingServer(t, store, servers)
	up := other(servers, down)
	store.StopServer(t, down)
	began := time.Now()
	oneDown.publishAll(t, store)
	took, counts := oneDown.awaitWhole(t, store, up, began, oneDownBound)
	t.Logf("k-no-loss: with %s stopped, %s held each of the %d messages %s after the first publish: %s", down, up, oneDown.n, took.Round(time.Millisecond), counts)
	store.StartServer(t, down)
	took, counts = oneDown.awaitWhole(t, store, down, time.Now(), catchUpBound)
	t.Logf("k-no-loss: %s, started again, held them %s after its start: %s", down, took.Round(time.Millisecond), counts)

	bothDown := newBatch("k-no-loss both servers down", bothDownBatch)
	for _, server := range servers {
		store.StopServer(t, server)
	}
	bothDown.publishAll(t, store)
	testwait.Span(t, bothDownSpan, "k-no-loss holds both servers down for 5 minutes: nothing the store does marks an outage's end")
	_, pending, ackPending := deliveries(t, store)
	t.Logf("k-no-loss: after %s with both servers stopped the durable holds %d messages unread and %d unacknowledged", bothDownSpan, pending, ackPending)
	if pending+ackPending < bothDown.n {
		t.Errorf("with both servers stopped the durable holds %d messages unread and %d unacknowledged, fewer than the %d published: the reader acknowledged what it did not store", pending, ackPending, bothDown.n)
	}
	for _, server := range servers {
		store.StartServer(t, server)
	}
	store.Settle(t)
	for _, server := range servers {
		_, counts := bothDown.awaitWhole(t, store, server, time.Now(), catchUpBound)
		t.Logf("k-no-loss: after both servers started again %s holds %s", server, counts)
	}
}

// k-no-loss's other negative controls, on a store of its own:
//
//   - with one replica stopped and the reader pointed at that replica alone (by the name it alone
//     answers to, in place of the one both answer to), the check k-no-loss makes of its second
//     batch fails: the other replica holds none of 100 messages 60 seconds after their publish;
//   - with that replica still stopped, a reader inserting at quorum 2 is refused with
//     TOO_FEW_LIVE_REPLICAS and stores none of 100 messages;
//   - the shipped reader, started in their place, stores both batches on the other replica, so
//     neither control lost a message;
//   - with both servers stopped, a reader whose sql_insert output falls back to Redpanda Connect's
//     drop output acknowledges 50 messages without storing them, and once both servers are back the
//     check k-no-loss makes of its last batch fails on it: events.bus lacks each of the 50.
func TestNoLossControls(t *testing.T) {
	store := twoReplicaStore(t)
	servers := store.Servers()
	down, up := servers[1], servers[0]
	store.StopReader(t)
	store.StopServer(t, down)

	alone := newBatch("control reader at the stopped replica alone", oneDownBatch)
	store.StartReaderAt(t, down)
	alone.publishAll(t, store)
	testwait.Span(t, oneDownBound, "the control waits out k-no-loss's 60-second bound, which nothing the store does marks")
	if counts := alone.counts(t, store, up); counts.whole(alone.n) || counts.held != 0 {
		t.Errorf("control: with %s stopped and the reader pointed at it alone, %s holds %s after %s; want none, so the check of one replica down fails", down, up, counts, oneDownBound)
	} else {
		t.Logf("control: with %s stopped and the reader pointed at it alone, %s holds %s %s after the publish, so the check of one replica down fails on it", down, up, counts, oneDownBound)
	}
	store.KillReader(t)

	refused := newBatch("control quorum 2", oneDownBatch)
	store.StartReaderOn(t, quorumReaderConfig(t, 2))
	began := time.Now()
	refused.publishAll(t, store)
	logged := testwait.Until(t, "the reader at quorum 2 to log TOO_FEW_LIVE_REPLICAS", func() (int, bool) {
		n := strings.Count(store.ReaderLog(t), "TOO_FEW_LIVE_REPLICAS")
		return n, n >= 3
	})
	if counts := refused.counts(t, store, up); counts.held != 0 || counts.copies != 0 || counts.final != 0 {
		t.Errorf("control: with %s stopped, the reader at quorum 2 stored on %s %s, want none", down, up, counts)
	} else {
		t.Logf("control: with %s stopped, the reader at quorum 2 logged TOO_FEW_LIVE_REPLICAS %d times in %s and %s holds none of the %d messages", down, logged, time.Since(began).Round(time.Millisecond), up, refused.n)
	}
	store.KillReader(t)

	store.StartReader(t)
	for _, batch := range []noLossBatch{alone, refused} {
		took, counts := batch.awaitWhole(t, store, up, time.Now(), catchUpBound)
		t.Logf("control: the shipped reader, started in their place, stored %s on %s within %s: %s", batch.name, up, took.Round(time.Millisecond), counts)
	}
	store.StartServer(t, down)
	store.Settle(t)

	// The reader makes its login on a server that runs, so it starts before the outage.
	dropped := newBatch("control drop fallback", bothDownBatch)
	store.StopReader(t)
	store.StartReaderOn(t, dropFallbackReaderConfig(t))
	for _, server := range servers {
		store.StopServer(t, server)
	}
	dropped.publishAll(t, store)
	store.Settle(t)
	_, pending, ackPending := deliveries(t, store)
	for _, server := range servers {
		store.StartServer(t, server)
	}
	for _, server := range servers {
		counts := dropped.counts(t, store, server)
		if counts.whole(dropped.n) || counts.held != 0 {
			t.Errorf("control: the reader that falls back to drop left %d unread and %d unacknowledged, and %s holds %s; want none of the %d messages, so the check fails", pending, ackPending, server, counts, dropped.n)
			continue
		}
		t.Logf("control: the reader that falls back to drop acknowledged each of the %d messages (%d unread, %d unacknowledged) and %s holds %s, so the check of the last batch fails on it", dropped.n, pending, ackPending, server, counts)
	}
}

// quorumReaderConfig is the shipped reader's configuration inserting at insert_quorum quorum.
func quorumReaderConfig(t *testing.T, quorum int) []byte {
	t.Helper()
	config := readerConfig(t)
	output := config["output"].(map[string]any)["sql_insert"].(map[string]any)
	output["dsn"] = output["dsn"].(string) + "&insert_quorum=" + strconv.Itoa(quorum)
	return marshalReaderConfig(t, config)
}

// dropFallbackReaderConfig is the shipped reader's configuration whose sql_insert output falls
// back to Redpanda Connect's drop output.
func dropFallbackReaderConfig(t *testing.T) []byte {
	t.Helper()
	config := readerConfig(t)
	config["output"] = map[string]any{"fallback": []any{config["output"], map[string]any{"drop": map[string]any{}}}}
	return marshalReaderConfig(t, config)
}

func readerConfig(t *testing.T) map[string]any {
	t.Helper()
	var config map[string]any
	if err := yaml.Unmarshal(telemetry.ReaderConfig, &config); err != nil {
		t.Fatalf("read the shipped reader's configuration: %v", err)
	}
	return config
}

func marshalReaderConfig(t *testing.T, config map[string]any) []byte {
	t.Helper()
	data, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The rig's own test, packages/envoy/scripts/telemetry-rig.sh --replicas 2: on two replicas one
// message gives one row read from each; with one stopped, a message is read from the other within
// 60 seconds and the stopped one, started again, holds it; and the same with one killed. The
// control: a server stopped or killed answers no query, so the reads came from the other.
func TestTwoReplicaRig(t *testing.T) {
	store := twoReplicaStore(t)
	servers := store.Servers()
	message := newBatch("rig one message", 1)
	message.publish(t, store, 1)
	for _, server := range servers {
		took, counts := message.awaitWhole(t, store, server, time.Now(), oneDownBound)
		if counts.final != 1 {
			t.Errorf("%s holds %s, want one row", server, counts)
		}
		t.Logf("two replicas: one message gives one row on %s within %s: %s", server, took.Round(time.Millisecond), counts)
	}
	for _, way := range []struct {
		name     string
		takeDown func(t testing.TB, name string)
	}{{"stopped", store.StopServer}, {"killed", store.KillServer}} {
		for _, down := range servers {
			up := other(servers, down)
			way.takeDown(t, down)
			if _, err := store.ServerClient(t, down, telemetrytest.Admin).Query(t.Context(), "SELECT 1"); err == nil {
				t.Errorf("control: %s answered a query after it was %s", down, way.name)
			}
			batch := newBatch("rig "+way.name+" "+down, 1)
			began := time.Now()
			batch.publish(t, store, 1)
			took, counts := batch.awaitWhole(t, store, up, began, oneDownBound)
			t.Logf("two replicas: with %s %s, %s read the message within %s: %s", down, way.name, up, took.Round(time.Millisecond), counts)
			store.StartServer(t, down)
			took, counts = batch.awaitWhole(t, store, down, time.Now(), catchUpBound)
			t.Logf("two replicas: %s, started again, held it within %s: %s", down, took.Round(time.Millisecond), counts)
		}
	}
}

// k-no-loss's CI cases (INFRA-979's t-ci-capture), on the two-replica rig: one workflow_job of a
// job's one attempt and action reaches events.ci_jobs as one row read with FINAL, on each
// server, when GitHub redelivers its delivery after the CI stream's duplicate window under the
// same delivery id (the listener's Nats-Msg-Id), when a fan-out copy of that delivery is stored on
// a second subject, and when a second GitHub App delivers the same job, attempt and action under
// its own delivery. The control: events.bus holds each of the four messages, and the typed view,
// keyed on nothing, counts the job four times, so the one-row check reads the store's merge of
// them, not one message.
func TestNoLossCICases(t *testing.T) {
	store := twoReplicaStore(t)
	servers := store.Servers()
	stream, err := store.JS.StreamInfo(testnatsstream.CIStream)
	if err != nil {
		t.Fatal(err)
	}
	window := stream.Config.Duplicates
	if window <= 0 {
		t.Fatalf("the CI stream %s keeps no duplicate window, so no redelivery can come after one", testnatsstream.CIStream)
	}
	jobID := time.Now().UnixNano() % 1_000_000_000
	job := func(delivery string, installation int) telemetrytest.Publish {
		body := fmt.Sprintf(`{"action":"completed","installation":{"id":%d},"repository":{"full_name":"acme/no-loss"},"workflow_job":{"id":%d,"run_id":9100,"run_attempt":1,"name":"test","workflow_name":"CI","head_branch":"main","head_sha":"0123456789abcdef0123456789abcdef01234567","status":"completed","conclusion":"success","labels":["ubuntu-24.04"],"runner_name":"runner-1","created_at":"2026-12-21T06:00:00Z","started_at":"2026-12-21T06:01:00Z","completed_at":"2026-12-21T06:05:00Z"}}`, installation, jobID)
		return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_job"`), Delivery: delivery, Body: json.RawMessage(body), Path: "ci-case/" + delivery}
	}
	publish := func(p telemetrytest.Publish, subject string, msgID string) telemetrytest.Message {
		t.Helper()
		messages, err := p.Messages()
		if err != nil || len(messages) != 1 {
			t.Fatalf("%s: %v, %d messages", p.Path, err, len(messages))
		}
		message := messages[0]
		if subject != "" {
			message.Subject = subject
		}
		var options []nats.PubOpt
		if msgID != "" {
			options = append(options, nats.MsgId(msgID))
		}
		ack, err := store.JS.Publish(message.Subject, message.Data, options...)
		if err != nil {
			t.Fatalf("%s: publish on %s: %v", p.Path, message.Subject, err)
		}
		if ack.Duplicate {
			t.Fatalf("%s: the stream took the publish on %s for a duplicate and stored nothing", p.Path, message.Subject)
		}
		return message
	}
	first := uuid.NewString()
	original := publish(job(first, 1), "", first)
	testwait.Span(t, window+5*time.Second, "GitHub's redelivery comes after the CI stream's duplicate window, which no event of the stream marks")
	publish(job(first, 1), "", first)
	publish(telemetrytest.Publish{Route: "stored", Subject: strings.TrimSuffix(original.Subject, ".workflow_job") + "-fanout.workflow_job", Body: json.RawMessage(original.Data), Path: "ci-case/fan-out"}, "", "")
	second := uuid.NewString()
	publish(job(second, 2), "", second)
	store.Settle(t)
	where := "repository = 'acme/no-loss' AND job_id = " + strconv.FormatInt(jobID, 10)
	for _, server := range servers {
		var final, copies, noKey string
		testwait.Until(t, server+" to hold the job's four messages and its one row", func() (string, bool) {
			copies = store.QueryOn(t, server, telemetrytest.Admin, "SELECT count() FROM events.bus WHERE stream = 'ENVOY_CI_EVENTS' AND JSONExtractUInt(JSONExtractString(body, 'payload'), 'workflow_job', 'id') = "+strconv.FormatInt(jobID, 10))
			final = store.QueryOn(t, server, telemetrytest.Admin, "SELECT count() FROM events.ci_jobs FINAL WHERE "+where)
			return "events.bus " + copies + ", ci_jobs " + final, copies == "4" && final == "1"
		})
		noKey = store.QueryOn(t, server, telemetrytest.Admin, "SELECT count() FROM ("+store.TypedView(t, "ci_jobs")+") WHERE "+where)
		if noKey != "4" {
			t.Errorf("control: keyed on nothing, the typed view counts the job %s times on %s, want 4: one for each message", noKey, server)
		}
		deliveries := store.QueryOn(t, server, telemetrytest.Admin, "SELECT arrayStringConcat(arraySort(groupUniqArray(delivery_id)), ',') FROM ("+store.TypedView(t, "ci_jobs")+") WHERE "+where)
		t.Logf("CI cases on %s: a redelivery after the %s duplicate window, a fan-out copy on a second subject and a second App's delivery are %s messages in events.bus and %s row of events.ci_jobs read with FINAL (keyed on nothing, %s rows, deliveries %s)", server, window, copies, final, noKey, deliveries)
	}
}

func atoi(t *testing.T, text string) int {
	t.Helper()
	n, err := strconv.Atoi(text)
	if err != nil {
		t.Fatalf("%q is not a count", text)
	}
	return n
}

// tail is the last n lines of text.
func tail(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
