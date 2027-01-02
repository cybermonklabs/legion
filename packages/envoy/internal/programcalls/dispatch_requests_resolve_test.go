package programcalls

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const vaultPost = `{"event":{"type":"message.created","issue_key":"VAULT-1","actor":{"kind":"user","id":"alice"},"payload":{` +
	`"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":"VAULT-1","author":{"kind":"user","id":"alice"},"body":"look",` +
	`"target":"session:ses_c","in_reply_to":null,"created_at":"2026-11-23T20:00:00Z","deliveries":[]}},"delivery":{"attempt":1,"mode":"steer"}}`

func dispatchPost(session, payload string) contracts.Envelope {
	message := contracts.Message{Source: "dispatch", Text: "look"}
	if payload != "" {
		message.Payload = &payload
	}
	return contracts.AgentSendEnvelope(session, "k1", message)
}

func toSend(session string, item contracts.Envelope, changes ...fields) fields {
	asked := fields{
		"read_only": false, "session_id": session, "subject": item.Topic, "envelope": item,
		"project": nil, "handoff": true, "connected_only": false, "direct_send": nil,
	}
	for _, change := range changes {
		maps.Copy(asked, change)
	}
	return asked
}

func (h *hub) resolves(request fields) listenerwire.SendsResolveAnswer {
	h.t.Helper()
	answer := dispatchAsks(h, listenerwire.DecodeSendsResolveAnswer, native.DispatchEndpointSendsResolve, request)
	answer.RequestID = ""
	return answer
}

func TestDispatchLearnsWhereItsMessageToASessionGoes(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.follows("ses_run", []string{"CORE", "VAULT"})
	h.runs("ses_run", "the reader", "steer")
	h.follows("ses_stop", []string{"CORE"})
	h.replaces("ses_replaced", "ses_run", "CORE")
	h.legionAgents(map[string]string{"ses_asleep": "CORE-1"})
	h.open()
	const unknown = "no live session ses_nobody; this listener does not know when it last registered"
	vault := fields{"project": "VAULT"}
	for _, row := range []struct {
		name    string
		request fields
		want    listenerwire.SendsResolveAnswer
	}{
		{"a session that runs", toSend("ses_run", dispatchPost("ses_run", "")), listenerwire.SendsResolveAnswer{Outcome: "connected"}},
		{"a session that stopped", toSend("ses_stop", dispatchPost("ses_stop", "")), listenerwire.SendsResolveAnswer{Outcome: "stopped"}},
		{"one that stopped, for connected ones alone", toSend("ses_stop", dispatchPost("ses_stop", ""), fields{"connected_only": true}), listenerwire.SendsResolveAnswer{Outcome: "stopped"}},
		{"a session whose successor runs", toSend("ses_replaced", dispatchPost("ses_replaced", "")), listenerwire.SendsResolveAnswer{Outcome: "connected"}},
		{"a sleeping Legion agent that has no list", toSend("ses_asleep", dispatchPost("ses_asleep", "")), listenerwire.SendsResolveAnswer{Outcome: "stopped"}},
		{"nobody", toSend("ses_nobody", dispatchPost("ses_nobody", "")), listenerwire.SendsResolveAnswer{Outcome: "unknown", Error: unknown}},
		{"an id that no session has", toSend("ses nobody", dispatchPost("ses_nobody", "")), listenerwire.SendsResolveAnswer{Outcome: "unknown", Error: "no live session ses nobody"}},
		{"a private project that the session reads", toSend("ses_run", dispatchPost("ses_run", vaultPost), vault), listenerwire.SendsResolveAnswer{Outcome: "connected"}},
		{"a private project that it does not read", toSend("ses_stop", dispatchPost("ses_stop", vaultPost), vault), listenerwire.SendsResolveAnswer{Outcome: "outside_projects"}},
		{"a private post with no project named", toSend("ses_stop", dispatchPost("ses_stop", vaultPost)), listenerwire.SendsResolveAnswer{Outcome: "refused", Error: listenerwire.NoLoginForPost}},
		{"a delivery mode that it does not take", toSend("ses_run", dispatchPost("ses_run", `{"delivery":{"mode":"btw"}}`)), listenerwire.SendsResolveAnswer{Outcome: "refused", Error: "session ses_run does not advertise btw"}},
	} {
		require.Equal(t, row.want, h.resolves(row.request), row.name)
	}
	require.Empty(t, h.messages(), "Dispatch stores its message itself")
}

func TestDispatchIsToldWhatIsWrongWithItsSend(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_run", nil)
	h.runs("ses_run", "the reader")
	h.open()
	changed := func(change func(*contracts.Envelope)) contracts.Envelope {
		item := dispatchPost("ses_run", "")
		change(&item)
		return item
	}
	plain := changed(func(*contracts.Envelope) {})
	fromAgent := changed(func(item *contracts.Envelope) { item.Source, item.SourceSession = "agent", "ses_a" })
	for name, row := range map[string]struct {
		request fields
		words   string
	}{
		"a project on another source's send": {toSend("ses_run", fromAgent, fields{"project": "CORE"}), "project is taken only on a send whose source is dispatch"},
		"a project that is none":             {toSend("ses_run", plain, fields{"project": "not a key"}), "is neither"},
		"the listener's own copies":          {toSend("takeover", plain), "session_id is reserved for the listener's takeover copies"},
		"a task subagent as the target":      {toSend(contracts.TaskSubagentPrefix+"ses_a.worker", plain), "task subagent addresses are only for plain direct agent messages"},
		"a task subagent as the sender": {toSend("ses_run", changed(func(item *contracts.Envelope) {
			item.SourceSession = " " + contracts.TaskSubagentPrefix + "ses_a.worker"
		})), "task subagent addresses are only for plain direct agent messages"},
		"a send for a role":   {toSend("ses_run", changed(func(item *contracts.Envelope) { item.Role = "triage" })), "envelope.role is refused"},
		"a blank sender":      {toSend("ses_run", changed(func(item *contracts.Envelope) { item.SourceSession = " " })), "source_session must not be blank"},
		"no message at all":   {fields{"read_only": false, "session_id": "ses_run"}, "sends resolve request"},
		"a word for no read":  {fields{"read_only": "everything", "session_id": "ses_run"}, "sends resolve request"},
		"a message too large": {toSend("ses_run", dispatchPost("ses_run", `{"text":"`+strings.Repeat("x", 1<<20)+`"}`)), bus.ErrTooLarge.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			h.dispatchIsRefused(native.DispatchEndpointSendsResolve, row.request, "", row.words)
		})
	}
	require.Empty(t, h.messages())
}

func TestDispatchHearsThatNobodyKnowsWhetherASessionRuns(t *testing.T) {
	h := newHub(t)
	h.follows("ses_stop", nil)
	h.open()
	failed := func(request fields) {
		t.Helper()
		h.dispatchIsRefused(native.DispatchEndpointSendsResolve, request, listenerwire.DispatchUnavailableFailed, errAbsenceUnknown.Error())
	}
	failed(toSend("ses_stop", dispatchPost("ses_stop", ""), fields{"connected_only": true}))
	failed(toSend("ses_nobody", dispatchPost("ses_nobody", "")))
	failed(fields{"read_only": "send", "session_id": "ses_nobody", "project": nil})
	failed(fields{"read_only": "live_move", "session_id": "ses_stop"})
	failed(fields{"read_only": "stopped_move", "session_id": "ses_stop"})
	require.Equal(t, "stopped", h.resolves(toSend("ses_stop", dispatchPost("ses_stop", ""))).Outcome, "its message waits in the log either way")
}

func TestAMessageOfDispatchThatTheLogHoldsIsResolvedWhateverIsKnownOfItsSession(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.open()
	item := dispatchPost("ses_nobody", "")
	require.Equal(t, "unknown", h.resolves(toSend("ses_nobody", item)).Outcome)
	agent := contracts.LegacyAgentSubject("ses_nobody")
	_, err := h.client.PublishAckAsKeptFor(testwait.Context(t), agent, item, bus.KeyedMsgID(item, agent), bus.Keep{})
	require.NoError(t, err)

	require.Equal(t, listenerwire.SendsResolveAnswer{Outcome: "stopped"}, h.resolves(toSend("ses_nobody", item)))

	h.runs("ses_nobody", "back again")
	require.Equal(t, listenerwire.SendsResolveAnswer{Outcome: "connected"}, h.resolves(toSend("ses_nobody", item)))
}

func TestDispatchReadsWhatIsKnownOfASession(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_run", []string{"CORE"})
	h.runs("ses_run", "the reader", "steer")
	h.follows("ses_stop", []string{"CORE"})
	h.open()
	read := func(session string, project any) listenerwire.SendsResolveAnswer {
		t.Helper()
		answer := h.resolves(fields{"read_only": "send", "session_id": session, "project": project})
		if answer.Session != nil && answer.Session.State != "unknown" {
			require.Positive(t, answer.Session.LastSeen)
			answer.Session.LastSeen = 0
		}
		return answer
	}
	session := func(of listenerwire.ResolvedSession) listenerwire.SendsResolveAnswer {
		return listenerwire.SendsResolveAnswer{Outcome: "session", Session: &of}
	}
	require.Equal(t, session(listenerwire.ResolvedSession{SessionID: "ses_run", State: "live", Title: "the reader", Capabilities: []string{"steer"}}), read("ses_run", "CORE"))
	require.Equal(t, session(listenerwire.ResolvedSession{SessionID: "ses_stop", State: "stopped", Capabilities: []string{}, FromRecord: true}), read("ses_stop", nil))
	require.Equal(t, listenerwire.SendsResolveAnswer{Outcome: "outside_projects"}, read("ses_run", "VAULT"))
	for _, id := range []string{"ses_nobody", "no session id"} {
		require.Equal(t, session(listenerwire.ResolvedSession{SessionID: id, State: "unknown", Capabilities: []string{}}), read(id, "VAULT"))
	}
}

func (h *hub) listOfPrincipal(session, scope, onBehalfOf string) {
	h.t.Helper()
	answer, err := native.EncodeTokenAnswer(native.TokenAnswer{Scope: scope, Projects: []string{"CORE"}, Owner: "fleet", BindingGeneration: 1, OnBehalfOf: onBehalfOf})
	require.NoError(h.t, err)
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: listentry.List{
		ContextID: strings.Repeat("c", 64), ListID: "list", Scope: answer, TakenOff: map[string][]string{}, Topics: []string{},
	}})
	require.NoError(h.t, err)
	_, err = h.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	require.NoError(h.t, err)
}

func TestDispatchReadsWhoMayMoveAStoppedSession(t *testing.T) {
	h := newHub(t)
	h.heard()
	const person = "person:alice@example.com"
	for _, session := range []string{"ses_person", "ses_run"} {
		h.listOfPrincipal(session, native.RoleScopePerson, person)
	}
	h.listOfPrincipal("ses_named", native.RoleScopeNamed, person)
	h.listOfPrincipal("ses_service", native.RoleScopeNamed, "service:nightly")
	h.runs("ses_run", "the reader")
	h.open()
	read := func(word, session string) listenerwire.SendsResolveAnswer {
		t.Helper()
		return h.resolves(fields{"read_only": word, "session_id": session})
	}
	owned := func(owner listenerwire.StoppedMoveOwner) listenerwire.SendsResolveAnswer {
		return listenerwire.SendsResolveAnswer{Outcome: "owner", Owner: &owner}
	}
	notFound := func(text string) listenerwire.SendsResolveAnswer {
		return listenerwire.SendsResolveAnswer{Outcome: "not_found", Error: text}
	}
	still := listenerwire.SendsResolveAnswer{Outcome: "still_registered", Error: "the session still has a registration"}

	require.Equal(t, owned(listenerwire.StoppedMoveOwner{SessionID: "ses_person", Person: "alice@example.com"}), read("stopped_move", "ses_person"))
	require.Equal(t, owned(listenerwire.StoppedMoveOwner{SessionID: "ses_named", Unsupported: true}), read("stopped_move", "ses_named"))
	require.Equal(t, owned(listenerwire.StoppedMoveOwner{SessionID: "ses_service", NonPerson: true}), read("stopped_move", "ses_service"))
	require.Equal(t, notFound("no authenticated stopped move owner is recorded"), read("stopped_move", "ses_nobody"))
	require.Equal(t, still, read("stopped_move", "ses_run"))
	require.Equal(t, still, read("stopped_move_registration", "ses_run"))
	require.Equal(t, notFound("no stopped move registration is recorded"), read("stopped_move_registration", "ses_person"))
	require.Equal(t, notFound("no authenticated live move registration is recorded"), read("live_move", "ses_run"))
	require.Equal(t, notFound("no live session ses_person"), read("live_move", "ses_person"))
	require.Equal(t, notFound("no live session no session id"), read("live_move", "no session id"))

	h.open(func(config *Config) {
		config.Clock = clocktest.New(time.Now().Add(contracts.SessionLiveWindow + time.Minute))
	})
	require.Equal(t, still, read("stopped_move", "ses_run"), "an unresponsive session can come back")
}
