package programcalls

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	widgets    = "notifications.team.widgets"
	coreTriage = contracts.RoleTopicPrefix + "CORE.triage"
)

func TestATopicPublishCountsTheOtherSessionsThatFollowIt(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_a", nil, widgets)
	h.runs("ses_a", "the sender")
	h.follows("ses_b", nil, widgets)
	h.runs("ses_b", "a live reader")
	h.follows("ses_c", nil, widgets)
	h.follows("ses_d", nil, "notifications.team.gadgets")
	h.runs("ses_d", "a reader of another topic")
	h.open()
	publish := fields{"source": "agent", "source_session": "ses_a", "topic": widgets, "message": "hello", "idempotency_key": "k1"}

	first := h.publish(agent("ses_a"), publish).says(t, http.StatusOK)
	require.Equal(t, 2, *first.Recipients)
	require.Equal(t, 1, *first.Connected)
	again := h.publish(agent("ses_a"), publish).says(t, http.StatusOK)
	require.True(t, again.Duplicate)
	require.Equal(t, first.EventID, again.EventID)
	h.publish(script, fields{"topic": widgets, "message": "from a script"}).says(t, http.StatusOK)
	stored := h.onTopic(widgets)
	require.Len(t, stored, 2)
	require.Equal(t, "the sender", stored[0].Sender.Title)
}

func TestATopicPublishLeavesOutACountThatNobodyCanMake(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.open(func(config *Config) { config.Followers = behindFollowers{} })

	got := h.publish(script, fields{"topic": widgets, "message": "hello"}).says(t, http.StatusOK)
	require.Nil(t, got.Recipients)
	require.Nil(t, got.Connected)
	require.Len(t, h.onTopic(widgets), 1)
}

func TestWhatAPublishMayNotSay(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.open(func(config *Config) { config.LegionKeyPolicy = legionKeyEnforce })
	for name, row := range map[string]struct {
		change fields
		status int
	}{
		"no topic":                         {fields{"topic": ""}, http.StatusBadRequest},
		"no message":                       {fields{"message": ""}, http.StatusBadRequest},
		"a topic outside":                  {fields{"topic": "elsewhere.widgets"}, http.StatusBadRequest},
		"a session's topic":                {fields{"topic": "notifications.agent.ses_b"}, http.StatusBadRequest},
		"the lane of GitHub":               {fields{"topic": contracts.GithubTopicPrefix + "acme.widgets.push"}, http.StatusBadRequest},
		"a wildcard":                       {fields{"topic": "notifications.team.*"}, http.StatusBadRequest},
		"two keys":                         {fields{"dedupe_key": "a", "idempotency_key": "b"}, http.StatusBadRequest},
		"a reserved key":                   {fields{"dedupe_key": contracts.RoleForwardDedupePrefix + "a"}, http.StatusBadRequest},
		"a key of a daemon":                {fields{"dedupe_key": "legion-outbox-1"}, http.StatusForbidden},
		"a publisher's source":             {fields{"source": "github"}, http.StatusBadRequest},
		"a running session of a topic":     {fields{"connected_only": true}, http.StatusBadRequest},
		"a time to keep it":                {fields{"keep_for": "5m"}, http.StatusForbidden},
		"a post of Dispatch's":             {fields{"dispatch_post": fields{"kind": "comment", "id": "11111111-1111-4111-8111-111111111111"}}, http.StatusForbidden},
		"a role of a private project":      {fields{"topic": contracts.RoleTopicPrefix + "VAULT.triage"}, http.StatusForbidden},
		"a role whose name is no role's":   {fields{"topic": contracts.RoleTopicPrefix + "CORE.."}, http.StatusBadRequest},
		"a source session that only blank": {fields{"source_session": " "}, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			body := fields{"topic": widgets, "message": "hello"}
			for key, value := range row.change {
				body[key] = value
			}
			h.publish(script, body).says(t, row.status)
		})
	}
	require.Empty(t, h.messages())
	require.Empty(t, h.roles.took())
}

func TestARolePublishOfAnAgentAndOfAScriptGoesToTheRoleServiceAlone(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_h", []string{"CORE"})
	h.runs("ses_h", "the holder")
	h.roles.answers(native.RoleSendAnswer{
		Outcome: native.RoleSendOutcomeDelivered, EventID: "event-1",
		Holder: &native.RoleSendHolder{Session: "ses_h", Process: "ses_h-1", HolderEpoch: 3, HolderState: listenerwire.SessionLive},
	})
	h.open()

	got := h.publish(agent("ses_a", "CORE"), fields{"source": "agent", "source_session": "ses_a", "topic": coreTriage, "message": "hello", "idempotency_key": "k1"}).says(t, http.StatusOK)
	require.Equal(t, "ses_h", got.Holder)
	require.Equal(t, listenerwire.SessionLive, got.HolderState)
	require.Equal(t, uint64(3), got.HolderEpoch)
	require.Equal(t, "event-1", got.EventID)
	h.publish(script, fields{"topic": coreTriage, "message": "hello", "idempotency_key": "k1", "connected_only": true}).says(t, http.StatusOK)
	h.publish(script, fields{"topic": coreTriage, "message": "another text", "idempotency_key": "k1"}).says(t, http.StatusOK)

	took := h.roles.took()
	require.Len(t, took, 3)
	require.Equal(t, "publish.k1", took[0].PublicationID)
	require.Equal(t, []string{"CORE", "triage"}, []string{took[0].Project, took[0].Role})
	require.Equal(t, native.RoleCallerSession, took[0].Authority.Delegated.Kind)
	require.Equal(t, "ses_a", took[0].Authority.Delegated.Session)
	require.Equal(t, native.RoleCallerUnnamed, took[1].Authority.Delegated.Kind)
	require.Equal(t, native.RoleDeliveryConnectedOnly, took[1].DeliveryMode)
	require.NotEqual(t, took[1].PublicationID, took[2].PublicationID)
	require.Empty(t, h.messages())
	require.Equal(t, int64(3), counted(h.front.counters.roleSends, "delivery_status", "delivered"))
}

func TestWhatTheRoleServiceSaysOfAMessage(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.follows("ses_h", []string{"CORE"})
	h.follows("ses_hidden", []string{"VAULT"})
	h.roles.holds("ses_h", "CORE", "review", native.HolderGone)
	h.open()
	holder := &native.RoleSendHolder{Session: "ses_h", Process: "ses_h-1", HolderEpoch: 3, HolderState: listenerwire.SessionGone}
	refused := func(reason string, holder *native.RoleSendHolder) native.RoleSendAnswer {
		return native.RoleSendAnswer{Outcome: native.RoleSendOutcomeRefused, Reason: reason, Holder: holder}
	}
	for name, row := range map[string]struct {
		answer       native.RoleSendAnswer
		status       int
		reason, code string
		holder       string
		delivery     string
	}{
		"stored":                  {native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "event-1"}, http.StatusAccepted, "", "", "", "kept"},
		"nobody holds it":         {refused(native.RoleSendRefusalUnclaimed, nil), http.StatusNotFound, string(roles.Unclaimed), "", "", "skipped"},
		"its holder is gone":      {refused(native.RoleSendRefusalHolderLapsed, holder), http.StatusNotFound, string(roles.Lapsed), "", "ses_h", "failed"},
		"no session runs":         {refused(native.RoleSendRefusalSessionStopped, nil), http.StatusConflict, "", "", "", "failed"},
		"a mode it does not take": {refused(native.RoleSendRefusalForbiddenMode, nil), http.StatusForbidden, "capability", "", "", "failed"},
		"another's key":           {refused(native.RoleSendRefusalKeyTaken, nil), http.StatusConflict, "", "", "", "failed"},
		"too large":               {refused(native.RoleSendRefusalTooLarge, nil), http.StatusRequestEntityTooLarge, "", "", "", "failed"},
		"another project":         {refused(native.RoleSendRefusalTopicNotInProject, nil), http.StatusForbidden, "", "", "", "failed"},
		"another sender":          {refused(native.RoleSendRefusalSenderMismatch, nil), http.StatusForbidden, "", "", "", "failed"},
		"too many": {native.RoleSendAnswer{Outcome: native.RoleSendOutcomeUnavailable, Reason: native.RoleUnavailableSenderRateLimited, RetryAfterMS: 2500},
			http.StatusTooManyRequests, "sender_rate_limited", "", "", "failed"},
		"not now": {native.RoleSendAnswer{Outcome: native.RoleSendOutcomeUnavailable, RetryAfterMS: native.RoleUnavailableRetryMS},
			http.StatusServiceUnavailable, "", listenerwire.CodeNotSent, "", "failed"},
		"perhaps": {native.RoleSendAnswer{Outcome: native.RoleSendOutcomeUnavailable, Reason: native.RoleUnavailableMaybeStored, RetryAfterMS: native.RoleUnavailableRetryMS},
			http.StatusServiceUnavailable, "", listenerwire.CodeMaybeStored, "", "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			h.roles.answers(row.answer)
			before := counted(h.front.counters.roleSends, "delivery_status", row.delivery)
			answer := h.publish(agent("ses_a", "CORE"), fields{"source_session": "ses_a", "topic": coreTriage, "message": "hello"})
			got := answer.says(t, row.status)
			require.Equal(t, row.reason, got.Reason)
			require.Equal(t, row.code, got.Code)
			require.Equal(t, row.holder, got.Holder)
			require.Equal(t, row.status == http.StatusAccepted, got.Kept)
			require.Equal(t, row.status >= http.StatusTooManyRequests, answer.header.Get("Retry-After") != "")
			require.Equal(t, before+1, counted(h.front.counters.roleSends, "delivery_status", row.delivery))
		})
	}
	h.roles.answers(refused(native.RoleSendRefusalHolderLapsed, &native.RoleSendHolder{Session: "ses_hidden", HolderState: listenerwire.SessionGone}))
	hidden := h.publish(agent("ses_a", "CORE"), fields{"source_session": "ses_a", "topic": coreTriage, "message": "hello"})
	require.Equal(t, string(roles.Unclaimed), hidden.says(t, http.StatusNotFound).Reason)
	require.NotContains(t, hidden.body, "ses_hidden")

	h.roles.answers(refused(native.RoleSendRefusalUnclaimed, nil))
	bare := h.publish(script, fields{"topic": contracts.RoleTopicPrefix + "review", "message": "hello"}).says(t, http.StatusNotFound)
	require.Contains(t, bare.Error, contracts.RoleTopicPrefix+"CORE.review")
	require.Empty(t, h.messages())
}

func TestAPublishWithoutASenderHearsThatNothingWasKept(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_h", []string{"CORE"})
	h.roles.holds("ses_h", "CORE", "triage", native.HolderGone)
	h.roles.answers(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalNoSourceSession})
	h.open()

	kept := h.publish(script, fields{"topic": coreTriage, "message": "hello"}).says(t, http.StatusNotFound)
	require.Equal(t, string(roles.Lapsed), kept.Reason)
	require.Equal(t, "ses_h", kept.Holder)
	require.Contains(t, kept.Error, nothingKept)
	unkept := h.publish(script, fields{"topic": coreTriage, "message": "hello", "keep": false}).says(t, http.StatusNotFound)
	require.NotContains(t, unkept.Error, nothingKept)
	h.publish(agent("ses_a", "CORE"), fields{"source_session": "ses_a", "topic": coreTriage, "message": "hello", "keep": false}).says(t, http.StatusBadRequest)
}

func TestARolePublishSaysWhetherTheServiceMayHaveTakenIt(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.open()
	publish := fields{"topic": coreTriage, "message": "hello"}

	h.roles.garbles(true)
	require.Equal(t, listenerwire.CodeMaybeStored, h.publish(script, publish).says(t, http.StatusServiceUnavailable).Code)
	require.NoError(t, h.roles.service.Unsubscribe())
	require.NoError(t, h.admin.Flush())
	require.Equal(t, listenerwire.CodeNotSent, h.publish(script, publish).says(t, http.StatusServiceUnavailable).Code)
}

func TestDispatchAsksTheRoleServiceItself(t *testing.T) {
	t.Setenv(dispatchPrincipalEnvVar, dispatchName)
	h := newHub(t)
	h.heard()
	h.open()
	dispatch := Caller{Principal: dispatchName}

	sent := h.publish(dispatch, fields{"source": "dispatch", "topic": coreTriage, "message": "hello", "dispatch_post": fields{"kind": "comment", "id": "11111111-1111-4111-8111-111111111111"}})
	require.Equal(t, listenerwire.CodeNotSent, sent.says(t, http.StatusServiceUnavailable).Code)
	require.Equal(t, listenerwire.CodeBusUnanswered, h.get(dispatch, rolesRoute+"CORE.triage").says(t, http.StatusServiceUnavailable).Code)
	require.Equal(t, listenerwire.CodeNotSent,
		h.send(dispatch, fields{"source": "dispatch", "target_session": "ses_b", "message": "hello", "role": "triage"}).says(t, http.StatusServiceUnavailable).Code)
	require.Empty(t, h.roles.took())
	require.Equal(t, int64(3), counted(h.front.counters.tryAgain, "cause", "dispatch_through_listener"))
}

func TestARoleMessageSaysWhoSentIt(t *testing.T) {
	t.Setenv(finishedBodyLimitEnvVar, "1")
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.follows("ses_a", []string{"CORE"})
	h.runs("ses_a", "the sender")
	h.follows("ses_hidden", []string{"VAULT"})
	h.runs("ses_hidden", "secret work")
	h.roles.holds("ses_a", "CORE", "review", native.HolderLive)
	h.roles.answers(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "event-1"})
	h.open()
	require.Equal(t, []string{"ses_a"}, listed(t, h.get(script, sessionsRoute)))
	publish := func(caller Caller, payload string) answer {
		return h.publish(caller, fields{"source": "agent", "source_session": caller.Token.Session, "topic": coreTriage, "message": "hello", "payload": payload})
	}

	publish(agent("ses_a", "CORE"), "a").says(t, http.StatusAccepted)
	publish(agent("ses_hidden", "CORE", "VAULT"), "a").says(t, http.StatusAccepted)
	took := h.roles.took()
	require.Len(t, took, 2)
	var shown, hidden contracts.Envelope
	require.NoError(t, json.Unmarshal(took[0].Envelope, &shown))
	require.NoError(t, json.Unmarshal(took[1].Envelope, &hidden))
	require.Equal(t, &contracts.EnvelopeSender{SessionID: "ses_a", Title: "the sender", Roles: []string{"CORE.review"}, Machine: "box", Cwd: "/work/ses_a"}, shown.Sender)
	require.Equal(t, &contracts.EnvelopeSender{SessionID: "ses_hidden"}, hidden.Sender)

	shown.Sender = nil
	size, _, err := copyrules.FinishedBody(shown)
	require.NoError(t, err)
	const clockDigits = 20
	fits := strings.Repeat("a", int(copyrules.MaxFinishedBody-size-clockDigits))
	require.Contains(t, publish(agent("ses_a", "CORE"), fits).says(t, http.StatusRequestEntityTooLarge).Error, "finished body")
	require.Len(t, h.roles.took(), 2)
}

func TestARoleMessageThatIsNotKeptIsAnsweredAsSent(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.roles.answers(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "event-1"})
	h.open()
	daemon := agent("ses_daemon", "CORE")
	daemon.Daemon, daemon.DaemonProject = true, "CORE"
	publish := fields{"source": "agent", "source_session": "ses_daemon", "topic": coreTriage, "message": "hello", "keep": false}

	got := h.publish(daemon, publish)
	require.False(t, got.says(t, http.StatusOK).Kept, got.body)
	require.Equal(t, "event-1", got.says(t, http.StatusOK).EventID)
	require.Equal(t, int64(1), counted(h.front.counters.roleSends, "delivery_status", "delivered"))
	publish["keep"] = true
	require.True(t, h.publish(daemon, publish).says(t, http.StatusAccepted).Kept)
}

func TestATokenThatCannotBeProvedIsRefusedBeforeWhatItsMessageAsks(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.open()
	unproved := Caller{Broker: true, Token: ciphertoken.Caller{Session: "ses_a", Projects: []string{"CORE"}}}
	h.publish(unproved, fields{"source_session": "ses_a", "topic": coreTriage, "message": "hello", "keep": false}).says(t, http.StatusForbidden)
}

func TestCountingTheRecipientsNeverHoldsAPublishUp(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.roles.hushes()
	now := clocktest.New(time.Now())
	h.open(func(config *Config) { config.Clock = now })
	notice := contracts.LegionNoticeTopicPrefix + "core" + contracts.ControllerNoticeSuffix

	answered := make(chan answer, 1)
	began := now.Now()
	go func() { answered <- h.publish(script, fields{"topic": notice, "message": "hello"}) }()
	now.AwaitArmedAt(t, "the end of the wait for who holds the role", began.Add(500*time.Millisecond))
	now.Advance(500 * time.Millisecond)
	got := testwait.Receive(t, "the answer", answered).says(t, http.StatusOK)
	require.Nil(t, got.Recipients)
	require.Nil(t, got.Connected)
	require.Len(t, h.onTopic(notice), 1)
}

func TestAListThatNobodyUnderstandsLeavesTheCountsOut(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_b", nil, widgets)
	_, err := h.js.Publish(native.SessionListPrefix+"ses_garbled", []byte("no list"))
	require.NoError(t, err)
	h.open()

	got := h.publish(script, fields{"topic": "notifications.team.gadgets", "message": "hello"})
	require.Nil(t, got.says(t, http.StatusOK).Recipients, got.body)
	require.Nil(t, got.says(t, http.StatusOK).Connected, got.body)
}

func TestAMessageWithoutAllOfItsSenderIsLoggedOnce(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.unfinishedPrivateProjects()
	h.follows("ses_a", []string{"CORE"})
	h.runs("ses_a", "the sender")
	logs := &logtest.Buffer{}
	h.open(func(config *Config) { config.Logger = logging.NewWithWriter("box", logs) })

	h.publish(agent("ses_a", "CORE"), fields{"source_session": "ses_a", "topic": widgets, "message": "hello"}).says(t, http.StatusOK)
	require.Equal(t, &contracts.EnvelopeSender{SessionID: "ses_a"}, h.onTopic(widgets)[0].Sender)
	require.Equal(t, 1, strings.Count(logs.String(), "could not read all that a message says of its sender"), logs.String())
}
