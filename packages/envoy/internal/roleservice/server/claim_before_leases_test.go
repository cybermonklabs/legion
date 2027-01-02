package server

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const claimer = "ses_actor"

// subjectsOf counts the claims of session and records every other subject that names it, beside the answers to
// its calls.
func subjectsOf(t *testing.T, conn *nats.Conn, session, claimSubject, replies string) (claims func() int, others func() []string) {
	t.Helper()
	var mu sync.Mutex
	var claimed int
	var seen []string
	_, err := conn.Subscribe(">", func(message *nats.Msg) {
		if !strings.Contains(message.Subject, session) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case message.Subject == claimSubject:
			claimed++
		case strings.HasPrefix(message.Subject, replies+"."):
		default:
			seen = append(seen, message.Subject)
		}
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	claims = func() int {
		mu.Lock()
		defer mu.Unlock()
		return claimed
	}
	others = func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
	return claims, others
}

func TestASessionClaimBeforeTheLeasesAreLiveWaitsAMinuteAndItsRoleMailGoesToTheListener(t *testing.T) {
	t.Parallel()
	s := startGranted(t, roles.Group{Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}}, roles.Group{Side: roles.GroupListener})
	var next atomic.Pointer[native.RolePassAnswer]
	passed := standInOn(t, s.signIn(t, hubListener), func(native.RolePassRequest) *native.RolePassAnswer { return next.Load() })
	role, actor, sender := acme("reviewer"), s.session(t, claimer, named("ACME")), s.session(t, "ses_sender", named("ACME"))
	claimSubject, err := native.RoleServiceSubject(native.RoleCallVerbClaim, native.RoleCallerSession, claimer, actor.contextID)
	require.NoError(t, err)
	claims, reached := subjectsOf(t, s.admin, claimer, claimSubject, actor.replies)
	before := s.written(t)

	var answers []native.RoleClaimAnswer
	var sends []answered
	for i, listener := range []func(native.RolePassRequest) *native.RolePassAnswer{
		accepted(),
		answersWith(http.StatusNotFound, listenerwire.RoleRefusal{Error: "no holder", Reason: "unclaimed"}),
	} {
		answers = append(answers, actor.claim(t, role, soft, ""))
		next.Store(listener(native.RolePassRequest{}))
		id := []string{"publish.held", "publish.unheld"}[i]
		sends = append(sends, sender.send(t, sender.request(t, id, role, map[string]any{"source_session": "ses_sender"})))
	}

	require.Eventually(t, func() bool { return claims() == len(answers) }, 5*time.Second, 10*time.Millisecond, "the watch saw %d of the claims", claims())
	require.Empty(t, reached(), "a message reached the claiming session")
	require.EqualValues(t, len(sends), passed.count.Load(), "a send did not go to the listener")
	require.Equal(t, native.RoleSendOutcomeDelivered, sends[0].Outcome, "%+v", sends[0])
	require.Equal(t, &native.RoleSendHolder{Session: "ses_holder", HolderState: "live"}, sends[0].Holder)
	require.Equal(t, answered{RoleSendAnswer: native.RoleSendAnswer{PublicationID: "publish.unheld", Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalUnclaimed}}, sends[1])
	for i, answer := range answers {
		require.Equal(t, native.RoleClaimResultUnavailable, answer.Result, "claim %d: %+v", i, answer)
		require.GreaterOrEqual(t, answer.RetryAfterMs, uint64(time.Minute/time.Millisecond), "claim %d", i)
	}
	require.Equal(t, before, s.written(t), "a claim or a message was stored")
}

func TestAClaimThatNoServiceTakesHearsNoResponders(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	contextID := sessionContext(t, claimer, named("ACME"))
	subject, err := native.RoleServiceSubject(native.RoleCallVerbClaim, native.RoleCallerSession, claimer, contextID)
	require.NoError(t, err)
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, claimer, contextID)
	require.NoError(t, err)
	reply, answers := replies+".claim1", make(chan *nats.Msg, 1)
	_, err = conn.ChanSubscribe(reply, answers)
	require.NoError(t, err)
	body, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: "reviewer", Project: "ACME", ClientInstanceID: "p1", Mode: soft})
	require.NoError(t, err)
	require.NoError(t, conn.PublishRequest(subject, reply, body))
	answer := testwait.Receive(t, "the answer", answers)
	require.Equal(t, "503", answer.Header.Get("Status"))
	require.Empty(t, answer.Data)
}
