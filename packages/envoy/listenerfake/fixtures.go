package listenerfake

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// SessionSeed is one session of PUT /__fixture/sessions, as e2e/agents.ts writes it: a session
// the listener holds an entry of, live, which every session route answers for (sessionInfo). A
// member it leaves out is answered empty, and last_seen left out is the moment of each read.
type SessionSeed struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Dir       string `json:"dir,omitempty"`
	MachineID string `json:"machine_id,omitempty"`
	// Host is the session's own machine, as its plugin reports it; left out, the answers name
	// MachineID, as the real listener does for a plugin that predates the field.
	Host string `json:"host,omitempty"`
	// TmuxPlace is the pane the session sits in, answered unchanged; left out for a session in no
	// pane.
	TmuxPlace    *listenerwire.TmuxPlace `json:"tmux_place,omitempty"`
	Roles        []string                `json:"roles,omitempty"`
	Capabilities []string                `json:"capabilities,omitempty"`
	LastSeen     int64                   `json:"last_seen,omitempty"`
	Port         int                     `json:"port,omitempty"`
	Topics       []string                `json:"topics,omitempty"`
}

// SessionPatch is the body of PATCH /__fixture/sessions/<session_id>, each member left out
// changing nothing: live, whether the listener's list holds the session; record, what its store
// holds (present, absent or unreadable; absent drops it from the list too); stopped, whether it is
// known only by its record (true drops it from the list, false puts it back); send_state, what a
// send to its entry finds (connected or stopped); send_status, how a send to it is answered (200
// takes it, 404 is no live session, 503 the listener behind its starting gate); state, what its
// record says of it (live or unresponsive); last_seen, the heartbeat its answers carry, epoch
// milliseconds; and send_hold, true to hold each later send to it open once it is recorded (GET
// /__fixture/sends lists it held) and false to release every send held for it, which then
// answers as any other.
type SessionPatch struct {
	Live       *bool           `json:"live,omitempty"`
	Record     *string         `json:"record,omitempty"`
	SendHold   json.RawMessage `json:"send_hold,omitempty"`
	SendState  *string         `json:"send_state,omitempty"`
	SendStatus *int            `json:"send_status,omitempty"`
	State      *string         `json:"state,omitempty"`
	Stopped    *bool           `json:"stopped,omitempty"`
	LastSeen   *int64          `json:"last_seen,omitempty"`
}

// SessionFixture is PATCH /__fixture/sessions/<session_id>'s answer: the session's fixture state
// once the patch applied, last_seen left out while neither its seed nor a patch set one.
type SessionFixture struct {
	LastSeen   int64                     `json:"last_seen,omitempty"`
	Live       bool                      `json:"live"`
	Record     string                    `json:"record"`
	SendHold   bool                      `json:"send_hold"`
	SendState  string                    `json:"send_state"`
	SendStatus int                       `json:"send_status"`
	SessionID  string                    `json:"session_id"`
	State      listenerwire.SessionState `json:"state"`
	Stopped    bool                      `json:"stopped"`
}

// Interest is one row of PUT /__fixture/interests: a session's persisted topics, answered by the
// interest routes as seeded. updated_at is the row's own last write; last_seen the session's last
// heartbeat as the listener still knows it, left out for a listener that restarted since the
// session ended.
type Interest struct {
	SessionID string   `json:"session_id"`
	Topics    []string `json:"topics"`
	UpdatedAt int64    `json:"updated_at,omitempty"`
	LastSeen  int64    `json:"last_seen,omitempty"`
}

// row is the interest as the real listener's interest routes answer it.
func (i Interest) row() listenerwire.InterestRow {
	return listenerwire.InterestRow{
		Interest: listenerwire.Interest{SessionID: i.SessionID, Topics: orEmpty(i.Topics), UpdatedAt: i.UpdatedAt},
		LastSeen: i.LastSeen,
	}
}

// LegionAgent is one row of PUT /__fixture/legion-agents: a Legion agent registry entry as the
// daemon writes it, recorded_at left out for the listener to stamp, which the fake reads as its
// started_at.
type LegionAgent = listenerwire.LegionAgentEntry

// Lists is the body of PUT /__fixture/lists: how the two list reads (GET /v1/sessions and GET
// /v1/interests/) answer, ok, refilling or down (listRefusal), and the Retry-After of a refilling
// answer, the real listener's 5 when it is left out.
type Lists struct {
	State             *string  `json:"state"`
	RetryAfterSeconds *float64 `json:"retry_after_seconds,omitempty"`
}

// ListsAnswer is PUT /__fixture/lists's answer.
type ListsAnswer struct {
	RetryAfterSeconds int    `json:"retry_after_seconds"`
	State             string `json:"state"`
}

// LegionRegistry is the body of PUT /__fixture/legion-registry, and its answer: how the three
// Legion agent registry reads answer, ok, unopened or unreadable (registryRefusal).
type LegionRegistry struct {
	State *string `json:"state"`
}

// BusFrame is one message GET /__fixture/bus-frames lists: what the stack's Dispatch published on
// a session's agent subject, as the fake read it off the bus: the subject, the session it names
// (its last token) and the envelope it carried, the message's JSON, or its text where it is not
// JSON.
type BusFrame struct {
	Subject  string          `json:"subject"`
	Session  string          `json:"session"`
	Envelope json.RawMessage `json:"envelope"`
}

// SentMessage is one send GET /__fixture/sends lists, oldest first: the send as Dispatch sent it,
// and held, true while the fake holds it open (SessionPatch.SendHold).
type SentMessage struct {
	listenerwire.SendRequest
	Held bool `json:"held"`
}

// RoleClaim is PUT /__fixture/role-claims/<role>'s answer: the session the claim written on the
// bus names, and the one the claim it replaced named, "" for none.
type RoleClaim struct {
	Holder   string `json:"holder"`
	Previous string `json:"previous"`
	Role     string `json:"role"`
}

// RoleRelease is DELETE /__fixture/role-claims/<role>'s answer: the session whose claim it
// released, "" where the bus held none.
type RoleRelease struct {
	Released string `json:"released"`
	Role     string `json:"role"`
}

// hold is one send held open (send): released is closed once, at the release of the hold, a
// reset, a reseed or Close, or as its caller goes away.
type hold struct {
	session  string
	sent     *SentMessage
	released chan struct{}
}

// releaseHolds releases each held send match names, which then answers on the state it finds,
// and is listed no longer held. The caller holds f.mu.
func (f *Fake) releaseHolds(match func(*hold) bool) {
	f.state.holds = slices.DeleteFunc(f.state.holds, func(held *hold) bool {
		if !match(held) {
			return false
		}
		held.sent.Held = false
		close(held.released)
		return true
	})
}

// fixture answers a control route that needs no bus, and reports whether r named one. Each body
// is decoded with unknown members refused (readControlBody). The caller holds f.mu.
func (f *Fake) fixture(r request) (reply, bool) {
	if !strings.HasPrefix(r.path, "/__fixture/") {
		return reply{}, false
	}
	done := reply{status: http.StatusOK, body: okBody{OK: true}}
	switch {
	case r.Method == http.MethodPut && r.path == "/__fixture/reset":
		// e2e/agents.ts's resetFakeEnvoy sends no body, which names nothing, and {} names nothing
		// either.
		if len(bytes.TrimSpace(r.body)) > 0 {
			var body struct{}
			if refused, ok := readControlBody(r, &body); !ok {
				return refused, true
			}
		}
		f.releaseHolds(func(*hold) bool { return true })
		f.state = emptyState()
	case r.Method == http.MethodPut && r.path == "/__fixture/sessions":
		var seeds []SessionSeed
		if refused, ok := readControlBody(r, &seeds); !ok {
			return refused, true
		}
		f.seedSessions(orEmpty(seeds))
	case r.Method == http.MethodPatch && strings.HasPrefix(r.path, "/__fixture/sessions/"):
		return f.patchSession(r, unescape(strings.TrimPrefix(r.path, "/__fixture/sessions/"))), true
	case r.Method == http.MethodPut && r.path == "/__fixture/legion-agents":
		var agents []LegionAgent
		if refused, ok := readControlBody(r, &agents); !ok {
			return refused, true
		}
		f.state.legionAgents = orEmpty(agents)
	case r.Method == http.MethodPut && r.path == "/__fixture/legion-registry":
		var body LegionRegistry
		if refused, ok := readControlBody(r, &body); !ok {
			return refused, true
		}
		if body.State == nil || !slices.Contains([]string{stateOK, registryUnopened, registryUnreadable}, *body.State) {
			return refusal(http.StatusBadRequest, "state must be ok, unopened or unreadable"), true
		}
		f.state.legionRegistry = *body.State
		return reply{status: http.StatusOK, body: LegionRegistry{State: body.State}}, true
	case r.Method == http.MethodPut && r.path == "/__fixture/lists":
		return f.setLists(r), true
	case r.Method == http.MethodGet && r.path == "/__fixture/sends":
		return reply{status: http.StatusOK, body: f.state.sent}, true
	case r.Method == http.MethodPut && r.path == "/__fixture/interests":
		var interests []Interest
		if refused, ok := readControlBody(r, &interests); !ok {
			return refused, true
		}
		f.state.interests = orEmpty(interests)
	case r.Method == http.MethodGet && r.path == "/__fixture/unsubscribe-calls":
		return reply{status: http.StatusOK, body: f.state.unsubscribeCalls}, true
	default:
		return reply{}, false
	}
	return done, true
}

// seedSessions starts the sessions over: seeds is every session the listener holds, each live
// and taking every send, and every send, hold, duplicate and per-session state of the sessions
// before goes, each held send released. The interest rows, the list state, the Legion agent
// registry and its state, the unsubscribe calls and the bus frames stay: a test sets each on its
// own, and the frames are the bus's.
func (f *Fake) seedSessions(seeds []SessionSeed) {
	f.releaseHolds(func(*hold) bool { return true })
	kept := f.state
	f.state = emptyState()
	f.state.sessions = seeds
	for _, seed := range seeds {
		f.state.live[seed.SessionID] = true
		f.state.sendStatuses[seed.SessionID] = http.StatusOK
	}
	f.state.interests = kept.interests
	f.state.lists, f.state.listsRetryAfter = kept.lists, kept.listsRetryAfter
	f.state.legionAgents, f.state.legionRegistry = kept.legionAgents, kept.legionRegistry
	f.state.unsubscribeCalls = kept.unsubscribeCalls
	f.state.busFrames = kept.busFrames
}

// patchSession answers PATCH /__fixture/sessions/<session_id>: every member of the body is checked
// before any is applied, so a refused patch changes nothing, and the answer is the session's
// fixture state once it applied (SessionFixture).
func (f *Fake) patchSession(r request, sessionID string) reply {
	var patch SessionPatch
	if refused, ok := readControlBody(r, &patch); !ok {
		return refused
	}
	index := slices.IndexFunc(f.state.sessions, func(seed SessionSeed) bool { return seed.SessionID == sessionID })
	if index < 0 {
		return refusal(http.StatusNotFound, "unknown fixture session "+sessionID)
	}
	var sendHold *bool
	if patch.SendHold != nil {
		switch held := string(bytes.TrimSpace(patch.SendHold)); held {
		case "true", "false":
			armed := held == "true"
			sendHold = &armed
		default:
			return refusal(http.StatusBadRequest, "send_hold must be true or false")
		}
	}
	switch {
	case patch.SendStatus != nil && !slices.Contains([]int{http.StatusOK, http.StatusNotFound, http.StatusServiceUnavailable}, *patch.SendStatus):
		return refusal(http.StatusBadRequest, "send_status must be 200, 404 or 503")
	case patch.Record != nil && !slices.Contains([]string{recordPresent, recordAbsent, recordUnreadable}, *patch.Record):
		return refusal(http.StatusBadRequest, "record must be present, absent or unreadable")
	case patch.SendState != nil && *patch.SendState != sendConnected && *patch.SendState != sendStopped:
		return refusal(http.StatusBadRequest, "send_state must be connected or stopped")
	case patch.State != nil && *patch.State != string(session.Live) && *patch.State != string(session.Unresponsive):
		return refusal(http.StatusBadRequest, "state must be live or unresponsive")
	case patch.LastSeen != nil && *patch.LastSeen <= 0:
		return refusal(http.StatusBadRequest, "last_seen must be a positive whole number of epoch milliseconds")
	}
	if patch.Live != nil {
		f.state.live[sessionID] = *patch.Live
	}
	if patch.SendStatus != nil {
		f.state.sendStatuses[sessionID] = *patch.SendStatus
	}
	if sendHold != nil {
		f.state.sendHolds[sessionID] = *sendHold
		if !*sendHold {
			f.releaseHolds(func(held *hold) bool { return held.session == sessionID })
		}
	}
	if patch.Record != nil {
		f.state.records[sessionID] = *patch.Record
		// An ended session is gone from the list as well as from the store.
		if *patch.Record == recordAbsent {
			f.state.live[sessionID] = false
		}
	}
	if patch.Stopped != nil {
		// A session that is not running is out of the list as well as out of the registry.
		f.state.stopped[sessionID] = *patch.Stopped
		f.state.live[sessionID] = !*patch.Stopped
	}
	if patch.SendState != nil {
		f.state.sendStates[sessionID] = *patch.SendState
	}
	if patch.State != nil {
		f.state.states[sessionID] = listenerwire.SessionState(*patch.State)
	}
	if patch.LastSeen != nil {
		f.state.sessions[index].LastSeen = *patch.LastSeen
	}
	return reply{status: http.StatusOK, body: SessionFixture{
		LastSeen:   f.state.sessions[index].LastSeen,
		Live:       f.state.live[sessionID],
		Record:     cmp.Or(f.state.records[sessionID], recordPresent),
		SendHold:   f.state.sendHolds[sessionID],
		SendState:  f.sendConnection(sessionID),
		SendStatus: cmp.Or(f.state.sendStatuses[sessionID], http.StatusOK),
		SessionID:  sessionID,
		State:      f.stateOf(sessionID),
		Stopped:    f.state.stopped[sessionID],
	}}
}

// setLists answers PUT /__fixture/lists (Lists).
func (f *Fake) setLists(r request) reply {
	var body Lists
	if refused, ok := readControlBody(r, &body); !ok {
		return refused
	}
	if body.State == nil || !slices.Contains([]string{stateOK, listsRefilling, listsDown}, *body.State) {
		return refusal(http.StatusBadRequest, "state must be ok, refilling or down")
	}
	retryAfter := float64(refillingRetryAfterSeconds)
	if body.RetryAfterSeconds != nil {
		retryAfter = *body.RetryAfterSeconds
	}
	if retryAfter < 1 || retryAfter != float64(int(retryAfter)) {
		return refusal(http.StatusBadRequest, "retry_after_seconds must be a whole number of seconds, 1 or more")
	}
	f.state.lists, f.state.listsRetryAfter = *body.State, int(retryAfter)
	return reply{status: http.StatusOK, body: ListsAnswer{RetryAfterSeconds: f.state.listsRetryAfter, State: f.state.lists}}
}

// readControlBody decodes r's body, one JSON value, into into with unknown members refused, and
// answers 400 naming the route and what did not decode (an unknown member by its name) when it
// does not. encoding/json matches a member's name to a field's without regard to case, so a member
// that differs from a known one in case alone is read as that one.
func readControlBody(r request, into any) (reply, bool) {
	decoder := json.NewDecoder(bytes.NewReader(r.body))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		if _, next := decoder.Token(); !errors.Is(next, io.EOF) {
			err = errors.New("the body holds more than one JSON value")
		}
	}
	if err != nil {
		return reply{status: http.StatusBadRequest, body: listenerwire.APIError{Code: invalidFixtureCode, Error: r.Method + " " + r.path + ": " + err.Error()}}, false
	}
	return reply{}, true
}

// invalidFixtureCode is the code of a control body that does not decode (readControlBody).
const invalidFixtureCode = "invalid_fixture"

// busRoute answers a control route that reads or writes the bus, and reports whether r named one:
// GET /__fixture/bus-frames and PUT and DELETE /__fixture/role-claims/<role>. Each answers 409 on a
// fake with no bus (noBus) and 503 on one whose bus did not answer (busLink.unreachable). It holds
// f.mu only to read the fixture, never across a bus call.
func (f *Fake) busRoute(r request) (reply, bool) {
	switch {
	case r.Method == http.MethodGet && r.path == "/__fixture/bus-frames":
		return f.busFrames(r), true
	case r.Method == http.MethodPut && strings.HasPrefix(r.path, "/__fixture/role-claims/"):
		return f.claimRole(r.Context(), unescape(strings.TrimPrefix(r.path, "/__fixture/role-claims/"))), true
	case r.Method == http.MethodDelete && strings.HasPrefix(r.path, "/__fixture/role-claims/"):
		return f.releaseRole(r.Context(), unescape(strings.TrimPrefix(r.path, "/__fixture/role-claims/"))), true
	}
	return reply{}, false
}

// noBus is the answer of each bus route of a fake with no bus: a row that reads one is a row whose
// stack has no bus, which is a failure of that row and never a skip.
func noBus() reply {
	return refusal(http.StatusConflict, "this listener has no bus: DISPATCH_E2E_NATS_URLS is unset")
}

// busUsable is the answer a bus route gives before it uses the bus, and false once there is a
// connection to use.
func (f *Fake) busUsable() (reply, bool) {
	if f.bus == nil {
		return noBus(), true
	}
	return f.bus.unreachable()
}

// busFrames answers GET /__fixture/bus-frames: every frame read off the agent subjects since the
// last reset, oldest first, or, with ?session=<id>, the frames of that session alone.
func (f *Fake) busFrames(r request) reply {
	if refused, ok := f.busUsable(); ok {
		return refused
	}
	sessionIDs, named := r.URL.Query()["session"]
	f.mu.Lock()
	defer f.mu.Unlock()
	frames := []BusFrame{}
	for _, frame := range f.state.busFrames {
		if !named || frame.Session == sessionIDs[0] {
			frames = append(frames, frame)
		}
	}
	return reply{status: http.StatusOK, body: frames}
}

// claimRole answers PUT /__fixture/role-claims/<role>: the claim of role on the bus, as the real
// listener writes it when a session claims the role (store.RoleClaim), naming the live holder the
// fake's own role lookup names (liveHolder), whose registration (session.SessionEntry) is written
// beside it, live from now, so Dispatch's outbox, which reads both buckets itself, forwards a role
// route to that session. A claim of a role the bus already holds a claim of names that claim's
// holder as previous. A role with no live holder is 404, and nothing is written.
func (f *Fake) claimRole(ctx context.Context, role string) reply {
	f.mu.Lock()
	holder, ok := f.liveHolder(role)
	f.mu.Unlock()
	if !ok {
		return refusal(http.StatusNotFound, "no live holder for role "+role)
	}
	if refused, ok := f.busUsable(); ok {
		return refused
	}
	roles, sessions, err := f.bus.roleBuckets(ctx)
	if err != nil {
		return busFailed("open the role claim buckets", err)
	}
	previous, err := claimedHolder(ctx, roles, role)
	if err != nil {
		return busFailed("read the claim of role "+role, err)
	}
	now := f.now().UnixMilli()
	// Both values are the listener's own types, each of which marshals.
	entry, _ := json.Marshal(session.SessionEntry{
		SessionID:    holder.SessionID,
		MachineID:    holder.MachineID,
		Dir:          holder.Dir,
		Title:        holder.Title,
		Capabilities: orEmpty(holder.Capabilities),
		UpdatedAt:    now,
		Host:         cmp.Or(holder.Host, holder.MachineID),
	})
	if _, err := sessions.Put(ctx, holder.SessionID, entry); err != nil {
		return busFailed("write the registration of session "+holder.SessionID, err)
	}
	claim, _ := json.Marshal(store.RoleClaim{
		HolderSessionID:   holder.SessionID,
		ClaimedAt:         now,
		PreviousSessionID: previous,
		RenewedAt:         now,
	})
	if _, err := roles.Put(ctx, role, claim); err != nil {
		return busFailed("write the claim of role "+role, err)
	}
	return reply{status: http.StatusOK, body: RoleClaim{Holder: holder.SessionID, Previous: previous, Role: role}}
}

// releaseRole answers DELETE /__fixture/role-claims/<role>: the claim of role on the bus and the
// registration of the session it named both go, which a row that claimed a role makes before it
// ends, since neither a reseed nor a reset reaches the bus.
func (f *Fake) releaseRole(ctx context.Context, role string) reply {
	if refused, ok := f.busUsable(); ok {
		return refused
	}
	roles, sessions, err := f.bus.roleBuckets(ctx)
	if err != nil {
		return busFailed("open the role claim buckets", err)
	}
	released, err := claimedHolder(ctx, roles, role)
	if err != nil {
		return busFailed("read the claim of role "+role, err)
	}
	if released != "" {
		if err := roles.Delete(ctx, role); err != nil {
			return busFailed("delete the claim of role "+role, err)
		}
		if err := sessions.Delete(ctx, released); err != nil {
			return busFailed("delete the registration of session "+released, err)
		}
	}
	return reply{status: http.StatusOK, body: RoleRelease{Released: released, Role: role}}
}

// busFailed is a bus route's answer to a call of the bus that failed: 503 naming the call.
func busFailed(call string, err error) reply {
	return refusal(http.StatusServiceUnavailable, "this listener's bus did not answer: "+call+": "+err.Error())
}

// roleBuckets are the two buckets of the real listener's that Dispatch's outbox reads itself
// (internal/roles.Buckets): the role claims, keyed by role, and the session registrations, keyed
// by session id, each opened at the first claim, and created where the bus holds neither, with
// the settings the listener creates it with.
func (b *busLink) roleBuckets(ctx context.Context) (roles, sessions jetstream.KeyValue, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.roles == nil {
		if b.roles, err = openBucket(ctx, b.js, jetstream.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: jetstream.FileStorage}); err != nil {
			return nil, nil, err
		}
	}
	if b.sessions == nil {
		if b.sessions, err = openBucket(ctx, b.js, jetstream.KeyValueConfig{Bucket: bus.SessionBucket, TTL: session.BucketMaxAge, Storage: jetstream.FileStorage}); err != nil {
			return nil, nil, err
		}
	}
	return b.roles, b.sessions, nil
}

// openBucket opens the bucket config names, creating it with config where the bus holds none.
func openBucket(ctx context.Context, js jetstream.JetStream, config jetstream.KeyValueConfig) (jetstream.KeyValue, error) {
	kv, err := js.KeyValue(ctx, config.Bucket)
	if !errors.Is(err, jetstream.ErrBucketNotFound) {
		return kv, err
	}
	kv, err = js.CreateKeyValue(ctx, config)
	if errors.Is(err, jetstream.ErrBucketExists) {
		// Another writer created it between the two calls.
		return js.KeyValue(ctx, config.Bucket)
	}
	return kv, err
}

// claimedHolder is the session the bus's claim of role names, "" for a role the bus holds no
// claim of or a claim that names no holder or does not decode.
func claimedHolder(ctx context.Context, roles jetstream.KeyValue, role string) (string, error) {
	entry, err := roles.Get(ctx, role)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	claim, err := store.DecodeRoleClaim(entry.Value())
	if err != nil {
		return "", nil
	}
	return claim.HolderSessionID, nil
}
