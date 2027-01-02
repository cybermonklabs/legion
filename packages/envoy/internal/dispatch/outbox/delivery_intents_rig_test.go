package outbox

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

// The rig of dispatch://INFRA-7343's outbox tests of the delivery intents (plan v9, W1, "In
// outbox"). Each test runs an API server of its own on its database (relayAPI), as cmd/dispatch
// runs one beside the outbox: its writes commit their delivery intents, and its relay
// (api.Background.RelayIntent) is the outbox's Deps.Intents, as cmd/dispatch hands it over. The
// server reaches a stand-in Envoy listener (standInListener), which
// stores each send on its session's agent subject under the listener's rule, one copy per
// agent.<session>.<idempotency key> and a repeat answered duplicate. The outbox publishes through
// a publisher (lanePublisher) whose copies to an agent subject land on those same subjects
// (agentLanes), so a test reads one session's subject in the order its copies arrived, whichever
// of the two ways each came.

const relayIssue = "T-1"

func relayAPI(
	t *testing.T, database *store.Store, broker *events.Broker, listener string,
	options ...func(*api.DepsInput),
) (http.Handler, api.Background) {
	t.Helper()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatalf("parse agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	tokenFile := filepath.Join(t.TempDir(), "envoy-account-token")
	if err := os.WriteFile(tokenFile, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's test account token: %v", err)
	}
	input := api.DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", Docs: documents, Events: broker,
		EnvoyURL: listener, EnvoyAccountTokenFile: tokenFile,
	}
	for _, option := range options {
		option(&input)
	}
	input.RolesAtService = input.RoleSender != nil
	apiDeps, err := api.NewDeps(input)
	if err != nil {
		t.Fatalf("API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), apiDeps)
	t.Cleanup(background.Wait)
	return mux, background
}

type relayRig struct {
	database   *store.Store
	broker     *events.Broker
	handler    http.Handler
	relay      model.RelayFunc
	background api.Background
	listener   *standInListener
	published  *lanePublisher
}

func newRelayRig(t *testing.T, listener *standInListener, options ...func(*api.DepsInput)) *relayRig {
	t.Helper()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, relayIssue, nil)
	handler, background := relayAPI(t, database, broker, listener.url, options...)
	return &relayRig{
		database: database, broker: broker, handler: handler, relay: background.RelayIntent, background: background,
		listener: listener, published: &lanePublisher{lanes: listener.lanes},
	}
}

func (rig *relayRig) requireRelay(t *testing.T) {
	t.Helper()
	if rig.relay == nil {
		t.Fatalf("the API server's Background has no RelayIntent, so no outbox relays a delivery intent: " +
			"the relay, api/conversations.(*Server).RelayIntent, which Register sets, is dispatch://INFRA-7343's W4")
	}
}

func (rig *relayRig) deps(t *testing.T) Deps {
	t.Helper()
	rig.requireRelay(t)
	holders := standInRoles{Windows: roleresolution.Windows{Now: roleRigNow}, listener: rig.listener}
	return Deps{
		Store: rig.database, Publisher: rig.published, Broker: rig.broker, Listen: rig.database.Pool.Listener,
		RoleClaims: holders, Sessions: holders, Intents: rig.relay, Undelivered: rig.background.Undelivered,
	}
}

func (rig *relayRig) runRelay(t *testing.T, timers *clocktest.Fake) (*Outbox, func(what string)) {
	t.Helper()
	return rig.runRelayOn(t, rig.deps(t), timers)
}

func (rig *relayRig) runRelayOn(t *testing.T, deps Deps, timers *clocktest.Fake) (*Outbox, func(what string)) {
	t.Helper()
	outbox := New(deps)
	if timers != nil {
		outbox.clock = timers
	}
	atRest := restReading(t, outbox)
	t.Cleanup(runOn(t, outbox))
	return outbox, atRest
}

func (rig *relayRig) mention(t *testing.T, body string, input map[string]any, targets ...string) string {
	t.Helper()
	mentions := []map[string]any{}
	for _, target := range targets {
		mentions = append(mentions, map[string]any{"target": target})
	}
	sent := map[string]any{"body": body, "mentions": mentions}
	maps.Copy(sent, input)
	return createdID(t, "the comment "+body, dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/issues/"+relayIssue+"/comments", sent))
}

func (rig *relayRig) directMessage(t *testing.T, session, body string) string {
	t.Helper()
	return createdID(t, "the message "+body, dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/agents/"+session+"/messages",
		map[string]any{"body": body, "delivery": "steer"}))
}

func (rig *relayRig) baseDirectMessage(t *testing.T, session, body string) string {
	t.Helper()
	return rig.baseMessage(t, session, model.Message{Body: body}, nil)
}

func (rig *relayRig) baseMessage(t *testing.T, session string, message model.Message, quote *string) string {
	t.Helper()
	return rig.baseMessageTo(t, "session:"+session, message, quote)
}

func (rig *relayRig) baseMessageTo(t *testing.T, target string, message model.Message, quote *string) string {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	author, err := json.Marshal(alice)
	if err != nil {
		t.Fatalf("encode the message's author: %v", err)
	}
	_, addressee, _ := strings.Cut(target, ":")
	id, owner := uuid.NewString(), "agent:"+addressee
	if message.IssueKey != nil {
		owner = *message.IssueKey
	}
	message.ID, message.Author, message.Target = id, alice, &target
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the base's message write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var created model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote)
			values ($1, $2, $3, $4, $5, $6, $7, $8)
		`, id, message.IssueKey, author, message.Body, target, message.InReplyTo, message.RepliesToBlock, quote)
		return rig.broker.QueueAppend(b, model.Event{
			IssueKey: message.IssueKey, Type: "message.created", Actor: alice,
			Payload: model.MessageEventPayload{Message: message},
		}, func(appended model.Event) { created = appended })
	}); err != nil {
		t.Fatalf("write the base's message and its event: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		with attempt as (
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
			values ($1, 1, 'steer', '', 'pending', now(), $2)
			returning claimed_at
		)
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
		select 'message', $1, $3, 1, $4, $5, $6, $7, 'direct', 'steer', false, $8, claimed_at from attempt`,
		id, author, target, created.ID, owner, created.Seq, addressee, model.MessageIdempotencyKey(id, "steer"),
	); err != nil {
		t.Fatalf("write the base's attempt 1 and its intent: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the base's message: %v", err)
	}
	rig.broker.Publish(created)
	return id
}

func (rig *relayRig) requireSentInOrder(t *testing.T, session string, intents []model.DeliveryIntent) {
	t.Helper()
	want := make([]string, len(intents))
	for index, intent := range intents {
		if settled := intentByID(t, rig.database, intent.ID); settled.State != model.IntentSent {
			t.Fatalf("intent %d settled as %+v, want sent", index+1, settled)
		}
		want[index] = sendOf(intent.DedupeID)
	}
	if got := sendsOnLane(rig.listener.lanes.of(session)); !slices.Equal(got, want) {
		t.Fatalf("%s's subject holds the sends %v, want %v: the %d, in the order of their writes, each once",
			session, got, want, len(intents))
	}
}

func dispatchAs(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the body of %s %s: %v", method, path, err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func takeAs(t *testing.T, handler http.Handler, post string, attempt int, session string) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{"state": "accepted", "actor": map[string]any{"kind": "session", "id": session}})
	if err != nil {
		t.Fatalf("encode %s's take of %s: %v", session, post, err)
	}
	request := httptest.NewRequest(http.MethodPut, fmt.Sprintf("/api/v2/comments/%s/deliveries/%d/state", post, attempt), bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func createdID(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("%s: read the created id from %s: %v", what, response.Body.String(), err)
	}
	return created.ID
}

func createdAttempt(t *testing.T, what string, response *httptest.ResponseRecorder) int {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	var created struct {
		Attempt int `json:"attempt"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil || created.Attempt == 0 {
		t.Fatalf("%s: read the attempt from %s: %v", what, response.Body.String(), err)
	}
	return created.Attempt
}

func envelopeKey(event int64) string {
	return fmt.Sprintf("dispatch-%d", event)
}

func eventOfPost(t *testing.T, database *store.Store, eventType, post string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where type = $1 and payload->>'id' = $2 order by id limit 1
	`, eventType, post).Scan(&id); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, post, err)
	}
	return id
}

func readDeliveryIntents(ctx context.Context, database *store.Store, where string, args ...any) ([]model.DeliveryIntent, error) {
	rows, err := database.Pool.Query(ctx,
		`select `+intentSelectColumns+` from delivery_intents d where `+where+` order by created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.DeliveryIntent, error) {
		return scanIntent(row)
	})
}

func intentsOfPost(t *testing.T, database *store.Store, post string) []model.DeliveryIntent {
	t.Helper()
	intents, err := readDeliveryIntents(context.Background(), database, `post_id = $1`, post)
	if err != nil {
		t.Fatalf("read the delivery intents of %s: %v (delivery_intents is dispatch://INFRA-7343's W2, and the writers commit their intents in it from its W3)", post, err)
	}
	return intents
}

func requireCommittedIntents(t *testing.T, database *store.Store, post string, count int) []model.DeliveryIntent {
	t.Helper()
	intents := intentsOfPost(t, database, post)
	if len(intents) != count {
		t.Fatalf("the write of %s committed %d delivery intents (%+v), want %d: one per addressee, in the write's own transaction (dispatch://INFRA-7343's W3)",
			post, len(intents), intents, count)
	}
	for _, intent := range intents {
		if intent.State != model.IntentPending {
			t.Fatalf("the intent %s of %s reads %s before any relay ran, want %s", intent.ID, post, intent.State, model.IntentPending)
		}
	}
	return intents
}

func seedExec(t *testing.T, database *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("seed %s: %v", what, err)
	}
}

func ageIntent(t *testing.T, database *store.Store, id string, age time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		update delivery_intents
		set created_at = created_at - make_interval(secs => $2), first_tried_at = first_tried_at - make_interval(secs => $2)
		where id = $1
	`, id, age.Seconds()); err != nil {
		t.Fatalf("move the commit and the first try of the delivery intent %s %s back: %v", id, age, err)
	}
}

func intentByID(t *testing.T, database *store.Store, id string) model.DeliveryIntent {
	t.Helper()
	intents, err := readDeliveryIntents(context.Background(), database, `id = $1`, id)
	if err != nil || len(intents) != 1 {
		t.Fatalf("read the delivery intent %s: %d rows, %v", id, len(intents), err)
	}
	return intents[0]
}

func awaitIntent(t *testing.T, database *store.Store, id, what string, done func(model.DeliveryIntent) bool) model.DeliveryIntent {
	t.Helper()
	return testwait.Until(t, "the delivery intent "+id+" "+what, func() (model.DeliveryIntent, bool) {
		intent := intentByID(t, database, id)
		return intent, done(intent)
	})
}

func awaitIntentSettled(t *testing.T, database *store.Store, id string) model.DeliveryIntent {
	t.Helper()
	return awaitIntent(t, database, id, "to settle", func(intent model.DeliveryIntent) bool {
		return intent.State != model.IntentPending
	})
}

func awaitFailedTry(t *testing.T, database *store.Store, id string, tries int) model.DeliveryIntent {
	t.Helper()
	return awaitIntent(t, database, id, fmt.Sprintf("to be tried %d times and backed off", tries), func(intent model.DeliveryIntent) bool {
		if intent.State != model.IntentPending {
			t.Fatalf("the delivery intent %s settled %s after a failure the relay tries again after: %+v", id, intent.State, intent)
		}
		return intent.AttemptCount >= tries && intent.LastError != nil && intent.NextAttemptAt != nil
	})
}

func dueIntent(t *testing.T, database *store.Store, id string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		with due as (update delivery_intents set next_attempt_at = now() where id = $1 returning event_id)
		update event_delivery_state set next_attempt_at = now() where id = (select event_id from due) and published_at is null
	`, id); err != nil {
		t.Fatalf("make the delivery intent %s and its event due: %v", id, err)
	}
}

func fireArmed(timers *clocktest.Fake) bool {
	_, moved := timers.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return slices.MaxFunc(armed, func(a, b time.Time) int { return a.Compare(b) }), true
	})
	return moved
}

func awaitFiring(t *testing.T, timers *clocktest.Fake, what string, done func() bool) {
	t.Helper()
	waitFor(t, what, func() bool {
		fireArmed(timers)
		return done()
	})
}

type deliveryAttempt struct {
	state     string
	sessionID *string
	failure   *string
	duplicate bool
	claimedAt *time.Time
}

func commentAttempt(t *testing.T, database *store.Store, comment, target string, attempt int) deliveryAttempt {
	t.Helper()
	var row deliveryAttempt
	if err := database.Pool.QueryRow(context.Background(), `
		select state, session_id, error, duplicate, claimed_at from comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3
	`, comment, target, attempt).Scan(&row.state, &row.sessionID, &row.failure, &row.duplicate, &row.claimedAt); err != nil {
		t.Fatalf("read attempt %d of %s's mention of %s: %v", attempt, comment, target, err)
	}
	return row
}

func messageAttempt(t *testing.T, database *store.Store, message string, attempt int) deliveryAttempt {
	t.Helper()
	var row deliveryAttempt
	var session string
	if err := database.Pool.QueryRow(context.Background(), `
		select state, session_id, error, duplicate, claimed_at from message_deliveries where message_id = $1 and attempt = $2
	`, message, attempt).Scan(&row.state, &session, &row.failure, &row.duplicate, &row.claimedAt); err != nil {
		t.Fatalf("read attempt %d of message %s: %v", attempt, message, err)
	}
	row.sessionID = &session
	return row
}

func commentReceipts(t *testing.T, database *store.Store, comment, target string, attempt int) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'target' = $2
		  and payload->>'attempt' = $3::int::text
	`, comment, target, attempt).Scan(&count); err != nil {
		t.Fatalf("count the receipts of attempt %d of %s's mention of %s: %v", attempt, comment, target, err)
	}
	return count
}

func commentReceiptsIn(t *testing.T, database *store.Store, comment, target string, attempt int, state string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where type = 'comment.delivery' and payload->>'comment_id' = $1 and payload->>'target' = $2
		  and payload->>'attempt' = $3::int::text and payload->>'state' = $4
	`, comment, target, attempt, state).Scan(&count); err != nil {
		t.Fatalf("count the %s receipts of attempt %d of %s's mention of %s: %v", state, attempt, comment, target, err)
	}
	return count
}

func diedOfSIGKILL(exit *exec.ExitError) bool {
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

func markedLine(output, prefix string) (string, bool) {
	for line := range strings.Lines(output) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSuffix(rest, "\n"), true
		}
	}
	return "", false
}

type agentLanes struct {
	mu     sync.Mutex
	stored map[string]struct{}
	copies map[string][]subjectCopy
}

type subjectCopy struct {
	key, what, note string
}

func newAgentLanes() *agentLanes {
	return &agentLanes{stored: map[string]struct{}{}, copies: map[string][]subjectCopy{}}
}

func (l *agentLanes) store(session, key, what, note string) (duplicate bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, held := l.stored[session+"\x00"+key]; held {
		return true
	}
	l.stored[session+"\x00"+key] = struct{}{}
	l.copies[session] = append(l.copies[session], subjectCopy{key: key, what: what, note: note})
	return false
}

func (l *agentLanes) of(session string) []subjectCopy {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.copies[session])
}

func sendOf(idempotencyKey string) string {
	return "send " + idempotencyKey
}

func indexOf(lane []subjectCopy, what string) int {
	return slices.IndexFunc(lane, func(c subjectCopy) bool { return c.what == what })
}

func countOfCopies(lane []subjectCopy, what string) int {
	count := 0
	for _, c := range lane {
		if c.what == what {
			count++
		}
	}
	return count
}

func sendsOnLane(lane []subjectCopy) []string {
	var sends []string
	for _, stored := range lane {
		if strings.HasPrefix(stored.what, sendOf("")) {
			sends = append(sends, stored.what)
		}
	}
	return sends
}

type lanePublisher struct {
	publishOnly
	lanes *agentLanes

	mu     sync.Mutex
	items  []contracts.Envelope
	refuse func(item contracts.Envelope) error
	note   func(session string, item contracts.Envelope) string
}

func (p *lanePublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

// PublishAsync answers a topic the stream does not capture as a window does (bus.ErrNotCaptured).
func (p *lanePublisher) PublishAsync(item contracts.Envelope) <-chan error {
	if !envoybustest.StreamCaptures(item.Topic) {
		return answered(fmt.Errorf("%w: %q", envoybustest.ErrNotCaptured, item.Topic))
	}
	p.mu.Lock()
	refuse, note := p.refuse, p.note
	p.mu.Unlock()
	if refuse != nil {
		if err := refuse(item); err != nil {
			return answered(err)
		}
	}
	if session, ok := strings.CutPrefix(item.Topic, contracts.AgentTopicPrefix); ok {
		written := ""
		if note != nil {
			written = note(session, item)
		}
		p.lanes.store(session, cmp.Or(item.DedupeKey, item.EventID), item.EventID, written)
	}
	p.mu.Lock()
	p.items = append(p.items, item)
	p.mu.Unlock()
	return answered(nil)
}

func (p *lanePublisher) setRefuse(refuse func(item contracts.Envelope) error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refuse = refuse
}

func (p *lanePublisher) setNote(note func(session string, item contracts.Envelope) string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.note = note
}

func (p *lanePublisher) tookOn(topic string, event int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.ContainsFunc(p.items, func(item contracts.Envelope) bool {
		return item.Topic == topic && item.EventID == envelopeKey(event)
	})
}

const (
	answersStored      = ""
	answersModeRefused = "mode refused"
	answersOutage      = "outage"
	answersMaybeStored = "maybe stored"
)

const standInLastSeen = 1762000000000

type standInListener struct {
	url   string
	lanes *agentLanes

	mu          sync.Mutex
	answers     map[string]string
	holders     map[string]string
	moves       map[string]uint64
	roleOutages map[string]bool
	held        map[string]chan struct{}
	sends       []standInSend
	envelopes   int

	// took, where set, runs on each send once it is recorded. faultOf, where set, is what a read of a
	// role or a session meets in place of its answer (standInNobody, standInNoAnswer), and lacksMode
	// whether a session advertises no steer.
	took      func(standInSend)
	faultOf   func() string
	lacksMode func(session string) bool
}

const (
	standInNobody   = "nobody"
	standInNoAnswer = "no answer"
)

// faulty answers a read with the fault that the test set for it, where it set one.
func (l *standInListener) faulty(w http.ResponseWriter, nobody string) bool {
	if l.faultOf == nil {
		return false
	}
	switch l.faultOf() {
	case standInNobody:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(nobody))
		return true
	case standInNoAnswer:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"service starting"}`))
		return true
	}
	return false
}

func (l *standInListener) modesOf(session string) []string {
	if l.lacksMode != nil && l.lacksMode(session) {
		return []string{"aside"}
	}
	return []string{"steer", "btw", "aside"}
}

// forget has the listener know session no more.
func (l *standInListener) forget(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.answers, session)
}

// standInSend is one send the stand-in took: the session and the role it named, its idempotency
// key, the attempt its frame names, the frame itself, and what the stand-in did with it.
type standInSend struct {
	session, role, key string
	attempt            int
	frame              string
	answered           string
}

const (
	sendStored      = "stored"
	sendDuplicate   = "duplicate"
	sendModeRefused = "refused"
	sendOutage      = "outage"
	sendMaybeStored = "maybe stored"
	sendKeptPrefix  = "kept for "
	sendHeld        = "held"
)

func (s standInSend) String() string {
	return fmt.Sprintf("send to %q (role %q) under %q, attempt %d: %s", s.session, s.role, s.key, s.attempt, s.answered)
}

func newStandInListener(t *testing.T, answers, holders map[string]string) *standInListener {
	t.Helper()
	l := &standInListener{
		lanes: newAgentLanes(), answers: map[string]string{}, holders: map[string]string{}, moves: map[string]uint64{},
		roleOutages: map[string]bool{}, held: map[string]chan struct{}{},
	}
	maps.Copy(l.answers, answers)
	maps.Copy(l.holders, holders)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			l.writeRegistry(w, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			l.mu.Lock()
			rows := []map[string]any{}
			for _, id := range slices.Sorted(maps.Keys(l.answers)) {
				rows = append(rows, standInSessionRow(id))
			}
			l.mu.Unlock()
			_ = json.NewEncoder(w).Encode(rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			l.writeRole(w, strings.TrimPrefix(r.URL.Path, "/v1/roles/"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			l.writeSend(t, w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
			l.writePublish(t, w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(server.Close)
	l.url = server.URL
	return l
}

func standInSessionRow(id string) map[string]any {
	return map[string]any{
		"session_id": id, "title": id, "machine_id": "m1", "host": "m1",
		"capabilities": []string{"steer", "btw", "aside"}, "topics": []string{}, "roles": []string{},
		"last_seen": standInLastSeen, "state": dispatchenvoy.StateLive,
	}
}

func (l *standInListener) writeRegistry(w http.ResponseWriter, id string) {
	if l.faulty(w, `{"error":"no live session `+id+`","state":"gone"}`) {
		return
	}
	l.mu.Lock()
	_, known := l.answers[id]
	l.mu.Unlock()
	if !known {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + id + `","state":"gone"}`))
		return
	}
	row := standInSessionRow(id)
	row["capabilities"] = l.modesOf(id)
	_ = json.NewEncoder(w).Encode(row)
}

func (l *standInListener) writeRole(w http.ResponseWriter, role string) {
	if l.faulty(w, `{"error":"no holder for role `+role+`","reason":"unclaimed"}`) {
		return
	}
	l.mu.Lock()
	holder, held := l.holders[role]
	epoch := 1 + l.moves[role]
	down := l.roleOutages[role]
	l.mu.Unlock()
	if down {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"service starting"}`))
		return
	}
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no holder for role ` + role + `","reason":"unclaimed"}`))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"role": role, "holder": holder, "title": holder, "capabilities": l.modesOf(holder),
		"holder_state": dispatchenvoy.StateLive, "last_seen": standInLastSeen, "holder_epoch": epoch,
	})
}

func (l *standInListener) failRoleLookup(role string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roleOutages[role] = true
}

func (l *standInListener) writeSend(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var send listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
		t.Errorf("decode a send at the stand-in listener: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	taken := standInSend{session: send.TargetSession, role: send.Role, key: send.IdempotencyKey}
	if send.Payload != nil {
		var frame struct {
			Delivery struct {
				Attempt int `json:"attempt"`
			} `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(*send.Payload), &frame); err != nil {
			t.Errorf("decode the frame of a send at the stand-in listener: %v", err)
		}
		taken.attempt, taken.frame = frame.Delivery.Attempt, *send.Payload
	}
	record := l.record
	if gate := l.gateOf(send.IdempotencyKey); gate != nil {
		arrived := l.arrive(taken)
		select {
		case <-gate:
		case <-r.Context().Done():
		}
		record = func(send standInSend) { l.recordAt(arrived, send) }
	}
	l.mu.Lock()
	answer := l.answers[send.TargetSession]
	holder, held := l.holders[send.Role]
	l.envelopes++
	envelope := fmt.Sprintf("envelope-%s-%d", send.TargetSession, l.envelopes)
	l.mu.Unlock()
	switch {
	case answer == answersModeRefused:
		taken.answered = sendModeRefused
		record(taken)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"session ` + send.TargetSession + ` does not advertise steer"}`))
		return
	case answer == answersOutage:
		taken.answered = sendOutage
		record(taken)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"service starting"}`))
		return
	case answer == answersMaybeStored:
		taken.answered = sendMaybeStored
		record(taken)
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "the stream did not acknowledge the publish", "code": listenerwire.CodeMaybeStored,
		})
		return
	case send.Role != "" && held && holder != send.TargetSession:
		l.lanes.store(holder, contracts.AgentSendDedupeKey(holder, send.IdempotencyKey), sendOf(send.IdempotencyKey), "")
		taken.answered = sendKeptPrefix + holder
		record(taken)
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": "kept-" + envelope, "recipient": send.TargetSession, "holder": holder,
			"kept": true, "kept_until": standInLastSeen,
		})
		return
	}
	reply := map[string]any{
		"event_id": envelope, "recipient": send.TargetSession,
		"recipient_state": dispatchenvoy.StateLive, "state": dispatchenvoy.SendStateConnected,
	}
	taken.answered = sendStored
	if l.lanes.store(send.TargetSession, contracts.AgentSendDedupeKey(send.TargetSession, send.IdempotencyKey), sendOf(send.IdempotencyKey), "") {
		taken.answered = sendDuplicate
		reply["duplicate"] = true
	}
	record(taken)
	_ = json.NewEncoder(w).Encode(reply)
}

func (l *standInListener) writePublish(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var publish listenerwire.PublishRequest
	if err := json.NewDecoder(r.Body).Decode(&publish); err != nil {
		t.Errorf("decode a publish at the stand-in listener: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	l.mu.Lock()
	l.envelopes++
	envelope := fmt.Sprintf("kept-%d", l.envelopes)
	l.mu.Unlock()
	role, _ := subjectnames.RoleClaim(publish.Topic)
	l.record(standInSend{
		role: role, key: publish.IdempotencyKey,
		answered: sendKeptPrefix + publish.Topic,
	})
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": envelope, "topic": publish.Topic, "kept": true, "kept_reason": "unclaimed", "kept_until": standInLastSeen,
	})
}

func (l *standInListener) record(send standInSend) {
	l.mu.Lock()
	l.sends = append(l.sends, send)
	l.mu.Unlock()
	if l.took != nil {
		l.took(send)
	}
}

func (l *standInListener) arrive(send standInSend) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	send.answered = sendHeld
	l.sends = append(l.sends, send)
	return len(l.sends) - 1
}

func (l *standInListener) recordAt(index int, send standInSend) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sends[index] = send
}

func (l *standInListener) hold(t *testing.T, idempotencyKey string) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	l.held[idempotencyKey] = gate
	l.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			l.mu.Lock()
			delete(l.held, idempotencyKey)
			l.mu.Unlock()
			close(gate)
		})
	}
	t.Cleanup(release)
	return release
}

func (l *standInListener) gateOf(idempotencyKey string) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held[idempotencyKey]
}

func (l *standInListener) answer(session, answer string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.answers[session] = answer
}

func (l *standInListener) moveRole(role, holder string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holders[role] != holder {
		l.moves[role]++
	}
	l.holders[role] = holder
	if holder == "" {
		delete(l.holders, role)
	}
}

func (l *standInListener) holderOf(role string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holders[role]
}

// epochOf is the epoch of role's claim, which each change of its holder raises.
func (l *standInListener) epochOf(role string) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return 1 + l.moves[role]
}

func (l *standInListener) sendsUnder(idempotencyKey string) []standInSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	var sends []standInSend
	for _, send := range l.sends {
		if send.key == idempotencyKey {
			sends = append(sends, send)
		}
	}
	return sends
}

func (l *standInListener) allSends() []standInSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.sends)
}

func sendsAnsweredOtherThan(sends []standInSend, answered string) []standInSend {
	return slices.DeleteFunc(slices.Clone(sends), func(send standInSend) bool { return send.answered == answered })
}

type standInRoles struct {
	roleresolution.Windows
	listener *standInListener
}

func (r standInRoles) RoleClaim(_ context.Context, role string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: r.listener.holderOf(role), BoundEpoch: r.listener.epochOf(role)}, nil
}

func (r standInRoles) Holder(_ context.Context, session string) (roleresolution.SessionEntry, error) {
	entry := roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: r.Now().UnixMilli()}
	if r.listener.lacksMode == nil || !r.listener.lacksMode(session) {
		entry.Capabilities = []string{"aside", "btw", "steer"}
	}
	return entry, nil
}

func (standInRoles) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

var errHeldBack = errors.New("test publisher: this copy is held back")
