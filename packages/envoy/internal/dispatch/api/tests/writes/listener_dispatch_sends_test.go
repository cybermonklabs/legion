//go:build testhooks

package writes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	rigHuman        = "alice"
	rigAgentToken   = "agent-token"
	rigDeliveryMode = "steer"
)

var rigCapabilities = []string{"aside", "btw", "steer"}

type storedSends struct {
	*envoybus.Publisher
	count atomic.Int32
}

func newStoredSends(t *testing.T, natsURL string) *storedSends {
	t.Helper()
	publisher, err := envoybus.ConnectPublisher(t.Name(), []string{natsURL}, testnats.SeedOnly(""), natsgrant.DispatchPublisherReplyPrefix("test-dispatch"), envoybus.PublisherClocks{})
	if err != nil {
		t.Fatalf("connect Dispatch's publisher of sends: %v", err)
	}
	t.Cleanup(publisher.Close)
	return &storedSends{Publisher: publisher}
}

func (s *storedSends) PublishStoredAck(ctx context.Context, subject string, item listenerwire.Envelope, id string) (envoybus.StoredAck, error) {
	ack, err := s.Publisher.PublishStoredAck(ctx, subject, item, id)
	if err == nil {
		s.count.Add(1)
	}
	return ack, err
}

func (s *storedSends) PublishDirectSend(ctx context.Context, subject string, item listenerwire.Envelope, id string, send listenerwire.DirectSend, epoch string) (envoybus.StoredAck, error) {
	ack, err := s.Publisher.PublishDirectSend(ctx, subject, item, id, send, epoch)
	if err == nil {
		s.count.Add(1)
	}
	return ack, err
}

type dispatchSendRig struct {
	server   *listenerservertest.Server
	stored   *storedSends
	sessions dispatchenvoy.SessionsClient
	database *store.Store
	dispatch http.Handler
}

func newDispatchSendRig(t *testing.T, configure func(*api.DepsInput), options ...listenerservertest.Option) *dispatchSendRig {
	t.Helper()
	server := listenerservertest.Start(t, append(options, listenerservertest.WithDispatchEndpoints())...)
	rig := &dispatchSendRig{
		server: server, stored: newStoredSends(t, server.NATSURL()), sessions: server.DispatchSessions(t), database: migratedDispatchDatabase(t),
	}
	rig.dispatch = rig.dispatchMux(t, nil, func(input *api.DepsInput) {
		input.EnvoyDirectory = testserver.Direct(rig.sessions, rig.stored, nil)
		if configure != nil {
			configure(input)
		}
	})
	return rig
}

func migratedDispatchDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(context.Background(), rigHuman); err != nil {
		t.Fatalf("record %s as having signed in: %v", rigHuman, err)
	}
	return database
}

func (rig *dispatchSendRig) dispatchMux(t *testing.T, clk *clocktest.Fake, configure func(*api.DepsInput)) http.Handler {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(rigAgentToken)
	if err != nil {
		t.Fatalf("parse the shared agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(rig.database.Pool, auth.SingleSigningKey("signing-key"), nil)
	broker := events.NewBroker()
	caller := identity.HeaderIdentity{People: people}
	documents := docs.New(docs.Deps{Store: rig.database, Events: broker, Identity: caller, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input := api.DepsInput{
		Store: rig.database, Identity: caller, AgentTokens: tokens, ServerURL: "https://dispatch.example",
		Docs: documents, Events: broker,
	}
	if rig.server != nil {
		input.AgentPublisher = rig.server.Publisher(t)
	}
	if clk != nil {
		input.Clock = clk
		input.ListenerTakeoverWindow = apitest.TestTakeoverWindow
	}
	configure(&input)
	deps, err := api.NewDeps(input)
	if err != nil {
		t.Fatalf("new Dispatch API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	testcleanup.Add(t, background.Wait)
	relayIntentsBeside(t, deps, background)
	return mux
}

func relayIntentsBeside(t *testing.T, deps core.Deps, background api.Background) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Broker: deps.Events, Listen: deps.Store.Pool.Listener,
			Intents: background.RelayIntent,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "Dispatch's relay of delivery intents to stop", stopped)
	})
}

func (rig *dispatchSendRig) Request(t *testing.T, method, target string, body any, header, value string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, apitest.RigRequest(t, method, target, body, header, value))
	return recorder
}

func (rig *dispatchSendRig) asHuman(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Request(t, method, target, body, identity.UserHeader, rigHuman)
}

func (rig *dispatchSendRig) AsSession(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Request(t, method, target, body, "Authorization", "Bearer "+rigAgentToken)
}

func (rig *dispatchSendRig) asSessionKeyed(t *testing.T, method, target, key string, body any, prefer ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.RigRequest(t, method, target, body, "Authorization", "Bearer "+rigAgentToken)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	request.Header["Prefer"] = prefer
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, request)
	return recorder
}

func (rig *dispatchSendRig) issueKey(t *testing.T, title string) string {
	t.Helper()
	project := rig.asHuman(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test project"})
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create the project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": title})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeRigBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

func decodeRigBody[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	return value
}

type rigDelivery struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
	Error     *string `json:"error"`
}

type rigComment struct {
	ID         string        `json:"id"`
	Deliveries []rigDelivery `json:"deliveries"`
}

type rigBroadcast struct {
	ID         string `json:"id"`
	Recipients []struct {
		SessionID string `json:"session_id"`
		Message   struct {
			Deliveries []rigDelivery `json:"deliveries"`
		} `json:"message"`
	} `json:"recipients"`
	Excluded []struct {
		SessionID string `json:"session_id"`
		Reason    string `json:"reason"`
	} `json:"excluded"`
}

type rigFailure struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func (rig *dispatchSendRig) Mention(t *testing.T, issueKey, sessionID, body string, done func(relayTry) bool) relayTry {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body": body, "delivery": rigDeliveryMode, "mentions": []map[string]any{{"target": "session:" + sessionID}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("comment mentioning %s: status=%d body=%s", sessionID, created.Code, created.Body.String())
	}
	comment := decodeRigBody[rigComment](t, created)
	return rig.awaitTry(t, "the relay's try of the mention of "+sessionID, done, comment.ID, "session:"+sessionID)
}

type relayTry struct {
	attempt   rigDelivery
	tries     int
	lastError *string
	claimed   bool
}

func (try relayTry) String() string {
	session, failure, last := "", "", ""
	if try.attempt.SessionID != nil {
		session = *try.attempt.SessionID
	}
	if try.attempt.Error != nil {
		failure = *try.attempt.Error
	}
	if try.lastError != nil {
		last = *try.lastError
	}
	return fmt.Sprintf("attempt %s to %q (error %q, claimed %t), %d tries backed off, the last failing %q",
		try.attempt.State, session, failure, try.claimed, try.tries, last)
}

var mentionTry = `
	select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
	from comment_deliveries d
	join delivery_intents i on i.post_kind = 'comment' and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt
	where d.comment_id = $1 and d.target = $2 and d.attempt = $3`

func tried(try relayTry) bool { return try.attempt.State != "pending" || try.tries > 0 }

func settled(try relayTry) bool { return try.attempt.State != "pending" }

func (rig *dispatchSendRig) awaitTry(t *testing.T, what string, done func(relayTry) bool, post, target string) relayTry {
	t.Helper()
	return rig.awaitAttempt(t, what, 1, done, post, target)
}

func (rig *dispatchSendRig) awaitAttempt(t *testing.T, what string, number int, done func(relayTry) bool, post, target string) relayTry {
	t.Helper()
	var try relayTry
	testwait.Until(t, what, func() (string, bool) {
		try = relayTry{}
		if err := rig.database.Pool.QueryRow(t.Context(), mentionTry, post, target, number).Scan(
			&try.attempt.SessionID, &try.attempt.State, &try.attempt.Error, &try.tries, &try.lastError, &try.claimed,
		); err != nil {
			t.Fatalf("read attempt %d of %s's mention of %s and its delivery intent: %v", number, post, target, err)
		}
		return try.String(), done(try)
	})
	return try
}

func (rig *dispatchSendRig) Claim(t *testing.T, key, sessionID, title string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.AsSession(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": map[string]any{"kind": "session", "id": sessionID, "origin": map[string]any{"session_title": title}},
	})
}

func (rig *dispatchSendRig) awaitBroadcastDeliveries(t *testing.T, broadcastID string) {
	t.Helper()
	testwait.Until(t, "every recipient of broadcast "+broadcastID+" to have a settled attempt", func() (string, bool) {
		read := rig.asHuman(t, http.MethodGet, "/api/v2/broadcasts/"+broadcastID, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read the broadcast: status=%d body=%s", read.Code, read.Body.String())
		}
		stored := decodeRigBody[rigBroadcast](t, read)
		settled := len(stored.Recipients) > 0
		for _, recipient := range stored.Recipients {
			if len(recipient.Message.Deliveries) == 0 || recipient.Message.Deliveries[0].State == "pending" {
				settled = false
			}
		}
		return fmt.Sprintf("recipients %#v", stored.Recipients), settled
	})
}

func TestDispatchMentionResolvesASessionTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, nil)
	planner := rig.server.Register(t, "ses_planner", "Planner", rigCapabilities...)
	key := rig.issueKey(t, "A mention while the cache refills")

	attempt := rig.Mention(t, key, planner.ID, "Please take this one.", settled).attempt
	if attempt.State != "sent" || attempt.Error != nil || attempt.SessionID == nil || *attempt.SessionID != planner.ID {
		t.Fatalf("the mention's attempt = %#v, want it sent to %s with no failure", attempt, planner.ID)
	}
	if frames := planner.Heard(t, []string{"Please take this one."})["Please take this one."]; len(frames) == 0 {
		t.Fatalf("no frame %s received carries the comment's body", planner.ID)
	}
	if sent := rig.stored.count.Load(); sent != 1 {
		t.Fatalf("Dispatch made %d sends for one mention, want one", sent)
	}
}

func TestDispatchBroadcastResolvesSessionsTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, nil)
	planner := rig.server.Register(t, "ses_planner", "Planner", rigCapabilities...)
	tester := rig.server.Register(t, "ses_tester", "Tester", rigCapabilities...)

	response := rig.asHuman(t, http.MethodPost, "/api/v2/broadcasts", map[string]any{
		"body": "Stand down and report status.", "delivery": rigDeliveryMode, "session_ids": []string{planner.ID, tester.ID},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast to two sessions: status=%d body=%s", response.Code, response.Body.String())
	}
	created := decodeRigBody[rigBroadcast](t, response)
	if len(created.Recipients) != 2 || len(created.Excluded) != 0 {
		t.Fatalf("the broadcast = %#v, want both sessions as recipients and nothing excluded", created)
	}
	recipients := map[string]bool{}
	for _, recipient := range created.Recipients {
		recipients[recipient.SessionID] = true
	}
	if !recipients[planner.ID] || !recipients[tester.ID] {
		t.Fatalf("recipients = %#v, want %s and %s", created.Recipients, planner.ID, tester.ID)
	}
	for _, live := range []*listenerservertest.Session{planner, tester} {
		if frames := live.Heard(t, []string{"Stand down and report status."})["Stand down and report status."]; len(frames) == 0 {
			t.Fatalf("no frame %s received carries the broadcast's body", live.ID)
		}
	}
	rig.awaitBroadcastDeliveries(t, created.ID)
	if sent := rig.stored.count.Load(); sent != 2 {
		t.Fatalf("Dispatch made %d sends for a broadcast to two sessions, want one to each", sent)
	}
}

func TestDispatchRefusesAClaimTakeoverWhileTheCacheRefills(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, nil)
	holder := rig.server.Register(t, "ses_holder", "Implementer", rigCapabilities...)
	contender := rig.server.Register(t, "ses_contender", "Second agent", rigCapabilities...)
	working := rig.issueKey(t, "Work a refilling cache must not hand over")

	if claimed := rig.Claim(t, working, holder.ID, "Implementer"); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status=%d body=%s", holder.ID, working, claimed.Code, claimed.Body.String())
	}
	contested := rig.Claim(t, working, contender.ID, "Second agent")
	if contested.Code != http.StatusConflict {
		t.Fatalf("a takeover from a working holder: status=%d body=%s, want 409", contested.Code, contested.Body.String())
	}
	refusal := decodeRigBody[rigFailure](t, contested)
	if refusal.Code != "ISSUE_CLAIMED" || !strings.Contains(refusal.Error, holder.ID) || !strings.Contains(refusal.Error, "Implementer") {
		t.Fatalf("the refusal = %#v, want ISSUE_CLAIMED naming %s and the title its record carries", refusal, holder.ID)
	}

	ended := rig.server.Register(t, "ses_ended", "Agent that stopped", rigCapabilities...)
	abandoned := rig.issueKey(t, "Work a session that stopped leaves behind")
	if claimed := rig.Claim(t, abandoned, ended.ID, "Agent that stopped"); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status=%d body=%s", ended.ID, abandoned, claimed.Code, claimed.Body.String())
	}
	rig.server.EndSession(t, ended.ID)

	takeover := rig.Claim(t, abandoned, contender.ID, "Second agent")
	if takeover.Code != http.StatusOK {
		t.Fatalf("a takeover from a holder the bucket has lost: status=%d body=%s, want it granted", takeover.Code, takeover.Body.String())
	}
	took := decodeRigBody[struct {
		Claim *struct {
			Actor struct {
				ID string `json:"id"`
			} `json:"actor"`
		} `json:"claim"`
	}](t, takeover)
	if took.Claim == nil || took.Claim.Actor.ID != contender.ID {
		t.Fatalf("%s now holds %s: %#v", contender.ID, abandoned, took.Claim)
	}
}

func TestDispatchQueuesATargetedMessageForASessionNoStoreHolds(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, func(input *api.DepsInput) { input.ListenerTakeoverWindow = apitest.TestTakeoverWindow })
	for _, session := range []string{"ses_unknown", "ses_released"} {
		subject := contracts.LegacyAgentSubject(session)
		response := rig.asHuman(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
			"body": "Pick the release back up.", "delivery": rigDeliveryMode,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("message %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
		message := decodeRigBody[struct {
			ID string `json:"id"`
		}](t, response)
		attempt := rig.awaitTry(t, "the relay to settle the message to "+session, settled, message.ID, "session:"+session)
		if got := attempt.attempt; got.State != "queued" || got.Error != nil || got.SessionID == nil || *got.SessionID != session || attempt.tries != 0 {
			t.Fatalf("the message's attempt: %s; want it queued for %s on the relay's first try with no failure", attempt, session)
		}
		queued := rig.server.LastStored(t, subject)
		if queued.Topic != subject || queued.Source != "dispatch" ||
			queued.DedupeKey != contracts.AgentSendDedupeKey(session, model.CommentMentionIdempotencyKey(message.ID, "session:"+session, rigDeliveryMode, 1)) ||
			queued.PayloadSummary != "Pick the release back up." || !strings.Contains(queued.Payload, message.ID) {
			t.Fatalf("the stored copy = %#v, want message %s from dispatch under its send's key, its frame as payload", queued, message.ID)
		}
		returned := rig.server.Register(t, session, "Released planner", rigCapabilities...)
		if handed := returned.Heard(t, []string{message.ID})[message.ID]; len(handed) != 1 || handed[0].Envelope.EventID != queued.EventID {
			t.Fatalf("the session %s that came back was handed %+v, want the queued copy %s once", session, handed, queued.EventID)
		}
	}
}

type rigMessage struct {
	ID         string `json:"id"`
	Deliveries []struct {
		SessionID string  `json:"session_id"`
		State     string  `json:"state"`
		Error     *string `json:"error"`
	} `json:"deliveries"`
	target string
}

func (rig *dispatchSendRig) Reply(t *testing.T, kind, id, sessionID string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": sessionID}
	reply["attempt"] = 1
	return rig.AsSession(t, http.MethodPost, "/api/v1/"+kind+"/"+id+"/reply", reply)
}

func (rig *dispatchSendRig) register(t *testing.T, sessionID, title string) *listenerservertest.Session {
	t.Helper()
	return rig.server.Register(t, sessionID, title, rigCapabilities...)
}

func receivedOnce(t *testing.T, s *listenerservertest.Session, role string, frames map[string][]listenerservertest.Frame, texts ...string) {
	t.Helper()
	for _, text := range texts {
		got := frames[text]
		if len(got) != 1 {
			t.Errorf("%s received %d copies of %q, want it once", s.ID, len(got), text)
			continue
		}
		if role != "" && got[0].Envelope.Role != role {
			t.Errorf("%s received %q marked with role %q, want %q", s.ID, text, got[0].Envelope.Role, role)
		}
	}
}

func TestSessionConsumerUnreachableSessionPausesAndSendsAgainAfterItsBackoff(t *testing.T) {
	t.Parallel()
	t.Run("direct Send becomes one user turn after a minute", func(t *testing.T) {
		t.Parallel()
		testDelayedDirectSend(t, delayedDirectSend{})
	})
	t.Run("direct Send can be accepted before the attempt settles", func(t *testing.T) {
		t.Parallel()
		testDelayedDirectSend(t, delayedDirectSend{holdSettlement: true})
	})
	t.Run("direct Send becomes one user turn though the listener stores its first handling late", func(t *testing.T) {
		t.Parallel()
		testDelayedDirectSend(t, delayedDirectSend{storeHandlingLate: true})
	})
}

type delayedDirectSend struct {
	holdSettlement, storeHandlingLate bool
}

// heldToTheGiveUp is a held clock that moves past every bound armed on it when the test gives up,
// so a call that waits on one fails the test and does not hang the binary to its -timeout.
func heldToTheGiveUp(t *testing.T) *clocktest.Fake {
	t.Helper()
	fake := clocktest.Held()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return fake
	}
	left := end.Sub(testwait.Now())
	var mu sync.Mutex
	done := false
	move := time.AfterFunc(left, func() {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return
		}
		armed := fake.Armed()
		t.Errorf("the test gave up with its clock still held; the bounds armed on it: %v", armed)
		target := fake.Now().Add(left + time.Minute)
		if len(armed) > 0 && armed[len(armed)-1].After(target) {
			target = armed[len(armed)-1]
		}
		fake.StartMove("the move of the held clock past every bound armed on it", target)
	})
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		done = true
		move.Stop()
	})
	return fake
}

type directReceiver struct {
	dispatchenvoy.SessionsClient
	receiver listenerwire.DirectSendReceiver
}

func (r directReceiver) Resolve(ctx context.Context, request listenerwire.SendsResolveRequest, limitPassed func() bool) (listenerwire.SendsResolveAnswer, error) {
	answer, err := r.SessionsClient.Resolve(ctx, request, limitPassed)
	if err == nil && request.DirectSend != nil {
		answer.DirectSend = &r.receiver
	}
	return answer, err
}

type enrolledSends struct {
	*storedSends
	streamID, session, epoch string
	recorded                 func(ctx context.Context, eventID string)
	mu                       sync.Mutex
	sends                    []listenerservertest.DirectSend
}

func (s *enrolledSends) RecordDirectSendOrigin(ctx context.Context, attempt envoybus.DirectSendAttempt, publication envoybus.DirectSendPublication, ack envoybus.StoredAck) error {
	err := s.Publisher.RecordDirectSendOrigin(ctx, attempt, publication, ack)
	s.mu.Lock()
	s.sends = append(s.sends, listenerservertest.DirectSend{
		Session: s.session, MessageID: attempt.Message, Attempt: attempt.Attempt,
		StreamID: s.streamID, Sequence: ack.Sequence, EventID: publication.EventID, Epoch: s.epoch,
	})
	s.mu.Unlock()
	if err == nil && s.recorded != nil {
		s.recorded(ctx, publication.EventID)
	}
	return err
}

func (s *enrolledSends) stored(t *testing.T) listenerservertest.DirectSend {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sends) != 1 {
		t.Fatalf("the stream took the direct Sends %+v, want one", s.sends)
	}
	return s.sends[0]
}

func testDelayedDirectSend(t *testing.T, row delayedDirectSend) {
	t.Helper()
	const sessionID = "s1"
	const body = "Take this as my next turn."
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	ctx := testwait.Context(t)
	sends := listenerservertest.StartDirectSends(t)
	publication := make(chan string, 1)
	settle := make(chan struct{})
	var settledOnce sync.Once
	unhold := func() { settledOnce.Do(func() { close(settle) }) }
	listener := envoytest.New(t, envoytest.Live(sessionID, "Receiver", rigCapabilities...))
	enrolled := &enrolledSends{storedSends: newStoredSends(t, testnats.URL(t)), streamID: sends.StreamID(), session: sessionID, epoch: epoch}
	if row.holdSettlement {
		enrolled.recorded = func(ctx context.Context, eventID string) {
			publication <- eventID
			select {
			case <-settle:
			case <-ctx.Done():
			}
		}
	}
	t.Cleanup(unhold)
	dispatch := &dispatchSendRig{database: migratedDispatchDatabase(t)}
	receiver := directReceiver{listener.Sessions(nil), listenerwire.DirectSendReceiver{StreamID: sends.StreamID(), Epoch: epoch}}
	accepts := heldToTheGiveUp(t)
	dispatch.dispatch = dispatch.dispatchMux(t, accepts, func(input *api.DepsInput) {
		input.AgentPublisher = sends.Publisher()
		input.EnvoyDirectory = testserver.Direct(receiver, enrolled, listener.Roles(nil))
	})
	database := dispatch.database

	created := dispatch.asHuman(t, http.MethodPost, "/api/v1/agents/"+sessionID+"/messages", map[string]any{
		"body": body, "delivery": "steer",
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("direct Send: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	message := decodeRigBody[model.Message](t, created)
	wantState := "sent"
	var envelopeID string
	if row.holdSettlement {
		wantState = "pending"
		envelopeID = testwait.Receive(t, "the stream to store the Send, and Dispatch to record its origin", publication)
	} else {
		try := dispatch.awaitTry(t, "the direct Send to settle", settled, message.ID, "session:"+sessionID)
		if try.attempt.State != "sent" || try.attempt.SessionID == nil || *try.attempt.SessionID != sessionID {
			t.Fatalf("direct Send: %s, want sent to %s", try, sessionID)
		}
	}

	var settledEnvelopeID *string
	if err := database.Pool.QueryRow(t.Context(), `
		update comment_deliveries
		set created_at = now() - $3::bigint * interval '1 millisecond'
		where comment_id = $1 and attempt = 1 and session_id = $2 and accepted_at is null
		  and state = $4
		returning envelope_id
	`, message.ID, sessionID, (time.Minute + time.Second).Milliseconds(), wantState).Scan(&settledEnvelopeID); err != nil {
		t.Fatalf("age the pinned Send attempt: %v", err)
	}
	if !row.holdSettlement && settledEnvelopeID != nil {
		envelopeID = *settledEnvelopeID
	}
	if envelopeID == "" || row.holdSettlement && settledEnvelopeID != nil {
		t.Fatalf("publication ID = %q, stored settlement ID = %v, attempt state = %s", envelopeID, settledEnvelopeID, wantState)
	}

	path := "/api/v1/messages/" + message.ID + "/deliveries/1/accept"
	actor := map[string]any{"actor": map[string]string{"kind": "session", "id": sessionID}}
	type refusal struct {
		Code string `json:"code"`
	}
	premature := dispatch.AsSession(t, http.MethodPost, path, actor)
	if premature.Code != http.StatusConflict || decodeRigBody[refusal](t, premature).Code != "ACCEPT_STALE" {
		t.Fatalf("accept before the paused relay reached the session: got %d %s, want 409 ACCEPT_STALE",
			premature.Code, premature.Body.String())
	}
	looks := sends.HandlingReads(t)
	forgeries := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		forgeries <- dispatch.asSessionKeyed(t, http.MethodPost, path, "4a9e7c2e-677f-4244-ac4d-077c607e7ecf", map[string]any{
			"actor": actor["actor"], "first_handling": "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		})
	}()
	testwait.UntilBeforeAnswer(t, "Dispatch looked for the forged receipt's first handling again after an answer that there is none", "the forged receipt", forgeries, func() (string, bool) {
		seen := looks.Load()
		return fmt.Sprintf("%d reads", seen), seen >= 2
	})
	accepts.Advance(conversations.DirectSendReceiptWait)
	forged := testwait.Receive(t, "Dispatch to answer the forged receipt", forgeries)
	if forged.Code != http.StatusConflict || decodeRigBody[refusal](t, forged).Code != "ACCEPT_STALE" {
		t.Fatalf("forged receipt before the relay reached the session: got %d %s, want 409 ACCEPT_STALE", forged.Code, forged.Body.String())
	}

	stored, asked := enrolled.stored(t), listener.Each(envoytest.AskResolve)
	if stored.EventID != envelopeID {
		t.Fatalf("Dispatch enrolled the Send as envelope %s, want %s", stored.EventID, envelopeID)
	}
	if len(asked) != 1 || asked[0].Send.Direct == nil {
		t.Fatalf("Dispatch asked Envoy of the Send as %v, want one question that names the direct Send", asked)
	}
	request := asked[0].Send
	target := "session:" + sessionID
	wantKey := model.CommentMentionIdempotencyKey(message.ID, target, "steer", 1)
	if request.Source != "dispatch" || request.Text != body || request.Key != wantKey || request.Role != "" || request.ConnectedOnly ||
		*request.Direct != (listenerwire.DirectSend{MessageID: message.ID, Attempt: 1}) {
		t.Fatalf("Dispatch's Send is %+v with direct Send %+v, want one that Envoy takes a receipt for: from dispatch, saying %q, under %s, for no role, to a stopped session too, naming attempt 1 of %s",
			request, *request.Direct, body, wantKey, message.ID)
	}
	payload := request.Payload
	var frame, delivery map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &frame); err != nil {
		t.Fatalf("decode the payload of Dispatch's Send %s: %v", payload, err)
	}
	if keys := slices.Sorted(maps.Keys(frame)); !slices.Equal(keys, []string{"delivery", "event"}) {
		t.Fatalf("the payload of Dispatch's Send %s has the keys %q, want delivery and event alone", payload, keys)
	}
	if err := json.Unmarshal(frame["delivery"], &delivery); err != nil {
		t.Fatalf("decode the delivery of Dispatch's Send %s: %v", payload, err)
	}
	if keys := slices.Sorted(maps.Keys(delivery)); !slices.Equal(keys, []string{"attempt", "comment_id", "mode", "target"}) ||
		string(delivery["attempt"]) != "1" || string(delivery["mode"]) != `"steer"` ||
		string(delivery["comment_id"]) != `"`+message.ID+`"` || string(delivery["target"]) != `"`+target+`"` {
		t.Fatalf("the delivery of Dispatch's Send is %s, want attempt 1, mode steer, the post %s and the target %s alone", frame["delivery"], message.ID, target)
	}
	var event struct {
		Payload struct {
			ID string `json:"id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(frame["event"], &event); err != nil || event.Payload.ID != message.ID {
		t.Fatalf("the event of Dispatch's Send %s names the message %q (%v), want %s", payload, event.Payload.ID, err, message.ID)
	}
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const token = "BCDEFGHIJKLMNOPQRSTUVWXYZ2"
	storeHandling := func() {
		t.Helper()
		if err := sends.RecordHandling(ctx, stored, key, token, time.Now()); err != nil {
			t.Fatalf("record the session's first handling of the Send: %v", err)
		}
	}
	var prefer []string
	if row.storeHandlingLate {
		prefer = []string{"wait=10"}
	} else {
		storeHandling()
	}
	looked := looks.Load()
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answers <- dispatch.asSessionKeyed(t, http.MethodPost, path, key, map[string]any{
			"actor": actor["actor"], "first_handling": token,
		}, prefer...)
	}()
	if row.storeHandlingLate {
		testwait.UntilBeforeAnswer(t, "Dispatch looked for the first handling again after an answer that there is none", "the accept", answers, func() (string, bool) {
			seen := looks.Load() - looked
			return fmt.Sprintf("%d reads", seen), seen >= 2
		})
		accepts.Advance(conversations.DirectSendReceiptWait)
		storeHandling()
	}
	accepted := testwait.Receive(t, "Dispatch to answer the accept", answers)
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept the delayed Send: got %d %s, want 200 user_turn; body=%s",
			accepted.Code, decodeRigBody[refusal](t, accepted).Code, accepted.Body.String())
	}
	turn := decodeRigBody[struct {
		model.MessageDelivery
		Body string `json:"body"`
	}](t, accepted)
	if turn.AcceptedAs == nil || *turn.AcceptedAs != "user_turn" || turn.AcceptedAt == nil ||
		turn.MessageID != message.ID || turn.Attempt != 1 || turn.SessionID != sessionID ||
		turn.Delivery != "steer" || turn.Body != body || turn.State != wantState {
		t.Fatalf("accepted Send: %s, want attempt 1 to %s accepted as user_turn with the stored body",
			accepted.Body.String(), sessionID)
	}
	unhold()
	again := dispatch.AsSession(t, http.MethodPost, path, actor)
	if again.Code != http.StatusConflict || decodeRigBody[refusal](t, again).Code != "ACCEPT_ALREADY_ACCEPTED" {
		t.Fatalf("accept the same frame again: got %d %s, want 409 ACCEPT_ALREADY_ACCEPTED", again.Code, again.Body.String())
	}
	var events int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) from events where type = 'comment.accepted' and payload ->> 'comment_id' = $1
	`, message.ID).Scan(&events); err != nil {
		t.Fatalf("count the Send's acceptance events: %v", err)
	}
	if events != 1 {
		t.Fatalf("comment.accepted events for the Send = %d, want one", events)
	}
}
