//go:build testhooks

package sight_test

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
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleresolution"
)

const (
	sendTaken       = ""
	sendStored      = "stored"
	sendRefused     = "refused"
	sendUnreachable = "unreachable"
)

type writersListener struct {
	mu           sync.Mutex
	sessions     []string
	modes        map[string]string
	capabilities map[string][]string
	successors   map[string][]string
	roleHolders  map[string]string
	url          string
}

func newWritersListener(t *testing.T, sessions ...string) *writersListener {
	t.Helper()
	listener := &writersListener{
		sessions: sessions, modes: map[string]string{}, capabilities: map[string][]string{}, successors: map[string][]string{},
		roleHolders: map[string]string{},
	}
	server := httptest.NewServer(http.HandlerFunc(listener.Serve))
	testcleanup.Add(t, server.Close)
	listener.url = server.URL
	return listener
}

func (l *writersListener) holdRole(role, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roleHolders[role] = session
}

func (l *writersListener) answerSends(session, mode string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.modes[session] = mode
}

func (l *writersListener) Replace(previous, successor string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.successors[previous] = append(l.successors[previous], successor)
}

func (l *writersListener) advertise(session string, capabilities ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.capabilities[session] = capabilities
}

func (l *writersListener) Serve(w http.ResponseWriter, r *http.Request) {
	row := func(id string) map[string]any {
		l.mu.Lock()
		capabilities, narrowed := l.capabilities[id]
		l.mu.Unlock()
		if !narrowed {
			capabilities = []string{"aside", "btw", "steer"}
		}
		return apitest.LiveRow(id, apitest.FakeSession{Title: "Title of " + id, Capabilities: capabilities})
	}
	successorsOf, readsSuccessors := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		rows := make([]map[string]any, 0, len(l.sessions))
		for _, session := range l.sessions {
			rows = append(rows, row(session))
		}
		_ = json.NewEncoder(w).Encode(rows)
	case r.Method == http.MethodGet && readsSuccessors && strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
		l.mu.Lock()
		successors := append([]string{}, l.successors[successorsOf]...)
		l.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": successorsOf, "successors": successors})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		_ = json.NewEncoder(w).Encode(row(strings.TrimPrefix(r.URL.Path, "/v1/registry/")))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
		role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		l.mu.Lock()
		holder := l.roleHolders[role]
		l.mu.Unlock()
		if holder == "" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no holder for role " + role, "reason": "unclaimed"})
			return
		}
		_ = json.NewEncoder(w).Encode(listenerwire.RoleHolder{
			Role: role, Holder: holder, HolderState: envoy.StateLive, Title: "Title of " + holder,
			Capabilities: []string{"aside", "btw", "steer"},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		var input listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": "kept-" + input.IdempotencyKey, "topic": input.Topic, "kept": true, "kept_reason": "unclaimed",
			"kept_until": time.Now().Add(time.Hour).UnixMilli(),
		})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/":
		_, _ = w.Write([]byte(`[]`))
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var request struct {
			TargetSession  string `json:"target_session"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.mu.Lock()
		mode := l.modes[request.TargetSession]
		l.mu.Unlock()
		answer := map[string]any{
			"event_id": "envelope-" + request.IdempotencyKey, "recipient": request.TargetSession,
			"recipient_state": envoy.StateLive, "state": envoy.SendStateConnected,
		}
		switch mode {
		case sendStored:
			answer["state"], answer["last_seen"] = envoy.SendStateStopped, apitest.StoppedLastSeen
		case sendRefused:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"the session's host refused the frame"}`))
			return
		case sendUnreachable:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"the listener is restarting"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}
}

// answersReader is a reader of a session's answers. sinceAgo, where set, is the window's start of
// its full reads before the rig's now, and sinceAt, where set, that start itself; with neither,
// its full reads take the default window.
type answersReader struct {
	session         string
	commandOutcomes bool
	sinceAgo        time.Duration
	sinceAt         string
}

func (r answersReader) String() string {
	name := r.session
	if r.commandOutcomes {
		name += " with command_outcomes"
	}
	if r.sinceAgo != 0 {
		name += " since " + r.sinceAgo.String() + " ago"
	}
	if r.sinceAt != "" {
		name += " since " + r.sinceAt
	}
	return name
}

type answersRead struct {
	items  map[model.SessionAnswerRef]json.RawMessage
	since  time.Time
	cursor string
}

type answersChange struct {
	changed map[model.SessionAnswerRef]json.RawMessage
	removed []model.SessionAnswerRef
	cursor  string
}

type writersRigOptions struct {
	clock       clock.Clock
	agentStream agentstream.Source
	envoyURL    string
	session     string
	readers     []answersReader
	atSend      bool
}

func (options writersRigOptions) serverOptions(envoyURL string) testserver.TestServerOptions {
	return testserver.TestServerOptions{
		EnvoyURL: envoyURL, EnvoyTimeout: apitest.PastTheRun, Clock: options.clock, AgentStream: options.agentStream,
		RecipientsByLookup: options.atSend,
	}
}

const writersIssueTitle = "Session answers"

type writersIssueSeed struct {
	database, issue, document string
}

func newWritersIssueSeed(t *testing.T) writersIssueSeed {
	t.Helper()
	listener := newWritersListener(t, apitest.AnswersSession, apitest.AnswersOther)
	database := storetest.Open(t)
	defer database.Pool.Close()
	options := (writersRigOptions{}).serverOptions(listener.url)
	options.Store, options.LeavesOwedSettlements = database, true
	handler, _, served, stop := testserver.NewStoppableTestServer(t, options)
	defer stop()
	issue := apitest.CreateInteractionIssue(t, handler, "ANS", writersIssueTitle, "The issue's spec.")
	if mark := api.ServerBootMarkForTest(served); mark != nil {
		testwait.Receive(t, "the answers fixture server's boot mark", mark)
	}
	before, err := writersFixtureRows(t.Context(), database)
	if err != nil {
		t.Fatalf("read the live answers fixture: %v", err)
	}
	stop()
	if err := checkWritersFixtureRows(t.Context(), database, before); err != nil {
		t.Fatalf("stopping the answers fixture changes its state: %v", err)
	}
	name := database.Pool.Config().ConnConfig.Database
	database.Pool.Close()
	copy := storetest.OpenSnapshot(t, name)
	var oldID, changedID int64
	if err := copy.Pool.QueryRow(t.Context(), `select last_value from public.events_id_seq`).Scan(&oldID); err != nil {
		t.Fatalf("read the events sequence in the control clone: %v", err)
	}
	if err := copy.Pool.QueryRow(t.Context(), `select setval('public.events_id_seq', $1, true)`, oldID+1).Scan(&changedID); err != nil || changedID != oldID+1 {
		t.Fatalf("advance the events sequence in the control clone from %d: got %d, %v", oldID, changedID, err)
	}
	if err := checkWritersFixtureRows(t.Context(), copy, before); err == nil || !strings.Contains(err.Error(), "relation public.events_id_seq differs") {
		t.Fatalf("the fixture reader missed the changed events sequence: %v", err)
	}
	t.Logf("answers-fixture-control caught events_id_seq %d -> %d", oldID, changedID)
	copy.Pool.Close()
	intact := storetest.OpenSnapshot(t, name)
	if err := checkWritersFixtureRows(t.Context(), intact, before); err != nil {
		t.Fatalf("the intact answers fixture clone: %v", err)
	}
	t.Logf("answers-fixture-equivalent %d relations before stop, after stop, and in a fresh clone", len(before))
	if t.Failed() {
		t.FailNow()
	}
	return writersIssueSeed{database.Pool.Config().ConnConfig.Database, issue.Key, issue.PrimaryArtifactID}
}

// writersRig drives one session's writers and reads its answers as each reader: read is each
// reader's last full read, and client the list a client holds that took its first full read and
// has applied each after read since, with the cursor of the last (chained: no after read starts
// from a full read's cursor but the first); last is each reader's last after read of a check.
type writersRig struct {
	*testserver.AnswersFixture
	listener *writersListener
	clock    clock.Clock
	session  string
	document string
	readers  []answersReader
	read     map[answersReader]answersRead
	client   map[answersReader]answersRead
	last     map[answersReader]answersChange
}

type writersPost struct {
	kind, id string
}

func (seed writersIssueSeed) newRig(t *testing.T, options writersRigOptions) *writersRig {
	t.Helper()
	rig := &writersRig{
		clock: cmp.Or[clock.Clock](options.clock, clock.Real()), session: cmp.Or(options.session, apitest.AnswersSession),
		readers: options.readers, read: map[answersReader]answersRead{}, client: map[answersReader]answersRead{},
		last: map[answersReader]answersChange{},
	}
	if rig.readers == nil {
		rig.readers = []answersReader{{session: rig.session}, {session: apitest.AnswersOther}}
	}
	envoyURL := options.envoyURL
	if envoyURL == "" {
		rig.listener = newWritersListener(t, rig.session, apitest.AnswersOther)
		envoyURL = rig.listener.url
	}
	server := options.serverOptions(envoyURL)
	issue, document := seed.issue, seed.document
	if seed.database != "" && options.clock == nil && options.agentStream == nil && options.envoyURL == "" && options.session == "" && !options.atSend {
		server.Store = storetest.OpenSnapshot(t, seed.database)
		server.LeavesOwedSettlements = true
	}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, server)
	if server.Store == nil {
		created := apitest.CreateInteractionIssue(t, handler, "ANS", writersIssueTitle, "The issue's spec.")
		issue, document = created.Key, created.PrimaryArtifactID
	}
	rig.AnswersFixture = &testserver.AnswersFixture{Handler: handler, Database: database, Deps: deps, Served: served, Issue: issue, Title: writersIssueTitle}
	rig.document = document
	rig.rebase(t)
	return rig
}

func itemsByRef(t *testing.T, what string, items []json.RawMessage) map[model.SessionAnswerRef]json.RawMessage {
	t.Helper()
	byRef := make(map[model.SessionAnswerRef]json.RawMessage, len(items))
	for _, item := range items {
		var ref model.SessionAnswerRef
		if err := json.Unmarshal(item, &ref); err != nil {
			t.Fatalf("decode an item of %s: %v (%s)", what, err, item)
		}
		if _, twice := byRef[ref]; twice {
			t.Errorf("%s lists %s %s twice", what, ref.Kind, ref.ID)
		}
		byRef[ref] = item
	}
	return byRef
}

func describeItems(items map[model.SessionAnswerRef]json.RawMessage) string {
	if len(items) == 0 {
		return "[]"
	}
	refs := slices.SortedFunc(maps.Keys(items), compareAnswerRefs)
	lines := make([]string, 0, len(refs))
	for _, ref := range refs {
		lines = append(lines, string(items[ref]))
	}
	return "[" + strings.Join(lines, ", ") + "]"
}

func compareAnswerRefs(a, b model.SessionAnswerRef) int {
	return strings.Compare(a.Kind+" "+a.ID, b.Kind+" "+b.ID)
}

func (reader answersReader) fullReadQuery(now time.Time) string {
	query := url.Values{}
	if reader.commandOutcomes {
		query.Set("command_outcomes", "true")
	}
	if reader.sinceAgo != 0 {
		query.Set("since", now.Add(-reader.sinceAgo).UTC().Format(time.RFC3339Nano))
	}
	if reader.sinceAt != "" {
		query.Set("since", reader.sinceAt)
	}
	if encoded := query.Encode(); encoded != "" {
		return "?" + encoded
	}
	return ""
}

func (rig *writersRig) fullRead(t *testing.T, reader answersReader) answersRead {
	t.Helper()
	read := decodeFullRead(t, reader, rig.AnswersRead(t, reader.session, reader.fullReadQuery(rig.clock.Now())))
	if read.cursor == "" {
		t.Fatalf("the full read of %s carries no cursor", reader)
	}
	return read
}

func decodeFullRead(t *testing.T, reader answersReader, response *httptest.ResponseRecorder) answersRead {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the full read of %s: status=%d body=%s", reader, response.Code, response.Body.String())
	}
	body := apitest.DecodeBody[struct {
		Since  time.Time         `json:"since"`
		Items  []json.RawMessage `json:"items"`
		Cursor string            `json:"cursor"`
	}](t, response)
	return answersRead{items: itemsByRef(t, "the full read of "+reader.String(), body.Items), since: body.Since, cursor: body.Cursor}
}

func (rig *writersRig) afterRead(t *testing.T, reader answersReader, cursor string) answersChange {
	t.Helper()
	query := "?after=" + url.QueryEscape(cursor)
	if reader.commandOutcomes {
		query += "&command_outcomes=true"
	}
	response := rig.AnswersRead(t, reader.session, query)
	if response.Code != http.StatusOK {
		t.Fatalf("the after read of %s from %s: status=%d body=%s", reader, cursor, response.Code, response.Body.String())
	}
	body := apitest.DecodeBody[struct {
		Cursor  string                   `json:"cursor"`
		Changed []json.RawMessage        `json:"changed"`
		Removed []model.SessionAnswerRef `json:"removed"`
	}](t, response)
	return answersChange{changed: itemsByRef(t, "the after read of "+reader.String(), body.Changed), removed: body.Removed, cursor: body.Cursor}
}

func (rig *writersRig) rebase(t *testing.T) {
	t.Helper()
	for _, reader := range rig.readers {
		full := rig.fullRead(t, reader)
		rig.read[reader], rig.client[reader] = full, full
	}
}

func (rig *writersRig) Check(t *testing.T, step string) {
	t.Helper()
	rig.checkWith(t, step, namesNothing)
}

func (rig *writersRig) checkCatchUpRepeat(t *testing.T, step string) {
	t.Helper()
	rig.checkWith(t, step, repeatsOnceThenNothing)
}

type repeatRule int

const (
	namesNothing repeatRule = iota
	repeatsOnceThenNothing
	repeatsWhileUnpublished
)

func (rig *writersRig) checkWith(t *testing.T, step string, repeats repeatRule) {
	t.Helper()
	settled := rig.nothingInFlight(t)
	for _, reader := range rig.readers {
		rig.last[reader] = rig.applyAfterRead(t, step, reader)
		full := rig.fullRead(t, reader)
		rig.requireClientHolds(t, step, reader, full)
		t.Logf("answers-fixture-list-opportunity %q %q eligible=%t", step, reader.String(), settled)
		if settled {
			rig.requireListAgrees(t, step, reader, full)
			t.Logf("answers-fixture-list-checked %q %q", step, reader.String())
		}
	}
	rig.CatchUpAnswers(t)
	for _, reader := range rig.readers {
		again := rig.applyAfterRead(t, step, reader)
		if repeats == namesNothing {
			if len(again.changed) != 0 || len(again.removed) != 0 {
				t.Errorf("I2 fails at %q for %s: the second after read, with no write between it and the first and the catch-up pass "+
					"caught up before it, names changed %s and removed %v; want nothing", step, reader, describeItems(again.changed), again.removed)
			}
			continue
		}
		rig.requireRepeat(t, step, "second", reader, again)
		rig.CatchUpAnswers(t)
		third := rig.applyAfterRead(t, step, reader)
		if repeats == repeatsWhileUnpublished {
			rig.requireRepeat(t, step, "third", reader, third)
			continue
		}
		if len(third.changed) != 0 || len(third.removed) != 0 {
			t.Errorf("I2 fails at %q for %s: the third after read, from a cursor the second answered once the catch-up pass had caught up, "+
				"names changed %s and removed %v; want nothing", step, reader, describeItems(third.changed), third.removed)
		}
	}
}

// nothingInFlight is whether the rig's database holds nothing in flight: no pending delivery intent
// or attempt, whose settle a writer still owes, and no event the outbox owes, one it has not
// published that is no pending subscription command.
func (rig *writersRig) nothingInFlight(t *testing.T) bool {
	t.Helper()
	var inFlight bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select exists (select from delivery_intents where state = 'pending')
		    or exists (select from comment_deliveries where state = 'pending')
		    or exists (select from message_deliveries where state = 'pending')
		    or exists (select from event_delivery where published_at is null and (payload->>'pending') is distinct from 'true')
	`).Scan(&inFlight); err != nil {
		t.Fatalf("read what is in flight: %v", err)
	}
	return !inFlight
}

// requireListAgrees holds List's list of reader, a read with max_chars, which hands out no cursor
// and reads the list the current state decides, to full, a full read's list as of its proven
// horizon (ListAsOf), from full's since: I3, the same items, each rendered the same.
func (rig *writersRig) requireListAgrees(t *testing.T, step string, reader answersReader, full answersRead) {
	t.Helper()
	query := url.Values{"max_chars": {fmt.Sprint(conversations.SessionAnswersMaxCharsForTest)}, "since": {full.since.Format(time.RFC3339Nano)}}
	if reader.commandOutcomes {
		query.Set("command_outcomes", "true")
	}
	response := rig.AnswersRead(t, reader.session, "?"+query.Encode())
	if response.Code != http.StatusOK {
		t.Fatalf("List's read of %s: status=%d body=%s", reader, response.Code, response.Body.String())
	}
	body := apitest.DecodeBody[struct {
		Items  []json.RawMessage `json:"items"`
		Cursor string            `json:"cursor"`
	}](t, response)
	if body.Cursor != "" {
		t.Fatalf("List's read of %s carries the cursor %q; a read with max_chars hands out none", reader, body.Cursor)
	}
	listed := itemsByRef(t, "List's read of "+reader.String(), body.Items)
	same := len(listed) == len(full.items)
	for ref, item := range full.items {
		same = same && bytes.Equal(listed[ref], item)
	}
	if !same {
		t.Errorf("I3 fails at %q for %s: with nothing in flight, List's list from %s is %s; the full read's list at its horizon is %s",
			step, reader, full.since, describeItems(listed), describeItems(full.items))
	}
}

// applyAfterRead is reader's after read from its client's cursor, which the client applies: it
// puts in each changed item and takes out each removed one, a delete of a key it does not hold
// being no change, and goes on from the read's cursor. Each removed item must be one the list as
// of the cursor held from no window's start (heldAt), whether or not the client holds it.
func (rig *writersRig) applyAfterRead(t *testing.T, step string, reader answersReader) answersChange {
	t.Helper()
	client := rig.client[reader]
	change := rig.afterRead(t, reader, client.cursor)
	if len(change.removed) != 0 {
		held := rig.heldAt(t, reader, client.cursor)
		for _, ref := range change.removed {
			if !held[ref] {
				t.Errorf("I1 fails at %q for %s: the after read names %s %s removed, which the list as of its cursor did not hold from any start: %v",
					step, reader, ref.Kind, ref.ID, slices.SortedFunc(maps.Keys(held), compareAnswerRefs))
			}
		}
	}
	items := maps.Clone(client.items)
	for _, ref := range change.removed {
		delete(items, ref)
	}
	maps.Copy(items, change.changed)
	rig.client[reader] = answersRead{items: items, cursor: change.cursor}
	return change
}

// heldAt is each item of reader's list as of the position cursor names, from no window's start:
// the full read's own list (sessionanswers.ListAsOf) at that position, from the year 1.
func (rig *writersRig) heldAt(t *testing.T, reader answersReader, cursor string) map[model.SessionAnswerRef]bool {
	t.Helper()
	position, err := sessionanswers.ParseCursor(cursor)
	if err != nil {
		t.Fatalf("parse %s's cursor %q: %v", reader, cursor, err)
	}
	viewer, err := api.ServerViewerOfForTest(rig.Served, t.Context(), model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true})
	if err != nil {
		t.Fatalf("resolve alice's viewer: %v", err)
	}
	_, items, err := sessionanswers.ListAsOf(t.Context(), rig.Database.Pool, viewer, reader.session, position.ID, time.Time{},
		rig.clock.Now().Add(-conversations.SessionAnswersOldestForTest), reader.commandOutcomes)
	if err != nil {
		t.Fatalf("list %s as of %+v from no start: %v", reader, position, err)
	}
	held := make(map[model.SessionAnswerRef]bool, len(items))
	for _, item := range items {
		held[model.SessionAnswerRef{Kind: item.Kind, ID: item.ID}] = true
	}
	return held
}

// requireClientHolds holds reader's client list to full, a full read taken at the client's
// cursor: the client holds each item full lists, as full renders it, and beyond them only items
// from before full's since, which an after read named changed over its 7 days or which aged out
// of the window with no event. Where the client's first full read took the default since and no
// item of the client's dates before it, that is equality.
func (rig *writersRig) requireClientHolds(t *testing.T, step string, reader answersReader, full answersRead) {
	t.Helper()
	rig.read[reader] = full
	client := rig.client[reader].items
	whole := true
	for ref, item := range full.items {
		whole = whole && bytes.Equal(client[ref], item)
	}
	for ref, item := range client {
		if _, listed := full.items[ref]; !listed && !answerTime(t, item).Before(full.since) {
			whole = false
		}
	}
	if !whole {
		change := rig.last[reader]
		t.Errorf("I1 fails at %q for %s: the after read names changed %s and removed %v, which makes the client's list %s; "+
			"the full list from %s is %s, and the client may hold beyond it only an item from before that start",
			step, reader, describeItems(change.changed), change.removed, describeItems(client), full.since, describeItems(full.items))
	}
}

func answerTime(t *testing.T, item json.RawMessage) time.Time {
	t.Helper()
	var timed struct {
		At time.Time `json:"at"`
	}
	if err := json.Unmarshal(item, &timed); err != nil {
		t.Fatalf("decode the time of %s: %v", item, err)
	}
	return timed.At
}

func (rig *writersRig) requireRepeat(t *testing.T, step, which string, reader answersReader, change answersChange) {
	t.Helper()
	listed := rig.read[reader].items
	for ref, item := range change.changed {
		if !bytes.Equal(item, listed[ref]) {
			t.Errorf("I2 fails at %q for %s: the %s after read names %s %s changed as %s; the full list holds %s",
				step, reader, which, ref.Kind, ref.ID, item, listed[ref])
		}
	}
	if len(change.removed) != 0 {
		t.Errorf("I2 fails at %q for %s: the %s after read names %v removed, want none", step, reader, which, change.removed)
	}
}

func (rig *writersRig) checkListing(t *testing.T, step string, post writersPost, listed bool) {
	t.Helper()
	rig.Check(t, step)
	rig.requireListed(t, rig.session, post, listed)
}

func (rig *writersRig) requireListed(t *testing.T, session string, post writersPost, listed bool) {
	t.Helper()
	rig.requireListedBy(t, answersReader{session: session}, post, listed)
}

func (rig *writersRig) requireListedBy(t *testing.T, reader answersReader, post writersPost, listed bool) {
	t.Helper()
	if _, ok := rig.read[reader].items[model.SessionAnswerRef{Kind: post.kind, ID: post.id}]; ok != listed {
		t.Errorf("%s's full read lists %s %s: %t, want %t", reader, post.kind, post.id, ok, listed)
	}
}

func (rig *writersRig) requireHeldBy(t *testing.T, reader answersReader, post writersPost, held bool) {
	t.Helper()
	if _, ok := rig.client[reader].items[model.SessionAnswerRef{Kind: post.kind, ID: post.id}]; ok != held {
		t.Errorf("%s's client list holds %s %s: %t, want %t", reader, post.kind, post.id, ok, held)
	}
}

func (rig *writersRig) requireRemovedBy(t *testing.T, reader answersReader, post writersPost) {
	t.Helper()
	if removed := rig.last[reader].removed; !slices.Contains(removed, model.SessionAnswerRef{Kind: post.kind, ID: post.id}) {
		t.Errorf("%s's after read names %v removed, want %s %s among them", reader, removed, post.kind, post.id)
	}
}

// fullReadAround takes reader's full read, as rebase does, with write committed between the read's
// position and its list: the read runs on a server of one connection, and a transaction holds
// comment_deliveries, which the list reads and the position does not, until the read's backend
// queues behind it.
func (rig *writersRig) fullReadAround(t *testing.T, reader answersReader, write func()) {
	t.Helper()
	ctx := t.Context()
	handler, pid := testserver.OneConnectionHandler(t, rig.Deps)
	holder, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds comment_deliveries: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table comment_deliveries in access exclusive mode`); err != nil {
		t.Fatalf("hold comment_deliveries: %v", err)
	}
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/agents/"+reader.session+"/answers"+reader.fullReadQuery(rig.clock.Now()), nil, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	if early, answeredEarly := storetest.WaitForQueuedBehind(t, holder, pid, answered); answeredEarly {
		t.Fatalf("the full read of %s answered %d %s before its list queued behind comment_deliveries", reader, early.Code, early.Body.String())
	}
	write()
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let go of comment_deliveries: %v", err)
	}
	full := decodeFullRead(t, reader, testwait.Receive(t, "the full read of "+reader.String(), answered))
	if full.cursor == "" {
		t.Fatalf("the full read of %s carries no cursor", reader)
	}
	rig.read[reader], rig.client[reader] = full, full
}

// receiptIDs are the ids of post's receipts, of either type, oldest first.
func (rig *writersRig) receiptIDs(t *testing.T, post writersPost) []int64 {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		select id from events
		where type in ('comment.delivery', 'message.delivery') and coalesce(payload->>'comment_id', payload->>'message_id') = $1
		order by id`, post.id)
	if err != nil {
		t.Fatalf("read the receipts of %s %s: %v", post.kind, post.id, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the receipts of %s %s: %v", post.kind, post.id, err)
	}
	return ids
}

func (rig *writersRig) runOutbox(t *testing.T, what string, done func() (string, bool)) {
	t.Helper()
	rig.runOutboxThrough(t, what, apitest.AcceptingPublisher{}, true, done)
}

func (rig *writersRig) publishEveryEvent(t *testing.T, what string) {
	t.Helper()
	rig.runOutbox(t, what, func() (string, bool) {
		unpublished := rig.Count(t, `select count(*) from event_delivery where published_at is null`)
		return fmt.Sprintf("%d events unpublished", unpublished), unpublished == 0
	})
}

func (rig *writersRig) runOutboxThrough(t *testing.T, what string, publisher outbox.Publisher, quiet bool, done func() (string, bool)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: rig.Database, Publisher: publisher, Broker: rig.Deps.Events, Listen: rig.Database.Pool.Listener,
			RoleClaims: apitest.UnclaimedRoles{}, Sessions: apitest.UnclaimedRoles{}, Intents: api.ServerBackgroundForTest(rig.Served).RelayIntent,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox to stop once cancelled", stopped)
	}()
	testwait.Until(t, what, func() (string, bool) {
		reading, finished := done()
		if !quiet {
			return reading, finished
		}
		left, settled := rig.Quiet(t)
		return reading + "; " + left, finished && settled
	})
}

type failingPublisher struct{ apitest.AcceptingPublisher }

func (p failingPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (failingPublisher) PublishAsync(contracts.Envelope) <-chan error { return failedPublish() }

func (failingPublisher) Request(string, contracts.Envelope, envoybustest.RequestOptions) <-chan error {
	return failedPublish()
}

func (failingPublisher) PublishStoredAsync(string, contracts.Envelope, string, *envoybustest.KeptCopyIdentity) <-chan error {
	return failedPublish()
}

func failedPublish() <-chan error {
	failed := make(chan error, 1)
	failed <- errors.New("the stream answered that its storage is full")
	return failed
}

type partialPublisher struct {
	apitest.AcceptingPublisher
	subject string
}

func (p partialPublisher) WindowUntil(func() time.Time) envoybustest.Sender { return p }

func (p partialPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.Publish(item.Topic)
}

func (p partialPublisher) Request(subject string, _ contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return p.Publish(subject)
}

func (p partialPublisher) PublishStoredAsync(subject string, _ contracts.Envelope, _ string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	return p.Publish(subject)
}

func (p partialPublisher) Publish(subject string) <-chan error {
	if subject != p.subject {
		return failedPublish()
	}
	published := make(chan error, 1)
	published <- nil
	return published
}

func (rig *writersRig) Quiet(t *testing.T) (string, bool) {
	t.Helper()
	var unpublished, untried int
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select (select count(*) from event_delivery e
		        where e.published_at is null and e.type in `+model.PersonWordsEventTypesSQL+`
		          and not exists (select 1 from delivery_intents i where i.event_id = e.id and i.state = 'pending')),
		       (select count(*) from delivery_intents where state = 'pending' and attempt_count = 0)
	`).Scan(&unpublished, &untried); err != nil {
		t.Fatalf("read what the outbox has left: %v", err)
	}
	return fmt.Sprintf("%d of a person's events unpublished with no pending intent, %d pending intents untried", unpublished, untried),
		unpublished == 0 && untried == 0
}

func (rig *writersRig) attempts(t *testing.T, post string) []string {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		select attempt, state, coalesce(error, '') from comment_deliveries where comment_id::text = $1
		union all
		select attempt, state, coalesce(error, '') from message_deliveries where message_id::text = $1
		order by 1
	`, post)
	if err != nil {
		t.Fatalf("read the attempts of %s: %v", post, err)
	}
	defer rows.Close()
	var attempts []string
	for rows.Next() {
		var attempt int
		var state, failure string
		if err := rows.Scan(&attempt, &state, &failure); err != nil {
			t.Fatalf("read an attempt of %s: %v", post, err)
		}
		if failure != "" {
			state += ": " + failure
		}
		attempts = append(attempts, state)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the attempts of %s: %v", post, err)
	}
	return attempts
}

func (rig *writersRig) requireAttempts(t *testing.T, post string, want ...string) {
	t.Helper()
	got := rig.attempts(t, post)
	if len(got) != len(want) {
		t.Fatalf("the attempts of %s are %q, want %q", post, got, want)
	}
	for index := range want {
		if !strings.HasPrefix(got[index], want[index]) {
			t.Fatalf("the attempts of %s are %q, want %q", post, got, want)
		}
	}
}

func (rig *writersRig) settled(t *testing.T, posts ...string) func() (string, bool) {
	return func() (string, bool) {
		readings := make([]string, 0, len(posts))
		settled := true
		for _, post := range posts {
			attempts := rig.attempts(t, post)
			readings = append(readings, fmt.Sprintf("%s: %q", post, attempts))
			settled = settled && len(attempts) > 0 && !slices.ContainsFunc(attempts, func(state string) bool {
				return strings.HasPrefix(state, model.DeliveryStatePending)
			})
		}
		return strings.Join(readings, "; "), settled
	}
}

func everyIntentTried() (string, bool) { return "every pending intent tried", true }

func (rig *writersRig) Post(t *testing.T, path string, body map[string]any, actor string) string {
	t.Helper()
	return rig.Write(t, http.MethodPost, path, body, actor)
}

func (rig *writersRig) Mention(t *testing.T) writersPost {
	t.Helper()
	return writersPost{kind: model.SessionAnswerKindComment, id: rig.Post(t, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{
		"body": "Please look at the queue.", "mentions": []map[string]any{{"target": "session:" + rig.session}},
	}, "alice")}
}

func (rig *writersRig) personComment(t *testing.T, issue, body string) writersPost {
	t.Helper()
	return writersPost{kind: model.SessionAnswerKindComment, id: rig.Post(t, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")}
}

func (rig *writersRig) IssueMessage(t *testing.T) writersPost {
	t.Helper()
	return writersPost{kind: model.SessionAnswerKindMessage, id: rig.Post(t, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{
		"body": "Please look at the pool.", "target": "session:" + rig.session, "delivery": "btw",
	}, "alice")}
}

func (rig *writersRig) DirectMessage(t *testing.T, body, delivery string) writersPost {
	t.Helper()
	return writersPost{kind: model.SessionAnswerKindMessage, id: rig.Post(t, "/api/v1/agents/"+rig.session+"/messages", map[string]any{
		"body": body, "delivery": delivery,
	}, "alice")}
}

func (rig *writersRig) BroadcastCopy(t *testing.T) writersPost {
	t.Helper()
	response := apitest.PostBroadcast(t, rig.Handler, map[string]any{
		"body": "Report your status.", "delivery": "btw", "session_ids": []string{rig.session, apitest.AnswersOther},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, recipient := range apitest.DecodeBody[apitest.BroadcastResponse](t, response).Recipients {
		if recipient.SessionID == rig.session {
			return writersPost{kind: model.SessionAnswerKindMessage, id: recipient.Message.ID}
		}
	}
	t.Fatalf("the broadcast made no copy for %s: %s", rig.session, response.Body.String())
	return writersPost{}
}

func (rig *writersRig) pendingPost(t *testing.T, kind string) writersPost {
	t.Helper()
	var post writersPost
	if kind == model.SessionAnswerKindMessage {
		post = rig.IssueMessage(t)
	} else {
		post = rig.Mention(t)
	}
	rig.requireAttempts(t, post.id, model.DeliveryStatePending)
	return post
}

func (rig *writersRig) replyTo(t *testing.T, post writersPost, session string, words map[string]any) {
	t.Helper()
	body := maps.Clone(words)
	if _, named := body["attempt"]; !named {
		body["attempt"] = 1
	}
	body["actor"] = apitest.AnswersActor(session)
	if _, named := body["target"]; !named && post.kind == model.SessionAnswerKindComment {
		body["target"] = "session:" + rig.session
	}
	response := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/"+post.kind+"s/"+post.id+"/reply", body)
	if response.Code != http.StatusCreated && response.Code != http.StatusOK {
		t.Fatalf("%s's reply %v to %s %s: status=%d body=%s", session, words, post.kind, post.id, response.Code, response.Body.String())
	}
}

var (
	sessionError = map[string]any{"error": "No migration tool on this host."}
	sessionReply = map[string]any{"body": "Ran it: 2 passed."}
	retryMode    = map[string]string{model.SessionAnswerKindComment: "steer", model.SessionAnswerKindMessage: "btw"}
)

func (rig *writersRig) retry(t *testing.T, post writersPost, delivery string) {
	t.Helper()
	rig.Post(t, "/api/v1/"+post.kind+"s/"+post.id+"/deliveries", map[string]any{"delivery": delivery}, "alice")
}

// lapseClaim ages the claim of the message post's first attempt past its lease, as a sender that
// stopped leaves it.
func (rig *writersRig) lapseClaim(t *testing.T, post writersPost) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "let the claim of a stopped sender's attempt lapse",
		`update message_deliveries set claimed_at = now() - interval '5 minutes' where message_id = $1 and attempt = 1`, post.id)
}

// requireOutcome holds a new full read of each reader of the rig's session to the command outcome
// want of post, which it must list.
func (rig *writersRig) requireOutcome(t *testing.T, post writersPost, want model.SessionAnswerCommandOutcome) {
	t.Helper()
	for _, reader := range rig.readers {
		if reader.session != rig.session {
			continue
		}
		raw, listed := rig.fullRead(t, reader).items[model.SessionAnswerRef{Kind: post.kind, ID: post.id}]
		if !listed {
			t.Errorf("%s's full read does not list %s %s", reader, post.kind, post.id)
			continue
		}
		var item model.SessionAnswer
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatalf("decode %s's item %s: %v", reader, raw, err)
		}
		if item.CommandOutcome != want {
			t.Errorf("%s's full read gives %s %s the outcome %q, want %q", reader, post.kind, post.id, item.CommandOutcome, want)
		}
	}
}

func (rig *writersRig) remove(t *testing.T, post writersPost) {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v1/"+post.kind+"s/"+post.id, nil, "alice")
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("delete %s %s: status=%d body=%s", post.kind, post.id, response.Code, response.Body.String())
	}
}

func (rig *writersRig) Accept(t *testing.T, post writersPost) {
	t.Helper()
	if response := apitest.AcceptDelivery(t, rig.Handler, post.id, 1, rig.session); response.Code != http.StatusOK {
		t.Fatalf("%s accepts message %s: status=%d body=%s", rig.session, post.id, response.Code, response.Body.String())
	}
}

func (rig *writersRig) newIssue(t *testing.T, title string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "ANS", "title": title, "spec": "The issue's spec.",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func (rig *writersRig) position(t *testing.T, reader answersReader) sessionanswers.Position {
	t.Helper()
	position, err := sessionanswers.ParseCursor(rig.read[reader].cursor)
	if err != nil {
		t.Fatalf("parse the cursor %q of %s's full read: %v", rig.read[reader].cursor, reader, err)
	}
	return position
}

func (rig *writersRig) editDocument(t *testing.T, actor string, op map[string]string) {
	t.Helper()
	rig.Post(t, "/api/v1/artifacts/"+rig.document+"/edits", map[string]any{"ops": []map[string]string{op}}, actor)
}

func (rig *writersRig) sessionAskBlock(t *testing.T) string {
	t.Helper()
	rig.editDocument(t, rig.session, map[string]string{"op": "insert", "after": "end", "markdown": apitest.TransportAsk})
	apitest.AwaitIndexedAskBlock(t, rig.Handler, rig.document, "decision", "Which transport?")
	return apitest.BlockAskID(t, rig.Handler, rig.Issue, "decision")
}

func (rig *writersRig) answerBlock(t *testing.T, askID string) model.Ask {
	t.Helper()
	read := testserver.ReadBlockAsk(t, rig.Handler, askID)
	if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"REST"}, "expected_edited_at": read.EditedAt,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer block ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	return testserver.ReadBlockAsk(t, rig.Handler, askID)
}

func (rig *writersRig) restoreBlock(t *testing.T, askID string) model.Ask {
	t.Helper()
	rig.editDocument(t, "alice", map[string]string{"op": "insert", "after": "end", "markdown": apitest.TransportAsk})
	apitest.SettleDocument(t, rig.Handler, rig.document, rig.Issue, "after-restore")
	ask := testserver.ReadBlockAsk(t, rig.Handler, askID)
	if ask.State != "answered" || ask.Answer == nil {
		t.Fatalf("the returned block's ask %s is %q with answer %+v, want its answer restored", askID, ask.State, ask.Answer)
	}
	return ask
}

type answersWriterRow struct {
	name string
	run  func(t *testing.T)
}

func (seed writersIssueSeed) relaySettlementRows() []answersWriterRow {
	newWritersRig := seed.newRig
	outcomes := []struct {
		mode, state string
	}{{sendTaken, model.DeliveryStateSent}, {sendStored, model.DeliveryStateQueued}, {sendRefused, model.DeliveryStateFailed}}
	posts := []struct {
		name  string
		write func(t *testing.T, rig *writersRig) writersPost
	}{
		{"a comment's mention", func(t *testing.T, rig *writersRig) writersPost { return rig.Mention(t) }},
		{"an edit that adds a mention", func(t *testing.T, rig *writersRig) writersPost {
			comment := rig.personComment(t, rig.Issue, "The pool needs a resize.")
			rig.Check(t, "the comment's create, with no mention")
			rig.Write(t, http.MethodPatch, "/api/v1/comments/"+comment.id, map[string]any{
				"body": "The pool needs a resize, [session](dispatch://agent/" + rig.session + ").",
			}, "alice")
			return comment
		}},
		{"a direct message", func(t *testing.T, rig *writersRig) writersPost {
			return rig.DirectMessage(t, "Please look at the shard.", "btw")
		}},
		{"an issue message", func(t *testing.T, rig *writersRig) writersPost { return rig.IssueMessage(t) }},
		{"a broadcast's copy", func(t *testing.T, rig *writersRig) writersPost { return rig.BroadcastCopy(t) }},
	}
	var rows []answersWriterRow
	for _, post := range posts {
		for _, outcome := range outcomes {
			rows = append(rows, answersWriterRow{
				name: fmt.Sprintf("%s, which the relay settles %s", post.name, outcome.state),
				run: func(t *testing.T) {
					rig := newWritersRig(t, writersRigOptions{})
					rig.listener.answerSends(rig.session, outcome.mode)
					written := post.write(t, rig)
					rig.requireAttempts(t, written.id, model.DeliveryStatePending)
					rig.checkListing(t, "the post's own write", written, true)
					rig.runOutbox(t, "the relay to settle the post's attempt", rig.settled(t, written.id))
					rig.requireAttempts(t, written.id, outcome.state)
					rig.checkListing(t, "the relay's "+outcome.state+" settlement", written, outcome.state != model.DeliveryStateFailed)
				},
			})
		}
	}
	return rows
}

func (seed writersIssueSeed) perKindRows(name string, run func(t *testing.T, rig *writersRig, kind string)) []answersWriterRow {
	var rows []answersWriterRow
	for _, kind := range []string{model.SessionAnswerKindComment, model.SessionAnswerKindMessage} {
		rows = append(rows, answersWriterRow{name: name + ", " + kind, run: func(t *testing.T) {
			run(t, seed.newRig(t, writersRigOptions{}), kind)
		}})
	}
	return rows
}

func (seed writersIssueSeed) attemptChangeRows() []answersWriterRow {
	perKindRows := seed.perKindRows
	var rows []answersWriterRow
	rows = append(rows, perKindRows("the deletion of a post whose delivery is pending, then the relay", func(t *testing.T, rig *writersRig, kind string) {
		post := rig.pendingPost(t, kind)
		rig.Check(t, "the post's own write")
		rig.remove(t, post)
		rig.Check(t, "the post's deletion")
		rig.runOutbox(t, "the relay to settle the deleted post's attempt", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.Check(t, "the relay's settlement of the deleted post")
	})...)
	rows = append(rows, perKindRows("a Retry of a failed attempt", func(t *testing.T, rig *writersRig, kind string) {
		rig.listener.answerSends(rig.session, sendRefused)
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.runOutbox(t, "the relay to fail the post's attempt", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.checkListing(t, "the relay's failed settlement", post, false)
		rig.listener.answerSends(rig.session, sendTaken)
		rig.retry(t, post, retryMode[kind])
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStatePending)
		rig.checkListing(t, "the Retry", post, false)
		rig.runOutbox(t, "the relay to send the Retry's attempt", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateSent)
		rig.checkListing(t, "the relay's sent settlement of the Retry's attempt", post, true)
	})...)
	rows = append(rows, perKindRows("the session's error on a Retry's attempt, then the relay", func(t *testing.T, rig *writersRig, kind string) {
		rig.listener.answerSends(rig.session, sendRefused)
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.runOutbox(t, "the relay to fail the post's attempt", rig.settled(t, post.id))
		rig.checkListing(t, "the relay's failed settlement", post, false)
		rig.listener.answerSends(rig.session, sendTaken)
		rig.retry(t, post, retryMode[kind])
		rig.checkListing(t, "the Retry", post, false)
		rig.replyTo(t, post, rig.session, map[string]any{"error": "No migration tool on this host.", "attempt": 2})
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback on the Retry's attempt", post, false)
		rig.runOutbox(t, "the relay to settle the intent of the failed attempt", everyIntentTried)
		rig.checkListing(t, "the relay, finding the Retry's attempt already settled", post, false)
	})...)
	rows = append(rows, perKindRows("a Retry's sent attempt that the session's error fails", func(t *testing.T, rig *writersRig, kind string) {
		rig.listener.answerSends(rig.session, sendRefused)
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.runOutbox(t, "the relay to fail the post's attempt", rig.settled(t, post.id))
		rig.checkListing(t, "the relay's failed settlement", post, false)
		rig.listener.answerSends(rig.session, sendTaken)
		rig.retry(t, post, retryMode[kind])
		rig.runOutbox(t, "the relay to send the Retry's attempt", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateSent)
		rig.checkListing(t, "the relay's sent settlement of the Retry's attempt", post, true)
		rig.replyTo(t, post, rig.session, map[string]any{"error": "No migration tool on this host.", "attempt": 2})
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback on the Retry's sent attempt", post, false)
	})...)
	rows = append(rows, perKindRows("a sent attempt the session's error fails, then a Retry's attempt it fails", func(t *testing.T, rig *writersRig, kind string) {
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.runOutbox(t, "the relay to send the post", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the relay's sent settlement", post, true)
		rig.replyTo(t, post, rig.session, sessionError)
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback, sent to failed", post, false)
		rig.retry(t, post, retryMode[kind])
		rig.checkListing(t, "the Retry", post, false)
		rig.replyTo(t, post, rig.session, map[string]any{"error": "No migration tool on this host.", "attempt": 2})
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback on the Retry's pending attempt", post, false)
	})...)
	rows = append(rows, perKindRows("a Retry's attempt sent and then failed by the session's error between two reads, after the first attempt failed", func(t *testing.T, rig *writersRig, kind string) {
		rig.listener.answerSends(rig.session, sendRefused)
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.runOutbox(t, "the relay to fail the post's attempt", rig.settled(t, post.id))
		rig.checkListing(t, "the relay's failed settlement", post, false)
		rig.listener.answerSends(rig.session, sendTaken)
		rig.retry(t, post, retryMode[kind])
		rig.runOutbox(t, "the relay to send the Retry's attempt", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateSent)
		rig.replyTo(t, post, rig.session, map[string]any{"error": "No migration tool on this host.", "attempt": 2})
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateFailed)
		rig.checkListing(t, "the Retry, the relay's send of its attempt and the session's error on it", post, false)
	})...)
	rows = append(rows, perKindRows("a Retry that supersedes the post's own pending attempt", func(t *testing.T, rig *writersRig, kind string) {
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.retry(t, post, map[string]string{model.SessionAnswerKindComment: "steer", model.SessionAnswerKindMessage: "aside"}[kind])
		rig.Check(t, "the Retry while the post's own attempt is pending")
		rig.runOutbox(t, "the relay to settle both attempts", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": "+map[string]string{
			model.SessionAnswerKindComment: conversations.UntriedSupersededTextForTest, model.SessionAnswerKindMessage: sessionanswers.MessageReplacedUntried,
		}[kind], model.DeliveryStateSent)
		rig.checkListing(t, "the relay's refusal of the superseded attempt and its sent settlement of the Retry's", post, true)
	})...)
	rows = append(rows, perKindRows("the session's error callback, then the relay", func(t *testing.T, rig *writersRig, kind string) {
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.replyTo(t, post, rig.session, sessionError)
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback on its pending attempt", post, false)
		rig.runOutbox(t, "the relay to settle the intent of the failed attempt", everyIntentTried)
		rig.checkListing(t, "the relay, finding the attempt already settled", post, false)
	})...)
	rows = append(rows, perKindRows("the session's reply to its pending attempt, then the relay", func(t *testing.T, rig *writersRig, kind string) {
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.replyTo(t, post, rig.session, sessionReply)
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the session's reply, pending to sent", post, true)
		rig.runOutbox(t, "the relay to settle the intent of the answered attempt", everyIntentTried)
		rig.checkListing(t, "the relay, finding the attempt already settled", post, true)
	})...)
	rows = append(rows, perKindRows("the session's error, then its reply", func(t *testing.T, rig *writersRig, kind string) {
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.replyTo(t, post, rig.session, sessionError)
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback", post, false)
		rig.replyTo(t, post, rig.session, sessionReply)
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the session's reply, failed to sent", post, true)
		rig.runOutbox(t, "the relay to settle the intent of the answered attempt", everyIntentTried)
		rig.checkListing(t, "the relay, finding the attempt already settled", post, true)
	})...)
	rows = append(rows, perKindRows("the session's error, then its successor's reply", func(t *testing.T, rig *writersRig, kind string) {
		rig.listener.Replace(rig.session, apitest.AnswersOther)
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.replyTo(t, post, rig.session, sessionError)
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback", post, false)
		rig.replyTo(t, post, apitest.AnswersOther, sessionReply)
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the successor's reply, failed to sent", post, true)
		rig.runOutbox(t, "the relay to settle the intent of the answered attempt", everyIntentTried)
		rig.checkListing(t, "the relay, finding the attempt already settled", post, true)
	})...)
	rows = append(rows, perKindRows("the successor's reply to the session's sent attempt", func(t *testing.T, rig *writersRig, kind string) {
		rig.listener.Replace(rig.session, apitest.AnswersOther)
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.runOutbox(t, "the relay to send the post", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the relay's sent settlement", post, true)
		rig.replyTo(t, post, apitest.AnswersOther, sessionReply)
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the successor's reply to the sent attempt", post, true)
	})...)
	rows = append(rows, perKindRows("a sent attempt the session's error fails and its reply sends again", func(t *testing.T, rig *writersRig, kind string) {
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.runOutbox(t, "the relay to send the post", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the relay's sent settlement", post, true)
		rig.replyTo(t, post, rig.session, sessionError)
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback, sent to failed", post, false)
		rig.replyTo(t, post, rig.session, sessionReply)
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the session's reply, failed to sent", post, true)
	})...)
	return rows
}

func commandReaders(session string) []answersReader {
	return []answersReader{{session: session}, {session: session, commandOutcomes: true}, {session: apitest.AnswersOther}}
}

func (rig *writersRig) outboxFor(client *envoybustest.Client, wake <-chan struct{}) outbox.Deps {
	holders := roleresolution.NewBuckets(client, roleresolution.Windows{})
	return outbox.Deps{
		Store: rig.Database, Publisher: client, Broker: rig.Deps.Events, Listen: rig.Database.Pool.Listener, Events: wake,
		RoleClaims: holders, Sessions: holders, KeptLanes: client, Intents: api.ServerBackgroundForTest(rig.Served).RelayIntent,
		Undelivered: api.ServerBackgroundForTest(rig.Served).Undelivered,
	}
}

const crossedFirst, crossedSecond = "session-recip-a", "session-recip-b"

func titledSession(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session, "origin": map[string]any{"session_title": "Title of " + session}}
}

func (rig *writersRig) titledMessage(t *testing.T, issue, author, to string) string {
	t.Helper()
	response := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
		"body": "Over to you.", "target": "session:" + to, "delivery": "btw", "actor": titledSession(author),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("%s's message to %s: status=%d body=%s", author, to, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

func (rig *writersRig) startTitledReply(t *testing.T, messageID, session string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(map[string]any{"attempt": 1, "body": "On it.", "actor": titledSession(session)})
	if err != nil {
		t.Fatalf("encode %s's reply: %v", session, err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/messages/"+messageID+"/reply", bytes.NewReader(data))
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.Handler.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	return answered
}

func requireReplied(t *testing.T, session string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusCreated {
		t.Errorf("%s's reply beside the other's: status=%d body=%s, want 201", session, answer.Code, answer.Body.String())
	}
}

func (seed writersIssueSeed) directMessageRows() []answersWriterRow {
	newWritersRig := seed.newRig
	var rows []answersWriterRow
	for recorded, atSend := range map[string]bool{"commit": false, "send": true} {
		rows = append(rows, answersWriterRow{name: "direct messages between the reads, with recipients recorded at the " + recorded, run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{atSend: atSend})
			first := rig.DirectMessage(t, "Please look at the shard.", "btw")
			rig.checkListing(t, "a direct message that the outbox has not published", first, true)
			second := rig.DirectMessage(t, "And at the pool.", "btw")
			rig.checkListing(t, "a second one, beside the first", second, true)
			rig.publishEveryEvent(t, "the outbox to publish both")
			rig.checkListing(t, "both direct messages published", first, true)
			rig.requireListed(t, rig.session, second, true)
		}})
	}
	return rows
}

func (seed writersIssueSeed) otherWriterRows() []answersWriterRow {
	newWritersRig := seed.newRig
	return []answersWriterRow{
		{name: "the relay's 24-hour stop, on the clock the relay reads", run: func(t *testing.T) {
			fake := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			rig := newWritersRig(t, writersRigOptions{clock: fake})
			rig.listener.answerSends(rig.session, sendUnreachable)
			mention, message := rig.Mention(t), rig.DirectMessage(t, "Please look at the shard.", "btw")
			rig.Check(t, "the posts' own writes")
			rig.runOutbox(t, "the relay to try both posts and back off", func() (string, bool) {
				tried := rig.Count(t, `select count(*) from delivery_intents where post_id = any($1::uuid[]) and attempt_count > 0 and state = 'pending'`,
					[]string{mention.id, message.id})
				return fmt.Sprintf("%d intents tried and pending", tried), tried == 2
			})
			rig.requireAttempts(t, mention.id, model.DeliveryStatePending)
			rig.requireAttempts(t, message.id, model.DeliveryStatePending)
			rig.checkListing(t, "the relay's retryable failures", mention, true)
			rig.requireListed(t, rig.session, message, true)
			fake.Advance(model.IntentMaxRetryAge + time.Hour)
			rig.runOutbox(t, "the relay to give both posts up past their day", rig.settled(t, mention.id, message.id))
			rig.requireAttempts(t, mention.id, model.DeliveryStateFailed)
			rig.requireAttempts(t, message.id, model.DeliveryStateFailed)
			rig.checkListing(t, "the relay's 24-hour stop", mention, false)
			rig.requireListed(t, rig.session, message, false)
		}},
		{name: "a message Retry in another mode that supersedes a stranded attempt", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.listener.answerSends(rig.session, sendUnreachable)
			post := rig.pendingPost(t, model.SessionAnswerKindMessage)
			rig.Check(t, "the message's own write")
			rig.runOutbox(t, "the relay to try the message and back off", everyIntentTried)
			if pinned := rig.Count(t, `select count(*) from message_deliveries where message_id = $1 and attempt = 1 and session_id = $2`,
				post.id, rig.session); pinned != 1 {
				t.Fatalf("the relay's retryable failure left attempt 1 of %s naming no session; its attempts are %q", post.id, rig.attempts(t, post.id))
			}
			rig.lapseClaim(t, post)
			rig.checkListing(t, "the relay's retryable failure, which strands the attempt", post, true)
			rig.listener.answerSends(rig.session, sendTaken)
			rig.retry(t, post, "aside")
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": "+model.MessageSupersededByModeChange, model.DeliveryStatePending)
			rig.checkListing(t, "the Retry in another mode", post, true)
			rig.runOutbox(t, "the relay to send the Retry's attempt", rig.settled(t, post.id))
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement of the Retry's attempt", post, true)
		}},
		{name: "a Retry in another mode whose attempt the relay leaves pending as it supersedes the first, and the session then fails", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.listener.answerSends(rig.session, sendUnreachable)
			post := rig.pendingPost(t, model.SessionAnswerKindMessage)
			rig.checkListing(t, "the message's own write", post, true)
			rig.retry(t, post, "aside")
			rig.checkListing(t, "the Retry while the first attempt is claimed", post, true)
			superseded := []string{model.DeliveryStateFailed + ": " + sessionanswers.MessageReplacedUntried, model.DeliveryStatePending}
			rig.runOutbox(t, "the relay to supersede the first attempt", func() (string, bool) {
				attempts := rig.attempts(t, post.id)
				return fmt.Sprintf("attempts %q", attempts), slices.Equal(attempts, superseded)
			})
			rig.checkListing(t, "the relay's superseded receipt", post, true)
			rig.replyTo(t, post, rig.session, map[string]any{"error": "No migration tool on this host.", "attempt": 2})
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateFailed)
			rig.checkListing(t, "the session's failure of the Retry's attempt", post, false)
			rig.requireRemovedBy(t, answersReader{session: rig.session}, post)
			rig.retry(t, post, "steer")
			rig.checkListing(t, "a Retry after that failure", post, false)
		}},
		{name: "a command's Retry as a btw that supersedes its stranded attempt", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(apitest.AnswersSession)})
			rig.listener.answerSends(rig.session, sendUnreachable)
			command := rig.DirectMessage(t, "/cost", "steer")
			rig.runOutbox(t, "the relay to try the command and back off", everyIntentTried)
			rig.lapseClaim(t, command)
			rig.checkListing(t, "the relay's retryable failure, which strands the attempt", command, true)
			rig.requireOutcome(t, command, model.SessionAnswerCommandNotKnown)
			rig.retry(t, command, "btw")
			rig.requireAttempts(t, command.id, model.DeliveryStateFailed+": "+model.MessageSupersededByModeChange, model.DeliveryStatePending)
			rig.checkListing(t, "the Retry as a btw", command, true)
			rig.requireOutcome(t, command, "")
		}},
		{name: "a Retry that changes the mode of an attempt no session is resolved for", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(apitest.AnswersSession)})
			asCommand, asBTW := rig.DirectMessage(t, "/cost", "btw"), rig.DirectMessage(t, "/context", "steer")
			rig.Check(t, "the messages' own writes")
			rig.requireOutcome(t, asCommand, "")
			rig.requireOutcome(t, asBTW, model.SessionAnswerCommandNotKnown)
			rig.lapseClaim(t, asCommand)
			rig.lapseClaim(t, asBTW)
			replaced := model.DeliveryStateFailed + ": " + sessionanswers.MessageReplacedUntried
			rig.retry(t, asCommand, "steer")
			rig.retry(t, asBTW, "btw")
			rig.requireAttempts(t, asCommand.id, replaced, model.DeliveryStatePending)
			rig.requireAttempts(t, asBTW.id, replaced, model.DeliveryStatePending)
			rig.requireOutcome(t, asCommand, model.SessionAnswerCommandNotKnown)
			rig.requireOutcome(t, asBTW, "")
			rig.runOutbox(t, "the relay to send both in their new modes", rig.settled(t, asCommand.id, asBTW.id))
			rig.checkListing(t, "the relay's sent settlements", asCommand, true)
			rig.requireOutcome(t, asCommand, model.SessionAnswerCommandNotKnown)
			rig.requireOutcome(t, asBTW, "")
		}},
		{name: "the acceptance callback on a pending command", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(apitest.AnswersSession)})
			command := rig.DirectMessage(t, "/cost", "steer")
			rig.checkListing(t, "a person's command to the session", command, true)
			rig.Accept(t, command)
			rig.checkListing(t, "the session's acceptance of its pending attempt", command, true)
			rig.runOutbox(t, "the relay to settle the accepted command", rig.settled(t, command.id))
			rig.checkListing(t, "the relay's settlement of the accepted command", command, true)
		}},
		{name: "acceptance, then the session's failure", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(apitest.AnswersSession)})
			recorded, plain := rig.DirectMessage(t, "/cost", "steer"), rig.DirectMessage(t, "/context", "aside")
			rig.runOutbox(t, "the relay to send both commands", rig.settled(t, recorded.id, plain.id))
			rig.Check(t, "the relay's sent settlements")
			rig.Accept(t, recorded)
			rig.Check(t, "the acceptance of the first command")
			rig.replyTo(t, recorded, rig.session, map[string]any{"error": "Canceled before handoff.", "command_outcome": "not_sent"})
			rig.requireAttempts(t, recorded.id, model.DeliveryStateFailed)
			rig.Check(t, "the session's failure of the accepted command, with its outcome")
			rig.Accept(t, plain)
			rig.Check(t, "the acceptance of the second command")
			rig.replyTo(t, plain, rig.session, sessionError)
			rig.requireAttempts(t, plain.id, model.DeliveryStateFailed)
			rig.Check(t, "the session's failure of the accepted command, with no outcome")
		}},
		{name: "the session's withdrawal of a command", run: func(t *testing.T) {
			stream := agentstream.NewMemory()
			session := uuid.NewString()
			rig := newWritersRig(t, writersRigOptions{agentStream: stream, session: session, readers: commandReaders(session)})
			command := rig.DirectMessage(t, "/cost", "steer")
			rig.runOutbox(t, "the relay to send the command", rig.settled(t, command.id))
			rig.Check(t, "the relay's sent settlement")
			rig.Accept(t, command)
			rig.Check(t, "the session's acceptance")
			stream.SetInterrupt(session, agentstream.Frame(`{"v":1,"outcome":"stopped","withdrawn":["`+command.id+`"]}`))
			if response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/agents/"+session+"/interrupts",
				conversations.AgentInterruptInputForTest{TurnID: "turn"}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("stop %s: status=%d body=%s", session, response.Code, response.Body.String())
			}
			if withdrawn := rig.Count(t, `select count(*) from message_deliveries where message_id = $1 and withdrawn_at is not null`, command.id); withdrawn != 1 {
				t.Fatalf("the stop withdrew %d attempts of %s, want its one", withdrawn, command.id)
			}
			rig.Check(t, "the session's withdrawal")
		}},
		{name: "a person's reply to the session's message", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			root := rig.Post(t, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{"body": "The deploy is blocked on review."}, rig.session)
			rig.Check(t, "the session's own message")
			reply := writersPost{kind: model.SessionAnswerKindMessage, id: rig.Post(t, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{
				"body": "I will review it now.", "in_reply_to": root,
			}, "alice")}
			rig.checkListing(t, "the person's reply", reply, true)
			rig.runOutbox(t, "the outbox to publish the reply", everyIntentTried)
			rig.checkListing(t, "the outbox's publish of the reply", reply, true)
		}},
		{name: "an ask's answer and its decline", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			answered := rig.Ask(t, rig.session, "Which database backs the queue?")
			rig.Check(t, "the session's ask")
			rig.Answer(t, answered, []string{"Postgres"}, "Postgres 18.", nil)
			rig.checkListing(t, "the person's answer", writersPost{kind: model.SessionAnswerKindAnswer, id: answered}, true)
			declined := rig.Ask(t, rig.session, "Which pool size?")
			rig.Check(t, "the session's second ask")
			rig.Decline(t, declined, nil)
			rig.Check(t, "the person's decline")
			rig.runOutbox(t, "the outbox to publish the answer and the decline", everyIntentTried)
			rig.Check(t, "the outbox's publish of the answer and the decline")
		}},
		{name: "a routed, a claimed and a credited comment", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.Route(t, "session:"+rig.session)
			rig.Check(t, "the issue's route to the session")
			routed := rig.personComment(t, rig.Issue, "Please take the flaky test next.")
			rig.checkListing(t, "a comment on the routed issue", routed, true)
			claimed := rig.newIssue(t, "Claimed by the other session")
			if response := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+claimed+"/claim", map[string]any{
				"actor": apitest.ClaimActorBody(apitest.AnswersOther, "Other"),
			}); response.Code != http.StatusOK {
				t.Fatalf("claim %s as %s: status=%d body=%s", claimed, apitest.AnswersOther, response.Code, response.Body.String())
			}
			rig.Check(t, "the other session's claim")
			onClaimed := rig.personComment(t, claimed, "The claim is yours.")
			rig.Check(t, "a comment on the claimed issue")
			rig.requireListed(t, apitest.AnswersOther, onClaimed, true)
			credited := rig.newIssue(t, "Credited to the session")
			if response := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+credited+"/artifacts/spec/edits", map[string]any{
				"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line the session wrote."}},
				"summary": "The session's line", "actor": apitest.AnswersActor(rig.session),
			}); response.Code != http.StatusOK {
				t.Fatalf("%s writes a version of %s's spec: status=%d body=%s", rig.session, credited, response.Code, response.Body.String())
			}
			rig.Check(t, "the session's version of the spec")
			onCredited := rig.personComment(t, credited, "The spec reads well.")
			rig.checkListing(t, "a comment on the issue whose spec credits the session", onCredited, true)
			rig.runOutbox(t, "the outbox to publish the comments", everyIntentTried)
			rig.Check(t, "the outbox's publish of the comments")
		}},
		{name: "an older build's unmarked event, recorded by the outbox's lookup path", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.Route(t, "session:"+rig.session)
			comment := rig.personComment(t, rig.Issue, "The shard moved.")
			event := apitest.CommentEventID(t, rig.Database, comment.id)
			apitest.Unmark(t, rig.Database, event)
			rig.rebase(t)
			rig.requireListed(t, rig.session, comment, false)
			rig.runOutbox(t, "the outbox to publish the unmarked event", everyIntentTried)
			if rows := rig.Count(t, `select count(*) from event_recipients where event_id = $1 and addressee = $2 and not at_commit`,
				event, rig.session); rows == 0 {
				t.Fatalf("the outbox recorded no row of %s for the unmarked event of comment %s", rig.session, comment.id)
			}
			rig.checkCatchUpRepeat(t, "the outbox's lookup path")
			rig.requireListed(t, rig.session, comment, true)
		}},
		{name: "an older build's unmarked event whose publish backs off having reached no session, then published", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.Route(t, "session:"+rig.session)
			rig.publishEveryEvent(t, "the outbox to publish the issue's earlier events")
			comment := rig.personComment(t, rig.Issue, "The shard moved back.")
			event := apitest.CommentEventID(t, rig.Database, comment.id)
			apitest.Unmark(t, rig.Database, event)
			rig.rebase(t)
			rig.requireListed(t, rig.session, comment, false)
			rig.runOutboxThrough(t, "the outbox to try the event and back it off", failingPublisher{}, false, func() (string, bool) {
				var attempts int
				var retry bool
				if err := rig.Database.Pool.QueryRow(context.Background(), `
					select attempt_count, published_at is null and next_attempt_at is not null from event_delivery where id = $1
				`, event).Scan(&attempts, &retry); err != nil {
					t.Fatalf("read event %d: %v", event, err)
				}
				return fmt.Sprintf("%d attempts, retry scheduled %t", attempts, retry), attempts > 0 && retry
			})
			if rows := rig.Count(t, `select count(*) from event_recipients where event_id = $1 and not at_commit`, event); rows != 0 {
				t.Fatalf("the lookup path wrote %d rows for the event of comment %s, which reached no destination", rows, comment.id)
			}
			rig.checkListing(t, "the lookup path's record of an event whose every send failed", comment, false)
			rig.checkListing(t, "an idle read while the event stays unpublished", comment, false)
			rig.runOutbox(t, "the outbox to publish the event", everyIntentTried)
			rig.checkCatchUpRepeat(t, "the publish of the event")
			rig.requireListed(t, rig.session, comment, true)
			rig.checkListing(t, "an idle read once the event is published", comment, true)
		}},
		{name: "an older build's unmarked event the lookup path sends to the session's subject alone, then published", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.Route(t, "session:"+rig.session)
			rig.publishEveryEvent(t, "the outbox to publish the issue's earlier events")
			comment := rig.personComment(t, rig.Issue, "The shard moved twice.")
			event := apitest.CommentEventID(t, rig.Database, comment.id)
			apitest.Unmark(t, rig.Database, event)
			rig.rebase(t)
			rig.requireListed(t, rig.session, comment, false)
			subject := contracts.LegacyAgentSubject(rig.session)
			rig.runOutboxThrough(t, "the outbox to publish the session's copy alone", partialPublisher{subject: subject}, false, func() (string, bool) {
				var published bool
				var destinations []string
				if err := rig.Database.Pool.QueryRow(context.Background(),
					`select published_at is not null, published_destinations from event_delivery where id = $1`, event,
				).Scan(&published, &destinations); err != nil {
					t.Fatalf("read event %d: %v", event, err)
				}
				rows := rig.Count(t, `select count(*) from event_recipients where event_id = $1 and addressee = $2 and not at_commit`, event, rig.session)
				return fmt.Sprintf("published %t to %v; %d rows of %s", published, destinations, rows, rig.session),
					!published && slices.Contains(destinations, subject) && rows > 0
			})
			rig.checkWith(t, "the copy that reached the session's subject", repeatsWhileUnpublished)
			rig.requireListed(t, rig.session, comment, true)
			rig.checkWith(t, "an idle read while the event owes its other copies", repeatsWhileUnpublished)
			rig.requireListed(t, rig.session, comment, true)
			rig.runOutbox(t, "the outbox to publish the event's other copies", everyIntentTried)
			if published := rig.Count(t, `select count(*) from event_delivery where id = $1 and published_at is not null`, event); published != 1 {
				t.Fatalf("the event of comment %s is not published after the outbox ran", comment.id)
			}
			rig.checkCatchUpRepeat(t, "the publish of the event")
			rig.checkListing(t, "an idle read once the event is published", comment, true)
		}},
		{name: "a command to a live session that does not advertise its delivery, failed at its resolution", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(apitest.AnswersSession)})
			rig.listener.advertise(rig.session, "aside", "btw")
			command := rig.DirectMessage(t, "/cost", "steer")
			rig.checkListing(t, "a person's command to the session", command, true)
			rig.runOutbox(t, "the relay to fail the command at its resolution", rig.settled(t, command.id))
			rig.requireAttempts(t, command.id, model.DeliveryStateFailed)
			if failed := rig.Count(t, `
				select count(*) from message_deliveries
				where message_id = $1 and session_id = $2 and envelope_id is null and not duplicate and reply_id is null
			`, command.id, rig.session); failed != 1 {
				t.Fatalf("command %s's attempt = %q, want it failed naming %s with no envelope, duplicate or reply", command.id, rig.attempts(t, command.id), rig.session)
			}
			rig.checkListing(t, "the relay's failure at the command's resolution", command, false)
			if _, listed := rig.read[answersReader{session: rig.session, commandOutcomes: true}].items[model.SessionAnswerRef{Kind: command.kind, ID: command.id}]; listed {
				t.Errorf("%s's full read with command_outcomes lists the command %s that never reached it", rig.session, command.id)
			}
		}},
		{name: "a targeted message and a mention, both written and refused by the relay between two reads", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.listener.answerSends(rig.session, sendRefused)
			mention := rig.Mention(t)
			message := rig.IssueMessage(t)
			rig.runOutbox(t, "the relay to refuse both posts", rig.settled(t, mention.id, message.id))
			rig.requireAttempts(t, mention.id, model.DeliveryStateFailed)
			rig.requireAttempts(t, message.id, model.DeliveryStateFailed)
			rig.checkListing(t, "the two posts' writes and the relay's refusals", mention, false)
			rig.requireListed(t, rig.session, message, false)
		}},
		{name: "a role's kept copy whose first holder reports an error", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			role := legionclaim.RoleToken("ans", rig.Issue, "reviewer")
			comment := writersPost{kind: model.SessionAnswerKindComment, id: rig.Post(t, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{
				"body": "Review this change.", "mentions": []map[string]any{{"target": "role:" + role}},
			}, "alice")}
			rig.runOutbox(t, "the relay to keep the role's copy", rig.settled(t, comment.id))
			rig.requireAttempts(t, comment.id, model.DeliveryStateQueued)
			rig.checkListing(t, "the relay's kept settlement", comment, false)
			rig.listener.holdRole(role, rig.session)
			rig.replyTo(t, comment, rig.session, map[string]any{"error": "No migration tool on this host.", "target": "role:" + role})
			if failed := rig.Count(t, `
				select count(*) from comment_deliveries
				where comment_id = $1 and session_id = $2 and state = 'failed' and envelope_id is not null
			`, comment.id, rig.session); failed != 1 {
				t.Fatalf("comment %s's attempt = %q, want it pinned to %s and failed with its envelope kept", comment.id, rig.attempts(t, comment.id), rig.session)
			}
			rig.checkListing(t, "the holder's error callback on the kept copy", comment, false)
		}},
		{name: "an edit that adds a first mention to a comment older than the window", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			comment := rig.personComment(t, rig.Issue, "The pool needs a resize.")
			if _, err := rig.Database.Pool.Exec(context.Background(),
				`update comments set created_at = now() - interval '30 days' where id = $1`, comment.id); err != nil {
				t.Fatalf("age comment %s past the window: %v", comment.id, err)
			}
			rig.rebase(t)
			rig.listener.answerSends(rig.session, sendRefused)
			rig.Write(t, http.MethodPatch, "/api/v1/comments/"+comment.id, map[string]any{
				"body": "The pool needs a resize, [session](dispatch://agent/" + rig.session + ").",
			}, "alice")
			rig.requireAttempts(t, comment.id, model.DeliveryStatePending)
			rig.checkListing(t, "the edit that adds a mention", comment, false)
			rig.runOutbox(t, "the relay to refuse the mention", rig.settled(t, comment.id))
			rig.requireAttempts(t, comment.id, model.DeliveryStateFailed)
			rig.checkListing(t, "the relay's refusal of the mention", comment, false)
		}},
		{name: "a targeted message written between a full read's position and its list, then refused by the relay", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.listener.answerSends(rig.session, sendRefused)
			reader := answersReader{session: rig.session}
			var message writersPost
			rig.fullReadAround(t, reader, func() { message = rig.IssueMessage(t) })
			position := rig.position(t, reader)
			if above := rig.Count(t, `select count(*) from events where type = 'message.created' and payload->>'id' = $1 and id > $2`,
				message.id, position.ID); above != 1 {
				t.Fatalf("the event of message %s is at or below the full read's position %+v, want it above, written after the position", message.id, position)
			}
			rig.requireListed(t, rig.session, message, false)
			rig.runOutbox(t, "the relay to refuse the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateFailed)
			rig.checkListing(t, "the relay's refusal of the message", message, false)
		}},
		{name: "a sent message the session's error fails between a full read's position and its list", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			message := rig.IssueMessage(t)
			rig.runOutbox(t, "the relay to send the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement", message, true)
			reader := answersReader{session: rig.session}
			rig.fullReadAround(t, reader, func() { rig.replyTo(t, message, rig.session, sessionError) })
			rig.requireAttempts(t, message.id, model.DeliveryStateFailed)
			position := rig.position(t, reader)
			if above := rig.Count(t, `select count(*) from events where type = 'message.delivery' and payload->>'message_id' = $1 and id > $2`,
				message.id, position.ID); above != 1 {
				t.Fatalf("message %s has %d receipts above the full read's position %+v, want its failure's one", message.id, above, position)
			}
			rig.requireListed(t, rig.session, message, true)
			rig.checkListing(t, "the session's error, after the full read's position", message, false)
		}},
		{name: "an edit that adds a first mention to a 4-day-old comment, under the default window and under a caller's since", run: func(t *testing.T) {
			reader, widened := answersReader{session: apitest.AnswersSession}, answersReader{session: apitest.AnswersSession, sinceAgo: 5 * 24 * time.Hour}
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{reader, widened}})
			comment := rig.personComment(t, rig.Issue, "The pool needs a resize.")
			apitest.SeedExec(t, rig.Database, "age the comment by four days", `update comments set created_at = now() - interval '4 days' where id = $1`, comment.id)
			rig.rebase(t)
			rig.Write(t, http.MethodPatch, "/api/v1/comments/"+comment.id, map[string]any{
				"body": "The pool needs a resize, [session](dispatch://agent/" + rig.session + ").",
			}, "alice")
			rig.requireAttempts(t, comment.id, model.DeliveryStatePending)
			rig.checkListing(t, "the edit that adds a mention", comment, false)
			rig.requireHeldBy(t, reader, comment, true)
			rig.requireListedBy(t, widened, comment, true)
			rig.runOutbox(t, "the relay to send the mention", rig.settled(t, comment.id))
			rig.requireAttempts(t, comment.id, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement of the mention", comment, false)
			rig.requireHeldBy(t, reader, comment, true)
			rig.requireListedBy(t, widened, comment, true)
		}},
		{name: "a sent message edited as it crosses the oldest start a read takes", run: func(t *testing.T) {
			fake := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			oldest := answersReader{session: apitest.AnswersSession, sinceAgo: conversations.SessionAnswersOldestForTest - time.Minute}
			rig := newWritersRig(t, writersRigOptions{clock: fake, readers: []answersReader{oldest}})
			message := rig.IssueMessage(t)
			rig.runOutbox(t, "the relay to send the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateSent)
			apitest.SeedExec(t, rig.Database, "age the message to an hour inside the oldest start", `update messages set created_at = $2 where id = $1`,
				message.id, fake.Now().Add(-conversations.SessionAnswersOldestForTest+time.Hour))
			rig.rebase(t)
			rig.requireListedBy(t, oldest, message, true)
			fake.Advance(2 * time.Hour)
			rig.Write(t, http.MethodPatch, "/api/v1/messages/"+message.id, map[string]any{"body": "Please look at the pool again."}, "alice")
			rig.Check(t, "the edit of the message past the oldest start")
			rig.requireListedBy(t, oldest, message, false)
		}},
		{name: "an answer an older build's settlement retracted, which its block's return restores, older than the full read's since", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{{session: apitest.AnswersSession}}})
			askID := rig.sessionAskBlock(t)
			answered := rig.answerBlock(t, askID)
			answer := writersPost{kind: model.SessionAnswerKindAnswer, id: askID}
			rig.checkListing(t, "the person's answer", answer, true)
			rig.editDocument(t, "alice", map[string]string{"op": "delete", "block": "decision"})
			apitest.SettleDocument(t, rig.Handler, rig.document, rig.Issue, "after-delete")
			rig.checkListing(t, "the removal of the answered block, which keeps its answer", answer, true)
			apitest.SeedExec(t, rig.Database, "retract the answer as a settlement before 5858c165d5 did", `
				update asks
				set state = 'resolved', answer = null,
				    resolution = jsonb_build_object(
				      'kind', 'retracted', 'reason', 'removed from the document in version 3',
				      'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'), 'at', now())
				where id = $1`, askID)
			after := answersReader{session: apitest.AnswersSession, sinceAt: answered.Answer.At.Add(time.Microsecond).UTC().Format(time.RFC3339Nano)}
			rig.readers = []answersReader{after}
			rig.rebase(t)
			rig.requireListedBy(t, after, answer, false)
			if restored := rig.restoreBlock(t, askID); !restored.Answer.At.Equal(answered.Answer.At) {
				t.Fatalf("the restored answer is at %s, want the answer's own %s", restored.Answer.At, answered.Answer.At)
			}
			rig.Check(t, "the settlement's restoration of the answer")
			rig.requireListedBy(t, after, answer, false)
			rig.requireHeldBy(t, after, answer, true)
		}},
		{name: "a pending message a narrow full read leaves out, an idle after read, then the relay's refusal", run: func(t *testing.T) {
			reader := answersReader{session: apitest.AnswersSession}
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{reader}})
			rig.listener.answerSends(rig.session, sendRefused)
			message := rig.pendingPost(t, model.SessionAnswerKindMessage)
			var createdAt time.Time
			if err := rig.Database.Pool.QueryRow(t.Context(), `select created_at from messages where id = $1`, message.id).Scan(&createdAt); err != nil {
				t.Fatalf("read when message %s was written: %v", message.id, err)
			}
			narrow := answersReader{session: apitest.AnswersSession, sinceAt: createdAt.Add(time.Microsecond).UTC().Format(time.RFC3339Nano)}
			rig.readers = []answersReader{reader, narrow}
			rig.rebase(t)
			rig.requireListedBy(t, reader, message, true)
			rig.requireListedBy(t, narrow, message, false)
			rig.Check(t, "an idle after read")
			rig.runOutbox(t, "the relay to refuse the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateFailed)
			rig.checkListing(t, "the relay's refusal of the message the narrow full read left out", message, false)
			rig.requireRemovedBy(t, reader, message)
			rig.requireRemovedBy(t, narrow, message)
			rig.requireHeldBy(t, narrow, message, false)
		}},
		{name: "a 4-day-old sent message an edit brings into the default reader's list, edited again once past the 7 days", run: func(t *testing.T) {
			fake := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			reader := answersReader{session: apitest.AnswersSession}
			rig := newWritersRig(t, writersRigOptions{clock: fake, readers: []answersReader{reader}})
			message := rig.IssueMessage(t)
			rig.runOutbox(t, "the relay to send the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateSent)
			apitest.SeedExec(t, rig.Database, "age the message by four days", `update messages set created_at = $2 where id = $1`,
				message.id, fake.Now().Add(-4*24*time.Hour))
			rig.rebase(t)
			rig.requireListedBy(t, reader, message, false)
			rig.Write(t, http.MethodPatch, "/api/v1/messages/"+message.id, map[string]any{"body": "Please look at the pool again."}, "alice")
			rig.Check(t, "the edit of the 4-day-old message")
			rig.requireListedBy(t, reader, message, false)
			rig.requireHeldBy(t, reader, message, true)
			fake.Advance(3*24*time.Hour + time.Hour)
			rig.Write(t, http.MethodPatch, "/api/v1/messages/"+message.id, map[string]any{"body": "Please look at the pool once more."}, "alice")
			rig.Check(t, "the edit of the message past the 7 days")
			rig.requireRemovedBy(t, reader, message)
			rig.requireHeldBy(t, reader, message, false)
		}},
		{name: "a sent message that ages past the 7 days with no event while the client holds it, then edited", run: func(t *testing.T) {
			fake := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			oldest := answersReader{session: apitest.AnswersSession, sinceAgo: conversations.SessionAnswersOldestForTest - time.Minute}
			rig := newWritersRig(t, writersRigOptions{clock: fake, readers: []answersReader{oldest}})
			message := rig.IssueMessage(t)
			rig.runOutbox(t, "the relay to send the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateSent)
			apitest.SeedExec(t, rig.Database, "age the message to an hour inside the oldest start", `update messages set created_at = $2 where id = $1`,
				message.id, fake.Now().Add(-conversations.SessionAnswersOldestForTest+time.Hour))
			rig.rebase(t)
			rig.requireListedBy(t, oldest, message, true)
			fake.Advance(2 * time.Hour)
			rig.Check(t, "an idle after read once the message aged past the 7 days")
			rig.requireListedBy(t, oldest, message, false)
			rig.requireHeldBy(t, oldest, message, true)
			rig.Write(t, http.MethodPatch, "/api/v1/messages/"+message.id, map[string]any{"body": "Please look at the pool again."}, "alice")
			rig.Check(t, "the edit of the message that aged out")
			rig.requireRemovedBy(t, oldest, message)
			rig.requireHeldBy(t, oldest, message, false)
		}},
		{name: "an accepted command its session fails with an outcome and then sends again, read while a writer holds the horizon between the two", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(apitest.AnswersSession)})
			plain, outcomes := answersReader{session: apitest.AnswersSession}, answersReader{session: apitest.AnswersSession, commandOutcomes: true}
			command := rig.DirectMessage(t, "/cost", "steer")
			rig.runOutbox(t, "the relay to send the command", rig.settled(t, command.id))
			rig.Check(t, "the relay's sent settlement")
			rig.Accept(t, command)
			rig.checkListing(t, "the session's acceptance", command, true)
			rig.replyTo(t, command, rig.session, map[string]any{"error": "Canceled before handoff.", "command_outcome": "not_sent"})
			rig.requireAttempts(t, command.id, model.DeliveryStateFailed)
			failure := slices.Max(rig.receiptIDs(t, command))
			if horizon, proven, err := api.ServerSinceHorizonForTest(rig.Served, t.Context(), core.ReferencesSinceWaitForTest); err != nil || !proven || horizon < failure {
				t.Fatalf("the horizon after the failure is %d, proven %t (%v); want it proven at or above the failure's receipt %d", horizon, proven, err, failure)
			}
			release := apitest.HoldEventWrite(t, rig.Database)
			rig.replyTo(t, command, rig.session, sessionReply)
			rig.requireAttempts(t, command.id, model.DeliveryStateSent)
			reply := slices.Max(rig.receiptIDs(t, command))
			for _, reader := range rig.readers {
				rig.last[reader] = rig.applyAfterRead(t, "the failure, read while a writer holds the horizon below the reply", reader)
				position, err := sessionanswers.ParseCursor(rig.client[reader].cursor)
				if err != nil || position.ID < failure || position.ID >= reply {
					t.Fatalf("%s's after read under the held horizon answers %+v (%v), want a position at or above the failure's receipt %d and below the reply's %d",
						reader, position, err, failure, reply)
				}
			}
			rig.requireHeldBy(t, outcomes, command, true)
			rig.requireHeldBy(t, plain, command, false)
			release()
			rig.Check(t, "the reply, once the writer ended")
			rig.requireListedBy(t, outcomes, command, true)
			rig.requireListedBy(t, plain, command, true)
		}},
		{name: "a role mention beside another session's, its holder's reply, then the other session's error, read while a writer holds the horizon between the two", run: func(t *testing.T) {
			holder, other := answersReader{session: apitest.AnswersSession}, answersReader{session: apitest.AnswersOther}
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{holder, other}})
			role := legionclaim.RoleToken("ans", rig.Issue, "reviewer")
			comment := writersPost{kind: model.SessionAnswerKindComment, id: rig.Post(t, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{
				"body": "Review this change.", "mentions": []map[string]any{{"target": "role:" + role}, {"target": "session:" + apitest.AnswersOther}},
			}, "alice")}
			rig.runOutbox(t, "the relay to keep the role's copy and send the other session's", rig.settled(t, comment.id))
			attempt := func(target string) string {
				var state, session string
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select state, coalesce(session_id, '') from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
				`, comment.id, target).Scan(&state, &session); err != nil {
					t.Fatalf("read the attempt of comment %s to %s: %v", comment.id, target, err)
				}
				return state + " " + session
			}
			if kept, sent := attempt("role:"+role), attempt("session:"+apitest.AnswersOther); kept != "queued " || sent != "sent "+apitest.AnswersOther {
				t.Fatalf("the role's attempt is %q and the other session's %q, want it queued for no session and the other sent", kept, sent)
			}
			rig.Check(t, "the relay's settlements")
			rig.requireListedBy(t, holder, comment, false)
			rig.requireListedBy(t, other, comment, true)
			rig.listener.holdRole(role, rig.session)
			rig.replyTo(t, comment, rig.session, map[string]any{"body": "Reviewed: one nit.", "target": "role:" + role})
			if taken := attempt("role:" + role); taken != "sent "+rig.session {
				t.Fatalf("the role's attempt after its holder's reply is %q, want it sent to %s", taken, rig.session)
			}
			replied := rig.Count(t, `select max(id) from events`)
			if horizon, proven, err := api.ServerSinceHorizonForTest(rig.Served, t.Context(), core.ReferencesSinceWaitForTest); err != nil || !proven || horizon < int64(replied) {
				t.Fatalf("the horizon after the holder's reply is %d, proven %t (%v); want it proven at or above event %d", horizon, proven, err, replied)
			}
			release := apitest.HoldEventWrite(t, rig.Database)
			rig.replyTo(t, comment, apitest.AnswersOther, map[string]any{"error": "No migration tool on this host.", "target": "session:" + apitest.AnswersOther})
			if failed := attempt("session:" + apitest.AnswersOther); failed != "failed "+apitest.AnswersOther {
				t.Fatalf("the other session's attempt after its error is %q, want it failed", failed)
			}
			failure := slices.Max(rig.receiptIDs(t, comment))
			for _, reader := range rig.readers {
				rig.last[reader] = rig.applyAfterRead(t, "the holder's reply, read while a writer holds the horizon below the other session's error", reader)
				position, err := sessionanswers.ParseCursor(rig.client[reader].cursor)
				if err != nil || position.ID < int64(replied) || position.ID >= failure {
					t.Fatalf("%s's after read under the held horizon answers %+v (%v), want a position at or above the reply's event %d and below the error's receipt %d",
						reader, position, err, replied, failure)
				}
			}
			rig.requireHeldBy(t, holder, comment, true)
			rig.requireHeldBy(t, other, comment, true)
			release()
			rig.Check(t, "the other session's error, once the writer ended")
			rig.requireListedBy(t, holder, comment, true)
			rig.requireListedBy(t, other, comment, false)
		}},
		{name: "an event writer held open past the full read's wait on a process that has just started", run: func(t *testing.T) {
			reader := answersReader{session: apitest.AnswersSession}
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{reader}})
			rig.Route(t, "session:"+rig.session)
			message, mention := rig.IssueMessage(t), rig.Mention(t)
			rig.runOutbox(t, "the relay to send both posts", rig.settled(t, message.id, mention.id))
			answered := rig.Ask(t, rig.session, "Which database backs the queue?")
			rig.Answer(t, answered, []string{"Postgres"}, "Postgres 18.", nil)
			answer := writersPost{kind: model.SessionAnswerKindAnswer, id: answered}
			rig.Check(t, "the settled posts and the answer")
			for _, post := range []writersPost{message, mention, answer} {
				rig.requireListedBy(t, reader, post, true)
			}
			release := apitest.HoldEventWrite(t, rig.Database)
			behind := rig.personComment(t, rig.Issue, "The pool is resized.")
			started, _ := testserver.OneConnectionHandler(t, rig.Deps)
			read := func() answersRead {
				return decodeFullRead(t, reader, apitest.DispatchRequest(t, started, http.MethodGet, "/api/v1/agents/"+reader.session+"/answers", nil, "alice"))
			}
			held := read()
			release()
			settled := read()
			if held.cursor != "" {
				t.Errorf("the full read while an event writer holds the horizon carries cursor %q, want none", held.cursor)
			}
			if settled.cursor == "" {
				t.Error("the full read once the event writer ended carries no cursor")
			}
			if !maps.EqualFunc(held.items, settled.items, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
				t.Errorf("the full read while an event writer holds the horizon lists %s; once the writer ended it lists %s",
					describeItems(held.items), describeItems(settled.items))
			}
			for _, post := range []writersPost{message, mention, answer, behind} {
				if _, listed := settled.items[model.SessionAnswerRef{Kind: post.kind, ID: post.id}]; !listed {
					t.Errorf("the full read once the event writer ended does not list %s %s", post.kind, post.id)
				}
			}
		}},
		{name: "the catch-up pass's row for an event an older build's outbox published, after a full read in its lag", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.Route(t, "session:"+rig.session)
			comment := rig.personComment(t, rig.Issue, "The shard is back.")
			rig.runOutbox(t, "the outbox to publish the comment", everyIntentTried)
			event := apitest.CommentEventID(t, rig.Database, comment.id)
			apitest.Unmark(t, rig.Database, event)
			rig.rebase(t)
			rig.requireListed(t, rig.session, comment, false)
			rig.CatchUpAnswers(t)
			if rows := rig.Count(t, `select count(*) from event_recipients where event_id = $1 and addressee = $2`, event, rig.session); rows == 0 {
				t.Fatalf("the catch-up pass recorded no row of %s for the published event of comment %s", rig.session, comment.id)
			}
			rig.checkListing(t, "the catch-up pass", comment, true)
		}},
		{name: "the outbox's adoption of an older build's attempt", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			post := rig.Mention(t)
			apitest.AsAnOlderBuildsAttempts(t, rig.Database, post.id, apitest.OldBuildAge)
			rig.rebase(t)
			rig.listener.answerSends(rig.session, sendUnreachable)
			rig.runOutbox(t, "the outbox to adopt the attempt and back off", func() (string, bool) {
				tried := rig.Count(t, `select count(*) from delivery_intents where post_id = $1 and attempt_count > 0`, post.id)
				return fmt.Sprintf("%d adopted intents tried", tried), tried == 1
			})
			rig.requireAttempts(t, post.id, model.DeliveryStatePending)
			rig.checkListing(t, "the outbox's adoption", post, false)
			rig.listener.answerSends(rig.session, sendTaken)
			rig.runOutbox(t, "the relay to send the adopted attempt", rig.settled(t, post.id))
			rig.requireAttempts(t, post.id, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement of the adopted attempt", post, true)
		}},
		{name: "the delivery sweep's settlement of a superseded mention", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			post := rig.Mention(t)
			rig.Check(t, "the comment's own write")
			rig.retry(t, post, "steer")
			rig.Check(t, "the Retry")
			apitest.AsAnOlderBuildsAttempt(t, rig.Database, post.id, 1, 0)
			rig.rebase(t)
			testserver.RelaySeededIntents(t, rig.Served, rig.Database, post.id)
			rig.requireAttempts(t, post.id, model.DeliveryStatePending, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement of the Retry's attempt", post, true)
			if err := api.ServerSettleOwedDeliveriesForTest(rig.Served, context.Background()); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": "+conversations.PossiblySentSupersededTextForTest, model.DeliveryStateSent)
			rig.checkListing(t, "the sweep's settlement of the superseded attempt", post, true)
		}},
		{name: "the delivery sweep's settlement of an undeliverable mention", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.Route(t, "session:"+rig.session)
			post := rig.Mention(t)
			rig.Check(t, "the comment's own write")
			apitest.AsAnOlderBuildsAttempts(t, rig.Database, post.id, apitest.OldBuildAge)
			apitest.SeedExec(t, rig.Database, "take the comment's mention away, as an older build's data can", `delete from comment_mentions where comment_id = $1`, post.id)
			rig.rebase(t)
			if err := api.ServerSettleOwedDeliveriesForTest(rig.Served, context.Background()); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": "+conversations.UndeliverableMentionGoneForTest)
			rig.Check(t, "the sweep's settlement of the undeliverable attempt")
		}},
		{name: "a comment whose event commits with an older created_at than a later message's intent", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.Route(t, "session:"+rig.session)
			rig.Check(t, "the issue's route to the session")
			ctx := context.Background()
			holder, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder of the issue's owner lock: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(rig.Issue)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{"body": "The index is in."}, "alice")
			written := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				recorder := httptest.NewRecorder()
				rig.Handler.ServeHTTP(recorder, request)
				written <- recorder
			}()
			if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, rig.Database, "the comment's write", written); answered {
				t.Fatalf("the comment's write answered %d %s while its issue's owner lock was held", early.Code, early.Body.String())
			}
			message := rig.DirectMessage(t, "Please look at the shard.", "btw")
			rig.Check(t, "a message whose intent commits while the comment's write waits")
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let go of the issue's owner lock: %v", err)
			}
			response := testwait.Receive(t, "the comment's write", written)
			if response.Code != http.StatusCreated {
				t.Fatalf("the comment's write: status=%d body=%s", response.Code, response.Body.String())
			}
			comment := writersPost{kind: model.SessionAnswerKindComment, id: apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID}
			if older := rig.Count(t, `
				select count(*) from events e, delivery_intents i
				where e.type = 'comment.created' and e.payload->>'id' = $1 and i.post_id = $2::uuid
				  and e.created_at < i.created_at and e.id > i.event_id
			`, comment.id, message.id); older != 1 {
				t.Fatal("the comment's event does not follow the message's intent with an older created_at")
			}
			rig.checkListing(t, "the comment's commit, older than the message's intent", comment, true)
		}},
		{name: "two sessions answering each other's pending messages on two issues at once", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{{session: crossedFirst}, {session: crossedSecond}}})
			ctx := context.Background()
			toFirst := rig.titledMessage(t, rig.Issue, crossedSecond, crossedFirst)
			toSecond := rig.titledMessage(t, rig.newIssue(t, "Answers across issues"), crossedFirst, crossedSecond)
			rig.Check(t, "each session's message to the other")
			waiting := func() int {
				return rig.Count(t, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`)
			}
			holder, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds %s's title row: %v", crossedFirst, err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			var held string
			if err := holder.QueryRow(ctx, `select session_id from session_titles where session_id = $1 for update`, crossedFirst).Scan(&held); err != nil {
				t.Fatalf("hold %s's title row: %v", crossedFirst, err)
			}
			firstReply := rig.startTitledReply(t, toFirst, crossedFirst)
			testwait.Until(t, "the first reply's commit to wait on its replier's title row", func() (int, bool) {
				waiters := waiting()
				return waiters, waiters >= 1
			})
			secondReply := rig.startTitledReply(t, toSecond, crossedSecond)
			var secondAnswer *httptest.ResponseRecorder
			testwait.Until(t, "the second reply to commit, or to wait for its issue's turn behind the first", func() (int, bool) {
				select {
				case secondAnswer = <-secondReply:
					return 0, true
				default:
				}
				waiters := waiting() + rig.Database.Pool.WritersInMemoryForTest()
				return waiters, waiters >= 2
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let go of %s's title row: %v", crossedFirst, err)
			}
			requireReplied(t, crossedFirst, testwait.Receive(t, "the first reply", firstReply))
			if secondAnswer == nil {
				secondAnswer = testwait.Receive(t, "the second reply", secondReply)
			}
			requireReplied(t, crossedSecond, secondAnswer)
			rig.Check(t, "both replies")
		}},
		{name: "two sessions answering each other's pending messages on one issue at once", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{{session: crossedFirst}, {session: crossedSecond}}})
			toFirst := rig.titledMessage(t, rig.Issue, crossedSecond, crossedFirst)
			toSecond := rig.titledMessage(t, rig.Issue, crossedFirst, crossedSecond)
			rig.Check(t, "each session's message to the other")
			firstReply, secondReply := rig.startTitledReply(t, toFirst, crossedFirst), rig.startTitledReply(t, toSecond, crossedSecond)
			requireReplied(t, crossedFirst, testwait.Receive(t, "the first reply", firstReply))
			requireReplied(t, crossedSecond, testwait.Receive(t, "the second reply", secondReply))
			rig.Check(t, "both replies")
		}},
		{name: "a role copy the listener kept, and the end of its keep", run: func(t *testing.T) {
			_, natsURL := testnats.Start(t)
			client, err := envoybustest.ConnectOwningStream([]string{natsURL})
			if err != nil {
				t.Fatalf("connect the bus client: %v", err)
			}
			testcleanup.Add(t, func() { envoybustest.Close(t, client) })
			listener := apitest.NewKeepingListener(t, client)
			rig := newWritersRig(t, writersRigOptions{envoyURL: listener.URL})
			notices := apitest.NewNoticeHub(rig.Database)
			wake := notices.Hub.Wake(events.EventsChannel)
			notices.Run(t)
			ctx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				outbox.New(rig.outboxFor(client, wake)).Run(ctx)
			}()
			testcleanup.Add(t, func() {
				cancel()
				<-stopped
			})
			rig.Route(t, "session:"+rig.session)
			rig.Check(t, "the issue's route to the session")
			role := legionclaim.RoleToken("ans", rig.Issue, "reviewer")
			comment := writersPost{kind: model.SessionAnswerKindComment, id: rig.Post(t, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{
				"body": "Review this change.", "mentions": []map[string]any{{"target": "role:" + role}},
			}, "alice")}
			testwait.Until(t, "the relay to settle the role mention kept", rig.settled(t, comment.id))
			rig.requireAttempts(t, comment.id, model.DeliveryStateQueued)
			rig.checkListing(t, "the relay's kept settlement", comment, true)
			copies := listener.Copies()
			if len(copies) != 1 {
				t.Fatalf("the listener kept %d copies of the mention, want one", len(copies))
			}
			var item contracts.Envelope
			if err := json.Unmarshal(copies[0].Data, &item); err != nil {
				t.Fatalf("decode the kept copy: %v", err)
			}
			if err := client.PublishKeptCopyExpiry(testwait.Context(t), envoybustest.KeptCopyExpiry{
				EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
				Attempt:   envoybustest.KeptCopyAttempt(copies[0].MsgID, item.DedupeKey, role),
				DedupeKey: item.DedupeKey, Sequence: copies[0].Sequence,
				KeptAt: copies[0].Time.UnixMilli(), DroppedAt: copies[0].Time.Add(time.Hour).UnixMilli(),
			}); err != nil {
				t.Fatalf("store the expiry notice of the kept copy: %v", err)
			}
			// The notice wakes no outbox: without a wake the next read of the expiries is up to 30 s away.
			notices.Hub.Signal(events.EventsChannel)
			testwait.Until(t, "the outbox to settle the kept attempt failed at its copy's expiry", func() (string, bool) {
				attempts := rig.attempts(t, comment.id)
				return strings.Join(attempts, ", "), len(attempts) == 1 && strings.HasPrefix(attempts[0], model.DeliveryStateFailed)
			})
			if comments := apitest.UndeliveredComments(t, rig.Database); len(comments) != 1 || !strings.Contains(comments[0], comment.id) {
				t.Fatalf("the kept attempt ended with the comments %q, want one about comment %s", comments, comment.id)
			}
			rig.checkListing(t, "the keep's expiry", comment, true)
		}},
	}
}

// Each writer that can change a session's answers list in this build - a post's own write, the
// relay's settlements, a Retry, the session's error, reply, acceptance and withdrawal, a
// successor's reply, the delivery sweep, the outbox's lookup path and adoption, the kept role
// copy's expiry and the catch-up pass - driven through its real route or pass, keeps three
// invariants after each step, for every session the step addresses, as a client
// reads them: one that takes a full read once and then only after reads, each from the cursor of
// the one before. I1: the client's list after an after read is its list before it with the changed
// items put in and the removed ones taken out, a delete of a key it does not hold being no change;
// each removed item is one the list as of the read's cursor held from no window's start; and that
// list holds each item a full read then lists, as rendered, and beyond them only items from before
// that read's since, which an after read named changed over its 7 days or which aged out with no
// event. I2: a second after read with no write between names nothing, the catch-up pass run between
// the two after reads, after the read that answered the cursor. Where the pass had not passed an
// event when the cursor was answered - a lookup path's event, at the step that publishes it - the
// second after read may name the event's item again, as the list holds it and with nothing
// removed, and the third names nothing. An older build's event whose copy reached the session's
// subject while it owes others holds every cursor's Unsettled until it is published, so until
// then each after read may name its item again in the same way; once it is published the reads go
// quiet as above. I3: after a step that leaves nothing in flight (nothingInFlight), the list List
// reads as the current state decides it, a read with max_chars, holds the items of the full read's
// list as of its horizon (ListAsOf), from the same since, each rendered the same. A row that stands
// in for an older build's data (an unmarked event, an attempt with no intent) takes a fresh full
// read after that setup, since the setup is no writer of this build, and so does a row that changes
// its readers. The relay's settlements and the changes of an attempt have a test of their own, below.
func TestEveryWriterOfASessionsAnswersKeepsItsAfterReadsWhole(t *testing.T) {
	t.Parallel()
	seed := newWritersIssueSeed(t)
	auditSeedCurrentLists(t, seed)
	eachWriterKeepsAfterReadsWhole(t, slices.Concat(seed.directMessageRows(), seed.otherWriterRows()))
}

// TestEveryWriterOfASessionsAnswersKeepsItsAfterReadsWholeWhenAnAttemptChanges holds the
// relay's settlements and each later change of an attempt to the same three invariants.
func TestEveryWriterOfASessionsAnswersKeepsItsAfterReadsWholeWhenAnAttemptChanges(t *testing.T) {
	t.Parallel()
	seed := newWritersIssueSeed(t)
	auditSeedCurrentLists(t, seed)
	eachWriterKeepsAfterReadsWhole(t, slices.Concat(seed.relaySettlementRows(), seed.attemptChangeRows()))
}

func eachWriterKeepsAfterReadsWhole(t *testing.T, rows []answersWriterRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func auditSeedCurrentLists(t *testing.T, seed writersIssueSeed) {
	t.Helper()
	for _, arm := range []struct {
		name string
		seed writersIssueSeed
	}{{"original", writersIssueSeed{}}, {"seeded", seed}} {
		rig := arm.seed.newRig(t, writersRigOptions{})
		rig.publishEveryEvent(t, "the audit fixture's initial events to publish")
		rig.CatchUpAnswers(t)
		rig.auditQuietLists(t, arm.name, "initial", writersPost{})

		rig.listener.answerSends(rig.session, sendTaken)
		message := rig.DirectMessage(t, "Please look at the shard.", "btw")
		rig.requireAttempts(t, message.id, model.DeliveryStatePending)
		rig.runOutbox(t, "the audit fixture's direct attempt to settle", rig.settled(t, message.id))
		rig.requireAttempts(t, message.id, model.DeliveryStateSent)
		rig.publishEveryEvent(t, "the audit fixture's direct message to publish")
		rig.CatchUpAnswers(t)
		rig.auditQuietLists(t, arm.name, "published-message", message)
	}
}

func (rig *writersRig) auditQuietLists(t *testing.T, arm, phase string, message writersPost) {
	t.Helper()
	if !rig.nothingInFlight(t) || len(rig.readers) != 2 {
		t.Fatalf("%s fixture %s: expected two readers and no work in flight", arm, phase)
	}
	for _, reader := range rig.readers {
		full := rig.fullRead(t, reader)
		want := 0
		if phase == "published-message" && reader.session == rig.session {
			want = 1
			if _, ok := full.items[model.SessionAnswerRef{Kind: message.kind, ID: message.id}]; !ok {
				t.Fatalf("%s fixture %s: %s has no direct message", arm, phase, reader)
			}
		}
		if len(full.items) != want {
			t.Fatalf("%s fixture %s: %s saw %d items, want %d", arm, phase, reader, len(full.items), want)
		}
		rig.requireListAgrees(t, phase, reader, full)
		t.Logf("answers-fixture-quiet arm=%s phase=%s reader=%q items=%d", arm, phase, reader.String(), len(full.items))
	}
}

type writersFixtureRelation struct {
	name, kind, settings, values string
}

func writersFixtureRows(ctx context.Context, database *store.Store) ([]writersFixtureRelation, error) {
	rows, err := database.Pool.Query(ctx, `
		select quote_ident(n.nspname) || '.' || quote_ident(c.relname), c.relkind::text,
		       coalesce((to_jsonb(s) - 'seqrelid')::text, '')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_sequence s on s.seqrelid = c.oid
		where n.nspname not like 'pg\_%' escape '\' and n.nspname <> 'information_schema'
		  and c.relkind in ('r', 'm', 'S')
		order by n.nspname, c.relname`)
	if err != nil {
		return nil, err
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writersFixtureRelation, error) {
		var relation writersFixtureRelation
		err := row.Scan(&relation.name, &relation.kind, &relation.settings)
		return relation, err
	})
	if err != nil {
		return nil, err
	}
	if len(relations) == 0 {
		return nil, fmt.Errorf("the session-answer fixture has no tables or sequences")
	}
	var batch pgx.Batch
	for i := range relations {
		relation := &relations[i]
		if relation.kind == "S" {
			batch.Queue("select jsonb_build_array(last_value, is_called)::text from " + relation.name).
				QueryRow(func(row pgx.Row) error { return row.Scan(&relation.values) })
			continue
		}
		batch.Queue(`select coalesce(string_agg(encode(value, 'hex'), ',' order by value), '')
			from (select record_send(held.*) as value from only ` + relation.name + ` held) values_in_order`).
			QueryRow(func(row pgx.Row) error { return row.Scan(&relation.values) })
	}
	if err := database.Pool.SendBatch(ctx, &batch).Close(); err != nil {
		return nil, err
	}
	return relations, nil
}

func checkWritersFixtureRows(ctx context.Context, database *store.Store, want []writersFixtureRelation) error {
	got, err := writersFixtureRows(ctx, database)
	if err != nil {
		return err
	}
	if len(got) != len(want) {
		return fmt.Errorf("got %d relations, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			return fmt.Errorf("relation %s differs from the route fixture's %s", got[i].name, want[i].name)
		}
	}
	return nil
}
