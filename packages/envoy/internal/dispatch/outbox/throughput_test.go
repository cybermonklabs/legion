package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/testnatsstream"
)

const busyPoolSize = 8

func busySharedPool(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	config := database.Pool.Config().Copy()
	config.MaxConns = busyPoolSize
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the busy shared pool: %v", err)
	}
	busy := &store.Store{Pool: store.NewPool(pool)}
	t.Cleanup(func() {
		testwait.Returns(t, "the busy pool's connections to come back and its pool to close", busy.Pool.Close)
	})
	for range busyPoolSize {
		conn, err := busy.Pool.Acquire(testwait.Context(t))
		if err != nil {
			t.Fatalf("occupy the shared pool: %v", err)
		}
		t.Cleanup(conn.Release)
	}
	return busy
}

func seedThroughputBacklog(t *testing.T, database *store.Store, broker *events.Broker, issues, count int) []model.Event {
	t.Helper()
	keys, parents := seedLoadMessageIssues(t, database, issues)
	written := make([]model.Event, 0, count)
	for index := range count {
		written = append(written, loadMessage(index, keys[index%issues], parents[index%issues], index%2 == 1))
	}
	return appendEvents(t, database, broker, written...)
}

func seedCommentReplyBacklog(t *testing.T, database *store.Store, broker *events.Broker, issues, count int) []model.Event {
	t.Helper()
	ctx := context.Background()
	half := issues / 2
	messageKeys, parents := seedLoadMessageIssues(t, database, half)
	person := model.Actor{Kind: "user", ID: "alice"}
	personJSON, err := json.Marshal(person)
	if err != nil {
		t.Fatalf("encode the person: %v", err)
	}
	commentKeys := make([]string, half)
	roots := make([]string, half)
	for index := range half {
		number := half + index + 1
		commentKeys[index] = fmt.Sprintf("TT-%d", number)
		claimant, err := json.Marshal(model.Actor{Kind: "session", ID: fmt.Sprintf("claimant-%d", index)})
		if err != nil {
			t.Fatalf("encode the claimant: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank, claimed_by, claimed_at)
			values ($1, 'TT', $2, 'Load', '{"kind":"user","id":"alice"}', 'U', $3, now())
		`, commentKeys[index], number, claimant); err != nil {
			t.Fatalf("create claimed issue %s: %v", commentKeys[index], err)
		}
		writer := model.Actor{Kind: "session", ID: fmt.Sprintf("writer-%d", index)}
		document := seedDocument(t, database, new(commentKeys[index]), fmt.Sprintf("spec-%d", index), writer, []model.Actor{writer})
		anchor, err := json.Marshal(anchorOn(document))
		if err != nil {
			t.Fatalf("encode the anchor: %v", err)
		}
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body, anchor) values ($1, $2, 'On this passage.', $3)
			returning id::text
		`, commentKeys[index], personJSON, anchor).Scan(&roots[index]); err != nil {
			t.Fatalf("create the thread root on %s: %v", commentKeys[index], err)
		}
		seedComment(t, database, commentKeys[index], writer, "Done.", &roots[index])
	}
	written := make([]model.Event, 0, count)
	replies := make([]loadComment, count/2)
	for i := range replies {
		thread := i % half
		replies[i] = loadComment{key: commentKeys[thread], root: new(roots[thread])}
	}
	commentIDs := seedLoadComments(t, database, personJSON, replies)
	for index := range count {
		if index%2 == 1 {
			message := index / 2
			written = append(written, loadMessage(index, messageKeys[message%half], parents[message%half], message%2 == 1))
			continue
		}
		reply := index / 2
		written = append(written, commentEvent(replies[reply], commentIDs[reply], person))
	}
	return appendEvents(t, database, broker, written...)
}

func seedUnclaimedCommentBacklog(t *testing.T, database *store.Store, broker *events.Broker, issues, count int) []model.Event {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	person := model.Actor{Kind: "user", ID: "alice"}
	personJSON, err := json.Marshal(person)
	if err != nil {
		t.Fatalf("encode the person: %v", err)
	}
	keys := make([]string, issues)
	roots := make([]string, issues)
	for index := range issues {
		number := index + 1
		keys[index] = fmt.Sprintf("TT-%d", number)
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'TT', $2, 'Load', '{"kind":"user","id":"alice"}', 'U')
		`, keys[index], number); err != nil {
			t.Fatalf("create issue %s: %v", keys[index], err)
		}
		writer := model.Actor{Kind: "session", ID: fmt.Sprintf("writer-%d", index)}
		document := seedDocument(t, database, new(keys[index]), "spec", writer, []model.Actor{writer})
		if _, err := database.Pool.Exec(ctx, `update artifacts set is_primary = true where id = $1`, document); err != nil {
			t.Fatalf("make the document of %s primary: %v", keys[index], err)
		}
		anchor, err := json.Marshal(anchorOn(document))
		if err != nil {
			t.Fatalf("encode the anchor: %v", err)
		}
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body, anchor) values ($1, $2, 'On this passage.', $3)
			returning id::text
		`, keys[index], personJSON, anchor).Scan(&roots[index]); err != nil {
			t.Fatalf("create the thread root on %s: %v", keys[index], err)
		}
		seedComment(t, database, keys[index], model.Actor{Kind: "session", ID: fmt.Sprintf("replier-%d", index)}, "Done.", &roots[index])
	}
	comments := make([]loadComment, count)
	for index := range comments {
		issue := (index / 2) % issues
		comments[index].key = keys[issue]
		if index%2 == 1 {
			comments[index].root = new(roots[issue])
		}
	}
	commentIDs := seedLoadComments(t, database, personJSON, comments)
	written := make([]model.Event, count)
	for index, comment := range comments {
		written[index] = commentEvent(comment, commentIDs[index], person)
	}
	return appendEvents(t, database, broker, written...)
}

type loadComment struct {
	key  string
	root *string
}

func seedLoadComments(t *testing.T, database *store.Store, author []byte, comments []loadComment) []string {
	t.Helper()
	var batch pgx.Batch
	ids := make([]string, len(comments))
	for i, comment := range comments {
		batch.Queue(`
			insert into comments (issue_key, author, body, reply_to) values ($1, $2, 'Load', $3)
			returning id::text
		`, comment.key, author, comment.root).QueryRow(func(row pgx.Row) error { return row.Scan(&ids[i]) })
	}
	if err := database.Pool.SendBatch(t.Context(), &batch).Close(); err != nil {
		t.Fatalf("seed load comments: %v", err)
	}
	return ids
}

func commentEvent(comment loadComment, id string, author model.Actor) model.Event {
	return model.Event{
		IssueKey: new(comment.key), Type: "comment.created", Actor: author,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{ID: id, IssueKey: new(comment.key), Author: author, Body: "Load", ReplyTo: comment.root},
		},
	}
}

func seedLoadMessageIssues(t *testing.T, database *store.Store, issues int) ([]string, []string) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		select 'TT-' || n, 'TT', n, 'Load', 'role:reviewer', '{"kind":"user","id":"alice"}', 'U'
		from generate_series(1, $1::int) n
	`, issues); err != nil {
		t.Fatalf("create routed issues: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `
		with parents as (
			insert into messages (issue_key, author, body)
			select key, jsonb_build_object('kind', 'session', 'id', 'agent-' || (number - 1)), 'Status?'
			from issues
			returning issue_key, id
		)
		select p.issue_key, p.id::text from parents p join issues i on i.key = p.issue_key order by i.number
	`)
	if err != nil {
		t.Fatalf("insert parent messages: %v", err)
	}
	defer rows.Close()
	keys, parents := make([]string, 0, issues), make([]string, 0, issues)
	for rows.Next() {
		var key, parent string
		if err := rows.Scan(&key, &parent); err != nil {
			t.Fatalf("read parent message: %v", err)
		}
		keys, parents = append(keys, key), append(parents, parent)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read parent messages: %v", err)
	}
	if len(parents) != issues {
		t.Fatalf("seeded %d parent messages, want one per issue (%d)", len(parents), issues)
	}
	return keys, parents
}

func loadMessage(index int, key, parent string, reply bool) model.Event {
	message := model.Message{ID: fmt.Sprintf("message-%d", index), IssueKey: new(key), Body: "Load"}
	if reply {
		message.InReplyTo = new(parent)
	}
	return model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: message},
	}
}

func unpublishedCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from event_delivery where published_at is null`).Scan(&count); err != nil {
		t.Fatalf("count unpublished events: %v", err)
	}
	return count
}

func streamMessages(t *testing.T, conn *natsgo.Conn) []*natsgo.RawStreamMsg {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if info.State.Msgs == 0 {
		return nil
	}
	sub, err := js.SubscribeSync(">", natsgo.BindStream(testnatsstream.NotificationsStream), natsgo.OrderedConsumer(), natsgo.StartSequence(info.State.FirstSeq))
	if err != nil {
		t.Fatalf("subscribe to the stream snapshot: %v", err)
	}
	defer func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Errorf("unsubscribe from the stream snapshot: %v", err)
		}
	}()
	ctx := testwait.Context(t)
	messages := make([]*natsgo.RawStreamMsg, 0, info.State.Msgs)
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq; sequence++ {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("read stream message %d: %v", sequence, err)
		}
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatalf("read metadata for stream message %d: %v", sequence, err)
		}
		if meta.Sequence.Stream != sequence {
			t.Fatalf("stream sequence = %d, want %d", meta.Sequence.Stream, sequence)
		}
		if strings.HasPrefix(msg.Subject, bus.ControllerDeliveryPermits) || strings.HasPrefix(msg.Subject, bus.ControllerDeliveryDuplicates) {
			continue
		}
		messages = append(messages, &natsgo.RawStreamMsg{
			Subject: msg.Subject, Sequence: sequence, Header: msg.Header, Data: msg.Data, Time: meta.Timestamp,
		})
	}
	return messages
}

func streamOrder(t *testing.T, conn *natsgo.Conn) (map[string][]int64, []int64) {
	t.Helper()
	bySubject := map[string][]int64{}
	var all []int64
	for _, message := range streamMessages(t, conn) {
		id := envelopeEventID(t, message.Data)
		bySubject[message.Subject] = append(bySubject[message.Subject], id)
		all = append(all, id)
	}
	return bySubject, all
}

func envelopeEventID(t *testing.T, data []byte) int64 {
	t.Helper()
	var envelope contracts.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode an envelope: %v", err)
	}
	return sourceEventID(t, envelope)
}

func sourceEventID(t *testing.T, envelope contracts.Envelope) int64 {
	t.Helper()
	id, err := strconv.ParseInt(envelope.SourceEventID, 10, 64)
	if err != nil {
		t.Fatalf("envelope source event id %q: %v", envelope.SourceEventID, err)
	}
	return id
}

func firstDescent(ids []int64) int {
	for index := 1; index < len(ids); index++ {
		if ids[index] < ids[index-1] {
			return index
		}
	}
	return -1
}

const throughputHolder = "ses_reviewer"

type throughputRig struct {
	database *store.Store
	client   *envoybustest.Client
	reader   *natsgo.Conn
	broker   *events.Broker
	clock    *clocktest.Fake
	roleMu   sync.Mutex
	role     []int64
	marks    markers
}

type outstandingSends struct {
	Publisher
	mu          sync.Mutex
	outstanding int
	peak        int
	floor       int
	ready       chan struct{}
	stop        <-chan struct{}
}

func (c *outstandingSends) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return outstandingWindow{Sender: c.Publisher.WindowUntil(deadline), sends: c}
}

func (c *outstandingSends) began() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outstanding++
	if c.outstanding > c.peak {
		c.peak = c.outstanding
		if c.peak == c.floor {
			close(c.ready)
		}
	}
}

func (c *outstandingSends) answered() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outstanding--
}

func (c *outstandingSends) peakOutstanding() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peak
}

func (c *outstandingSends) PublishAutomaticEnvelope(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep) (envoybustest.StoredAck, error) {
	return c.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, nil)
}

func (c *outstandingSends) PublishAutomaticEnvelopeUntil(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep, deadline func() time.Time) (envoybustest.StoredAck, error) {
	c.began()
	ack, err := c.Publisher.(*envoybustest.Client).PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, deadline)
	select {
	case <-c.ready:
	case <-c.stop:
		<-ctx.Done()
		return envoybustest.StoredAck{}, ctx.Err()
	}
	c.answered()
	return ack, err
}

type outstandingWindow struct {
	envoybustest.Sender
	sends *outstandingSends
}

// The backlog's gate counts sends outstanding one at a time, so this rig keeps each lane's sends one
// at a time.
func (s outstandingWindow) PublishBatchAsync(ctx context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	return (publishOnly{}).PublishBatchAsync(ctx, items)
}

func (s outstandingWindow) PublishAutomaticBatch(ctx context.Context, items []bus.AutomaticDeliveryBatchItem) envoybustest.BatchSends {
	return (publishOnly{}).PublishAutomaticBatch(ctx, items)
}

func (s outstandingWindow) PublishAsync(item contracts.Envelope) <-chan error {
	return s.count(s.Sender.PublishAsync(item))
}

func (s outstandingWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	return s.count(s.Sender.PublishStoredAsync(subject, item, msgID, identity))
}

func (s outstandingWindow) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	return s.count(s.Sender.Request(subject, item, opts))
}

func (s outstandingWindow) count(answer <-chan error) <-chan error {
	s.sends.began()
	relayed := make(chan error, 1)
	go func() {
		select {
		case <-s.sends.ready:
		case <-s.sends.stop:
			return
		}
		select {
		case err := <-answer:
			s.sends.answered()
			relayed <- err
		case <-s.sends.stop:
		}
	}()
	return relayed
}

type proxyChunkClock struct {
	*clocktest.Fake
	armed chan struct{}
}

func (c proxyChunkClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := c.NewTimer(d)
	defer timer.Stop()
	select {
	case c.armed <- struct{}{}:
	default:
	}
	select {
	case <-timer.C():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func runProxyClock(t *testing.T, c proxyChunkClock) {
	t.Helper()
	stop, done := make(chan struct{}), make(chan struct{})
	wake := notify(c.armed)
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if !fireNext(c.Fake) {
				testwait.Within(c.armed, testwait.Poll)
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		wake()
		testwait.Receive(t, "the proxy clock driver returning", done)
	})
}

func newThroughputRig(t *testing.T, rtt time.Duration) *throughputRig {
	t.Helper()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	direct, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect directly to seed role holders: %v", err)
	}
	t.Cleanup(direct.Close)
	seedRoleHolders(t, direct, map[string]string{"reviewer": throughputHolder})

	chunks := proxyChunkClock{Fake: clocktest.New(time.Time{}), armed: make(chan struct{}, 1)}
	proxied := testnats.StartProxy(t, url, testnats.ProxyLatency(rtt), testnats.ProxyClock(chunks)).URL()
	runProxyClock(t, chunks)
	client, err := envoybustest.Connect([]string{proxied}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the outbox's client through the latency proxy: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	reader := direct.Connection()
	database := storetest.Open(t)
	serveClientDeliveryAuthority(t, direct, database)
	rig := &throughputRig{database: database, client: client, reader: reader, broker: events.NewBroker(), clock: chunks.Fake}
	if _, err := reader.Subscribe(contracts.LegacyAgentSubject(throughputHolder), func(message *natsgo.Msg) {
		if rig.marks.took(message) {
			return
		}
		id := envelopeEventID(t, message.Data)
		rig.roleMu.Lock()
		rig.role = append(rig.role, id)
		rig.roleMu.Unlock()
	}); err != nil {
		t.Fatalf("subscribe the role's holder: %v", err)
	}
	flushSubscriber(t, reader)
	return rig
}

func seedRoleHolders(t testing.TB, client *envoybustest.Client, holders map[string]string) {
	t.Helper()
	stamp := fixtureTime.UnixMilli()
	claims := envoybustest.OpenTestBucket(t, client, natsgo.KeyValueConfig{Bucket: envoybustest.RoleClaimBucket, Storage: natsgo.FileStorage})
	sessions := envoybustest.OpenTestBucket(t, client, natsgo.KeyValueConfig{Bucket: envoybustest.SessionBucket, Storage: natsgo.FileStorage})
	put := func(kv envoybustest.KeyValue, key string, entry any) {
		t.Helper()
		value, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("encode %q: %v", key, err)
		}
		if _, err := kv.Put(key, value); err != nil {
			t.Fatalf("write %q: %v", key, err)
		}
	}
	for role, holder := range holders {
		put(claims, roleresolutiontest.RoleClaimKeyOf(role), roleresolution.RoleClaim{
			HolderSessionID: holder, ClaimedAt: stamp, RenewedAt: stamp,
		})
		put(sessions, holder, roleresolution.SessionEntry{
			SessionID: holder, MachineID: "test-machine", UpdatedAt: stamp, SelfSubscribed: true,
		})
	}
}

func (r *throughputRig) roleArrivals() []int64 {
	r.roleMu.Lock()
	defer r.roleMu.Unlock()
	return append([]int64(nil), r.role...)
}

func TestTheOutboxHoldsManySendsOutstandingUnderRemoteLatency(t *testing.T) {
	t.Parallel()
	const (
		backlogIssues  = 20
		backlogCount   = batchSize + backlogIssues
		burstCount     = batchSize
		minOutstanding = 20
	)
	for _, load := range []struct {
		name   string
		seed   func(t *testing.T, database *store.Store, broker *events.Broker, issues, count int) []model.Event
		stream func(count int) int
		routed func(count int) int
		burst  bool
	}{
		{"messages", seedThroughputBacklog, func(count int) int { return count + count/2 }, func(count int) int { return count }, true},
		{"comment replies", seedCommentReplyBacklog, func(count int) int { return 2*count + count/4 }, func(count int) int { return count / 2 }, false},
		{"unclaimed comments", seedUnclaimedCommentBacklog, func(count int) int { return 2*count + count/2 }, func(int) int { return 0 }, false},
	} {
		t.Run(load.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				rtt   time.Duration
				busy  bool
				burst bool
			}{
				{50 * time.Millisecond, false, false},
				{50 * time.Millisecond, true, false},
				{50 * time.Millisecond, false, true},
				{150 * time.Millisecond, false, false},
				{150 * time.Millisecond, true, false},
				{150 * time.Millisecond, false, true},
			} {
				if tc.burst && !load.burst {
					continue
				}
				rtt := tc.rtt
				shape := rtt.String() + " idle pool"
				if tc.busy {
					shape = rtt.String() + " busy pool"
				}
				issues, count := backlogIssues, backlogCount
				if tc.burst {
					shape = rtt.String() + " single-issue burst"
					issues, count = 1, burstCount
				}
				name := load.name + ", " + shape
				t.Run(shape, func(t *testing.T) {
					t.Parallel()
					rig := newThroughputRig(t, rtt)
					seeded := load.seed(t, rig.database, rig.broker, issues, count)
					outboxStore := rig.database
					if tc.busy {
						outboxStore = busySharedPool(t, rig.database)
					}

					started := rig.clock.Now()
					stopRelaying := make(chan struct{})
					sends := &outstandingSends{Publisher: rig.client, floor: minOutstanding, ready: make(chan struct{}), stop: stopRelaying}
					if tc.burst {
						sends.floor = 0
						close(sends.ready)
					}
					outbox := wiredOutboxJudgedBy(t, outboxStore, rig.client, sends, rig.broker, roleresolution.Windows{Now: func() time.Time { return fixtureTime }})
					outbox.deps.ControllerDeliveryGate = true
					stop := runOn(t, outbox)
					defer stop()
					defer close(stopRelaying)
					if !tc.burst {
						testwait.Until(t, fmt.Sprintf("%s: at least %d sends outstanding at the peak (a lower peak means the outbox waited for each send's answer before it made the next, instead of sending while earlier sends were unanswered)", name, minOutstanding), func() (int, bool) {
							peak := sends.peakOutstanding()
							return peak, peak >= minOutstanding
						})
					}
					waitFor(t, name+": every event published", func() bool { return unpublishedCount(t, rig.database) == 0 })
					elapsed := rig.clock.Now().Sub(started)
					rate := float64(count) / elapsed.Seconds()
					peak := sends.peakOutstanding()
					if tc.burst {
						t.Logf("%s: drained %d events on one issue in %s: %.1f events/s, %d sends outstanding at the peak", name, count, elapsed.Round(time.Millisecond), rate, peak)
					} else {
						t.Logf("%s: published %d events in %s: %.1f events/s, %d sends outstanding at the peak", name, count, elapsed.Round(time.Millisecond), rate, peak)
					}

					issueOf := map[int64]string{}
					for _, event := range seeded {
						issueOf[event.ID] = *event.IssueKey
					}
					bySubject, all := streamOrder(t, rig.reader)
					ownerSubjects := 0
					for subject, ids := range bySubject {
						if strings.HasPrefix(subject, "notifications.dispatch.issue.") {
							ownerSubjects++
						}
						byIssue := map[string][]int64{}
						for _, id := range ids {
							byIssue[issueOf[id]] = append(byIssue[issueOf[id]], id)
						}
						for issue, issueIDs := range byIssue {
							if at := firstDescent(issueIDs); at >= 0 {
								t.Fatalf("subject %s holds %s's event %d after its event %d: %v", subject, issue, issueIDs[at], issueIDs[at-1], issueIDs)
							}
						}
					}
					if ownerSubjects != issues {
						t.Fatalf("the stream holds %d issue subjects, want %d", ownerSubjects, issues)
					}
					rig.marks.await(t, rig.client, contracts.LegacyAgentSubject(throughputHolder))
					routed := load.routed(count)
					roles := rig.roleArrivals()
					arrivals := map[string][]int64{}
					for _, id := range roles {
						arrivals[issueOf[id]] = append(arrivals[issueOf[id]], id)
					}
					for issue, ids := range arrivals {
						if at := firstDescent(ids); at >= 0 {
							t.Fatalf("the role's holder received %s's event %d after its event %d", issue, ids[at], ids[at-1])
						}
					}
					logDestinations(t, name, seeded, all)
					if want := load.stream(count) + routed; len(all) != want {
						t.Fatalf("the stream holds %d messages, want %d", len(all), want)
					}
					if len(roles) != routed {
						t.Fatalf("the role's holder received %d forwards, want one per routed event: %d", len(roles), routed)
					}
				})
			}
		})
	}
}

func logDestinations(t *testing.T, name string, seeded []model.Event, stream []int64) {
	t.Helper()
	types := make(map[int64]string, len(seeded))
	counts := map[string]int{}
	for _, event := range seeded {
		eventType := event.Type
		if payload, ok := event.Payload.(model.CommentEventPayload); ok && payload.Comment.ReplyTo != nil {
			eventType += " reply"
		}
		types[event.ID] = eventType
		counts[eventType]++
	}
	destinations := map[string]int{}
	for _, id := range stream {
		destinations[types[id]]++
	}
	for _, eventType := range slices.Sorted(maps.Keys(counts)) {
		total := counts[eventType]
		t.Logf("%s: %d %s events reached %d destinations: %.2f per event", name, total, eventType, destinations[eventType], float64(destinations[eventType])/float64(total))
	}
}

func runOutbox(t *testing.T, database *store.Store, client *envoybustest.Client, broker *events.Broker) func() {
	t.Helper()
	return runOn(t, wiredOutbox(t, database, client, client, broker))
}

func wiredOutbox(t *testing.T, database *store.Store, client *envoybustest.Client, publisher Publisher, broker *events.Broker) *Outbox {
	t.Helper()
	return wiredOutboxJudgedBy(t, database, client, publisher, broker, roleresolution.Windows{})
}

func wiredOutboxJudgedBy(t *testing.T, database *store.Store, client *envoybustest.Client, publisher Publisher, broker *events.Broker, windows roleresolution.Windows) *Outbox {
	t.Helper()
	return New(wiredOutboxDeps(t, database, client, publisher, broker, windows))
}

func wiredOutboxDeps(t *testing.T, database *store.Store, client *envoybustest.Client, publisher Publisher, broker *events.Broker, windows roleresolution.Windows) Deps {
	t.Helper()
	pool, err := database.Pool.Outbox()
	if err != nil {
		t.Fatalf("open the outbox's pool: %v", err)
	}
	holders := roleresolution.NewBuckets(client, windows)
	return Deps{Store: &store.Store{Pool: pool}, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener,
		RoleClaims: holders, Sessions: holders}
}
