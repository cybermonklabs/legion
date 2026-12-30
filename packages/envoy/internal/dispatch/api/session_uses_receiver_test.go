package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionuse"
)

type sessionFloorFixture struct {
	mu          sync.Mutex
	entry       envoybus.SessionUseFloorEntry
	err         error
	beforeWrite func()
	afterRead   func()
}

func (f *sessionFloorFixture) Read(context.Context) (envoybus.SessionUseFloorEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.afterRead != nil {
		f.afterRead()
	}
	return f.entry, f.err
}

func (f *sessionFloorFixture) Write(_ context.Context, value []byte, previous uint64) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.beforeWrite != nil {
		f.beforeWrite()
	}
	if f.err != nil {
		return 0, f.err
	}
	if previous != f.entry.Revision {
		return 0, errors.New("unexpected floor revision")
	}
	f.entry = envoybus.SessionUseFloorEntry{Kind: envoybus.PrivacyAnswerPut, Revision: previous + 1, Value: bytes.Clone(value)}
	return f.entry.Revision, nil
}

func emptySessionUseBatch() oauthwire.NumberedUses {
	return oauthwire.NumberedUses{Uses: []oauthwire.NumberedUse{}, HeldOwn: []int64{}, NotHeldOwn: []int64{}, OwnUses: []oauthwire.OwnSessionUse{}, HistoricalAccounts: []oauthwire.HistoricalAccount{}}
}

func TestSessionUsesAuthenticatedReceiverCommitsAndRetainsExactEvidence(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}}})
	seedSessionProjects(t, database, "WIRE")
	floor := &sessionFloorFixture{entry: envoybus.SessionUseFloorEntry{Kind: envoybus.PrivacyAnswerAbsent}}
	served.deps.SessionUses = &SessionUseService{Store: database, Floor: floor, BrokerConfigured: true, PrivacyHubAbsent: true, DatabaseGeneration: func() uint64 { return 0 }}
	projects := []string{"WIRE"}
	use := oauthwire.NumberedUse{Number: 1, Kind: oauthwire.UseRecord, Session: "ses_receiver_exact", Principal: new("original-principal"), TokenUse: oauthwire.TokenUse{Person: new("alice"), Service: new(""), HeldFor: new("original-held-for"), ProjectScope: new("named"), Projects: &projects, FirstTokenAt: new(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))}, Principals: []string{}, CoveredBy: []int64{}}
	batch := emptySessionUseBatch()
	batch.Uses = []oauthwire.NumberedUse{use}
	batch.BrokerNewest = 1
	post := func(token string, raw []byte) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, oauthwire.NumberedUsesPath, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	raw := mustSessionUseJSON(t, batch)
	if refused := post("agent-token", raw); refused.Code < 400 {
		t.Fatalf("unlisted caller accepted: %d %s", refused.Code, refused.Body.String())
	}
	if held := countRows(t, database, `select count(*) from session_use_broker_records where session_id=$1`, use.Session); held != 0 {
		t.Fatalf("unauthorized request stored %d records", held)
	}
	floor.beforeWrite = func() {
		if held := countRows(t, database, `select count(*) from session_use_broker_records where session_id=$1`, use.Session); held != 1 {
			t.Errorf("hub publish ran before broker evidence committed: %d records", held)
		}
	}
	account := issuer.mint(t, serviceTokenAudience)
	confirm := func(sent oauthwire.NumberedUses) oauthwire.UseConfirmation {
		t.Helper()
		response := post(account, mustSessionUseJSON(t, sent))
		if response.Code != http.StatusOK {
			t.Fatalf("receiver: %d %s", response.Code, response.Body.String())
		}
		confirmation, err := oauthwire.DecodeUseConfirmation(response.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if err := confirmation.ValidateFor(sent); err != nil {
			t.Fatal(err)
		}
		return confirmation
	}
	for range 2 {
		if confirmation := confirm(batch); confirmation.Confirmed != 1 || len(confirmation.BrokerUses) != 0 {
			t.Fatalf("confirmation %+v", confirmation)
		}
	}
	var stored oauthwire.NumberedUse
	if err := database.Pool.QueryRow(t.Context(), `select payload from session_use_broker_records where number=1`).Scan(&stored); err != nil || !reflect.DeepEqual(stored, use) {
		t.Fatalf("original payload %+v, %v; want %+v", stored, err, use)
	}
	if returned := confirm(emptySessionUseBatch()).BrokerUses; len(returned) != 1 || !reflect.DeepEqual(returned[0], use) {
		t.Fatalf("a broker that lost its record got %+v back, want %+v", returned, use)
	}
	floor.err = errors.New("hub unavailable")
	batch.After = 1
	batch.Uses = []oauthwire.NumberedUse{}
	if response := post(account, mustSessionUseJSON(t, batch)); response.Code != http.StatusOK {
		t.Fatalf("hub outage blocked committed confirmation: %d %s", response.Code, response.Body.String())
	}
}

func TestSessionUsesReceiverRejectsMalformedPagesAndFailedCommit(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}}})
	served.deps.SessionUses = &SessionUseService{Store: database, BrokerConfigured: true, PrivacyHubAbsent: true, DatabaseGeneration: func() uint64 { return 0 }}
	account := issuer.mint(t, serviceTokenAudience)
	post := func(raw []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, oauthwire.NumberedUsesPath, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+account)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, raw := range []string{`{}`, `{"after":0,"after":0}`, strings.Repeat(" ", sessionUsesBodyLimit+1)} {
		if response := post([]byte(raw)); response.Code != http.StatusBadRequest && response.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("invalid body answered %d %s", response.Code, response.Body.String())
		}
	}
	projects := []string{}
	batch := emptySessionUseBatch()
	batch.BrokerNewest = 1
	batch.Uses = []oauthwire.NumberedUse{{Number: 1, Kind: oauthwire.UseRecord, Session: "ses_commit_refused", Principal: new("p"), TokenUse: oauthwire.TokenUse{Person: new("alice"), Projects: &projects}, Principals: []string{}, CoveredBy: []int64{}}}
	seedExec(t, database, "refuse the broker evidence commit", `create function test_broker_use_commit_refused() returns trigger language plpgsql as $$ begin raise exception 'commit refused'; end $$; create constraint trigger test_broker_use_commit_refused after insert on session_use_broker_records deferrable initially deferred for each row execute function test_broker_use_commit_refused()`)
	response := post(mustSessionUseJSON(t, batch))
	if response.Code < 500 {
		t.Fatalf("failed commit was confirmed: %d %s", response.Code, response.Body.String())
	}
	if held := countRows(t, database, `select count(*) from session_use_broker_records where session_id=$1`, batch.Uses[0].Session); held != 0 {
		t.Fatalf("failed commit retained %d records", held)
	}
}

func TestSessionUseCompletenessRequiresCurrentPoolGeneration(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	var generation uint64
	floor := &sessionFloorFixture{entry: envoybus.SessionUseFloorEntry{Kind: envoybus.PrivacyAnswerAbsent}}
	service := &SessionUseService{Store: database, Floor: floor, BrokerConfigured: true, PrivacyHubAbsent: true, DatabaseGeneration: func() uint64 { return generation }}
	if service.HubObserved() {
		t.Fatal("a new process already trusts the hub")
	}
	if err := service.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !service.HubObserved() {
		t.Fatal("successful observation was not retained")
	}
	generation++
	if service.HubObserved() {
		t.Fatal("a pool connection break retained the old observation")
	}
	floor.err = errors.New("hub unavailable")
	if err := service.Publish(t.Context()); err == nil || service.HubObserved() {
		t.Fatal("failed reread restored completeness")
	}
	floor.err = nil
	if err := service.Publish(t.Context()); err != nil || !service.HubObserved() {
		t.Fatalf("re-observe: %v", err)
	}
	floor.afterRead = func() { generation++ }
	if err := service.Publish(t.Context()); err == nil || service.HubObserved() {
		t.Fatal("generation change during observation was accepted")
	}
}

func TestSessionUseFloorKeepsUnacknowledgedOwnIdentities(t *testing.T) {
	t.Parallel()
	_, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	floor := &sessionFloorFixture{entry: envoybus.SessionUseFloorEntry{Kind: envoybus.PrivacyAnswerAbsent}}
	served.deps.SessionUses = &SessionUseService{Store: database, Floor: floor, BrokerConfigured: true, PrivacyHubAbsent: true, DatabaseGeneration: func() uint64 { return 0 }}
	if err := served.recordNamedSession(t.Context(), model.Actor{Owner: new("alice"), Credential: &model.Credential{Projects: []string{}}}, "ses_floor_retained"); err != nil {
		t.Fatal(err)
	}
	first, err := sessionuse.ParseFloor(floor.entry.Value)
	if err != nil || len(first.Outstanding) != 1 {
		t.Fatalf("outstanding floor %+v, %v", first, err)
	}
	if err := served.deps.SessionUses.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	again, err := sessionuse.ParseFloor(floor.entry.Value)
	if err != nil || !reflect.DeepEqual(again, first) {
		t.Fatalf("unacknowledged identity changed: %+v -> %+v (%v)", first, again, err)
	}
}

func TestSessionUseFloorDoesNotRewriteUnchangedBytes(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	floor := &sessionFloorFixture{entry: envoybus.SessionUseFloorEntry{Kind: envoybus.PrivacyAnswerAbsent}}
	service := &SessionUseService{Store: database, Floor: floor, BrokerConfigured: true, DatabaseGeneration: func() uint64 { return 0 }}
	if err := service.Publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	revision, body := floor.entry.Revision, bytes.Clone(floor.entry.Value)
	for range 2 {
		if err := service.Publish(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if floor.entry.Revision != revision || !bytes.Equal(floor.entry.Value, body) {
		t.Fatalf("unchanged floor was rewritten: revision %d -> %d", revision, floor.entry.Revision)
	}
	floor.err = errors.New("the configured hub cannot be read")
	if err := service.Publish(t.Context()); err == nil {
		t.Fatal("an unreadable floor was treated as unchanged")
	}
}

func TestSessionUseCompletenessWithoutBrokerChecksDurableLosses(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	service := &SessionUseService{Store: database, BrokerConfigured: false}
	if ready, err := service.Complete(t.Context(), database.Pool); err != nil || !ready {
		t.Fatalf("standalone completeness needs no hub or takeover: %t, %v", ready, err)
	}
	seedExec(t, database, "retain one unresolved exact floor loss", `insert into session_use_floor_losses
		(number, session_sha256, project_keys, restore_revision, observed_at) values (1, repeat('0',64), '{}', 1, now())`)
	if ready, err := service.Complete(t.Context(), database.Pool); err != nil || ready {
		t.Fatalf("standalone unresolved loss: %t, %v", ready, err)
	}
	seedExec(t, database, "close the missing identity", `update session_use_floor_losses set resolution='closed' where number=1`)
	if ready, err := service.Complete(t.Context(), database.Pool); err != nil || !ready {
		t.Fatalf("standalone resolved loss: %t, %v", ready, err)
	}
}

func TestSessionUsesReceiverKeepsUnreadableStoredAnswerUnknown(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	answer := newPrivacyAnswer(t, clocktest.New(time.Now()))
	answer.Client.Close()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		oidc: issuer.verifier(t), accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}},
		privacyAnswer: answer, privacyHubConfigured: true,
	})
	served.deps.SessionUses.BrokerConfigured = false
	post := func() oauthwire.UseConfirmation {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, oauthwire.NumberedUsesPath, bytes.NewReader(mustSessionUseJSON(t, emptySessionUseBatch())))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+issuer.mint(t, serviceTokenAudience))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("receiver: %d %s", w.Code, w.Body.String())
		}
		confirmation, err := oauthwire.DecodeUseConfirmation(w.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return confirmation
	}
	if confirmation := post(); confirmation.EffectiveOn != nil {
		t.Fatalf("unreadable stored answer became known: %+v", confirmation)
	}
	seedExec(t, database, "switch the row rules on", `update row_security_switch set turned_on_at=clock_timestamp()`)
	if confirmation := post(); confirmation.EffectiveOn == nil || !*confirmation.EffectiveOn {
		t.Fatalf("database ON was lost with the hub answer: %+v", confirmation)
	}
}
