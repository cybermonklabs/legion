package api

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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
	server := httptest.NewServer(http.HandlerFunc(listener.serve))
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

func (l *writersListener) replace(previous, successor string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.successors[previous] = append(l.successors[previous], successor)
}

func (l *writersListener) advertise(session string, capabilities ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.capabilities[session] = capabilities
}

func (l *writersListener) serve(w http.ResponseWriter, r *http.Request) {
	row := func(id string) map[string]any {
		l.mu.Lock()
		capabilities, narrowed := l.capabilities[id]
		l.mu.Unlock()
		if !narrowed {
			capabilities = []string{"aside", "btw", "steer"}
		}
		return liveRow(id, fakeSession{title: "Title of " + id, capabilities: capabilities})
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
			answer["state"], answer["last_seen"] = envoy.SendStateStopped, stoppedLastSeen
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
}

type writersRig struct {
	*answersFixture
	listener *writersListener
	clock    clock.Clock
	session  string
	document string
	readers  []answersReader
	read     map[answersReader]answersRead
}

type writersPost struct {
	kind, id string
}

func newWritersRig(t *testing.T, options writersRigOptions) *writersRig {
	t.Helper()
	rig := &writersRig{
		clock: cmp.Or[clock.Clock](options.clock, clock.Real()), session: cmp.Or(options.session, answersSession),
		readers: options.readers, read: map[answersReader]answersRead{},
	}
	if rig.readers == nil {
		rig.readers = []answersReader{{session: rig.session}, {session: answersOther}}
	}
	envoyURL := options.envoyURL
	if envoyURL == "" {
		rig.listener = newWritersListener(t, rig.session, answersOther)
		envoyURL = rig.listener.url
	}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: envoyURL, envoyTimeout: pastTheRun, clock: options.clock, agentStream: options.agentStream,
	})
	const title = "Session answers"
	issue := createInteractionIssue(t, handler, "ANS", title, "The issue's spec.")
	rig.answersFixture = &answersFixture{handler: handler, database: database, deps: deps, served: served, issue: issue.Key, title: title}
	rig.document = issue.PrimaryArtifactID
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

func (rig *writersRig) fullRead(t *testing.T, reader answersReader) answersRead {
	t.Helper()
	query := url.Values{}
	if reader.commandOutcomes {
		query.Set("command_outcomes", "true")
	}
	if reader.sinceAgo != 0 {
		query.Set("since", rig.clock.Now().Add(-reader.sinceAgo).UTC().Format(time.RFC3339Nano))
	}
	if reader.sinceAt != "" {
		query.Set("since", reader.sinceAt)
	}
	encoded := query.Encode()
	if encoded != "" {
		encoded = "?" + encoded
	}
	response := rig.answersRead(t, reader.session, encoded)
	if response.Code != http.StatusOK {
		t.Fatalf("the full read of %s: status=%d body=%s", reader, response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		Items  []json.RawMessage `json:"items"`
		Cursor string            `json:"cursor"`
	}](t, response)
	if body.Cursor == "" {
		t.Fatalf("the full read of %s carries no cursor: %s", reader, response.Body.String())
	}
	return answersRead{items: itemsByRef(t, "the full read of "+reader.String(), body.Items), cursor: body.Cursor}
}

func (rig *writersRig) afterRead(t *testing.T, reader answersReader, cursor string) answersChange {
	t.Helper()
	query := "?after=" + url.QueryEscape(cursor)
	if reader.commandOutcomes {
		query += "&command_outcomes=true"
	}
	response := rig.answersRead(t, reader.session, query)
	if response.Code != http.StatusOK {
		t.Fatalf("the after read of %s from %s: status=%d body=%s", reader, cursor, response.Code, response.Body.String())
	}
	body := decodeBody[struct {
		Cursor  string                   `json:"cursor"`
		Changed []json.RawMessage        `json:"changed"`
		Removed []model.SessionAnswerRef `json:"removed"`
	}](t, response)
	return answersChange{changed: itemsByRef(t, "the after read of "+reader.String(), body.Changed), removed: body.Removed, cursor: body.Cursor}
}

func (rig *writersRig) rebase(t *testing.T) {
	t.Helper()
	for _, reader := range rig.readers {
		rig.read[reader] = rig.fullRead(t, reader)
	}
}

func (rig *writersRig) check(t *testing.T, step string) {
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
	cursors := make(map[answersReader]string, len(rig.readers))
	for _, reader := range rig.readers {
		before := rig.read[reader]
		change := rig.afterRead(t, reader, before.cursor)
		full := rig.fullRead(t, reader)
		rebuilt := maps.Clone(before.items)
		for _, ref := range change.removed {
			if _, held := before.items[ref]; !held {
				t.Errorf("I1 fails at %q for %s: the after read names %s %s removed, which the previous list %s does not hold",
					step, reader, ref.Kind, ref.ID, describeItems(before.items))
			}
			delete(rebuilt, ref)
		}
		maps.Copy(rebuilt, change.changed)
		if !maps.EqualFunc(rebuilt, full.items, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
			t.Errorf("I1 fails at %q for %s: the after read from the previous cursor names changed %s and removed %v, "+
				"which makes the previous list %s into %s; the full list is %s",
				step, reader, describeItems(change.changed), change.removed, describeItems(before.items),
				describeItems(rebuilt), describeItems(full.items))
		}
		rig.read[reader] = full
		cursors[reader] = change.cursor
	}
	rig.catchUpAnswers(t)
	for _, reader := range rig.readers {
		again := rig.afterRead(t, reader, cursors[reader])
		if repeats == namesNothing {
			if len(again.changed) != 0 || len(again.removed) != 0 {
				t.Errorf("I2 fails at %q for %s: the second after read, with no write between it and the first and the catch-up pass "+
					"caught up before it, names changed %s and removed %v; want nothing", step, reader, describeItems(again.changed), again.removed)
			}
			continue
		}
		rig.requireRepeat(t, step, "second", reader, again)
		rig.catchUpAnswers(t)
		third := rig.afterRead(t, reader, again.cursor)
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
	rig.check(t, step)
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

func (rig *writersRig) runOutbox(t *testing.T, what string, done func() (string, bool)) {
	t.Helper()
	rig.runOutboxThrough(t, what, acceptingPublisher{}, true, done)
}

func (rig *writersRig) publishEveryEvent(t *testing.T, what string) {
	t.Helper()
	rig.runOutbox(t, what, func() (string, bool) {
		unpublished := rig.count(t, `select count(*) from events where published_at is null`)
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
			Store: rig.database, Publisher: publisher, Broker: rig.deps.Events, Listen: rig.database.Pool.Listener,
			RoleClaims: unclaimedRoles{}, Sessions: unclaimedRoles{}, Intents: rig.served.background().RelayIntent,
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
		left, settled := rig.quiet(t)
		return reading + "; " + left, finished && settled
	})
}

type failingPublisher struct{ acceptingPublisher }

func (p failingPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (failingPublisher) PublishAsync(contracts.Envelope) <-chan error { return failedPublish() }

func (failingPublisher) Request(string, contracts.Envelope, bus.RequestOptions) <-chan error {
	return failedPublish()
}

func (failingPublisher) PublishStoredAsync(string, contracts.Envelope, string) <-chan error {
	return failedPublish()
}

func failedPublish() <-chan error {
	failed := make(chan error, 1)
	failed <- errors.New("the stream answered that its storage is full")
	return failed
}

type partialPublisher struct {
	acceptingPublisher
	subject string
}

func (p partialPublisher) WindowUntil(func() time.Time) bus.Sender { return p }

func (p partialPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.publish(item.Topic)
}

func (p partialPublisher) Request(subject string, _ contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return p.publish(subject)
}

func (p partialPublisher) PublishStoredAsync(subject string, _ contracts.Envelope, _ string) <-chan error {
	return p.publish(subject)
}

func (p partialPublisher) publish(subject string) <-chan error {
	if subject != p.subject {
		return failedPublish()
	}
	published := make(chan error, 1)
	published <- nil
	return published
}

func (rig *writersRig) quiet(t *testing.T) (string, bool) {
	t.Helper()
	var unpublished, untried int
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from events e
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
	rows, err := rig.database.Pool.Query(context.Background(), `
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

func (rig *writersRig) post(t *testing.T, path string, body map[string]any, actor string) string {
	t.Helper()
	return rig.write(t, http.MethodPost, path, body, actor)
}

func (rig *writersRig) mention(t *testing.T) writersPost {
	t.Helper()
	return writersPost{kind: model.SessionAnswerKindComment, id: rig.post(t, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
		"body": "Please look at the queue.", "mentions": []map[string]any{{"target": "session:" + rig.session}},
	}, "alice")}
}

func (rig *writersRig) personComment(t *testing.T, issue, body string) writersPost {
	t.Helper()
	return writersPost{kind: model.SessionAnswerKindComment, id: rig.post(t, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")}
}

func (rig *writersRig) issueMessage(t *testing.T) writersPost {
	t.Helper()
	return writersPost{kind: model.SessionAnswerKindMessage, id: rig.post(t, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{
		"body": "Please look at the pool.", "target": "session:" + rig.session, "delivery": "btw",
	}, "alice")}
}

func (rig *writersRig) directMessage(t *testing.T, body, delivery string) writersPost {
	t.Helper()
	return writersPost{kind: model.SessionAnswerKindMessage, id: rig.post(t, "/api/v1/agents/"+rig.session+"/messages", map[string]any{
		"body": body, "delivery": delivery,
	}, "alice")}
}

func (rig *writersRig) broadcastCopy(t *testing.T) writersPost {
	t.Helper()
	response := postBroadcast(t, rig.handler, map[string]any{
		"body": "Report your status.", "delivery": "btw", "session_ids": []string{rig.session, answersOther},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, recipient := range decodeBody[broadcastResponse](t, response).Recipients {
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
		post = rig.issueMessage(t)
	} else {
		post = rig.mention(t)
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
	body["actor"] = answersActor(session)
	if _, named := body["target"]; !named && post.kind == model.SessionAnswerKindComment {
		body["target"] = "session:" + rig.session
	}
	response := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/"+post.kind+"s/"+post.id+"/reply", body)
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
	rig.post(t, "/api/v1/"+post.kind+"s/"+post.id+"/deliveries", map[string]any{"delivery": delivery}, "alice")
}

func (rig *writersRig) remove(t *testing.T, post writersPost) {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/"+post.kind+"s/"+post.id, nil, "alice")
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("delete %s %s: status=%d body=%s", post.kind, post.id, response.Code, response.Body.String())
	}
}

func (rig *writersRig) accept(t *testing.T, post writersPost) {
	t.Helper()
	if response := acceptDelivery(t, rig.handler, post.id, 1, rig.session); response.Code != http.StatusOK {
		t.Fatalf("%s accepts message %s: status=%d body=%s", rig.session, post.id, response.Code, response.Body.String())
	}
}

func (rig *writersRig) newIssue(t *testing.T, title string) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "ANS", "title": title, "spec": "The issue's spec.",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func (f *answersFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.database.Pool.QueryRow(context.Background(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", query, err)
	}
	return count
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
	rig.post(t, "/api/v1/artifacts/"+rig.document+"/edits", map[string]any{"ops": []map[string]string{op}}, actor)
}

func (rig *writersRig) sessionAskBlock(t *testing.T) string {
	t.Helper()
	rig.editDocument(t, rig.session, map[string]string{"op": "insert", "after": "end", "markdown": transportAsk})
	awaitIndexedAskBlock(t, rig.handler, rig.document, "decision", "Which transport?")
	return blockAskID(t, rig.handler, rig.issue, "decision")
}

func (rig *writersRig) answerBlock(t *testing.T, askID string) model.Ask {
	t.Helper()
	read := readBlockAsk(t, rig.handler, askID)
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"REST"}, "expected_edited_at": read.EditedAt,
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("answer block ask %s: status=%d body=%s", askID, response.Code, response.Body.String())
	}
	return readBlockAsk(t, rig.handler, askID)
}

func (rig *writersRig) restoreBlock(t *testing.T, askID string) model.Ask {
	t.Helper()
	rig.editDocument(t, "alice", map[string]string{"op": "insert", "after": "end", "markdown": transportAsk})
	settleDocument(t, rig.handler, rig.document, rig.issue, "after-restore")
	ask := readBlockAsk(t, rig.handler, askID)
	if ask.State != "answered" || ask.Answer == nil {
		t.Fatalf("the returned block's ask %s is %q with answer %+v, want its answer restored", askID, ask.State, ask.Answer)
	}
	return ask
}

type answersWriterRow struct {
	name string
	run  func(t *testing.T)
}

func relaySettlementRows() []answersWriterRow {
	outcomes := []struct {
		mode, state string
	}{{sendTaken, model.DeliveryStateSent}, {sendStored, model.DeliveryStateQueued}, {sendRefused, model.DeliveryStateFailed}}
	posts := []struct {
		name  string
		write func(t *testing.T, rig *writersRig) writersPost
	}{
		{"a comment's mention", func(t *testing.T, rig *writersRig) writersPost { return rig.mention(t) }},
		{"an edit that adds a mention", func(t *testing.T, rig *writersRig) writersPost {
			comment := rig.personComment(t, rig.issue, "The pool needs a resize.")
			rig.check(t, "the comment's create, with no mention")
			rig.write(t, http.MethodPatch, "/api/v1/comments/"+comment.id, map[string]any{
				"body": "The pool needs a resize, [session](dispatch://agent/" + rig.session + ").",
			}, "alice")
			return comment
		}},
		{"a direct message", func(t *testing.T, rig *writersRig) writersPost {
			return rig.directMessage(t, "Please look at the shard.", "btw")
		}},
		{"an issue message", func(t *testing.T, rig *writersRig) writersPost { return rig.issueMessage(t) }},
		{"a broadcast's copy", func(t *testing.T, rig *writersRig) writersPost { return rig.broadcastCopy(t) }},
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

func perKindRows(name string, run func(t *testing.T, rig *writersRig, kind string)) []answersWriterRow {
	var rows []answersWriterRow
	for _, kind := range []string{model.SessionAnswerKindComment, model.SessionAnswerKindMessage} {
		rows = append(rows, answersWriterRow{name: name + ", " + kind, run: func(t *testing.T) {
			run(t, newWritersRig(t, writersRigOptions{}), kind)
		}})
	}
	return rows
}

func attemptChangeRows() []answersWriterRow {
	var rows []answersWriterRow
	rows = append(rows, perKindRows("the deletion of a post whose delivery is pending, then the relay", func(t *testing.T, rig *writersRig, kind string) {
		post := rig.pendingPost(t, kind)
		rig.check(t, "the post's own write")
		rig.remove(t, post)
		rig.check(t, "the post's deletion")
		rig.runOutbox(t, "the relay to settle the deleted post's attempt", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.check(t, "the relay's settlement of the deleted post")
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
		rig.check(t, "the Retry while the post's own attempt is pending")
		rig.runOutbox(t, "the relay to settle both attempts", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": "+map[string]string{
			model.SessionAnswerKindComment: mentionSupersededError, model.SessionAnswerKindMessage: supersededByModeChangeText,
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
		rig.listener.replace(rig.session, answersOther)
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.replyTo(t, post, rig.session, sessionError)
		rig.requireAttempts(t, post.id, model.DeliveryStateFailed)
		rig.checkListing(t, "the session's error callback", post, false)
		rig.replyTo(t, post, answersOther, sessionReply)
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the successor's reply, failed to sent", post, true)
		rig.runOutbox(t, "the relay to settle the intent of the answered attempt", everyIntentTried)
		rig.checkListing(t, "the relay, finding the attempt already settled", post, true)
	})...)
	rows = append(rows, perKindRows("the successor's reply to the session's sent attempt", func(t *testing.T, rig *writersRig, kind string) {
		rig.listener.replace(rig.session, answersOther)
		post := rig.pendingPost(t, kind)
		rig.checkListing(t, "the post's own write", post, true)
		rig.runOutbox(t, "the relay to send the post", rig.settled(t, post.id))
		rig.requireAttempts(t, post.id, model.DeliveryStateSent)
		rig.checkListing(t, "the relay's sent settlement", post, true)
		rig.replyTo(t, post, answersOther, sessionReply)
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
	return []answersReader{{session: session}, {session: session, commandOutcomes: true}, {session: answersOther}}
}

func (rig *writersRig) outboxFor(client *bus.Client) outbox.Deps {
	holders := roles.NewBuckets(client, roles.Windows{})
	return outbox.Deps{
		Store: rig.database, Publisher: client, Broker: rig.deps.Events, Listen: rig.database.Pool.Listener,
		RoleClaims: holders, Sessions: holders, KeptLanes: client, Intents: rig.served.background().RelayIntent,
	}
}

func otherWriterRows() []answersWriterRow {
	return []answersWriterRow{
		{name: "the relay's 24-hour stop, on the clock the relay reads", run: func(t *testing.T) {
			fake := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			rig := newWritersRig(t, writersRigOptions{clock: fake})
			rig.listener.answerSends(rig.session, sendUnreachable)
			mention, message := rig.mention(t), rig.directMessage(t, "Please look at the shard.", "btw")
			rig.check(t, "the posts' own writes")
			rig.runOutbox(t, "the relay to try both posts and back off", func() (string, bool) {
				tried := rig.count(t, `select count(*) from delivery_intents where post_id = any($1::uuid[]) and attempt_count > 0 and state = 'pending'`,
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
			rig.check(t, "the message's own write")
			rig.runOutbox(t, "the relay to try the message and back off", everyIntentTried)
			if pinned := rig.count(t, `select count(*) from message_deliveries where message_id = $1 and attempt = 1 and session_id = $2`,
				post.id, rig.session); pinned != 1 {
				t.Fatalf("the relay's retryable failure left attempt 1 of %s naming no session; its attempts are %q", post.id, rig.attempts(t, post.id))
			}
			seedExec(t, rig.database, "let the claim of the stopped relay's attempt lapse",
				`update message_deliveries set claimed_at = now() - interval '5 minutes' where message_id = $1 and attempt = 1`, post.id)
			rig.checkListing(t, "the relay's retryable failure, which strands the attempt", post, true)
			rig.listener.answerSends(rig.session, sendTaken)
			rig.retry(t, post, "aside")
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": "+supersededByModeChangeText, model.DeliveryStatePending)
			rig.checkListing(t, "the Retry in another mode", post, false)
			rig.runOutbox(t, "the relay to send the Retry's attempt", rig.settled(t, post.id))
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement of the Retry's attempt", post, true)
		}},
		{name: "the acceptance callback on a pending command", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(answersSession)})
			command := rig.directMessage(t, "/cost", "steer")
			rig.checkListing(t, "a person's command to the session", command, false)
			rig.accept(t, command)
			rig.checkListing(t, "the session's acceptance of its pending attempt", command, false)
			rig.runOutbox(t, "the relay to settle the accepted command", rig.settled(t, command.id))
			rig.checkListing(t, "the relay's settlement of the accepted command", command, true)
		}},
		{name: "acceptance, then the session's failure", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(answersSession)})
			recorded, plain := rig.directMessage(t, "/cost", "steer"), rig.directMessage(t, "/context", "aside")
			rig.runOutbox(t, "the relay to send both commands", rig.settled(t, recorded.id, plain.id))
			rig.check(t, "the relay's sent settlements")
			rig.accept(t, recorded)
			rig.check(t, "the acceptance of the first command")
			rig.replyTo(t, recorded, rig.session, map[string]any{"error": "Canceled before handoff.", "command_outcome": "not_sent"})
			rig.requireAttempts(t, recorded.id, model.DeliveryStateFailed)
			rig.check(t, "the session's failure of the accepted command, with its outcome")
			rig.accept(t, plain)
			rig.check(t, "the acceptance of the second command")
			rig.replyTo(t, plain, rig.session, sessionError)
			rig.requireAttempts(t, plain.id, model.DeliveryStateFailed)
			rig.check(t, "the session's failure of the accepted command, with no outcome")
		}},
		{name: "the session's withdrawal of a command", run: func(t *testing.T) {
			stream := agentstream.NewMemory()
			session := uuid.NewString()
			rig := newWritersRig(t, writersRigOptions{agentStream: stream, session: session, readers: commandReaders(session)})
			command := rig.directMessage(t, "/cost", "steer")
			rig.runOutbox(t, "the relay to send the command", rig.settled(t, command.id))
			rig.check(t, "the relay's sent settlement")
			rig.accept(t, command)
			rig.check(t, "the session's acceptance")
			stream.SetInterrupt(session, agentstream.Frame(`{"v":1,"outcome":"stopped","withdrawn":["`+command.id+`"]}`))
			if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/agents/"+session+"/interrupts",
				agentInterruptInput{TurnID: "turn"}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("stop %s: status=%d body=%s", session, response.Code, response.Body.String())
			}
			if withdrawn := rig.count(t, `select count(*) from message_deliveries where message_id = $1 and withdrawn_at is not null`, command.id); withdrawn != 1 {
				t.Fatalf("the stop withdrew %d attempts of %s, want its one", withdrawn, command.id)
			}
			rig.check(t, "the session's withdrawal")
		}},
		{name: "a person's reply to the session's message", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			root := rig.post(t, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{"body": "The deploy is blocked on review."}, rig.session)
			rig.check(t, "the session's own message")
			reply := writersPost{kind: model.SessionAnswerKindMessage, id: rig.post(t, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{
				"body": "I will review it now.", "in_reply_to": root,
			}, "alice")}
			rig.checkListing(t, "the person's reply", reply, true)
			rig.runOutbox(t, "the outbox to publish the reply", everyIntentTried)
			rig.checkListing(t, "the outbox's publish of the reply", reply, true)
		}},
		{name: "an ask's answer and its decline", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			answered := rig.ask(t, rig.session, "Which database backs the queue?")
			rig.check(t, "the session's ask")
			rig.answer(t, answered, []string{"Postgres"}, "Postgres 18.", nil)
			rig.checkListing(t, "the person's answer", writersPost{kind: model.SessionAnswerKindAnswer, id: answered}, true)
			declined := rig.ask(t, rig.session, "Which pool size?")
			rig.check(t, "the session's second ask")
			rig.decline(t, declined, nil)
			rig.check(t, "the person's decline")
			rig.runOutbox(t, "the outbox to publish the answer and the decline", everyIntentTried)
			rig.check(t, "the outbox's publish of the answer and the decline")
		}},
		{name: "a routed, a claimed and a credited comment", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.route(t, "session:"+rig.session)
			rig.check(t, "the issue's route to the session")
			routed := rig.personComment(t, rig.issue, "Please take the flaky test next.")
			rig.checkListing(t, "a comment on the routed issue", routed, true)
			claimed := rig.newIssue(t, "Claimed by the other session")
			if response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+claimed+"/claim", map[string]any{
				"actor": claimActorBody(answersOther, "Other"),
			}); response.Code != http.StatusOK {
				t.Fatalf("claim %s as %s: status=%d body=%s", claimed, answersOther, response.Code, response.Body.String())
			}
			rig.check(t, "the other session's claim")
			onClaimed := rig.personComment(t, claimed, "The claim is yours.")
			rig.check(t, "a comment on the claimed issue")
			rig.requireListed(t, answersOther, onClaimed, true)
			credited := rig.newIssue(t, "Credited to the session")
			if response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+credited+"/artifacts/spec/edits", map[string]any{
				"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line the session wrote."}},
				"summary": "The session's line", "actor": answersActor(rig.session),
			}); response.Code != http.StatusOK {
				t.Fatalf("%s writes a version of %s's spec: status=%d body=%s", rig.session, credited, response.Code, response.Body.String())
			}
			rig.check(t, "the session's version of the spec")
			onCredited := rig.personComment(t, credited, "The spec reads well.")
			rig.checkListing(t, "a comment on the issue whose spec credits the session", onCredited, true)
			rig.runOutbox(t, "the outbox to publish the comments", everyIntentTried)
			rig.check(t, "the outbox's publish of the comments")
		}},
		{name: "an older build's unmarked event, recorded by the outbox's lookup path", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.route(t, "session:"+rig.session)
			comment := rig.personComment(t, rig.issue, "The shard moved.")
			event := commentEventID(t, rig.database, comment.id)
			unmark(t, rig.database, event)
			rig.rebase(t)
			rig.requireListed(t, rig.session, comment, false)
			rig.runOutbox(t, "the outbox to publish the unmarked event", everyIntentTried)
			if rows := rig.count(t, `select count(*) from event_recipients where event_id = $1 and addressee = $2 and not at_commit`,
				event, rig.session); rows == 0 {
				t.Fatalf("the outbox recorded no row of %s for the unmarked event of comment %s", rig.session, comment.id)
			}
			rig.checkCatchUpRepeat(t, "the outbox's lookup path")
			rig.requireListed(t, rig.session, comment, true)
		}},
		{name: "an older build's unmarked event whose publish backs off having reached no session, then published", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.route(t, "session:"+rig.session)
			rig.publishEveryEvent(t, "the outbox to publish the issue's earlier events")
			comment := rig.personComment(t, rig.issue, "The shard moved back.")
			event := commentEventID(t, rig.database, comment.id)
			unmark(t, rig.database, event)
			rig.rebase(t)
			rig.requireListed(t, rig.session, comment, false)
			rig.runOutboxThrough(t, "the outbox to try the event and back it off", failingPublisher{}, false, func() (string, bool) {
				var attempts int
				var retry bool
				if err := rig.database.Pool.QueryRow(context.Background(), `
					select attempt_count, published_at is null and next_attempt_at is not null from events where id = $1
				`, event).Scan(&attempts, &retry); err != nil {
					t.Fatalf("read event %d: %v", event, err)
				}
				return fmt.Sprintf("%d attempts, retry scheduled %t", attempts, retry), attempts > 0 && retry
			})
			if rows := rig.count(t, `select count(*) from event_recipients where event_id = $1 and not at_commit`, event); rows != 0 {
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
			rig.route(t, "session:"+rig.session)
			rig.publishEveryEvent(t, "the outbox to publish the issue's earlier events")
			comment := rig.personComment(t, rig.issue, "The shard moved twice.")
			event := commentEventID(t, rig.database, comment.id)
			unmark(t, rig.database, event)
			rig.rebase(t)
			rig.requireListed(t, rig.session, comment, false)
			subject := contracts.LegacyAgentSubject(rig.session)
			rig.runOutboxThrough(t, "the outbox to publish the session's copy alone", partialPublisher{subject: subject}, false, func() (string, bool) {
				var published bool
				var destinations []string
				if err := rig.database.Pool.QueryRow(context.Background(),
					`select published_at is not null, published_destinations from events where id = $1`, event,
				).Scan(&published, &destinations); err != nil {
					t.Fatalf("read event %d: %v", event, err)
				}
				rows := rig.count(t, `select count(*) from event_recipients where event_id = $1 and addressee = $2 and not at_commit`, event, rig.session)
				return fmt.Sprintf("published %t to %v; %d rows of %s", published, destinations, rows, rig.session),
					!published && slices.Contains(destinations, subject) && rows > 0
			})
			rig.checkWith(t, "the copy that reached the session's subject", repeatsWhileUnpublished)
			rig.requireListed(t, rig.session, comment, true)
			rig.checkWith(t, "an idle read while the event owes its other copies", repeatsWhileUnpublished)
			rig.requireListed(t, rig.session, comment, true)
			rig.runOutbox(t, "the outbox to publish the event's other copies", everyIntentTried)
			if published := rig.count(t, `select count(*) from events where id = $1 and published_at is not null`, event); published != 1 {
				t.Fatalf("the event of comment %s is not published after the outbox ran", comment.id)
			}
			rig.checkCatchUpRepeat(t, "the publish of the event")
			rig.checkListing(t, "an idle read once the event is published", comment, true)
		}},
		{name: "a command to a live session that does not advertise its delivery, failed at its resolution", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: commandReaders(answersSession)})
			rig.listener.advertise(rig.session, "aside", "btw")
			command := rig.directMessage(t, "/cost", "steer")
			rig.checkListing(t, "a person's command to the session", command, false)
			rig.runOutbox(t, "the relay to fail the command at its resolution", rig.settled(t, command.id))
			rig.requireAttempts(t, command.id, model.DeliveryStateFailed)
			if failed := rig.count(t, `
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
			mention := rig.mention(t)
			message := rig.issueMessage(t)
			rig.runOutbox(t, "the relay to refuse both posts", rig.settled(t, mention.id, message.id))
			rig.requireAttempts(t, mention.id, model.DeliveryStateFailed)
			rig.requireAttempts(t, message.id, model.DeliveryStateFailed)
			rig.checkListing(t, "the two posts' writes and the relay's refusals", mention, false)
			rig.requireListed(t, rig.session, message, false)
		}},
		{name: "a role's kept copy whose first holder reports an error", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			role := legionclaim.RoleToken("ans", rig.issue, "reviewer")
			comment := writersPost{kind: model.SessionAnswerKindComment, id: rig.post(t, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
				"body": "Review this change.", "mentions": []map[string]any{{"target": "role:" + role}},
			}, "alice")}
			rig.runOutbox(t, "the relay to keep the role's copy", rig.settled(t, comment.id))
			rig.requireAttempts(t, comment.id, model.DeliveryStateQueued)
			rig.checkListing(t, "the relay's kept settlement", comment, false)
			rig.listener.holdRole(role, rig.session)
			rig.replyTo(t, comment, rig.session, map[string]any{"error": "No migration tool on this host.", "target": "role:" + role})
			if failed := rig.count(t, `
				select count(*) from comment_deliveries
				where comment_id = $1 and session_id = $2 and state = 'failed' and envelope_id is not null
			`, comment.id, rig.session); failed != 1 {
				t.Fatalf("comment %s's attempt = %q, want it pinned to %s and failed with its envelope kept", comment.id, rig.attempts(t, comment.id), rig.session)
			}
			rig.checkListing(t, "the holder's error callback on the kept copy", comment, false)
		}},
		{name: "an edit that adds a first mention to a comment older than the window", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			comment := rig.personComment(t, rig.issue, "The pool needs a resize.")
			if _, err := rig.database.Pool.Exec(context.Background(),
				`update comments set created_at = now() - interval '30 days' where id = $1`, comment.id); err != nil {
				t.Fatalf("age comment %s past the window: %v", comment.id, err)
			}
			rig.rebase(t)
			rig.listener.answerSends(rig.session, sendRefused)
			rig.write(t, http.MethodPatch, "/api/v1/comments/"+comment.id, map[string]any{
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
			release := holdEventWrite(t, rig.database)
			message := rig.issueMessage(t)
			rig.rebase(t)
			position := rig.position(t, answersReader{session: rig.session})
			if above := rig.count(t, `select count(*) from events where type = 'message.created' and payload->>'id' = $1 and id > $2`,
				message.id, position.ID); above != 1 {
				t.Fatalf("the event of message %s is at or below the full read's position %+v, want it above, past the held write", message.id, position)
			}
			rig.requireListed(t, rig.session, message, false)
			release()
			rig.runOutbox(t, "the relay to refuse the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateFailed)
			rig.checkListing(t, "the relay's refusal of the message", message, false)
		}},
		{name: "a sent message the session's error fails between a full read's position and its list", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			message := rig.issueMessage(t)
			rig.runOutbox(t, "the relay to send the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement", message, true)
			release := holdEventWrite(t, rig.database)
			rig.replyTo(t, message, rig.session, sessionError)
			rig.requireAttempts(t, message.id, model.DeliveryStateFailed)
			rig.rebase(t)
			position := rig.position(t, answersReader{session: rig.session})
			if above := rig.count(t, `select count(*) from events where type = 'message.delivery' and payload->>'message_id' = $1 and id > $2`,
				message.id, position.ID); above != 1 {
				t.Fatalf("message %s has %d receipts above the full read's position %+v, want its failure's one", message.id, above, position)
			}
			rig.requireListed(t, rig.session, message, true)
			release()
			rig.checkListing(t, "the session's error, after the full read's position", message, false)
		}},
		{name: "an edit that adds a first mention to a 4-day-old comment, under the default window and under a caller's since", run: func(t *testing.T) {
			widened := answersReader{session: answersSession, sinceAgo: 5 * 24 * time.Hour}
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{{session: answersSession}, widened}})
			comment := rig.personComment(t, rig.issue, "The pool needs a resize.")
			seedExec(t, rig.database, "age the comment by four days", `update comments set created_at = now() - interval '4 days' where id = $1`, comment.id)
			rig.rebase(t)
			rig.write(t, http.MethodPatch, "/api/v1/comments/"+comment.id, map[string]any{
				"body": "The pool needs a resize, [session](dispatch://agent/" + rig.session + ").",
			}, "alice")
			rig.requireAttempts(t, comment.id, model.DeliveryStatePending)
			rig.checkListing(t, "the edit that adds a mention", comment, false)
			rig.requireListedBy(t, widened, comment, true)
			rig.runOutbox(t, "the relay to send the mention", rig.settled(t, comment.id))
			rig.requireAttempts(t, comment.id, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement of the mention", comment, false)
			rig.requireListedBy(t, widened, comment, true)
		}},
		{name: "a sent message edited as it crosses the oldest start a read takes", run: func(t *testing.T) {
			fake := clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			oldest := answersReader{session: answersSession, sinceAgo: sessionAnswersOldest - time.Minute}
			rig := newWritersRig(t, writersRigOptions{clock: fake, readers: []answersReader{oldest}})
			message := rig.issueMessage(t)
			rig.runOutbox(t, "the relay to send the message", rig.settled(t, message.id))
			rig.requireAttempts(t, message.id, model.DeliveryStateSent)
			seedExec(t, rig.database, "age the message to an hour inside the oldest start", `update messages set created_at = $2 where id = $1`,
				message.id, fake.Now().Add(-sessionAnswersOldest+time.Hour))
			rig.rebase(t)
			rig.requireListedBy(t, oldest, message, true)
			fake.Advance(2 * time.Hour)
			rig.write(t, http.MethodPatch, "/api/v1/messages/"+message.id, map[string]any{"body": "Please look at the pool again."}, "alice")
			rig.check(t, "the edit of the message past the oldest start")
			rig.requireListedBy(t, oldest, message, false)
		}},
		{name: "an answer an older build's settlement retracted, which its block's return restores, older than the window the cursor carries", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{{session: answersSession}}})
			askID := rig.sessionAskBlock(t)
			answered := rig.answerBlock(t, askID)
			answer := writersPost{kind: model.SessionAnswerKindAnswer, id: askID}
			rig.checkListing(t, "the person's answer", answer, true)
			rig.editDocument(t, "alice", map[string]string{"op": "delete", "block": "decision"})
			settleDocument(t, rig.handler, rig.document, rig.issue, "after-delete")
			rig.checkListing(t, "the removal of the answered block, which keeps its answer", answer, true)
			seedExec(t, rig.database, "retract the answer as a settlement before 5858c165d5 did", `
				update asks
				set state = 'resolved', answer = null,
				    resolution = jsonb_build_object(
				      'kind', 'retracted', 'reason', 'removed from the document in version 3',
				      'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'), 'at', now())
				where id = $1`, askID)
			after := answersReader{session: answersSession, sinceAt: answered.Answer.At.Add(time.Microsecond).UTC().Format(time.RFC3339Nano)}
			rig.readers = []answersReader{after}
			rig.rebase(t)
			rig.requireListedBy(t, after, answer, false)
			if restored := rig.restoreBlock(t, askID); !restored.Answer.At.Equal(answered.Answer.At) {
				t.Fatalf("the restored answer is at %s, want the answer's own %s", restored.Answer.At, answered.Answer.At)
			}
			rig.check(t, "the settlement's restoration of the answer")
			rig.requireListedBy(t, after, answer, false)
		}},
		{name: "the catch-up pass's row for an event an older build's outbox published, after a full read in its lag", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.route(t, "session:"+rig.session)
			comment := rig.personComment(t, rig.issue, "The shard is back.")
			rig.runOutbox(t, "the outbox to publish the comment", everyIntentTried)
			event := commentEventID(t, rig.database, comment.id)
			unmark(t, rig.database, event)
			rig.rebase(t)
			rig.requireListed(t, rig.session, comment, false)
			rig.catchUpAnswers(t)
			if rows := rig.count(t, `select count(*) from event_recipients where event_id = $1 and addressee = $2`, event, rig.session); rows == 0 {
				t.Fatalf("the catch-up pass recorded no row of %s for the published event of comment %s", rig.session, comment.id)
			}
			rig.checkListing(t, "the catch-up pass", comment, true)
		}},
		{name: "the outbox's adoption of an older build's attempt", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			post := rig.mention(t)
			asAnOlderBuildsAttempts(t, rig.database, post.id, oldBuildAge)
			rig.rebase(t)
			rig.listener.answerSends(rig.session, sendUnreachable)
			rig.runOutbox(t, "the outbox to adopt the attempt and back off", func() (string, bool) {
				tried := rig.count(t, `select count(*) from delivery_intents where post_id = $1 and attempt_count > 0`, post.id)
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
			post := rig.mention(t)
			rig.check(t, "the comment's own write")
			rig.retry(t, post, "steer")
			rig.check(t, "the Retry")
			asAnOlderBuildsAttempt(t, rig.database, post.id, 1, 0)
			rig.rebase(t)
			relaySeededIntents(t, rig.served, rig.database, post.id)
			rig.requireAttempts(t, post.id, model.DeliveryStatePending, model.DeliveryStateSent)
			rig.checkListing(t, "the relay's sent settlement of the Retry's attempt", post, true)
			if err := rig.served.settleOwedDeliveries(context.Background()); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": "+mentionSupersededError, model.DeliveryStateSent)
			rig.checkListing(t, "the sweep's settlement of the superseded attempt", post, true)
		}},
		{name: "the delivery sweep's settlement of an undeliverable mention", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.route(t, "session:"+rig.session)
			post := rig.mention(t)
			rig.check(t, "the comment's own write")
			asAnOlderBuildsAttempts(t, rig.database, post.id, oldBuildAge)
			seedExec(t, rig.database, "take the comment's mention away, as an older build's data can", `delete from comment_mentions where comment_id = $1`, post.id)
			rig.rebase(t)
			if err := rig.served.settleOwedDeliveries(context.Background()); err != nil {
				t.Fatalf("sweep: %v", err)
			}
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": "+undeliverableMentionGone)
			rig.check(t, "the sweep's settlement of the undeliverable attempt")
		}},
		{name: "the outbox's settlement of an abandoned mention", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.route(t, "session:"+rig.session)
			post := rig.mention(t)
			rig.check(t, "the comment's own write")
			asAnOlderBuildsAttempts(t, rig.database, post.id, model.MentionSweepWindow+time.Hour)
			rig.rebase(t)
			rig.runOutbox(t, "the outbox to publish the comment and settle its attempt", rig.settled(t, post.id))
			rig.requireAttempts(t, post.id, model.DeliveryStateFailed+": the outbox published the comment's own copy instead")
			rig.check(t, "the outbox's settlement of the abandoned attempt")
		}},
		{name: "a comment whose event commits with an older created_at than a later message's intent", run: func(t *testing.T) {
			rig := newWritersRig(t, writersRigOptions{})
			rig.route(t, "session:"+rig.session)
			rig.check(t, "the issue's route to the session")
			ctx := context.Background()
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder of the issue's owner lock: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(rig.issue)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "The index is in."}, "alice")
			written := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				recorder := httptest.NewRecorder()
				rig.handler.ServeHTTP(recorder, request)
				written <- recorder
			}()
			if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, rig.database, "the comment's write", written); answered {
				t.Fatalf("the comment's write answered %d %s while its issue's owner lock was held", early.Code, early.Body.String())
			}
			message := rig.directMessage(t, "Please look at the shard.", "btw")
			rig.check(t, "a message whose intent commits while the comment's write waits")
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let go of the issue's owner lock: %v", err)
			}
			response := testwait.Receive(t, "the comment's write", written)
			if response.Code != http.StatusCreated {
				t.Fatalf("the comment's write: status=%d body=%s", response.Code, response.Body.String())
			}
			comment := writersPost{kind: model.SessionAnswerKindComment, id: decodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID}
			if older := rig.count(t, `
				select count(*) from events e, delivery_intents i
				where e.type = 'comment.created' and e.payload->>'id' = $1 and i.post_id = $2::uuid
				  and e.created_at < i.created_at and e.id > i.event_id
			`, comment.id, message.id); older != 1 {
				t.Fatal("the comment's event does not follow the message's intent with an older created_at")
			}
			rig.checkListing(t, "the comment's commit, older than the message's intent", comment, true)
		}},
		{name: "two sessions answering each other's pending messages at once", run: func(t *testing.T) {
			const first, second = "session-recip-a", "session-recip-b"
			rig := newWritersRig(t, writersRigOptions{readers: []answersReader{{session: first}, {session: second}}})
			ctx := context.Background()
			titled := func(session string) map[string]any {
				return map[string]any{"kind": "session", "id": session, "origin": map[string]any{"session_title": "Title of " + session}}
			}
			message := func(author, to string) string {
				response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{
					"body": "Over to you.", "target": "session:" + to, "delivery": "btw", "actor": titled(author),
				})
				if response.Code != http.StatusCreated {
					t.Fatalf("%s's message to %s: status=%d body=%s", author, to, response.Code, response.Body.String())
				}
				return decodeBody[struct {
					ID string `json:"id"`
				}](t, response).ID
			}
			toFirst, toSecond := message(second, first), message(first, second)
			rig.check(t, "each session's message to the other")
			reply := func(messageID, session string) <-chan *httptest.ResponseRecorder {
				data, err := json.Marshal(map[string]any{"attempt": 1, "body": "On it.", "actor": titled(session)})
				if err != nil {
					t.Fatalf("encode %s's reply: %v", session, err)
				}
				request := httptest.NewRequest(http.MethodPost, "/api/v1/messages/"+messageID+"/reply", bytes.NewReader(data))
				request.Header.Set("Authorization", "Bearer agent-token")
				request.Header.Set("Content-Type", "application/json")
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					recorder := httptest.NewRecorder()
					rig.handler.ServeHTTP(recorder, request)
					answered <- recorder
				}()
				return answered
			}
			waiting := func() int {
				return rig.count(t, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`)
			}
			holder, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds %s's title row: %v", first, err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			var held string
			if err := holder.QueryRow(ctx, `select session_id from session_titles where session_id = $1 for update`, first).Scan(&held); err != nil {
				t.Fatalf("hold %s's title row: %v", first, err)
			}
			firstReply := reply(toFirst, first)
			testwait.Until(t, "the first reply's commit to wait on its replier's title row", func() (int, bool) {
				waiters := waiting()
				return waiters, waiters >= 1
			})
			secondReply := reply(toSecond, second)
			var secondAnswer *httptest.ResponseRecorder
			testwait.Until(t, "the second reply to commit, or to wait beside the first", func() (int, bool) {
				select {
				case secondAnswer = <-secondReply:
					return 0, true
				default:
				}
				waiters := waiting()
				return waiters, waiters >= 2
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let go of %s's title row: %v", first, err)
			}
			firstAnswer := testwait.Receive(t, "the first reply", firstReply)
			if secondAnswer == nil {
				secondAnswer = testwait.Receive(t, "the second reply", secondReply)
			}
			for session, answer := range map[string]*httptest.ResponseRecorder{first: firstAnswer, second: secondAnswer} {
				if answer.Code != http.StatusCreated {
					t.Errorf("%s's reply beside the other's: status=%d body=%s, want 201", session, answer.Code, answer.Body.String())
				}
			}
			rig.check(t, "both replies")
		}},
		{name: "a role copy the listener kept, and the end of its keep", run: func(t *testing.T) {
			_, natsURL := testnats.Start(t)
			client, err := bus.ConnectOwningStream([]string{natsURL})
			if err != nil {
				t.Fatalf("connect the bus client: %v", err)
			}
			testcleanup.Add(t, func() { bustest.Close(t, client) })
			listener := newKeepingListener(t, client)
			rig := newWritersRig(t, writersRigOptions{envoyURL: listener.URL})
			ctx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				outbox.New(rig.outboxFor(client)).Run(ctx)
			}()
			testcleanup.Add(t, func() {
				cancel()
				<-stopped
			})
			rig.route(t, "session:"+rig.session)
			rig.check(t, "the issue's route to the session")
			role := legionclaim.RoleToken("ans", rig.issue, "reviewer")
			comment := writersPost{kind: model.SessionAnswerKindComment, id: rig.post(t, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
				"body": "Review this change.", "mentions": []map[string]any{{"target": "role:" + role}},
			}, "alice")}
			testwait.Until(t, "the relay to settle the role mention kept", rig.settled(t, comment.id))
			rig.requireAttempts(t, comment.id, model.DeliveryStateQueued)
			rig.checkListing(t, "the relay's kept settlement", comment, true)
			copies := listener.copies()
			if len(copies) != 1 {
				t.Fatalf("the listener kept %d copies of the mention, want one", len(copies))
			}
			var item contracts.Envelope
			if err := json.Unmarshal(copies[0].Data, &item); err != nil {
				t.Fatalf("decode the kept copy: %v", err)
			}
			if err := client.PublishKeptCopyExpiry(testwait.Context(t), bus.KeptCopyExpiry{
				EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
				Attempt:   bus.KeptCopyAttempt(copies[0].MsgID, item.DedupeKey, role),
				DedupeKey: item.DedupeKey, Sequence: copies[0].Sequence,
				KeptAt: copies[0].Time.UnixMilli(), DroppedAt: copies[0].Time.Add(time.Hour).UnixMilli(),
			}); err != nil {
				t.Fatalf("store the expiry notice of the kept copy: %v", err)
			}
			testwait.Until(t, "the outbox to settle the kept attempt failed at its copy's expiry", func() (string, bool) {
				attempts := rig.attempts(t, comment.id)
				return strings.Join(attempts, ", "), len(attempts) == 1 && strings.HasPrefix(attempts[0], model.DeliveryStateFailed)
			})
			rig.checkListing(t, "the keep's expiry", comment, true)
		}},
	}
}

// Each writer that can change a session's answers list in this build - a post's own write, the
// relay's settlements, a Retry, the session's error, reply, acceptance and withdrawal, a
// successor's reply, the delivery sweep, the outbox's lookup path, adoption and abandoned-mention
// settlement, the kept role copy's expiry and the catch-up pass - driven through its real route or
// pass, keeps two invariants after each step, for every session the step addresses. I1: the full
// list equals the previous full list with the after read's changed items put in and its removed
// items taken out, each removed item one the previous list held and each item equal as rendered.
// I2: a second after read with no write between names nothing, the catch-up pass run between the
// two after reads, after the read that answered the cursor. Where the pass had not passed an event
// when the cursor was answered - a lookup path's event, at the step that publishes it - the second
// after read may name the event's item again, as the list holds it and with nothing removed, and
// the third names nothing. An older build's event whose copy reached the session's subject while it
// owes others holds every cursor's Unsettled until it is published, so until then each after read
// may name its item again in the same way; once it is published the reads go quiet as above. A row
// that stands in for an older build's data (an unmarked event, an attempt with no intent) takes a
// fresh full read after that setup, since the setup is no writer of this build.
func TestEveryWriterOfASessionsAnswersKeepsItsAfterReadsWhole(t *testing.T) {
	t.Parallel()
	rows := slices.Concat(relaySettlementRows(), attemptChangeRows(), otherWriterRows())
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}
