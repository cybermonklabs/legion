package programcalls

import (
	"context"
	"encoding/base64"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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

func TestTheSourceCheckRefusesAMessageUnderAPublishersName(t *testing.T) {
	for name, on := range map[string]bool{"off": false, "on": true} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.heard()
			h.privateProjects()
			h.follows("ses_b", []string{"CORE"})
			h.legionAgents(map[string]string{"ses_asleep": "CORE-1"})
			client := bustest.Client(t, h.url, bus.WithSourceCheck(on))
			h.open(func(config *Config) { config.Client = client })
			judged := http.StatusOK
			if on {
				judged = http.StatusBadRequest
			}
			for _, target := range []string{"ses_b", "ses_asleep"} {
				for _, row := range []struct {
					source, session string
					status          int
				}{{"agent", "ses_a", http.StatusOK}, {"envoy", "", judged}, {"slack", "", judged}, {"agent", "dispatch", judged}, {"agent", "Slack ", judged}} {
					before := len(h.messages())
					h.send(script, fields{"source": row.source, "source_session": row.session, "target_session": target, "message": "hello"}).says(t, row.status)
					require.Equal(t, row.status == http.StatusOK, len(h.messages()) > before, "%s: %+v", target, row)
				}
				under := func(source string) fields {
					return toSend(target, contracts.AgentSendEnvelope(target, "k1", contracts.Message{Source: source, Text: "look"}))
				}
				h.dispatchIsRefused(native.DispatchEndpointSendsResolve, under("github"), "", "source")
				if on {
					h.dispatchIsRefused(native.DispatchEndpointSendsResolve, under("slack"), "", "source")
				} else {
					require.Equal(t, "stopped", h.resolves(under("slack")).Outcome, target)
				}
				own := dispatchPost(target, "")
				subject, topic, err := contracts.DispatchSessionCopyNames("CORE", target)
				require.NoError(t, err)
				own.Topic = topic
				require.Equal(t, "stopped", h.resolves(toSend(target, own, fields{"subject": subject, "project": "CORE"})).Outcome, target)
			}
			for _, row := range []struct {
				source string
				status int
			}{{"agent", http.StatusOK}, {"slack", judged}, {"envoy", judged}, {"github", http.StatusBadRequest}} {
				before := len(h.onTopic(widgets))
				h.publish(script, fields{"topic": widgets, "source": row.source, "message": "hello"}).says(t, row.status)
				require.Equal(t, row.status == http.StatusOK, len(h.onTopic(widgets)) > before, "a publish under %s", row.source)
			}
		})
	}
}

// TestAFaultTellsNoSessionOfAPrivateProjectFromNone asks for such a session and for one that never was, in the
// lookup, in the list by id and with a send, while a read fails that only one of the two needs.
func TestAFaultTellsNoSessionOfAPrivateProjectFromNone(t *testing.T) {
	for name, row := range map[string]struct {
		breaks func(t *testing.T, h *hub) []func(*Config)
		looked int
		sent   int
		listed int
	}{
		"the log gives a message and does not say which subjects it holds": {func(t *testing.T, h *hub) []func(*Config) {
			h.privateProjects("VAULT")
			h.follows("ses_hidden", []string{"VAULT"})
			relay := testnats.StartPublishRewriteRelayOn(t, h.url, "$JS.API.STREAM.INFO."+bus.Stream, func([]byte) ([]byte, error) { return []byte("{"), nil })
			client := bustest.Client(t, relay.URL())
			return []func(*Config){func(config *Config) { config.Client = client }}
		}, http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusOK},
		"the last list of the session cannot be understood": {func(t *testing.T, h *hub) []func(*Config) {
			h.privateProjects("VAULT")
			_, err := h.js.Publish(native.SessionListPrefix+"ses_hidden", []byte("no list"))
			require.NoError(t, err)
			return nil
		}, http.StatusNotFound, http.StatusNotFound, http.StatusOK},
		"nobody can read which agents Legion knows": {func(t *testing.T, h *hub) []func(*Config) {
			h.privateProjects("VAULT")
			h.follows("ses_hidden", []string{"VAULT"})
			h.legionAgents(map[string]string{"ses_hidden": "VAULT-1"})
			relay := testnats.StartPublishRewriteRelayOn(t, h.url, "$JS.API.STREAM.MSG.GET.KV_"+bus.LegionAgentBucket, func([]byte) ([]byte, error) { return []byte("{"), nil })
			client := bustest.Client(t, relay.URL())
			return []func(*Config){func(config *Config) { config.Client = client }}
		}, http.StatusNotFound, http.StatusServiceUnavailable, http.StatusOK},
		"nobody has read which projects are private": {func(_ *testing.T, h *hub) []func(*Config) {
			h.unfinishedPrivateProjects()
			h.follows("ses_hidden", []string{"VAULT"})
			return nil
		}, http.StatusServiceUnavailable, http.StatusServiceUnavailable, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.heard()
			changes := row.breaks(t, h)
			h.runs("ses_hidden", "secret work")
			h.open(changes...)
			for what, ask := range map[string]struct {
				status int
				of     func(session string) answer
			}{
				"the lookup":              {row.looked, func(session string) answer { return h.get(script, registryRoute+session) }},
				"the lookup of a stopped": {row.looked, func(session string) answer { return h.get(script, registryRoute+session+"?include=stopped") }},
				"the list":                {row.listed, func(session string) answer { return h.get(script, sessionsRoute+"?ids="+session) }},
				"the send": {row.sent, func(session string) answer {
					return h.send(script, fields{"target_session": session, "message": "hello"})
				}},
			} {
				hidden, unknown := ask.of("ses_hidden"), ask.of("ses_absent")
				require.Equal(t, ask.status, unknown.status, "%s: %s", what, unknown.body)
				unknown.body = strings.ReplaceAll(unknown.body, "ses_absent", "ses_hidden")
				require.Equal(t, unknown, hidden, what)
			}
			require.Empty(t, h.messages())
		})
	}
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
	h.unfinishedPrivateProjects()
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

func closedMove(t *testing.T, session string, side native.Side) []byte {
	t.Helper()
	move, longAgo := strings.Repeat("a", 32), time.Now().Add(-96*time.Hour).UTC().Truncate(time.Millisecond)
	record, err := native.EncodeTransfer(native.Transfer{
		State: native.TransferClosed, SessionID: session, TransferID: move, To: side, OpenedAt: longAgo, Run: move, Log: "log-1",
		Change: &native.TransferChange{TransferID: move, Place: 7, Link: strings.Repeat("b", 64), At: longAgo, Side: side,
			Start: &native.TransferStart{Seq: 1, Source: native.StartSourceServer, Log: "log-1", Topics: []string{}}},
	})
	require.NoError(t, err)
	return record
}

func TestASessionWhoseListTheLogDroppedIsKnownByItsRecord(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.open()
	h.send(script, fields{"target_session": "ses_new", "message": "hello"}).says(t, http.StatusNotFound)
	testnats.CreateKeyValueOn(t, h.admin, &nats.KeyValueConfig{Bucket: native.TransfersBucket})
	h.moves("ses_new", closedMove(t, "ses_new", native.SideNative))
	h.moves("ses_back", closedMove(t, "ses_back", native.SideLegacy))
	h.moves("ses_garbled", []byte("no record"))
	h.moves("ses_other", closedMove(t, "ses_new", native.SideNative))
	send := func(target string) answer {
		return h.send(script, fields{"target_session": target, "message": "hello"})
	}

	got := send("ses_new").says(t, http.StatusOK)
	require.Equal(t, listenerwire.SendStopped, got.State)
	require.Equal(t, listenerwire.SessionGone, got.RecipientState)
	require.Len(t, h.mailOf("ses_new"), 1)
	h.send(script, fields{"target_session": "ses_new", "message": "only now", "connected_only": true}).says(t, http.StatusConflict)
	for _, target := range []string{"ses_back", "ses_nobody"} {
		require.Contains(t, send(target).says(t, http.StatusNotFound).Error, contracts.NoLiveSession+" "+target)
	}
	for _, target := range []string{"ses_garbled", "ses_other"} {
		require.Equal(t, listenerwire.CodeNotSent, send(target).says(t, http.StatusServiceUnavailable).Code, target)
	}
	require.Len(t, h.messages(), 1)
}

func TestAMessageToASleepingLegionAgentWithoutAListIsStored(t *testing.T) {
	for name, before := range map[string]func(h *hub){
		"never moved": func(*hub) {},
		"moved and not started since": func(h *hub) {
			h.moves("ses_asleep", closedMove(h.t, "ses_asleep", native.SideNative))
		},
		"moved back to the old way": func(h *hub) {
			h.moves("ses_asleep", closedMove(h.t, "ses_asleep", native.SideLegacy))
		},
		"moved back, with the end of its list still in the log": func(h *hub) {
			h.writeList("ses_asleep", []string{"CORE"}, listentry.List{Topics: []string{}, Ended: "move", LeftBy: new(uint64(9))})
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			h.heard()
			h.privateProjects("VAULT")
			testnats.CreateKeyValueOn(t, h.admin, &nats.KeyValueConfig{Bucket: native.TransfersBucket})
			h.follows("ses_a", []string{"CORE"})
			h.legionAgents(map[string]string{"ses_asleep": "CORE-1", "ses_hidden": "VAULT-1"})
			before(h)
			h.open()
			to := func(target string, more fields) fields {
				body := fields{"source": "agent", "source_session": "ses_a", "target_session": target, "message": "wake up"}
				maps.Copy(body, more)
				return body
			}

			h.send(agent("ses_c", "CORE"), to("ses_asleep", nil)).says(t, http.StatusForbidden)
			h.send(agent("ses_a", "CORE"), to("ses_asleep", fields{"connected_only": true})).says(t, http.StatusConflict)
			require.Empty(t, h.messages())

			got := h.send(agent("ses_a", "CORE"), to("ses_asleep", nil)).says(t, http.StatusOK)
			require.Equal(t, listenerwire.SendStopped, got.State)
			require.Equal(t, listenerwire.SessionGone, got.RecipientState)
			require.Len(t, h.mailOf("ses_asleep"), 1)
			for _, target := range []string{"ses_hidden", "ses_nobody"} {
				require.Contains(t, h.send(agent("ses_a", "CORE"), to(target, nil)).says(t, http.StatusNotFound).Error, contracts.NoLiveSession+" "+target)
			}
			h.send(agent("ses_a", "CORE", "VAULT"), to("ses_hidden", nil)).says(t, http.StatusOK)
			require.Len(t, h.messages(), 2)
		})
	}
}

func TestAnUnreadRegistryIsNoProofThatALegionAgentIsUnknown(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.legionAgents(map[string]string{"ses_asleep": "CORE-1"})
	_, err := h.js.Publish("$KV."+bus.LegionAgentBucket+".session.ses_garbled", []byte("no entry"))
	require.NoError(t, err)
	h.open()
	send := fields{"target_session": "ses_garbled", "message": "hello"}
	require.Equal(t, listenerwire.CodeNotSent, h.send(script, send).says(t, http.StatusServiceUnavailable).Code)
	require.Empty(t, h.messages())
}

func TestADaemonsTokenForASessionSendsOnlyThatSessionsDirectMessages(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_a", []string{"CORE"})
	h.follows("ses_b", []string{"CORE"})
	h.runs("ses_b", "the reader")
	h.open()
	delegated := agent("ses_a", "CORE")
	delegated.Token.Delegated = true

	h.send(delegated, fields{"source_session": "ses_a", "target_session": "ses_b", "message": "hello"}).says(t, http.StatusOK)
	for name, body := range map[string]fields{
		"no sender":      {"target_session": "ses_b", "message": "hello"},
		"another sender": {"source_session": "ses_b", "target_session": "ses_b", "message": "hello"},
		"no target":      {"source_session": "ses_a", "message": "hello"},
		"a role":         {"source_session": "ses_a", "target_session": "ses_b", "message": "hello", "role": "triage"},
		"a subagent":     {"source_session": "ses_a", "target_session": subagentOf("ses_b", "worker"), "message": "hello"},
	} {
		require.Equal(t, listenerwire.CodeDelegationOnlyToken, h.send(delegated, body).says(t, http.StatusForbidden).Code, name)
	}
	require.Len(t, h.messages(), 1)
	require.True(t, DelegatedRoute(httptest.NewRequest(http.MethodPost, sendRoute, nil)))
	require.False(t, DelegatedRoute(httptest.NewRequest(http.MethodGet, sendRoute, nil)))
	require.False(t, DelegatedRoute(httptest.NewRequest(http.MethodPost, publishRoute, nil)))
}

func TestARequestThatIsRefusedBeforeItIsReadLeavesItsLine(t *testing.T) {
	h := newHub(t)
	h.heard()
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	h.open()
	for status, outcome := range map[int]string{
		http.StatusUnauthorized: "auth_refused", http.StatusForbidden: "auth_refused", http.StatusServiceUnavailable: "auth_unavailable",
		http.StatusTooManyRequests: "auth_rate_limited", http.StatusUnsupportedMediaType: "invalid_request", http.StatusTeapot: "pre_handler_response",
	} {
		logs := &logtest.Buffer{}
		refuses := RecordRefusals(logging.NewWithWriter("box", logs), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
		for route, line := range map[string]string{sendRoute: "listener send", publishRoute: "listener publish"} {
			refuses.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, route, nil))
			said := logs.Lines(line)
			require.Equal(t, 1, strings.Count(said, line), logs.String())
			require.Contains(t, said, outcome)
		}
		refuses.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, sessionsRoute, nil))
		require.Equal(t, 2, strings.Count(logs.String(), outcome), logs.String())
	}

	logs := &logtest.Buffer{}
	h.open(func(config *Config) { config.Logger = logging.NewWithWriter("box", logs) })
	request := httptest.NewRequestWithContext(context.WithValue(t.Context(), callerKey{}, script), http.MethodPost, sendRoute,
		strings.NewReader(`{"target_session":"ses_b","message":"hello"}`))
	RecordRefusals(h.front.logger, h.routes).ServeHTTP(httptest.NewRecorder(), request)
	require.Equal(t, 1, strings.Count(logs.String(), `"msg":"listener send"`), logs.String())
}
