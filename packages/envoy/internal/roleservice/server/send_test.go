package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func accepted() func(native.RolePassRequest) *native.RolePassAnswer {
	return answersWith(http.StatusOK, listenerwire.PublishResponse{Envelope: storedMessage(), Holder: "ses_holder", HolderState: "live"})
}

func storedMessage() listenerwire.Envelope {
	return listenerwire.Envelope{EventID: "event-stored", Source: "agent", SourceSession: sender}
}

func TestEachAnswerOfTheListenerBecomesOneOutcome(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRig(t, url)
	var next atomic.Pointer[native.RolePassAnswer]
	listener := newStandIn(t, url, func(native.RolePassRequest) *native.RolePassAnswer { return next.Load() })
	session, daemon := newSession(t, url, sender, full(named("INFRA"))), newCaller(t, url, native.RoleCallerDaemon, "infra", "")
	refused := func(reason string) answered {
		return answered{RoleSendAnswer: native.RoleSendAnswer{Outcome: native.RoleSendOutcomeRefused, Reason: reason}}
	}
	unavailable := func(reason string, retry uint64) answered {
		return answered{RoleSendAnswer: native.RoleSendAnswer{Outcome: native.RoleSendOutcomeUnavailable, Reason: reason, RetryAfterMS: retry}}
	}
	delivered := func(holder *native.RoleSendHolder) answered {
		return answered{RoleSendAnswer: native.RoleSendAnswer{Outcome: native.RoleSendOutcomeDelivered, EventID: "event-stored", Holder: holder}}
	}
	stored := answered{RoleSendAnswer: native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "event-stored"}}
	epoch := int64(7)
	withEpoch, taken := storedMessage(), listenerwire.Envelope{EventID: "event-other", Topic: "notifications.role.INFRA.reviewer"}
	withEpoch.HolderEpoch = &epoch
	lapsed := func(state listenerwire.SessionState) listenerwire.RoleRefusal {
		return listenerwire.RoleRefusal{Error: "lapsed", Reason: "holder_lapsed", Holder: "ses_holder", HolderEpoch: 7, HolderState: state, ClientInstanceID: "process-a"}
	}
	holderLapsed := func(state string) answered {
		want := refused(native.RoleSendRefusalHolderLapsed)
		want.Holder = &native.RoleSendHolder{Session: "ses_holder", Process: "process-a", HolderEpoch: 7, HolderState: state}
		return want
	}
	lapsedIn := func(process string) listenerwire.RoleRefusal {
		body := lapsed("unresponsive")
		body.ClientInstanceID = process
		return body
	}
	holderLapsedIn := func(process string) answered {
		want := holderLapsed("unresponsive")
		want.Holder.Process = process
		return want
	}
	for i, row := range []struct {
		name          string
		status        int
		body          any
		retryAfterMS  uint64
		connectedOnly bool
		fromDaemon    bool
		fields        map[string]any
		want          answered
	}{
		{name: "delivered", status: 200, body: listenerwire.PublishResponse{Envelope: withEpoch, Holder: "ses_holder", HolderState: "live"},
			want: delivered(&native.RoleSendHolder{Session: "ses_holder", HolderEpoch: 7, HolderState: "live"})},
		{name: "repeat of a delivered message", status: 200, body: listenerwire.PublishResponse{Envelope: storedMessage(), Duplicate: true, Holder: "ses_holder"}, want: delivered(&native.RoleSendHolder{Session: "ses_holder"})},
		{name: "delivered to a holder that the listener hides", status: 200, body: listenerwire.PublishResponse{Envelope: storedMessage()}, want: delivered(nil)},
		{name: "handed to a Legion daemon", status: 200, body: listenerwire.PublishResponse{Envelope: storedMessage(), Recipient: "ses_stopped"}, want: delivered(&native.RoleSendHolder{Session: "ses_stopped"})},
		{name: "kept", status: 202, body: listenerwire.PublishResponse{Envelope: storedMessage(), Kept: true, Holder: "ses_holder"}, want: stored},
		{name: "delivered under a key that another sender's message has", status: 200, body: listenerwire.PublishResponse{Envelope: taken, Duplicate: true}, want: refused(native.RoleSendRefusalKeyTaken)},
		{name: "kept under a key that another sender's message has", status: 202, body: listenerwire.PublishResponse{Envelope: taken, Duplicate: true, Kept: true}, want: refused(native.RoleSendRefusalKeyTaken)},
		{name: "acceptance that names no message", status: 200, body: map[string]any{}, want: unavailable(native.RoleUnavailableMaybeStored, 1000)},
		{name: "no holder", status: 404, body: listenerwire.RoleRefusal{Error: "no holder", Reason: "unclaimed"}, want: refused(native.RoleSendRefusalUnclaimed)},
		{name: "lapsed holder", status: 404, body: lapsed("unresponsive"), want: holderLapsed("unresponsive")},
		{name: "lapsed holder with the longest process that fits", status: 404, body: lapsedIn(strings.Repeat("p", 64)), want: holderLapsedIn(strings.Repeat("p", 64))},
		{name: "lapsed holder with a process that does not fit", status: 404, body: lapsedIn(strings.Repeat("p", 65)), want: holderLapsedIn("")},
		{name: "no source session", status: 404, body: listenerwire.RoleRefusal{Code: listenerwire.CodeRoleNotKept, Error: "no holder; nothing was kept", Reason: "unclaimed"},
			want: refused(native.RoleSendRefusalNoSourceSession)},
		{name: "no source session and a lapsed holder", status: 404, body: listenerwire.RoleRefusal{Code: listenerwire.CodeRoleNotKept, Error: "lapsed; nothing was kept", Reason: "holder_lapsed", Holder: "ses_holder", HolderState: "gone"},
			want: refused(native.RoleSendRefusalNoSourceSession)},
		{name: "no holder for a message that names no source session", status: 404, body: listenerwire.RoleRefusal{Error: "no holder", Reason: "unclaimed"}, fields: map[string]any{"source_session": nil},
			want: refused(native.RoleSendRefusalUnclaimed)},
		{name: "no holder for a daemon", status: 404, fromDaemon: true, body: listenerwire.RoleRefusal{Error: "no holder", Reason: "unclaimed"}, fields: map[string]any{"source_session": nil},
			want: refused(native.RoleSendRefusalUnclaimed)},
		{name: "unresponsive holder for a daemon", status: 404, fromDaemon: true, body: lapsed("unresponsive"), fields: map[string]any{"source_session": nil}, want: holderLapsed("unresponsive")},
		{name: "gone holder for a daemon", status: 404, fromDaemon: true, body: lapsed("gone"), fields: map[string]any{"source_session": nil}, want: holderLapsed("gone")},
		{name: "stopped session", status: 409, connectedOnly: true, body: listenerwire.APIError{Error: "role INFRA.reviewer has no live holder"}, want: refused(native.RoleSendRefusalSessionStopped)},
		{name: "too large", status: 413, body: listenerwire.APIError{Error: "too large"}, want: refused(native.RoleSendRefusalTooLarge)},
		{name: "delivery mode", status: 403, body: listenerwire.CapabilityRefusal{Error: "takes no aside", Reason: "capability", Holder: "ses_holder"}, want: refused(native.RoleSendRefusalForbiddenMode)},
		{name: "private project", status: 403, body: listenerwire.EdgeRefusal{Error: "a private project", Reason: "topic_not_in_project"}, want: refused(native.RoleSendRefusalTopicNotInProject)},
		{name: "sender's budget", status: 429, retryAfterMS: 12000, body: listenerwire.SenderRateLimited{Error: "limited", Reason: "sender_rate_limited", RetryAfterSeconds: 12},
			want: unavailable(native.RoleUnavailableSenderRateLimited, 12000)},
		{name: "maybe stored", status: 503, retryAfterMS: 1000, body: listenerwire.APIError{Error: "not acknowledged", Code: listenerwire.CodeMaybeStored}, want: unavailable(native.RoleUnavailableMaybeStored, 1000)},
		{name: "bus unavailable", status: 503, retryAfterMS: 1000, body: listenerwire.APIError{Error: "the bus did not answer"}, want: unavailable("", 1000)},
		{name: "not stored in the window", status: 504, body: listenerwire.RoleSendFailure{Error: "not stored within 4s", Reason: "delivery_failed", Attempts: 3}, want: unavailable("", 1000)},
		{name: "unreadable claim", status: 500, body: listenerwire.APIError{Error: "the claim record is unreadable"}, want: unavailable("", 1000)},
		{name: "denied publish", status: 403, body: listenerwire.APIError{Error: listenerwire.PublishDeniedPrefix + ": denied"}, want: unavailable("", 1000)},
		{name: "invalid request", status: 400, body: listenerwire.APIError{Error: "message is required", Expected: []string{"message"}}, want: answered{code: "400", text: "message is required"}},
		{name: "another refusal with no reason", status: 403, body: listenerwire.APIError{Error: "only the daemon may use this key"}, want: answered{code: "403", text: "only the daemon may use this key"}},
		{name: "key of another message", status: 409, body: listenerwire.APIError{Error: "use a new key"}, want: answered{code: "409", text: "use a new key"}},
		{name: "refusal with no text", status: 400, body: map[string]any{}, want: answered{code: "400", text: "Bad Request"}},
		{name: "refusal that cannot be read", status: 404, body: map[string]any{"error": "no holder", "reason": 7}, want: unavailable(native.RoleUnavailableMaybeStored, 1000)},
		{name: "too large that cannot be read", status: 413, body: map[string]any{"error": 7}, want: unavailable(native.RoleUnavailableMaybeStored, 1000)},
	} {
		t.Run(row.name, func(t *testing.T) {
			listenerAnswers := answersWith(row.status, row.body)(native.RolePassRequest{})
			listenerAnswers.RetryAfterMS = row.retryAfterMS
			next.Store(listenerAnswers)
			from, scope := session, full(named("INFRA"))
			if row.fromDaemon {
				from, scope = daemon, behind("daemon:infra", named("INFRA"))
			}
			request := sendOf(t, fmt.Sprintf("publish.answer-%d", i), scope, row.fields)
			if row.connectedOnly {
				request.DeliveryMode = native.RoleDeliveryConnectedOnly
			}
			if row.want.code == "" {
				row.want.PublicationID = request.PublicationID
			}
			before := listener.count.Load()
			require.Equal(t, row.want, from.send(t, request))
			require.Equal(t, before+1, listener.count.Load(), "the hand-overs of one send")
		})
	}
}

func TestALimitedMembersAgentIsHeldToItsLoginWhereAListenerServesTheRole(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	pass := NewPass(conn, slog.New(slog.DiscardHandler), NewSends(metrics.New()))
	var sent atomic.Pointer[native.RolePassAnswer]
	listener := newStandIn(t, url, func(native.RolePassRequest) *native.RolePassAnswer { return sent.Load() })
	var read atomic.Pointer[native.RoleLeaseRead]
	var questions atomic.Int64
	_, err := conn.Subscribe(native.RolePassReadSubject, func(message *nats.Msg) {
		questions.Add(1)
		body, err := native.EncodeRoleLeaseRead(*read.Load())
		if err != nil || message.Respond(body) != nil {
			t.Errorf("the stand-in could not answer: %v", err)
		}
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	limitedTo := func(projects ...string) native.CanonicalScope {
		scope := named(projects...)
		scope.Member = native.TokenMemberLimited
		return scope
	}
	by := func(scope native.CanonicalScope) Caller {
		return Caller{
			Subject:  native.RoleServiceCaller{Kind: native.RoleCallerSession, Identity: sender, ContextID: sessionContext(t, sender, scope)},
			Verified: native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: sender, Session: sender, Scope: scope},
		}
	}
	send := func(id string, scope native.CanonicalScope) (native.RoleSendAnswer, error) {
		answer, err := pass.Send(t.Context(), by(scope), sendOf(t, id, scope, nil))
		if err == nil {
			_, unfit := native.EncodeRoleSendAnswer(answer)
			require.NoError(t, unfit, "%+v", answer)
		}
		return answer, err
	}
	ask := func(scope native.CanonicalScope) native.RoleLeaseRead {
		return pass.Read(t.Context(), by(scope), native.RoleLeaseReadRequest{Role: "reviewer", Project: "INFRA"})
	}

	for i, holder := range []string{"ses_holder", sender} {
		kept := holder == sender
		sent.Store(answersWith(http.StatusOK, listenerwire.PublishResponse{Envelope: storedMessage(), Holder: holder, HolderState: "live"})(native.RolePassRequest{}))
		whole, err := send(fmt.Sprintf("publish.full-%d", i), full(named("INFRA")))
		require.NoError(t, err)
		require.Equal(t, holder, whole.Holder.Session)
		cut, err := send(fmt.Sprintf("publish.limited-%d", i), limitedTo("INFRA"))
		require.NoError(t, err)
		require.Equal(t, native.RoleSendOutcomeDelivered, cut.Outcome)
		require.Equal(t, kept, cut.Holder != nil, "a send hears of the holder %s", holder)

		sent.Store(answersWith(http.StatusNotFound, listenerwire.RoleRefusal{Error: "lapsed", Reason: "holder_lapsed", Holder: holder, HolderEpoch: 7, HolderState: "gone"})(native.RolePassRequest{}))
		whole, err = send(fmt.Sprintf("publish.lapsed-full-%d", i), full(named("INFRA")))
		require.NoError(t, err)
		require.Equal(t, native.RoleSendRefusalHolderLapsed, whole.Reason)
		cut, err = send(fmt.Sprintf("publish.lapsed-%d", i), limitedTo("INFRA"))
		require.NoError(t, err)

		held := native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{Session: holder, HolderState: native.HolderLive, LastSeen: new(int64(1))}}
		read.Store(&held)
		require.Equal(t, held, ask(full(named("INFRA"))))
		wantRefused := native.RoleSendAnswer{PublicationID: cut.PublicationID, Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalUnclaimed}
		wantRead := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
		if kept {
			wantRefused.Reason, wantRefused.Holder, wantRead = native.RoleSendRefusalHolderLapsed, whole.Holder, held
		}
		require.Equal(t, wantRefused, cut, "a refused send hears of the holder %s", holder)
		require.Equal(t, wantRead, ask(limitedTo("INFRA")), "a read of the role that %s holds", holder)
	}

	sent.Store(answersWith(http.StatusConflict, listenerwire.APIError{Error: "the copy for ses_holder is not its own"})(native.RolePassRequest{}))
	_, err = send("publish.text-full", full(named("INFRA")))
	require.ErrorContains(t, err, "ses_holder")
	_, err = send("publish.text-limited", limitedTo("INFRA"))
	require.Equal(t, &RequestError{Status: http.StatusConflict, Message: "Conflict"}, err)

	sends, reads := listener.count.Load(), questions.Load()
	outside, err := send("publish.outside", limitedTo("CORE"))
	require.NoError(t, err)
	require.Equal(t, native.RoleSendAnswer{PublicationID: "publish.outside", Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalTopicNotInProject}, outside)
	require.Equal(t, native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}, ask(limitedTo("CORE")))
	require.Equal(t, []int64{sends, reads}, []int64{listener.count.Load(), questions.Load()}, "no listener is asked about a project that the login does not name")
	_, err = send("publish.outside-full", full(named("CORE")))
	require.Error(t, err)
	require.Equal(t, sends+1, listener.count.Load(), "a full member's send goes to the listener")
}

func TestTheHandOverCarriesTheSendAndItsVerifiedCaller(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRig(t, url)
	listener := newStandIn(t, url, accepted())
	scope, ceiling := named("INFRA"), behind("listener:listener-a", everyProject())
	ofDaemon, ofDispatch := behind("daemon:infra", scope), behind("dispatch:dispatch-a", everyProject())
	delegated := native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: sender, Session: sender, Process: "process-a", Scope: scope}
	contextID, err := native.ListenerContextID("listener-a", ceiling)
	require.NoError(t, err)
	fromListener := sendOf(t, "publish.delegated", scope, nil)
	fromListener.Authority = native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &delegated}
	direct := sendOf(t, "publish.direct", scope, map[string]any{"payload": "a <b> & \n second line"})
	direct.DeliveryMode = native.RoleDeliveryConnectedOnly
	again := sendOf(t, "publish.kept", ofDispatch, map[string]any{"source": "dispatch", "source_session": nil})
	again.PublicationID = bus.KeptAttemptMsgID("publish.kept", "INFRA.reviewer", 2)
	for _, row := range []struct {
		name    string
		caller  *caller
		request native.RoleSendRequest
		want    native.VerifiedDelegatedCaller
	}{
		{"session", newSession(t, url, sender, scope), direct, native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: sender, Session: sender, Scope: scope}},
		{"listener for a session", newCaller(t, url, native.RoleCallerListener, "listener-a", contextID), fromListener, delegated},
		{"daemon", newCaller(t, url, native.RoleCallerDaemon, "infra", ""), sendOf(t, "legion-outbox:1", ofDaemon, nil), native.VerifiedDelegatedCaller{Kind: native.RoleCallerDaemon, Identity: "infra", Scope: ofDaemon}},
		{"Dispatch's second attempt", newCaller(t, url, native.RoleCallerDispatch, "dispatch-a", ""), again, native.VerifiedDelegatedCaller{Kind: native.RoleCallerDispatch, Identity: "dispatch-a", Scope: ofDispatch}},
	} {
		require.Equal(t, native.RoleSendOutcomeDelivered, row.caller.send(t, row.request).Outcome, row.name)
		require.Equal(t, native.RolePassRequest{
			PublicationID: row.request.PublicationID, Envelope: row.request.Envelope, DeliveryMode: row.request.DeliveryMode, Caller: row.want,
		}, testwait.Receive(t, "the hand-over", listener.passes), row.name)
	}
}

func TestASendThatIsNotItsCallersOwnReachesNoListener(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRig(t, url)
	listener := newStandIn(t, url, accepted())
	scope, readOnly, owned, bound, ceiling := named("INFRA"), named("INFRA"), named("INFRA"), named("INFRA"), behind("listener:listener-a", everyProject())
	readOnly.ReadOnly, owned.Owner, bound.BindingGeneration = true, "legion-infra", 1
	session := newSession(t, url, sender, scope)
	reader := newSession(t, url, sender, readOnly)
	daemon, dispatch := newCaller(t, url, native.RoleCallerDaemon, "infra", ""), newCaller(t, url, native.RoleCallerDispatch, "dispatch-a", "")
	contextID, err := native.ListenerContextID("listener-a", ceiling)
	require.NoError(t, err)
	fromDispatch := map[string]any{"source": "dispatch", "source_session": nil}
	alone := sendOf(t, "listener-alone", scope, nil)
	alone.Authority = native.RoleRequestAuthority{Ceiling: &ceiling}
	otherRole := sendOf(t, "other-role", scope, nil)
	otherRole.Role = "implementer"
	attempt := sendOf(t, "publish.kept", scope, nil)
	attempt.PublicationID = bus.KeptAttemptMsgID("publish.kept", "INFRA.reviewer", 2)
	for _, row := range []struct {
		name         string
		caller       *caller
		request      native.RoleSendRequest
		code, reason string
	}{
		{"scope that the subject does not prove", session, sendOf(t, "forged-scope", named("INFRA", "SECRET"), nil), "", native.RoleSendRefusalForbiddenCaller},
		{"right to write that the subject does not prove", reader, sendOf(t, "forged-write", scope, nil), "", native.RoleSendRefusalForbiddenCaller},
		{"owner that the subject does not prove", session, sendOf(t, "forged-owner", owned, nil), "", native.RoleSendRefusalForbiddenCaller},
		{"binding that the subject does not prove", session, sendOf(t, "forged-binding", bound, nil), "", native.RoleSendRefusalForbiddenCaller},
		{"person that the subject does not prove", session, sendOf(t, "forged-person", behind("person:babbage@example.com", scope), nil), "", native.RoleSendRefusalForbiddenCaller},
		{"session with every project", session, sendOf(t, "forged-all", everyProject(), nil), "", native.RoleSendRefusalForbiddenCaller},
		{"service with another scope than its configured one", daemon, sendOf(t, "forged-service", behind("daemon:infra", everyProject()), nil), "", native.RoleSendRefusalForbiddenCaller},
		{"Dispatch on behalf of another one", dispatch, sendOf(t, "forged-dispatch", behind("dispatch:dispatch-b", everyProject()), fromDispatch), "", native.RoleSendRefusalForbiddenCaller},
		{"Dispatch on behalf of a person", dispatch, sendOf(t, "forged-dispatch-person", everyProject(), fromDispatch), "", native.RoleSendRefusalForbiddenCaller},
		{"service that no row names", newCaller(t, url, native.RoleCallerDaemon, "docs", ""), sendOf(t, "unlisted", behind("daemon:docs", scope), nil), "", native.RoleSendRefusalForbiddenCaller},
		{"topic of another role", session, otherRole, "400", ""},
		{"topic of no role", session, sendOf(t, "team-topic", scope, map[string]any{"topic": "notifications.team.a"}), "400", ""},
		{"id that is not the envelope's key", session, attempt, "400", ""},
		{"another session as the source", session, sendOf(t, "source-session", scope, map[string]any{"source_session": "ses_other"}), "", native.RoleSendRefusalSenderMismatch},
		{"scope that may only read", reader, sendOf(t, "read-only", readOnly, nil), "", native.RoleSendRefusalForbiddenCaller},
		{"listener for nobody", newCaller(t, url, native.RoleCallerListener, "listener-a", contextID), alone, "", native.RoleSendRefusalForbiddenCaller},
	} {
		answer := row.caller.send(t, row.request)
		require.Equal(t, row.code, answer.code, "%s: %+v", row.name, answer)
		require.Equal(t, row.reason, answer.Reason, "%s: %+v", row.name, answer)
	}
	require.Equal(t, native.RoleSendOutcomeDelivered, session.send(t, sendOf(t, "own", scope, nil)).Outcome)
	require.EqualValues(t, 1, listener.count.Load(), "only the caller's own send was handed over")
}

func TestEachCallerStatesItsOwnSourceAlone(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRig(t, url)
	listener := newStandIn(t, url, accepted())
	scope, ceiling := named("INFRA"), behind("listener:listener-a", everyProject())
	ofDaemon, ofOperator, ofDispatch := behind("daemon:infra", scope), behind("operator:operator-a", scope), behind("dispatch:dispatch-a", everyProject())
	contextID, err := native.ListenerContextID("listener-a", ceiling)
	require.NoError(t, err)
	session, speaker := newSession(t, url, sender, scope), newCaller(t, url, native.RoleCallerListener, "listener-a", contextID)
	delegating := func(caller native.VerifiedDelegatedCaller) native.RoleRequestAuthority {
		return native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &caller}
	}
	handedOver := 0
	for _, from := range []struct {
		name      string
		caller    *caller
		authority native.RoleRequestAuthority
		own       string
	}{
		{"session", session, native.RoleRequestAuthority{Scope: &scope}, "agent"},
		{"daemon", newCaller(t, url, native.RoleCallerDaemon, "infra", ""), native.RoleRequestAuthority{Scope: &ofDaemon}, "agent"},
		{"operator", newCaller(t, url, native.RoleCallerOperator, "operator-a", ""), native.RoleRequestAuthority{Scope: &ofOperator}, "agent"},
		{"dispatch", newCaller(t, url, native.RoleCallerDispatch, "dispatch-a", ""), native.RoleRequestAuthority{Scope: &ofDispatch}, "dispatch"},
		{"listener for a session", speaker, delegating(native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: sender, Session: sender, Scope: scope}), "agent"},
	} {
		for _, source := range []string{"agent", "human", "envoy", "github", "slack", "whatsapp", "ghostwispr", "dispatch", "dispatch-repair", "legion-daemon"} {
			request := sendOf(t, "publish.source", scope, map[string]any{"source": source, "source_session": nil})
			request.Authority = from.authority
			answer := from.caller.send(t, request)
			if source == from.own {
				require.Equal(t, native.RoleSendOutcomeDelivered, answer.Outcome, "%s from a %s: %+v", source, from.name, answer)
				handedOver++
				continue
			}
			require.Equal(t, "403", answer.code, "%s from a %s: %+v", source, from.name, answer)
		}
	}
	thenSpelled := func(id, source, other string) native.RoleSendRequest {
		request := sendOf(t, id, scope, map[string]any{"source": source})
		request.Envelope = append(bytes.TrimSuffix(request.Envelope, []byte("}")), fmt.Sprintf(`,"Source":%q}`, other)...)
		return request
	}
	require.Equal(t, "403", session.send(t, thenSpelled("source-twice", "dispatch", "agent")).code)
	require.Equal(t, "400", session.send(t, thenSpelled("own-spelling", "agent", "human")).code, "a listener refuses a second spelling of a name too")
	require.EqualValues(t, handedOver, listener.count.Load())
}

func TestAFaultOfTheAuthorityIsRefusedAndTheMessagesOwnFaultIsAnError(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRig(t, url)
	listener := newStandIn(t, url, accepted())
	raw := func(value any) json.RawMessage {
		text, err := json.Marshal(value)
		require.NoError(t, err)
		return text
	}
	forbidden := func(id string) answered {
		return answered{RoleSendAnswer: native.RoleSendAnswer{PublicationID: id, Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalForbiddenCaller}}
	}
	const id = "publish.fault"
	for _, from := range []struct {
		name   string
		caller *caller
		scope  native.CanonicalScope
		fields map[string]any
	}{
		{"session", newSession(t, url, sender, named("INFRA")), named("INFRA"), map[string]any{}},
		{"dispatch", newCaller(t, url, native.RoleCallerDispatch, "dispatch-a", ""), behind("dispatch:dispatch-a", everyProject()), map[string]any{"source": "dispatch", "source_session": nil}},
		{"daemon", newCaller(t, url, native.RoleCallerDaemon, "infra", ""), behind("daemon:infra", named("INFRA")), map[string]any{"source_session": nil}},
	} {
		var sound map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(encoded(t, sendOf(t, id, from.scope, from.fields)), &sound))
		authority, onBehalfOf := string(sound["authority"]), `"on_behalf_of":"`+from.scope.OnBehalfOf+`"`
		require.Equal(t, 1, strings.Count(authority, onBehalfOf), authority)
		fromGitHub := maps.Clone(from.fields)
		fromGitHub["source"] = "github"
		messages := []struct {
			name, member, code string
			value              json.RawMessage
		}{
			{"broken envelope", "envelope", "400", raw("{}")},
			{"id that is not the envelope's key", "publication_id", "400", raw("publish.other")},
			{"source of another publisher", "envelope", "403", raw(string(envelope(t, id, fromGitHub)))},
		}
		ask := func(request map[string]json.RawMessage) answered {
			answer, err := from.caller.ask(t, raw(request))
			require.NoError(t, err)
			return answer
		}
		for _, message := range messages {
			request := maps.Clone(sound)
			request[message.member] = message.value
			require.Equal(t, message.code, ask(request).code, "%s: sound authority, %s", from.name, message.name)
		}
		for _, fault := range []struct{ name, authority string }{
			{"missing", ""},
			{"unreadable", `"none"`},
			{"without on_behalf_of", strings.Replace(authority, ","+onBehalfOf, "", 1)},
			{"with a member that this release does not know", strings.Replace(authority, onBehalfOf, onBehalfOf+`,"later":true`, 1)},
			{"of another caller", strings.Replace(authority, from.scope.OnBehalfOf, "person:babbage@example.com", 1)},
		} {
			require.NotEqual(t, authority, fault.authority, fault.name)
			request := maps.Clone(sound)
			delete(request, "authority")
			if fault.authority != "" {
				request["authority"] = json.RawMessage(fault.authority)
			}
			require.Equal(t, forbidden(id), ask(request), "%s: authority %s", from.name, fault.name)
			for _, message := range messages {
				both := maps.Clone(request)
				both[message.member] = message.value
				require.Equal(t, message.code, ask(both).code, "%s: authority %s, %s", from.name, fault.name, message.name)
			}
		}
	}
	ceiling := behind("listener:listener-a", everyProject())
	contextID, err := native.ListenerContextID("listener-a", ceiling)
	require.NoError(t, err)
	attempt := sendOf(t, "publish.kept", ceiling, map[string]any{"source": "dispatch", "source_session": nil})
	attempt.PublicationID = bus.KeptAttemptMsgID("publish.kept", "INFRA.reviewer", 2)
	speaker := newCaller(t, url, native.RoleCallerListener, "listener-a", contextID)
	for _, row := range []struct {
		name         string
		request      native.RoleSendRequest
		code, reason string
	}{
		{"a session's message", sendOf(t, "publish.session", ceiling, nil), "", native.RoleSendRefusalForbiddenCaller},
		{"a later attempt of Dispatch's", attempt, "400", ""},
		{"a message of Dispatch's", sendOf(t, "publish.dispatch", ceiling, map[string]any{"source": "dispatch", "source_session": nil}), "403", ""},
		{"a person's message", sendOf(t, "publish.person", ceiling, map[string]any{"source": "human"}), "403", ""},
	} {
		var delegated map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(encoded(t, row.request), &delegated))
		delegated["authority"] = json.RawMessage(`"none"`)
		answer, err := speaker.ask(t, raw(delegated))
		require.NoError(t, err)
		require.Equal(t, []string{row.code, row.reason}, []string{answer.code, answer.Reason}, "a listener with an unreadable authority sends %s: %+v", row.name, answer)
	}
	require.Zero(t, listener.count.Load())
}

func TestAnAnswerGoesOnlyToTheCallersOwnReplySubject(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRig(t, url)
	listener := newStandIn(t, url, accepted())
	scope, ceiling := named("INFRA"), behind("listener:listener-a", everyProject())
	ofDispatch, ofDaemon, ofOperator := behind("dispatch:dispatch-a", everyProject()), behind("daemon:infra", scope), behind("operator:operator-a", scope)
	contextID, err := native.ListenerContextID("listener-a", ceiling)
	require.NoError(t, err)
	of := func(authority native.RoleRequestAuthority) func(id string) []byte {
		return func(id string) []byte {
			request := sendOf(t, id, scope, nil)
			if authority.Scope == &ofDispatch {
				request = sendOf(t, id, scope, map[string]any{"source": "dispatch", "source_session": nil})
			}
			request.Authority = authority
			return encoded(t, request)
		}
	}
	delegated := native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: sender, Session: sender, Process: "process-a", Scope: scope}
	conn := testnats.Connect(t, url)
	var foreign []*nats.Subscription
	for i, row := range []struct {
		caller  *caller
		request func(id string) []byte
	}{
		{newSession(t, url, sender, scope), of(native.RoleRequestAuthority{Scope: &scope})},
		{newCaller(t, url, native.RoleCallerListener, "listener-a", contextID), of(native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &delegated})},
		{newCaller(t, url, native.RoleCallerDispatch, "dispatch-a", ""), of(native.RoleRequestAuthority{Scope: &ofDispatch})},
		{newCaller(t, url, native.RoleCallerDaemon, "infra", ""), of(native.RoleRequestAuthority{Scope: &ofDaemon})},
		{newCaller(t, url, native.RoleCallerOperator, "operator-a", ""), of(native.RoleRequestAuthority{Scope: &ofOperator})},
	} {
		inbox, _, found := strings.Cut(row.caller.replies, ".roles")
		require.True(t, found, row.caller.replies)
		for _, reply := range []string{fmt.Sprintf("elsewhere.%d", i), inbox + ".a"} {
			answers, err := conn.SubscribeSync(reply)
			require.NoError(t, err)
			foreign = append(foreign, answers)
			require.NoError(t, conn.PublishMsg(&nats.Msg{Subject: row.caller.subject, Reply: reply, Data: row.request("foreign")}))
		}
		require.NoError(t, conn.Flush())
		own := fmt.Sprintf("own-%d", i)
		answer, err := row.caller.ask(t, row.request(own))
		require.NoError(t, err)
		require.Equal(t, native.RoleSendOutcomeDelivered, answer.Outcome, "%s: %+v", row.caller.subject, answer)
		require.Equal(t, own, testwait.Receive(t, "the hand-over", listener.passes).PublicationID, row.caller.subject)
	}
	require.NoError(t, conn.Flush())
	for _, answers := range foreign {
		pending, _, err := answers.Pending()
		require.NoError(t, err)
		require.Zero(t, pending, answers.Subject)
	}
}

func TestAPublicationIDNamesTheEnvelopesOneMessage(t *testing.T) {
	t.Parallel()
	const key, role = "publish.post-1", "INFRA.reviewer"
	kinds := []string{native.RoleCallerSession, native.RoleCallerDaemon, native.RoleCallerDispatch, native.RoleCallerOperator}
	second := bus.KeptAttemptMsgID(key, role, 2)
	first := strings.TrimSuffix(second, "2")
	for _, row := range []struct {
		name, id string
		takes    []string
	}{
		{"the dedupe key", key, kinds},
		{"attempt 2", second, []string{native.RoleCallerDispatch}},
		{"attempt 3", bus.KeptAttemptMsgID(key, role, 3), []string{native.RoleCallerDispatch}},
		{"attempt 1 in that form", first + "1", nil},
		{"attempt 1 as it is stored", bus.KeptAttemptMsgID(key, role, 1), nil},
		{"attempt 02", first + "02", nil},
		{"attempt +2", first + "+2", nil},
		{"another role's attempt", bus.KeptAttemptMsgID(key, "INFRA.implementer", 2), nil},
		{"another key's attempt", bus.KeptAttemptMsgID("publish.post-2", role, 2), nil},
		{"another key", "publish.post-2", nil},
	} {
		for _, kind := range kinds {
			source := "agent"
			if kind == native.RoleCallerDispatch {
				source = "dispatch"
			}
			request := sendOf(t, key, everyProject(), map[string]any{"source": source, "source_session": nil})
			request.PublicationID = row.id
			stated, err := listenerwire.DecodeEnvelope(request.Envelope)
			require.NoError(t, err)
			refusal := checkMessage(kind, request, stated)
			var takes bool
			for _, taken := range row.takes {
				takes = takes || taken == kind
			}
			if takes {
				require.Nil(t, refusal, "%s from %s", row.name, kind)
				continue
			}
			require.NotNil(t, refusal, "%s from %s", row.name, kind)
			require.Equal(t, http.StatusBadRequest, refusal.Status)
			require.Contains(t, refusal.Message, "publication_id must equal the envelope's dedupe_key")
		}
	}
}

func TestAnEnvelopeStatesEachFieldOnce(t *testing.T) {
	t.Parallel()
	const key = "publish.post-1"
	for _, row := range []struct {
		name, member string
		takes        bool
	}{
		{"a field that stands twice", `"dedupe_key":"` + key + `"`, false},
		{"a field again in another case", `"Topic":"notifications.role.infra-implementer"`, false},
		{"a member that is no field, in any case", `"note":1,"Note":2`, true},
	} {
		for kind, source := range map[string]string{native.RoleCallerSession: "agent", native.RoleCallerDispatch: "dispatch"} {
			request := sendOf(t, key, everyProject(), map[string]any{"source": source, "source_session": nil})
			request.Envelope = append([]byte("{"+row.member+","), request.Envelope[1:]...)
			stated, err := listenerwire.DecodeEnvelope(request.Envelope)
			require.NoError(t, err)
			refusal := checkMessage(kind, request, stated)
			if row.takes {
				require.Nil(t, refusal, "%s from %s", row.name, kind)
				continue
			}
			require.NotNil(t, refusal, "%s from %s", row.name, kind)
			require.Equal(t, http.StatusBadRequest, refusal.Status)
			require.Contains(t, refusal.Message, "states a field in two ways")
		}
	}
}

func TestAnEnvelopeStatesNoOtherRoleThanTheRequest(t *testing.T) {
	t.Parallel()
	const key = "publish.post-1"
	for stated, takes := range map[string]bool{"INFRA.reviewer": true, "PRIV.reviewer": false, "INFRA.tester": false, "no role": false} {
		request := sendOf(t, key, everyProject(), map[string]any{"source": "agent", "source_session": nil, "role": stated})
		request.PublicationID = key
		envelope, err := listenerwire.DecodeEnvelope(request.Envelope)
		require.NoError(t, err)
		refusal := checkMessage(native.RoleCallerDaemon, request, envelope)
		if takes {
			require.Nil(t, refusal, stated)
			continue
		}
		require.NotNil(t, refusal, stated)
		require.Equal(t, http.StatusBadRequest, refusal.Status)
		require.Contains(t, refusal.Message, "the envelope's role is not role")
	}
}

func TestAProjectThatTheMessageNamesDecidesNothing(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRig(t, url)
	listener := newStandIn(t, url, accepted())
	session := newSession(t, url, sender, named("INFRA"))
	plain := sendOf(t, "publish.projects", named("INFRA"), nil)
	foreign := plain
	foreign.Projects = []string{"INFRA", "SECRET"}
	require.Equal(t, session.send(t, plain), session.send(t, foreign))
	require.Equal(t, testwait.Receive(t, "the first hand-over", listener.passes), testwait.Receive(t, "the second hand-over", listener.passes))
}

func TestNoListenerIsAnsweredAtOnce(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	r := newRigWaiting(t, url, 24*time.Hour)
	answer := newSession(t, url, sender, named("INFRA")).send(t, sendOf(t, "publish.alone", named("INFRA"), nil))
	require.Equal(t, answered{RoleSendAnswer: native.RoleSendAnswer{PublicationID: "publish.alone", Outcome: native.RoleSendOutcomeUnavailable, RetryAfterMS: native.RoleUnavailableRetryMS}}, answer)
	require.Contains(t, r.logs.String(), `"handover":"no_listener"`)
}

func TestASendThatGetsNoAnswerMayBeStoredAndItsRepeatStoresNothingMore(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "STORED", Subjects: []string{"stored"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	first := true
	newStandIn(t, url, func(request native.RolePassRequest) *native.RolePassAnswer {
		if _, err := js.Publish("stored", request.Envelope, nats.MsgId(request.PublicationID)); err != nil {
			t.Errorf("store the hand-over: %v", err)
		}
		if first {
			first = false
			return nil
		}
		return answersWith(http.StatusAccepted, listenerwire.PublishResponse{Envelope: storedMessage(), Kept: true})(request)
	})
	session, request := newSession(t, url, sender, named("INFRA")), sendOf(t, "publish.silent", named("INFRA"), nil)
	impatient := newRigWaiting(t, url, 100*time.Millisecond)
	answer := session.send(t, request)
	require.Equal(t, native.RoleSendOutcomeUnavailable, answer.Outcome)
	require.Equal(t, native.RoleUnavailableMaybeStored, answer.Reason)
	require.EqualValues(t, native.RoleUnavailableRetryMS, answer.RetryAfterMS)
	require.Contains(t, impatient.logs.String(), `"handover":"no_answer"`)
	require.NoError(t, impatient.endpoint.Stop(testwait.Context(t)))
	newRigWaiting(t, url, 24*time.Hour)
	require.Equal(t, native.RoleSendOutcomeStored, session.send(t, request).Outcome)
	info, err := js.StreamInfo("STORED")
	require.NoError(t, err)
	require.EqualValues(t, 1, info.State.Msgs)
}

func silentFor(id string) func(native.RolePassRequest) *native.RolePassAnswer {
	answer := accepted()
	return func(request native.RolePassRequest) *native.RolePassAnswer {
		if strings.HasPrefix(request.PublicationID, id) {
			return nil
		}
		return answer(request)
	}
}

func TestASilentListenerHoldsUpNoOtherSend(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRigWaiting(t, url, 24*time.Hour)
	listener := newStandIn(t, url, silentFor("publish.silent"))
	session := newSession(t, url, sender, named("INFRA"))
	silent := session.begin(t, sendOf(t, "publish.silent", named("INFRA"), nil))
	require.Equal(t, "publish.silent", testwait.Receive(t, "the first hand-over", listener.passes).PublicationID)
	require.Equal(t, native.RoleSendOutcomeDelivered, session.send(t, sendOf(t, "publish.second", named("INFRA"), nil)).Outcome)
	require.Empty(t, silent)
}

type faulty struct {
	name         string
	request      native.RoleSendRequest
	code, reason string
}

func faultyFrom(t *testing.T) []faulty {
	t.Helper()
	scope := named("INFRA")
	otherRole, attempt := sendOf(t, "other-role", scope, nil), sendOf(t, "publish.kept", scope, nil)
	otherRole.Role = "implementer"
	attempt.PublicationID = bus.KeptAttemptMsgID("publish.kept", "INFRA.reviewer", 2)
	return []faulty{
		{"topic of another role", otherRole, "400", ""},
		{"topic of no role", sendOf(t, "team-topic", scope, map[string]any{"topic": "notifications.team.a"}), "400", ""},
		{"id that is not the envelope's key", attempt, "400", ""},
		{"source of another publisher", sendOf(t, "source-github", scope, map[string]any{"source": "github"}), "403", ""},
		{"another session as the source", sendOf(t, "source-session", scope, map[string]any{"source_session": "ses_other"}), "", native.RoleSendRefusalSenderMismatch},
		{"scope that the subject does not prove", sendOf(t, "forged-scope", named("INFRA", "SECRET"), nil), "", native.RoleSendRefusalForbiddenCaller},
	}
}

type recorder chan string

func (r recorder) Send(_ context.Context, _ Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	r <- request.PublicationID
	return native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeStored, EventID: "event-stored"}, nil
}

func TestNoSenderGetsASendAtFault(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn, given := testnats.Connect(t, url), make(recorder, 32)
	_, err := Serve(conn, given, trustedHere(), NewSends(metrics.New()), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	readOnly := named("INFRA")
	readOnly.ReadOnly = true
	session, reader := newSession(t, url, sender, named("INFRA")), newSession(t, url, sender, readOnly)
	for _, row := range faultyFrom(t) {
		answer := session.send(t, row.request)
		require.Equal(t, []string{row.code, row.reason}, []string{answer.code, answer.Reason}, "%s: %+v", row.name, answer)
	}
	require.Equal(t, native.RoleSendRefusalForbiddenCaller, reader.send(t, sendOf(t, "read-only", readOnly, nil)).Reason)
	require.Equal(t, native.RoleSendOutcomeStored, session.send(t, sendOf(t, "sound", named("INFRA"), nil)).Outcome)
	require.Equal(t, "sound", testwait.Receive(t, "the sound send", given))
	require.Empty(t, given)
}

func TestASendPastTheBoundIsAnsweredAtOnce(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	newRigWaiting(t, url, 24*time.Hour)
	listener := newStandIn(t, url, silentFor("publish.silent"))
	session := newSession(t, url, sender, named("INFRA"))
	for i := range maxSends {
		session.begin(t, sendOf(t, fmt.Sprintf("publish.silent-%d", i), named("INFRA"), nil))
	}
	for range maxSends {
		testwait.Receive(t, "a hand-over", listener.passes)
	}
	answer := session.send(t, sendOf(t, "publish.over", named("INFRA"), nil))
	require.Equal(t, answered{RoleSendAnswer: native.RoleSendAnswer{PublicationID: "publish.over", Outcome: native.RoleSendOutcomeUnavailable, RetryAfterMS: native.RoleUnavailableRetryMS}}, answer)
	for _, row := range faultyFrom(t) {
		answer := session.send(t, row.request)
		require.Equal(t, []string{row.code, row.reason}, []string{answer.code, answer.Reason}, "%s: %+v", row.name, answer)
	}
	require.Empty(t, listener.passes)
}

func TestAStopAnswersTheSendThatRunsAndTakesNoOther(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	r := newRigWaiting(t, url, 24*time.Hour)
	release := make(chan struct{})
	answer := accepted()
	listener := newStandIn(t, url, func(request native.RolePassRequest) *native.RolePassAnswer {
		<-release
		return answer(request)
	})
	session := newSession(t, url, sender, named("INFRA"))
	running := session.begin(t, sendOf(t, "publish.running", named("INFRA"), nil))
	testwait.Receive(t, "the hand-over", listener.passes)
	stopped := make(chan error, 1)
	go func() { stopped <- r.endpoint.Stop(testwait.Context(t)) }()
	testwait.Eventually(t, "the endpoint to take no send", func() bool {
		_, err := session.ask(t, encoded(t, sendOf(t, "publish.late", everyProject(), nil)))
		return err == nats.ErrNoResponders
	})
	waitsForSends(t, r.endpoint, stopped)
	close(release)
	require.Equal(t, native.RoleSendOutcomeDelivered, testwait.Receive(t, "the running send's answer", running).Outcome)
	require.NoError(t, testwait.Receive(t, "the stop", stopped))
}

type lateRequest struct {
	micro.Request
	subject, reply string
	data           []byte
}

func (r lateRequest) Subject() string { return r.subject }
func (r lateRequest) Reply() string   { return r.reply }
func (r lateRequest) Data() []byte    { return r.data }

func TestASendThatArrivesDuringAStopIsUnavailable(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	r := newRig(t, url)
	listener := newStandIn(t, url, accepted())
	session := newSession(t, url, sender, named("INFRA"))
	require.NoError(t, r.endpoint.Stop(testwait.Context(t)))
	reply := session.conn.NewInbox()
	answers, err := session.conn.SubscribeSync(reply)
	require.NoError(t, err)
	require.NoError(t, session.conn.Flush())
	r.endpoint.take(lateRequest{subject: session.subject, reply: reply, data: encoded(t, sendOf(t, "publish.late", named("INFRA"), nil))})
	message, err := answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	answer, err := native.DecodeRoleSendAnswer(message.Data)
	require.NoError(t, err)
	require.Equal(t, native.RoleSendAnswer{PublicationID: "publish.late", Outcome: native.RoleSendOutcomeUnavailable, RetryAfterMS: native.RoleUnavailableRetryMS}, answer)
	require.Empty(t, listener.passes)
}

func TestAStopEndsWithItsContext(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	r := newRigWaiting(t, url, 24*time.Hour)
	listener := newStandIn(t, url, silentFor("publish.silent"))
	newSession(t, url, sender, named("INFRA")).begin(t, sendOf(t, "publish.silent", named("INFRA"), nil))
	testwait.Receive(t, "the hand-over", listener.passes)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, r.endpoint.Stop(ctx), context.Canceled)
}

func TestASendThatFitsOnlyTheFirstHopIsTooLarge(t *testing.T) {
	t.Parallel()
	const limit = 8192
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", limit), []string{"-js"}, true)
	newRig(t, url)
	listener := newStandIn(t, url, accepted())
	id := "ses_" + strings.Repeat("a", 100)
	session := newSession(t, url, id, named("INFRA"))
	request := func(payload int) native.RoleSendRequest {
		return sendOf(t, "publish.size", named("INFRA"), map[string]any{"source_session": id, "payload": strings.Repeat("<", payload)})
	}
	scope := named("INFRA")
	passSize := func(send native.RoleSendRequest) int {
		body, err := native.EncodeRolePassRequest(native.RolePassRequest{PublicationID: send.PublicationID, Envelope: send.Envelope, DeliveryMode: send.DeliveryMode,
			Caller: native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: id, Session: id, Scope: scope}})
		require.NoError(t, err)
		return len(body)
	}
	fits := request(0)
	fits.Envelope = bytes.Replace(fits.Envelope, []byte(`"payload":""`), []byte(`"payload":"`+strings.Repeat("x", limit-passSize(fits))+`"`), 1)
	require.Equal(t, limit, passSize(fits))
	require.Equal(t, native.RoleSendOutcomeDelivered, session.send(t, fits).Outcome)
	over := fits
	over.Envelope = bytes.Replace(fits.Envelope, []byte(`"payload":"`), []byte(`"payload":"x`), 1)
	require.LessOrEqual(t, len(encoded(t, over)), limit, "the first hop takes the send")
	answer := session.send(t, over)
	require.Equal(t, native.RoleSendOutcomeRefused, answer.Outcome)
	require.Equal(t, native.RoleSendRefusalTooLarge, answer.Reason)
	require.EqualValues(t, 1, listener.count.Load())
}

func TestEachSendIsLoggedOnce(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	r := newRig(t, url)
	newStandIn(t, url, accepted())
	session := newSession(t, url, sender, named("INFRA"))
	session.send(t, sendOf(t, "publish.passed", named("INFRA"), nil))
	session.send(t, sendOf(t, "publish.forged", everyProject(), nil))
	logs := r.logs.String()
	require.Equal(t, 1, strings.Count(logs, "publish.passed"), logs)
	require.Equal(t, 1, strings.Count(logs, "publish.forged"), logs)
	for _, field := range []string{`"handover":"answered"`, `"listener_status":200`, `"caller":"` + sender + `"`, `"outcome":"delivered","reason":""`,
		`"outcome":"refused","reason":"forbidden_caller","error":"native: the authority of session ses_sender does not match`} {
		require.Contains(t, logs, field)
	}
}

func TestNoLogLineHoldsTheTextOfAMessage(t *testing.T) {
	t.Parallel()
	const words, number, letter = "words-of-a-message", "7316529480137.25", "Ж"
	url := testnats.URL(t)
	r := newRig(t, url)
	newStandIn(t, url, accepted())
	session := newSession(t, url, sender, named("INFRA"))
	of := func(id string, field string, value any) []byte {
		return envelope(t, id, map[string]any{"payload_summary": words, "payload": words, field: value})
	}
	twice := of("publish.two-ways", "body", nil)
	for id, message := range map[string]struct {
		envelope []byte
		code     string
	}{
		"publish.read":     {of("publish.read", "body", nil), ""},
		"publish.no-text":  {of("publish.no-text", "trace_id", json.Number(number)), "400"},
		"publish.no-whole": {of("publish.no-whole", "issued_at", json.Number(number)), "400"},
		"publish.no-json":  {[]byte(letter + words), "400"},
		"publish.two-ways": {append([]byte(`{"Payload":"`+words+`",`), twice[1:]...), "400"},
	} {
		body := encoded(t, sendOf(t, id, named("INFRA"), nil))
		plain, err := json.Marshal(string(envelope(t, id, nil)))
		require.NoError(t, err)
		stated, err := json.Marshal(string(message.envelope))
		require.NoError(t, err)
		require.Equal(t, 1, bytes.Count(body, plain), "%s", body)
		answer, err := session.ask(t, bytes.Replace(body, plain, stated, 1))
		require.NoError(t, err)
		require.Equal(t, message.code, answer.code, "%s: %+v", id, answer)
	}
	logs := r.logs.String()
	require.Contains(t, logs, "publish.read")
	require.Equal(t, 4, strings.Count(logs, "role send refused"), logs)
	for _, mark := range []string{words, number, letter} {
		require.NotContains(t, logs, mark)
	}
}

func TestWhoStandsBehindASendIsInNoLogLineAndNoAnswer(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	r := newRig(t, url)
	newStandIn(t, url, accepted())
	scope, ceiling := named("INFRA"), behind("listener:listener-a", everyProject())
	contextID, err := native.ListenerContextID("listener-a", ceiling)
	require.NoError(t, err)
	session, listener := newSession(t, url, sender, scope), newCaller(t, url, native.RoleCallerListener, "listener-a", contextID)
	direct := sendOf(t, "publish.behind", scope, nil)
	delegated := direct
	delegated.Authority = native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &native.VerifiedDelegatedCaller{
		Kind: native.RoleCallerSession, Identity: sender, Session: sender, Process: "process-a", Scope: scope,
	}}
	const forbidden = native.RoleSendRefusalForbiddenCaller
	rows := []struct{ name, onBehalfOf, direct, delegated string }{
		{"the caller's own", `"person:lovelace@example.com"`, "", ""},
		{"another person", `"person:lovelace@example.org"`, forbidden, ""},
		{"empty", `""`, forbidden, forbidden},
		{"with a space", `"person:lovelace @example.com"`, forbidden, forbidden},
		{"outside ASCII", `"person:lovelace@ex\u00e4mple.com"`, forbidden, forbidden},
		{"too long", `"person:lovelace@` + strings.Repeat("e", 512) + `"`, forbidden, forbidden},
		{"a list", `["person:lovelace@example.com"]`, forbidden, forbidden},
		{"an object", `{"who":"person:lovelace@example.com"}`, forbidden, forbidden},
	}
	for _, row := range rows {
		for _, sent := range []struct {
			from    *caller
			request native.RoleSendRequest
			reason  string
		}{{session, direct, row.direct}, {listener, delegated, row.delegated}} {
			body := encoded(t, sent.request)
			require.Equal(t, 1, bytes.Count(body, []byte(`"on_behalf_of":"`+person+`"`)), "%s", body)
			answer, err := sent.from.ask(t, bytes.Replace(body, []byte(`"`+person+`"`), []byte(row.onBehalfOf), 1))
			require.NoError(t, err, row.name)
			require.Equal(t, sent.reason, answer.Reason, "%s: %+v", row.name, answer)
			require.Empty(t, answer.text, row.name)
		}
	}
	logs := r.logs.String()
	require.Equal(t, 2*len(rows), strings.Count(logs, `"caller_kind"`), logs)
	require.NotContains(t, logs, "lovelace")
}

func waitsForSends(t *testing.T, endpoint *Endpoint, stopped <-chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "it took every free place and waited for the send that runs", "the stop", stopped, func() (int, bool) {
		return len(endpoint.slots), len(endpoint.slots) == cap(endpoint.slots)
	})
}
