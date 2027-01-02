//go:build testhooks

package writes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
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
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	rigHuman        = "alice"
	rigAgentToken   = "agent-token"
	rigDeliveryMode = "steer"
)

var rigCapabilities = []string{"aside", "btw", "steer"}

type sendWatch struct {
	mu      sync.Mutex
	before  func()
	answers []watchedSend
}

type watchedSend struct {
	status int
	body   string
}

func (s *sendWatch) Wrap(t *testing.T, next string) http.Handler {
	target, err := url.Parse(next)
	if err != nil {
		t.Fatalf("parse the listener's URL %s: %v", next, err)
	}
	transport := &http.Transport{}
	testcleanup.Add(t, transport.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/send" {
			proxy.ServeHTTP(w, r)
			return
		}
		s.mu.Lock()
		before := s.before
		s.before = nil
		s.mu.Unlock()
		if before != nil {
			before()
		}
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, r)
		s.mu.Lock()
		s.answers = append(s.answers, watchedSend{status: recorder.Code, body: recorder.Body.String()})
		s.mu.Unlock()
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	})
}

func (s *sendWatch) beforeNextSend(step func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = step
}

func (s *sendWatch) Answered() []watchedSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]watchedSend(nil), s.answers...)
}

// storedSends is Dispatch's own publisher, which counts the sends to a session that the stream took.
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
	server *listenerservertest.Server
	// sends are the sends for a role, which Dispatch asks of the listener, and stored those to a session.
	sends    *sendWatch
	stored   *storedSends
	sessions dispatchenvoy.SessionsClient
	url      string
	database *store.Store
	dispatch http.Handler
}

func newDispatchSendRig(t *testing.T, configure func(*api.DepsInput), options ...listenerservertest.Option) *dispatchSendRig {
	t.Helper()
	server := listenerservertest.Start(t, append(options, listenerservertest.WithDispatchEndpoints())...)
	sends := &sendWatch{}
	front := httptest.NewServer(sends.Wrap(t, server.URL))
	testcleanup.Add(t, front.Close)
	rig := &dispatchSendRig{
		server: server, sends: sends, stored: newStoredSends(t, server.NATSURL()), sessions: server.DispatchSessions(t),
		url: front.URL, database: migratedDispatchDatabase(t),
	}
	tokenFile := server.AccountTokenFile(t)
	rig.dispatch = rig.dispatchMux(t, nil, func(input *api.DepsInput) {
		input.EnvoyAccountTokenFile = tokenFile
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
		EnvoyURL: rig.url, Docs: documents, Events: broker,
	}
	if rig.server != nil {
		input.AgentPublisher = rig.server.Publisher(t)
		input.EnvoyDirectory = func(client *dispatchenvoy.Client) dispatchenvoy.Directory {
			return dispatchenvoy.NewDirect(client, rig.sessions, rig.stored)
		}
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

func (rig *dispatchSendRig) ownDispatch(t *testing.T, title string, configure func(*api.DepsInput)) (*dispatchSendRig, string) {
	t.Helper()
	own := &dispatchSendRig{server: rig.server, sends: rig.sends, url: rig.url, database: migratedDispatchDatabase(t)}
	own.dispatch = own.dispatchMux(t, nil, configure)
	return own, own.issueKey(t, title)
}

func rigRequest(t *testing.T, method, target string, body any, header, value string) *http.Request {
	t.Helper()
	var data []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the %s %s body: %v", method, target, err)
		}
		data = encoded
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(header, value)
	return request
}

func (rig *dispatchSendRig) Request(t *testing.T, method, target string, body any, header, value string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, rigRequest(t, method, target, body, header, value))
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
	request := rigRequest(t, method, target, body, "Authorization", "Bearer "+rigAgentToken)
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
	return rig.awaitTry(t, "the relay's try of the mention of "+sessionID, mentionTry, done, comment.ID, "session:"+sessionID)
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

var (
	messageTry = messageTryAt(1)
	mentionTry = `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from comment_deliveries d
		join delivery_intents i on i.post_kind = 'comment' and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt
		where d.comment_id = $1 and d.target = $2 and d.attempt = 1`
)

func messageTryAt(attempt int) string {
	return `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from message_deliveries d
		join delivery_intents i on i.post_kind = 'message' and i.post_id = d.message_id and i.attempt = d.attempt
		where d.message_id = $1 and d.attempt = ` + strconv.Itoa(attempt)
}

func tried(try relayTry) bool { return try.attempt.State != "pending" || try.tries > 0 }

func settled(try relayTry) bool { return try.attempt.State != "pending" }

func (rig *dispatchSendRig) awaitTry(t *testing.T, what, query string, done func(relayTry) bool, args ...any) relayTry {
	t.Helper()
	var try relayTry
	testwait.Until(t, what, func() (string, bool) {
		try = relayTry{}
		if err := rig.database.Pool.QueryRow(t.Context(), query, args...).Scan(
			&try.attempt.SessionID, &try.attempt.State, &try.attempt.Error, &try.tries, &try.lastError, &try.claimed,
		); err != nil {
			t.Fatalf("read the first attempt of %v and its delivery intent: %v", args, err)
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

const stalledReadAnswer = "packages/envoy/cmd/listener/testdata/stalled-session-read-answer.json"

func TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	var answer struct {
		Status        int             `json:"status"`
		RetryAfter    string          `json:"retry_after"`
		Body          json.RawMessage `json:"body"`
		AnsweredAfter string          `json:"answered_after"`
	}
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), stalledReadAnswer))
	if err == nil {
		err = json.Unmarshal(data, &answer)
	}
	if err != nil {
		t.Fatalf("read the listener's answer %s: %v", stalledReadAnswer, err)
	}
	if after, err := time.ParseDuration(answer.AnsweredAfter); err != nil || after <= 0 || after >= min(dispatchenvoy.CallWindow, conversationkit.BroadcastResolveTimeoutForTest) {
		t.Fatalf("the listener answers a stalled read after %q (%v), want sooner than Dispatch's window of a call, %s, and of a broadcast's reads, %s",
			answer.AnsweredAfter, err, dispatchenvoy.CallWindow, conversationkit.BroadcastResolveTimeoutForTest)
	}
	var beside struct {
		sync.Mutex
		requests []string
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			beside.Lock()
			beside.requests = append(beside.requests, r.Method+" "+r.URL.RequestURI())
			beside.Unlock()
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if answer.RetryAfter != "" {
			w.Header().Set("Retry-After", answer.RetryAfter)
		}
		w.WriteHeader(answer.Status)
		_, _ = w.Write(answer.Body)
	}))
	testcleanup.Add(t, listener.Close)
	fake := clocktest.New(time.Now())
	rig := &dispatchSendRig{url: listener.URL, database: migratedDispatchDatabase(t)}
	tokenFile := filepath.Join(t.TempDir(), "dispatch-account-token")
	if err := os.WriteFile(tokenFile, []byte("dispatch-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's account token: %v", err)
	}
	published := conversations.NewAgentPublishRecorder()
	rig.dispatch = rig.dispatchMux(t, fake, func(input *api.DepsInput) {
		input.EnvoyAccountTokenFile, input.AgentPublisher = tokenFile, published
	})
	key := rig.issueKey(t, "A mention while the bucket cannot be read")

	response := rig.asHuman(t, http.MethodPost, "/api/v2/broadcasts", map[string]any{
		"body": "Stand down and report status.", "delivery": rigDeliveryMode, "session_ids": []string{"ses_planner", "ses_tester"},
	})
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("broadcast while the session bucket cannot be read: status=%d body=%s, want 503", response.Code, response.Body.String())
	}
	if failure := decodeRigBody[rigFailure](t, response); failure.Code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("the refusal = %#v, want ENVOY_UNAVAILABLE", failure)
	}
	var rows int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from broadcasts`).Scan(&rows); err != nil {
		t.Fatalf("count the broadcasts: %v", err)
	}
	if rows != 0 {
		t.Fatalf("%d broadcasts were written, want none: a send whose reads did not answer commits nothing", rows)
	}
	beside.Lock()
	requests := append([]string(nil), beside.requests...)
	beside.Unlock()
	if queued := published.Published(); len(requests) != 0 || len(queued) != 0 {
		t.Fatalf("beside its session reads, the refused broadcast made the requests %q of the listener and published %+v, want neither: no session may receive it", requests, queued)
	}

	try := rig.Mention(t, key, "ses_planner", "Please take this one.", tried)
	if try.attempt.State != "pending" || try.attempt.Error != nil || try.tries < 1 || try.lastError == nil {
		t.Fatalf("the mention's first try: %s; want its attempt pending, no error on it, and the try backed off with a recorded cause", try)
	}
	if strings.HasPrefix(*try.lastError, contracts.NoLiveSession+" ") {
		t.Fatalf("the mention's try recorded %q, which Dispatch and the dashboard read as a session that has ended", *try.lastError)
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
		attempt := rig.awaitTry(t, "the relay to settle the message to "+session, messageTry, settled, message.ID)
		if got := attempt.attempt; got.State != "queued" || got.Error != nil || got.SessionID == nil || *got.SessionID != session || attempt.tries != 0 {
			t.Fatalf("the message's attempt: %s; want it queued for %s on the relay's first try with no failure", attempt, session)
		}
		queued := rig.server.LastStored(t, subject)
		if queued.Topic != subject || queued.Source != "dispatch" ||
			queued.DedupeKey != contracts.AgentSendDedupeKey(session, message.ID+":"+rigDeliveryMode) ||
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
}

func roleMessageRequest(t *testing.T, key, role, body string) *http.Request {
	t.Helper()
	return rigRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/messages",
		map[string]any{"body": body, "target": "role:" + role, "delivery": rigDeliveryMode}, identity.UserHeader, rigHuman)
}

func roleMessageCreated(t *testing.T, role string, created *httptest.ResponseRecorder) rigMessage {
	t.Helper()
	if created.Code != http.StatusCreated {
		t.Fatalf("the message to role:%s: status=%d body=%s", role, created.Code, created.Body.String())
	}
	message := decodeRigBody[rigMessage](t, created)
	if len(message.Deliveries) != 1 {
		t.Fatalf("the message to role:%s has attempts %+v, want one", role, message.Deliveries)
	}
	return message
}

func (rig *dispatchSendRig) roleMessage(t *testing.T, key, role, body string) rigMessage {
	t.Helper()
	created := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(created, roleMessageRequest(t, key, role, body))
	message := roleMessageCreated(t, role, created)
	rig.readRoleMessage(t, &message, "the relay's first try of the message to role:"+role, tried)
	return message
}

func (rig *dispatchSendRig) readRoleMessage(t *testing.T, message *rigMessage, what string, done func(relayTry) bool) {
	t.Helper()
	try := rig.awaitTry(t, what, messageTry, done, message.ID)
	delivery := &message.Deliveries[0]
	delivery.SessionID, delivery.State, delivery.Error = "", try.attempt.State, try.attempt.Error
	if try.attempt.SessionID != nil {
		delivery.SessionID = *try.attempt.SessionID
	}
}

func (rig *dispatchSendRig) roleMention(t *testing.T, key, role, body string) (string, rigDelivery) {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": body, "delivery": rigDeliveryMode, "mentions": []map[string]any{{"target": "role:" + role}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("the comment mentioning role:%s: status=%d body=%s", role, created.Code, created.Body.String())
	}
	comment := decodeRigBody[rigComment](t, created)
	settled := testwait.Until(t, fmt.Sprintf("the first attempt of the mention of role:%s to settle", role), func() ([]rigDelivery, bool) {
		read := rig.asHuman(t, http.MethodGet, "/api/v1/comments/"+comment.ID, nil)
		stored := decodeRigBody[struct {
			Comment rigComment `json:"comment"`
		}](t, read).Comment
		return stored.Deliveries, len(stored.Deliveries) == 1 && stored.Deliveries[0].State != "pending"
	})
	return comment.ID, settled[0]
}

func (rig *dispatchSendRig) Reply(t *testing.T, kind, id, sessionID string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": sessionID}
	reply["attempt"] = 1
	return rig.AsSession(t, http.MethodPost, "/api/v1/"+kind+"/"+id+"/reply", reply)
}

func (rig *dispatchSendRig) sendAfterRelease(t *testing.T, key, role, body string) (rigMessage, []watchedSend) {
	t.Helper()
	released := make(chan error, 1)
	rig.sends.beforeNextSend(func() { released <- rig.server.ReleaseRole(role) })
	before := len(rig.sends.Answered())
	message := rig.roleMessage(t, key, role, body)
	if err := testwait.Receive(t, "the delete of "+role+"'s claim, made after Dispatch's lookup and before the send reached the listener", released); err != nil {
		t.Fatalf("delete role %s's claim: %v", role, err)
	}
	return message, rig.sends.Answered()[before : before+1]
}

func (rig *dispatchSendRig) releasedBeforeSend(t *testing.T, key, role, body string) rigMessage {
	t.Helper()
	message, answers := rig.sendAfterRelease(t, key, role, body)
	requireNotKept(t, answers, role)
	if got := rig.server.StoredForRole(t, role, ""); got != 0 {
		t.Fatalf("role %s's kept lane holds %d copies after the refused send; want none", role, got)
	}
	if got := message.Deliveries[0]; got.State != "pending" || got.Error != nil {
		t.Fatalf("the attempt = %+v, want pending with no error: Dispatch sends it again until a session holds %s", got, role)
	}
	return message
}

func (rig *dispatchSendRig) settleForTest(t *testing.T, message rigMessage) {
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update message_deliveries set state = 'failed', error = 'ended by the test'
		where message_id = $1 and attempt = 1 and state = 'pending'`, message.ID); err != nil {
		t.Errorf("end message %s's pending attempt: %v", message.ID, err)
	}
}

func (rig *dispatchSendRig) resumeAfter(t *testing.T, message rigMessage, age time.Duration, untilSettled bool) []watchedSend {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update message_deliveries set created_at = now() - make_interval(secs => $2)
		where message_id = $1 and attempt = 1`, message.ID, age.Seconds()); err != nil {
		t.Fatalf("move message %s's attempt back by %s: %v", message.ID, age, err)
	}
	before := len(rig.sends.Answered())
	moved := rig.awaitTry(t, "message "+message.ID+"'s attempt as the move left it", messageTry, func(relayTry) bool { return true }, message.ID)
	rig.awaitTry(t, "the relay's next try of message "+message.ID, messageTry, func(try relayTry) bool {
		return settled(try) || (!untilSettled && try.tries > moved.tries)
	}, message.ID)
	return rig.sends.Answered()[before:]
}

func (rig *dispatchSendRig) attemptOf(t *testing.T, message rigMessage) (state string, failure *string) {
	t.Helper()
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select state, error from message_deliveries where message_id = $1 and attempt = 1`, message.ID,
	).Scan(&state, &failure); err != nil {
		t.Fatalf("read message %s's attempt: %v", message.ID, err)
	}
	return state, failure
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

func roleOf(frames []listenerservertest.Frame) string {
	if len(frames) == 0 {
		return ""
	}
	return frames[0].Envelope.Role
}

func requireNotKept(t *testing.T, answers []watchedSend, role string) {
	t.Helper()
	var refusal struct {
		listenerwire.RoleRefusal
		Code string `json:"code"`
	}
	if len(answers) != 1 || json.Unmarshal([]byte(answers[0].body), &refusal) != nil ||
		answers[0].status != http.StatusNotFound || refusal.Code != "role_not_kept" || refusal.Reason != "unclaimed" ||
		!strings.Contains(refusal.Error, "nothing was kept, because the send names no source_session") {
		t.Fatalf("the listener answered %+v, want one 404 for role %s with code role_not_kept, reason unclaimed, saying nothing was kept because the send names no source_session",
			answers, role)
	}
}

func requireEachNotKept(t *testing.T, answers []watchedSend, role string) {
	t.Helper()
	if len(answers) == 0 {
		t.Fatalf("the listener answered no send for role %s, want each refused 404 role_not_kept", role)
	}
	for _, answer := range answers {
		requireNotKept(t, []watchedSend{answer}, role)
	}
}

func rotateAccountToken(t *testing.T, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the account token: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("replace the account token: %v", err)
	}
}

func TestADispatchMessageForARoleReachesTheSessionThatTakesTheRole(t *testing.T) {
	t.Parallel()
	storetest.SkipWithoutDatabase(t)
	routeRig := func(t *testing.T) (*dispatchSendRig, string) {
		t.Helper()
		rig := newDispatchSendRig(t, nil)
		return rig, rig.issueKey(t, "Role-route sends")
	}

	t.Run("(1) a different session takes R: it receives each once, and its reply and its error callback are accepted", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
		const role = "route-takeover"
		holder := rig.register(t, "ses_route_takeover_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		rig.server.Crash(t, holder)
		message := rig.roleMessage(t, key, role, "Takeover message one")
		failing := rig.roleMessage(t, key, role, "Takeover message two")
		comment, attempt := rig.roleMention(t, key, role, "Takeover mention one")
		failingComment, _ := rig.roleMention(t, key, role, "Takeover mention two")
		for _, delivery := range append(message.Deliveries, failing.Deliveries...) {
			if delivery.SessionID != holder.ID || delivery.Error != nil {
				t.Fatalf("a message to role:%s went %+v, want to %s", role, delivery, holder.ID)
			}
		}
		if attempt.SessionID == nil || *attempt.SessionID != holder.ID || attempt.Error != nil {
			t.Fatalf("the mention of role:%s went %+v, want to %s", role, attempt, holder.ID)
		}

		next := rig.register(t, "ses_route_takeover_b", "Holder B")
		rig.server.Claim(t, next.ID, role)
		texts := []string{"Takeover message one", "Takeover message two", "Takeover mention one", "Takeover mention two"}
		receivedOnce(t, next, role, next.Heard(t, texts), texts...)

		if answered := rig.Reply(t, "messages", message.ID, next.ID, map[string]any{"body": "B answers message one."}); answered.Code != http.StatusCreated {
			t.Errorf("B's reply to the message: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if failed := rig.Reply(t, "messages", failing.ID, next.ID, map[string]any{"error": "B cannot run message two"}); failed.Code != http.StatusOK {
			t.Errorf("B's error callback on the message: status=%d body=%s, want 200", failed.Code, failed.Body.String())
		}
		if answered := rig.Reply(t, "comments", comment, next.ID, map[string]any{"body": "B answers mention one."}); answered.Code != http.StatusCreated {
			t.Errorf("B's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if failed := rig.Reply(t, "comments", failingComment, next.ID, map[string]any{"error": "B cannot run mention two"}); failed.Code != http.StatusOK {
			t.Errorf("B's error callback on the mention: status=%d body=%s, want 200", failed.Code, failed.Body.String())
		}
	})

	t.Run("(2) no takeover, the holder continues: it receives each once, and its reply is accepted", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchSendRig(t, nil)
		key := rig.issueKey(t, "Role-route sends to the returning holder")
		const role = "route-continues"
		holder := rig.register(t, "ses_route_continues", "Holder")
		rig.server.Claim(t, holder.ID, role)
		rig.server.Crash(t, holder)
		message := rig.roleMessage(t, key, role, "Continues message")
		comment, _ := rig.roleMention(t, key, role, "Continues mention")

		resumed := rig.register(t, holder.ID, "Holder")
		texts := []string{"Continues message", "Continues mention"}
		receivedOnce(t, resumed, "", resumed.Heard(t, texts), texts...)
		if answered := rig.Reply(t, "messages", message.ID, holder.ID, map[string]any{"body": "Back, and answering."}); answered.Code != http.StatusCreated {
			t.Errorf("the holder's reply to the message: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if answered := rig.Reply(t, "comments", comment, holder.ID, map[string]any{"body": "Back, and answering the mention."}); answered.Code != http.StatusCreated {
			t.Errorf("the holder's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
	})

	t.Run("(6) Dispatch resolved holder A and B takes R before the send arrives: it is kept for R, answered 202 kept, and B receives it once", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
		const role = "route-moved"
		holder := rig.register(t, "ses_route_moved_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		next := rig.register(t, "ses_route_moved_b", "Holder B")
		claimed := make(chan error, 1)
		rig.sends.beforeNextSend(func() { claimed <- rig.server.ClaimFor(next.ID, role) })
		before := len(rig.sends.Answered())

		message := rig.roleMessage(t, key, role, "Moved message")
		if err := testwait.Receive(t, "B's claim of "+role+", made after Dispatch resolved A and before the send reached the listener", claimed); err != nil {
			t.Fatal(err)
		}
		answers := rig.sends.Answered()[before:]
		var answer struct {
			Recipient string `json:"recipient"`
			Kept      bool   `json:"kept"`
			KeptUntil int64  `json:"kept_until"`
		}
		if len(answers) != 1 || json.Unmarshal([]byte(answers[0].body), &answer) != nil ||
			answers[0].status != http.StatusAccepted || !answer.Kept || answer.KeptUntil == 0 || answer.Recipient != holder.ID {
			t.Errorf("the listener answered the send %+v, want one 202 kept for role %s naming %s and kept_until", answers, role, holder.ID)
		}
		if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
			t.Errorf("the attempt = %+v, want sent, naming %s, the holder Dispatch resolved", got, holder.ID)
		}
		receivedOnce(t, next, role, next.Heard(t, []string{"Moved message"}), "Moved message")
		if stored := rig.server.StoredForSession(t, holder.ID, "Moved message"); stored != 0 {
			t.Errorf("A's agent subject holds %d copies of the message kept for %s, want none", stored, role)
		}
		if got := holder.Heard(t, nil, "Moved message")["Moved message"]; len(got) != 0 {
			t.Errorf("A, which no longer holds %s, received the message %d times, want none", role, len(got))
		}
	})

	t.Run("(7) Dispatch with no identity refuses a send for R, naming the setting, and sends nothing unmarked; with its identity the same send is made", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
		const role = "route-no-identity"
		holder := rig.register(t, "ses_route_no_identity", "Holder")
		rig.server.Claim(t, holder.ID, role)
		shared, sharedKey := rig.ownDispatch(t, "Role-route sends with no identity", func(input *api.DepsInput) { input.EnvoyToken = listenerservertest.SharedToken })
		before := len(rig.sends.Answered())
		refused := shared.roleMessage(t, sharedKey, role, "No-identity message")
		got := refused.Deliveries[0]
		if got.State != "failed" || got.Error == nil || !strings.Contains(*got.Error, "ENVOY_ACCOUNT_TOKEN_FILE") ||
			!strings.Contains(*got.Error, "Dispatch's identity at the Envoy listener") {
			t.Fatalf("the send for %s from a Dispatch with no identity = %+v, want failed, its reason naming ENVOY_ACCOUNT_TOKEN_FILE and the README section", role, got)
		}
		if sent := rig.sends.Answered()[before:]; len(sent) != 0 {
			t.Fatalf("a Dispatch with no identity made %d sends to the listener for the send for %s it refused (%+v), want none", len(sent), role, sent)
		}
		sent := rig.roleMessage(t, key, role, "Identity message")
		if got := sent.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
			t.Fatalf("control: the send for %s from a Dispatch with its identity = %+v, want sent to %s", role, got, holder.ID)
		}
		frames := holder.Heard(t, []string{"Identity message"}, "No-identity message")
		if unmarked := frames["No-identity message"]; len(unmarked) != 0 {
			t.Fatalf("the holder received %d copies of a send Dispatch refused, the first marked %q; want none", len(unmarked), roleOf(unmarked))
		}
		receivedOnce(t, holder, role, frames, "Identity message")
	})

	t.Run("(8) Dispatch resolved holder A and R's claim is gone before the send arrives: the send is refused 404 with code role_not_kept and nothing kept, and the attempt stays pending", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
		const role = "route-released"
		holder := rig.register(t, "ses_route_released_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		message := rig.releasedBeforeSend(t, key, role, "Released message")
		testcleanup.Add(t, func() { rig.settleForTest(t, message) })
	})

	t.Run("(8a) R's claim is gone before Dispatch's send arrives and B takes R inside the hour: B receives the message once and the attempt is sent", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
		const role = "route-released-taken"
		holder := rig.register(t, "ses_route_released_taken_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		message, _ := rig.sendAfterRelease(t, key, role, "Taken message")
		next := rig.register(t, "ses_route_released_taken_b", "Holder B")
		rig.server.Claim(t, next.ID, role)
		rig.resumeAfter(t, message, 2*time.Minute, true)
		receivedOnce(t, next, role, next.Heard(t, []string{"Taken message"}), "Taken message")
		if state, failure := rig.attemptOf(t, message); state != "sent" || failure != nil {
			t.Fatalf("the attempt is %s (error %v) once B holds %s, want sent", state, failure, role)
		}
	})

	t.Run("(8b) R's claim is gone before the send arrives and no session takes R: each try of the relay inside the hour sends again and keeps the attempt pending, and the first send past the hour settles it failed with the listener's reason", func(t *testing.T) {
		t.Parallel()
		rig, key := routeRig(t)
		const role = "route-released-unclaimed"
		holder := rig.register(t, "ses_route_released_unclaimed_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		message := rig.releasedBeforeSend(t, key, role, "Unclaimed message")

		requireEachNotKept(t, rig.resumeAfter(t, message, 2*time.Minute, false), role)
		if state, failure := rig.attemptOf(t, message); state != "pending" || failure != nil {
			t.Fatalf("the attempt is %s (error %v) after a try inside the hour, want pending", state, failure)
		}
		requireEachNotKept(t, rig.resumeAfter(t, message, 61*time.Minute, true), role)
		state, failure := rig.attemptOf(t, message)
		if state != "failed" || failure == nil || !strings.Contains(*failure, "nothing was kept, because the send names no source_session") {
			t.Fatalf("the attempt is %s (error %v) after a try past the hour, want failed naming why nothing was kept", state, failure)
		}
	})

	t.Run("(8c) an off-route comment mention survives a holder gap or fails at its bound", func(t *testing.T) {
		t.Parallel()
		for _, recoverHolder := range []bool{true, false} {
			name := "the holder returns inside the hour"
			if !recoverHolder {
				name = "no holder returns inside the hour"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig, key := routeRig(t)
				role := fmt.Sprintf("route-gap-mention-%t", recoverHolder)
				body := "Off-route mention " + role
				holder := rig.register(t, "ses_"+role+"_a", "Holder A")
				rig.server.Claim(t, holder.ID, role)
				released := make(chan error, 1)
				rig.sends.beforeNextSend(func() { released <- rig.server.ReleaseRole(role) })
				before := len(rig.sends.Answered())
				response := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
					"body": body, "delivery": rigDeliveryMode, "mentions": []map[string]any{{"target": "role:" + role}},
				})
				if response.Code != http.StatusCreated {
					t.Fatalf("create comment: status %d, body %s", response.Code, response.Body.String())
				}
				comment := decodeRigBody[rigComment](t, response)
				testwait.Eventually(t, "the listener answers the comment's first send", func() bool {
					return len(rig.sends.Answered()) > before
				})
				if err := testwait.Receive(t, "the delete of "+role+"'s claim, made before the mention's send reached the listener", released); err != nil {
					t.Fatalf("delete role claim before send: %v", err)
				}
				requireNotKept(t, rig.sends.Answered()[before:before+1], role)
				backedOff := rig.awaitTry(t, "the relay to back the refused mention off", mentionTry, tried, comment.ID, "role:"+role)
				if got := backedOff.attempt; got.State != "pending" || got.Error != nil || backedOff.tries < 1 || !backedOff.claimed {
					t.Fatalf("after the refusal: %s; want the original attempt pending under the relay's claim, its try backed off", backedOff)
				}
				age := 61 * time.Minute
				if recoverHolder {
					age = 2 * time.Minute
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update comment_deliveries set created_at = now() - make_interval(secs => $3)
					where comment_id = $1 and target = $2 and attempt = 1`, comment.ID, "role:"+role, age.Seconds()); err != nil {
					t.Fatalf("set the mention attempt's age: %v", err)
				}
				if recoverHolder {
					next := rig.register(t, "ses_"+role+"_b", "Holder B")
					rig.server.Claim(t, next.ID, role)
					receivedOnce(t, next, role, next.Heard(t, []string{body}), body)
					sent := rig.awaitTry(t, "the relay to settle the mention once B holds "+role, mentionTry, settled, comment.ID, "role:"+role)
					if got := sent.attempt; got.State != "sent" || got.Error != nil {
						t.Fatalf("after B claims the role: %s; want sent", sent)
					}
					return
				}
				failed := rig.awaitTry(t, "the relay to settle the mention past the hour", mentionTry, settled, comment.ID, "role:"+role)
				if got := failed.attempt; got.State != "failed" || got.Error == nil || !strings.Contains(*got.Error, "nothing was kept, because the send names no source_session") {
					t.Fatalf("after the hour: %s; want failed with the listener's reason", failed)
				}
			})
		}
	})

	t.Run("(10) Dispatch's token file holds no token when a send for R starts and a live one moments later: the attempt is tried again and sent, marked", func(t *testing.T) {
		t.Parallel()
		rig := newDispatchSendRig(t, nil)
		const role, text = "route-token-late", "Message sent once the token is there"
		holder := rig.register(t, "ses_route_token_late", "Holder")
		rig.server.Claim(t, holder.ID, role)
		path := filepath.Join(t.TempDir(), "dispatch-account-token")
		late, lateKey := rig.ownDispatch(t, "Role-route sends before the token is there", func(input *api.DepsInput) { input.EnvoyAccountTokenFile = path })
		message := late.roleMessage(t, lateKey, role, text)
		if got := message.Deliveries[0]; got.State != "pending" || got.Error != nil {
			t.Fatalf("premise: the first try with no token in the file left the attempt %+v, want pending, backed off", got)
		}
		rotateAccountToken(t, path, rig.server.Token(t, listenerservertest.DispatchPrincipal))
		late.readRoleMessage(t, &message, "the relay to settle the message once the token file holds a token", settled)
		if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
			t.Fatalf("the attempt begun before the token file held a token = %+v, want sent to %s once the file held one", got, holder.ID)
		}
		frames := holder.Heard(t, []string{text})[text]
		if len(frames) != 1 || frames[0].Envelope.Role != role {
			t.Fatalf("the holder received %d copies, the first marked %q; want one copy marked %s", len(frames), roleOf(frames), role)
		}
	})
}

func TestADispatchSendForARoleOnItsGoogleIdentityIsTriedAgainUntilTheMetadataServerAnswers(t *testing.T) {
	rig := newDispatchSendRig(t, nil)
	const role, text = "route-metadata-outage", "Message sent once the metadata server answers"
	holder := rig.register(t, "ses_route_metadata_outage", "Holder")
	rig.server.Claim(t, holder.ID, role)
	token := rig.server.Token(t, listenerservertest.DispatchPrincipal)
	var asked atomic.Int32
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) <= 4 {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			_, _ = w.Write([]byte(token))
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			_, _ = w.Write([]byte("dispatch@example-project.iam.gserviceaccount.com"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer metadata.Close()
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
	google, key := rig.ownDispatch(t, "Role-route sends on Google identity", func(input *api.DepsInput) {
		input.EnvoyAccountTokenFile = ""
		input.EnvoyGoogleAudience = "envoy-listener"
	})
	message := google.roleMessage(t, key, role, text)
	google.readRoleMessage(t, &message, "the relay to settle the message once the metadata server answers", settled)
	if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
		t.Fatalf("the attempt begun while the metadata server did not answer = %+v, want sent to %s once it answered", got, holder.ID)
	}
	if n := asked.Load(); n <= 4 {
		t.Fatalf("the metadata server was asked %d times, want more than the 4 it dropped", n)
	}
	frames := holder.Heard(t, []string{text})[text]
	if len(frames) != 1 || frames[0].Envelope.Role != role {
		t.Fatalf("the holder received %d copies, the first marked %q; want one copy marked %s", len(frames), roleOf(frames), role)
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

// directReceiver is the stand-in's endpoints for a session that takes receipts of direct Sends.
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

// enrolledSends keeps where the stream stored Dispatch's direct Send, and runs recorded once Dispatch has
// recorded the Send's origin.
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
	dispatch := &dispatchSendRig{url: listener.URL, database: migratedDispatchDatabase(t)}
	receiver := directReceiver{listener.Sessions(nil), listenerwire.DirectSendReceiver{StreamID: sends.StreamID(), Epoch: epoch}}
	accepts := heldToTheGiveUp(t)
	dispatch.dispatch = dispatch.dispatchMux(t, accepts, func(input *api.DepsInput) {
		input.AgentPublisher, input.EnvoyAccountTokenFile = sends.Publisher(), apitest.TestEnvoyAccountTokenFile(t, listener.URL)
		input.EnvoyCallDeadline = clock.DeadlineAt(testwait.GiveUpAt(t))
		input.EnvoyDirectory = func(client *dispatchenvoy.Client) dispatchenvoy.Directory {
			return dispatchenvoy.NewDirect(client, receiver, enrolled)
		}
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
		try := dispatch.awaitTry(t, "the direct Send to settle", messageTry, settled, message.ID)
		if try.attempt.State != "sent" || try.attempt.SessionID == nil || *try.attempt.SessionID != sessionID {
			t.Fatalf("direct Send: %s, want sent to %s", try, sessionID)
		}
	}

	var settledEnvelopeID *string
	if err := database.Pool.QueryRow(t.Context(), `
		update message_deliveries
		set created_at = now() - $3::bigint * interval '1 millisecond'
		where message_id = $1 and attempt = 1 and session_id = $2 and accepted_at is null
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
	if request.Source != "dispatch" || request.Text != body || request.Key != message.ID+":steer" || request.Role != "" || request.ConnectedOnly ||
		*request.Direct != (listenerwire.DirectSend{MessageID: message.ID, Attempt: 1}) {
		t.Fatalf("Dispatch's Send is %+v with direct Send %+v, want one that Envoy takes a receipt for: from dispatch, saying %q, under %s:steer, for no role, to a stopped session too, naming attempt 1 of %s",
			request, *request.Direct, body, message.ID, message.ID)
	}
	// encoding/json takes a key in any case and a session does not, so the keys are compared.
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
	if keys := slices.Sorted(maps.Keys(delivery)); !slices.Equal(keys, []string{"attempt", "mode"}) ||
		string(delivery["attempt"]) != "1" || string(delivery["mode"]) != `"steer"` {
		t.Fatalf("the delivery of Dispatch's Send is %s, want attempt 1 and mode steer alone", frame["delivery"])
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
		select count(*) from events where type = 'message.accepted' and payload ->> 'message_id' = $1
	`, message.ID).Scan(&events); err != nil {
		t.Fatalf("count the Send's acceptance events: %v", err)
	}
	if events != 1 {
		t.Fatalf("message.accepted events for the Send = %d, want one", events)
	}
}
