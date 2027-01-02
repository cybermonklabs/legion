package programcalls

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

func subagentOf(session, child string) string {
	return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(session)) + "~" + child
}

func TestAnAgentAndAScriptReachASessionWithNoOldStore(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_a", []string{"CORE"})
	h.runs("ses_a", "the sender")
	h.follows("ses_b", []string{"CORE"})
	h.runs("ses_b", "the reader")
	h.open()

	got := h.send(agent("ses_a", "CORE"), fields{"source": "agent", "source_session": "ses_a", "target_session": "ses_b", "message": "from an agent"}).says(t, http.StatusOK)
	require.Equal(t, listenerwire.SendConnected, got.State)
	require.Equal(t, listenerwire.SessionLive, got.RecipientState)
	require.Equal(t, "ses_b", got.Recipient)
	require.Equal(t, "the sender", got.Sender.Title)
	h.send(script, fields{"target_session": "ses_b", "message": "from a script"}).says(t, http.StatusOK)

	mail := h.mailOf("ses_b")
	require.Len(t, mail, 2)
	require.Equal(t, "from an agent", mail[0].PayloadSummary)
	require.Equal(t, got.EventID, mail[0].EventID)
	require.Equal(t, "box", mail[0].Sender.Machine)
	require.Equal(t, "from a script", mail[1].PayloadSummary)
	require.Nil(t, mail[1].Sender)
	for _, bucket := range []string{"envoy_sessions", "envoy_known_sessions", "envoy_interests", "envoy_roles"} {
		_, err := h.js.KeyValue(bucket)
		require.ErrorIs(t, err, nats.ErrBucketNotFound, bucket)
	}
}

func TestAStoppedSessionGetsItsMailUnlessTheSenderAsksForARunningOne(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_b", nil)
	h.open()

	plain := h.send(script, fields{"target_session": "ses_b", "message": "read this later"}).says(t, http.StatusOK)
	require.Equal(t, listenerwire.SendStopped, plain.State)
	require.Equal(t, listenerwire.SessionGone, plain.RecipientState)
	require.NotZero(t, plain.LastSeen)
	h.send(script, fields{"target_session": "ses_b", "message": "only now", "connected_only": true}).says(t, http.StatusConflict)
	require.Len(t, h.mailOf("ses_b"), 1)
}

func TestNobodyCallsASessionStoppedWhileItsServiceWasAway(t *testing.T) {
	h := newHub(t)
	h.privateProjects()
	h.follows("ses_b", nil)
	h.open()

	got := h.send(script, fields{"target_session": "ses_b", "message": "only now", "connected_only": true})
	require.Equal(t, listenerwire.CodeNotSent, got.says(t, http.StatusServiceUnavailable).Code)
	require.NotEmpty(t, got.header.Get("Retry-After"))
	require.Equal(t, listenerwire.CodeNotSent,
		h.send(script, fields{"target_session": "ses_nobody", "message": "hello"}).says(t, http.StatusServiceUnavailable).Code)
	require.Empty(t, h.messages())
}

func TestASendStoresNothingForASessionThatNobodyKnows(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.writeList("ses_moved", nil, listentry.List{Topics: []string{}, Ended: "move", LeftBy: new(uint64(7))})
	h.open()

	for _, target := range []string{"ses_nobody", "ses_moved"} {
		got := h.send(script, fields{"target_session": target, "message": "hello"}).says(t, http.StatusNotFound)
		require.Equal(t, listenerwire.SessionGone, got.State)
		require.Contains(t, got.Error, contracts.NoLiveSession+" "+target)
	}
	require.Empty(t, h.messages())
}

func TestTheAnswerOfAKeyedSendHoldsForItsRepeats(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_a", nil)
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	h.open()
	send := fields{"source": "agent", "source_session": "ses_a", "target_session": "ses_b", "message": "once", "idempotency_key": "k1", "connected_only": true}

	first := h.send(agent("ses_a"), send).says(t, http.StatusOK)
	require.False(t, first.Duplicate)
	h.stops("ses_b")
	second := h.send(agent("ses_a"), send).says(t, http.StatusOK)
	require.True(t, second.Duplicate)
	require.Equal(t, first.EventID, second.EventID)
	require.Len(t, h.mailOf("ses_b"), 1)
}

func TestAnotherSendersKeyTellsNothingOfItsMessage(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_a", nil)
	h.follows("ses_b", nil)
	h.follows("ses_c", nil)
	h.runs("ses_b", "the reader")
	h.open()
	h.send(agent("ses_a"), fields{"source": "agent", "source_session": "ses_a", "target_session": "ses_b", "message": "the first text", "idempotency_key": "k1"}).says(t, http.StatusOK)
	other := fields{"source": "agent", "source_session": "ses_c", "target_session": "ses_b", "message": "the second text", "idempotency_key": "k1"}

	plain := h.send(agent("ses_c"), other)
	require.Equal(t, "the second text", plain.says(t, http.StatusOK).PayloadSummary)
	require.True(t, plain.says(t, http.StatusOK).Duplicate)
	require.NotContains(t, plain.body, "the first text")
	require.NotContains(t, plain.body, "ses_a")

	told := h.send(agent("ses_c"), other, listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	require.Equal(t, h.mailOf("ses_b")[0].EventID, told.says(t, http.StatusOK).EventID)
	require.NotContains(t, told.body, "the first text")
	require.NotContains(t, told.body, "the second text")
	require.Len(t, h.mailOf("ses_b"), 1)
}

func TestASessionOfAPrivateProjectLooksLikeNone(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.follows("ses_hidden", []string{"VAULT"})
	h.runs("ses_hidden", "secret work")
	h.open()
	to := func(target string) fields { return fields{"target_session": target, "message": "hello"} }

	hidden := h.send(script, to("ses_hidden"))
	unknown := h.send(script, to("ses_absent"))
	require.Equal(t, http.StatusNotFound, hidden.status, hidden.body)
	require.Equal(t, unknown.status, hidden.status)
	require.Equal(t, strings.ReplaceAll(unknown.body, "ses_absent", "ses_hidden"), hidden.body)
	require.Empty(t, h.messages())

	h.send(agent("ses_a", "VAULT"), to("ses_hidden")).says(t, http.StatusOK)
	h.send(agent("ses_hidden", "VAULT"), fields{"source_session": "ses_hidden", "target_session": "ses_hidden", "message": "a note to myself"}).says(t, http.StatusOK)
	require.Len(t, h.mailOf("ses_hidden"), 2)
}

func TestASendersTitleStaysHiddenFromAReaderOutsideItsProject(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.follows("ses_hidden", []string{"VAULT"})
	h.runs("ses_hidden", "secret work")
	h.follows("ses_b", []string{"CORE"})
	h.follows("ses_c", []string{"VAULT"})
	h.open()
	for _, target := range []string{"ses_b", "ses_c"} {
		h.send(agent("ses_hidden", "VAULT", "CORE"), fields{"source": "agent", "source_session": "ses_hidden", "target_session": target, "message": "hello"}).says(t, http.StatusOK)
	}

	require.Equal(t, &contracts.EnvelopeSender{SessionID: "ses_hidden"}, h.mailOf("ses_b")[0].Sender)
	require.Equal(t, "secret work", h.mailOf("ses_c")[0].Sender.Title)
}

func TestAnUnreadPrivateListRefusesOnlyWhatItWouldDecide(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_b", []string{"CORE"})
	h.runs("ses_b", "the reader")
	h.open()
	send := fields{"target_session": "ses_b", "message": "hello"}

	got := h.send(script, send)
	require.Equal(t, listenerwire.CodePrivateProjectsUnknown, got.says(t, http.StatusServiceUnavailable).Code)
	require.True(t, strings.HasPrefix(got.says(t, http.StatusServiceUnavailable).Error, contracts.MessageNotSentPrefix+": "), got.body)
	require.Equal(t, "1", got.header.Get("Retry-After"))
	require.Empty(t, h.messages())
	h.send(agent("ses_a", "CORE"), send).says(t, http.StatusOK)
}

func TestTaskSubagentsHaveAddressesOnlyOnTheirParentsList(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	named, unnamed := subagentOf("ses_a", "one"), subagentOf("ses_a", "two")
	h.follows("ses_a", nil, contracts.LegacyAgentSubject(named))
	h.runs("ses_a", "the parent")
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	h.open()

	h.send(script, fields{"target_session": named, "message": "to a subagent"}).says(t, http.StatusOK)
	require.Len(t, h.onTopic(contracts.LegacyAgentSubject(named)), 1)
	h.send(script, fields{"target_session": unnamed, "message": "to nobody"}).says(t, http.StatusNotFound)
	from := func(alias string) fields {
		return fields{"source": "agent", "source_session": alias, "target_session": "ses_b", "message": "from a subagent"}
	}
	h.send(agent("ses_a"), from(named)).says(t, http.StatusOK)
	h.send(agent("ses_a"), from(unnamed)).says(t, http.StatusForbidden)
	h.send(agent("ses_b"), from(named)).says(t, http.StatusForbidden)
	h.publish(agent("ses_a"), fields{"source_session": named, "topic": "notifications.team.widgets", "message": "hello"}).says(t, http.StatusForbidden)
	h.send(script, fields{"target_session": named, "message": "hello", "payload": `{"delivery":{"mode":"steer"}}`}).says(t, http.StatusForbidden)
	require.Len(t, h.messages(), 2)
}

func TestWhatASendMayNotSay(t *testing.T) {
	t.Setenv(dispatchPrincipalEnvVar, dispatchName)
	h := newHub(t)
	h.heard()
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader", "steer")
	h.open()
	for name, row := range map[string]struct {
		caller Caller
		change fields
		status int
		field  string
	}{
		"another session's name": {agent("ses_a"), fields{"source_session": "ses_c"}, http.StatusForbidden, "source_session"},
		"a publisher's source":   {script, fields{"source": "github"}, http.StatusBadRequest, "source"},
		"Dispatch's source":      {script, fields{"source": "dispatch"}, http.StatusForbidden, "source"},
		"a project":              {script, fields{"project": "CORE"}, http.StatusBadRequest, "project"},
		"a role mark":            {script, fields{"role": "triage"}, http.StatusForbidden, "role"},
		"a time to keep it":      {script, fields{"keep_for": "5m"}, http.StatusForbidden, "keep_for"},
		"no message":             {script, fields{"message": " "}, http.StatusBadRequest, "message"},
		"no session":             {script, fields{"target_session": ""}, http.StatusBadRequest, "target_session"},
		"a wildcard":             {script, fields{"target_session": "ses_*"}, http.StatusBadRequest, "target_session"},
		"an unknown urgency":     {script, fields{"urgency": "now"}, http.StatusBadRequest, "urgency"},
		"an unsupported mode":    {script, fields{"payload": `{"delivery":{"mode":"aside"}}`}, http.StatusForbidden, ""},
		"an unreadable mode":     {script, fields{"payload": `{"delivery":{"mode":"shout"}}`}, http.StatusForbidden, ""},
	} {
		t.Run(name, func(t *testing.T) {
			body := fields{"target_session": "ses_b", "message": "hello"}
			for key, value := range row.change {
				body[key] = value
			}
			got := h.send(row.caller, body).says(t, row.status)
			if row.field != "" {
				require.Equal(t, []string{row.field}, got.Expected)
			}
		})
	}
	h.call(script, http.MethodGet, sendRoute, nil).says(t, http.StatusMethodNotAllowed)
	require.Empty(t, h.messages())
	h.send(script, fields{"target_session": "ses_b", "message": "hello", "payload": `{"delivery":{"mode":"steer"}}`}).says(t, http.StatusOK)
}

func TestDispatchSendsUnderItsProjectAndADirectSendIsAPlainOne(t *testing.T) {
	t.Setenv(dispatchPrincipalEnvVar, dispatchName)
	h := newHub(t)
	h.heard()
	h.privateProjects("VAULT")
	h.follows("ses_b", []string{"CORE", "VAULT"})
	h.follows("ses_c", []string{"CORE"})
	h.writeList("ses_replaced", []string{"CORE"}, listentry.List{Handover: &listentry.HandoverTo{To: "ses_b", Since: 1, OfList: 1}})
	h.open()
	const payload = `{"event":{"type":"message.created","issue_key":"VAULT-1","actor":{"kind":"user","id":"alice"},"payload":{` +
		`"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":"VAULT-1","author":{"kind":"user","id":"alice"},"body":"look",` +
		`"target":"session:ses_c","in_reply_to":null,"created_at":"2026-11-23T20:00:00Z","deliveries":[]}},"delivery":{"attempt":1,"mode":"steer"}}`
	post := func(target string) answer {
		t.Helper()
		return h.send(Caller{Principal: dispatchName}, fields{
			"source": "dispatch", "target_session": target, "message": "look", "payload": payload, "project": "VAULT",
			"direct_send": fields{"message_id": "11111111-1111-4111-8111-111111111111", "attempt": 1},
		})
	}

	post("ses_b").says(t, http.StatusOK)
	require.Len(t, h.mailOf("ses_b"), 1)
	require.Equal(t, listenerwire.NoLoginForPost, post("ses_c").says(t, http.StatusForbidden).Error)
	require.Empty(t, h.mailOf("ses_c"))
	post("ses_replaced").says(t, http.StatusOK)
	require.Len(t, h.mailOf("ses_replaced"), 1)
	h.send(script, fields{"target_session": "ses_c", "message": "hello", "direct_send": fields{"message_id": "11111111-1111-4111-8111-111111111111", "attempt": 1}}).says(t, http.StatusOK)
	require.Len(t, h.mailOf("ses_c"), 1)
}

func TestASenderLimitCountsOnlyWhatWasStored(t *testing.T) {
	t.Setenv(bus.SenderMessagesPerMinuteEnvVar, "1")
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_a", nil)
	h.follows("ses_b", nil)
	h.open()
	to := func(target string) fields {
		return fields{"source": "agent", "source_session": "ses_a", "target_session": target, "message": "hello"}
	}

	h.send(agent("ses_a"), to("ses_nobody")).says(t, http.StatusNotFound)
	h.send(agent("ses_a"), to("ses_b")).says(t, http.StatusOK)
	got := h.send(agent("ses_a"), to("ses_b"))
	require.Equal(t, "sender_rate_limited", got.says(t, http.StatusTooManyRequests).Reason)
	require.NotEmpty(t, got.header.Get("Retry-After"))
	require.Len(t, h.mailOf("ses_b"), 1)
}

func TestAFinishedBodyPastItsLimitIsRefusedAndCounted(t *testing.T) {
	t.Setenv(finishedBodyLimitEnvVar, "1")
	h := newHub(t)
	h.heard()
	h.follows("ses_b", nil)
	h.open()

	got := h.send(script, fields{"target_session": "ses_b", "message": "hello", "payload": strings.Repeat("a", 1_000_001)}).says(t, http.StatusRequestEntityTooLarge)
	require.Contains(t, got.Error, "finished body")
	require.Equal(t, int64(1), counted(h.front.counters.finishedBodyRefused, "", ""))
	require.Empty(t, h.messages())
}

func TestWhatFailsBeforeItsWriteSaysThatNothingWasSent(t *testing.T) {
	plain := fields{"source": "agent", "source_session": "ses_a", "target_session": "ses_b", "message": "hello"}
	keyed := fields{"source": "agent", "source_session": "ses_a", "target_session": "ses_b", "message": "hello", "idempotency_key": "k1"}
	subagents := fields{"source": "agent", "source_session": subagentOf("ses_a", "one"), "target_session": "ses_b", "message": "hello"}
	topic := fields{"source": "agent", "source_session": "ses_a", "topic": widgets, "message": "hello"}
	for name, row := range map[string]struct {
		breaks  func(t *testing.T, h *hub)
		publish string
		prefix  string
	}{
		"a closed connection": {func(_ *testing.T, h *hub) { h.client.Close() }, listenerwire.CodeNotSent, contracts.MessageNotSentPrefix},
		"a frozen hub":        {func(t *testing.T, h *hub) { t.Cleanup(h.server.Freeze(t)) }, listenerwire.CodeMaybeStored, contracts.BusUnansweredPrefix},
		"a log that is gone": {func(t *testing.T, h *hub) { require.NoError(t, h.js.DeleteStream(bus.Stream)) },
			listenerwire.CodeBusUnanswered, contracts.BusUnansweredPrefix},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.heard()
			h.privateProjects()
			h.follows("ses_a", nil, contracts.LegacyAgentSubject(subagentOf("ses_a", "one")))
			h.follows("ses_b", nil)
			h.runs("ses_b", "the reader")
			h.open()
			h.send(agent("ses_a"), plain).says(t, http.StatusOK)
			row.breaks(t, h)

			for _, body := range []fields{plain, keyed, subagents} {
				got := h.send(agent("ses_a"), body)
				require.Equal(t, listenerwire.CodeNotSent, got.says(t, http.StatusServiceUnavailable).Code, got.body)
				require.True(t, strings.HasPrefix(got.says(t, http.StatusServiceUnavailable).Error, contracts.MessageNotSentPrefix+": "), got.body)
				require.Equal(t, "1", got.header.Get("Retry-After"))
			}
			got := h.publish(agent("ses_a"), topic)
			require.Equal(t, row.publish, got.says(t, http.StatusServiceUnavailable).Code, got.body)
			require.True(t, strings.HasPrefix(got.says(t, http.StatusServiceUnavailable).Error, row.prefix+": "), got.body)
		})
	}
}
