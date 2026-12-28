package server

import (
	"bytes"
	"cmp"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func scrape(t testing.TB, base string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, base+"/metrics", nil)
	require.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	require.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return string(body)
}

func TestEverySendSeriesReadsZeroBeforeTheFirstSend(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	base, _, _ := runShifts(t, inMemory(url, roleservice.SideListener))
	awaitReady(t, base, http.StatusOK)
	var got, want []string
	for line := range strings.Lines(scrape(t, base)) {
		if strings.HasPrefix(line, SendsMetric+"{") {
			got = append(got, strings.TrimSpace(line))
		}
	}
	for outcome, reasons := range map[string][]string{
		"delivered": {""},
		"stored":    {""},
		"refused": {"forbidden_caller", "forbidden_mode", "holder_lapsed", "key_taken", "no_source_session",
			"sender_mismatch", "session_stopped", "too_large", "topic_not_in_project", "unclaimed"},
		"unavailable": {"listener_failed", "listener_maybe_stored", "listener_publish_denied", "listener_unavailable",
			"no_answer", "no_connection", "no_listener", "sender_rate_limited", "stores_unavailable", "too_many_sends", "unreadable_answer"},
		"ended": {"expired", "recipient_refused"},
		"error": {"foreign_reply", "invalid_request", "listener_refused"},
	} {
		for _, reason := range reasons {
			for _, kind := range []string{"session", "listener", "dispatch", "daemon", "operator"} {
				want = append(want, fmt.Sprintf("%s{caller_kind=%q,outcome=%q,reason=%q} 0", SendsMetric, kind, outcome, reason))
			}
		}
	}
	want = append(want, SendsMetric+`{caller_kind="unknown",outcome="error",reason="foreign_reply"} 0`)
	require.ElementsMatch(t, want, got)
}

func heldBack(owner string, roles int) string {
	return fmt.Sprintf("envoy_role_service_roles_held_back{owner=%q} %d\n", owner, roles)
}

func TestEachOwnerOfTheSettingHasItsSeriesOfRolesHeldBack(t *testing.T) {
	t.Parallel()
	base, _ := startServer(t, "nats://"+testport.Refused(t), "ENVOY_MARK_OWNERS=theorem-session,daemon-1")
	awaitReady(t, base, http.StatusServiceUnavailable)
	series := scrape(t, base)
	require.Contains(t, series, heldBack("theorem-session", 0))
	require.Contains(t, series, heldBack("daemon-1", 0))
}

var update = flag.Bool("update", false, "write testdata/served-series.txt from what the service serves now")

// The alert rules of packages/envoy/alerts may name only a series of this list.
func TestTheRoleServiceServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	base, _ := startServer(t, "nats://"+testport.Refused(t), "ENVOY_MARK_OWNERS=theorem-session")
	awaitReady(t, base, http.StatusServiceUnavailable)
	var served []string
	for line := range strings.Lines(scrape(t, base)) {
		if strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	file := filepath.Join("testdata", "served-series.txt")
	if *update {
		require.NoError(t, os.WriteFile(file, []byte(strings.Join(served, "")), 0o644))
		return
	}
	listed, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, string(listed), strings.Join(served, ""), "go test ./internal/roleservice/server/ -run '^%s$' -update writes %s again", t.Name(), file)
}

func TestEachSendIsCountedByItsCallersKindAndTheReasonThatTheServiceDecided(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn, closed := testnats.Connect(t, url), testnats.Connect(t, url)
	closed.Close()
	var next atomic.Pointer[native.RolePassAnswer]
	listen := sync.OnceFunc(func() {
		newStandIn(t, url, func(native.RolePassRequest) *native.RolePassAnswer { return next.Load() })
	})
	says := func(status int, body any) *native.RolePassAnswer {
		return answersWith(status, body)(native.RolePassRequest{})
	}
	scope := named("INFRA")
	session := newSession(t, url, sender, scope)
	send := func(scope native.CanonicalScope, fields map[string]any) []byte {
		return encoded(t, sendOf(t, "publish.counted", scope, fields))
	}
	readOnly := scope
	readOnly.ReadOnly = true
	reader := newSession(t, url, sender, readOnly)
	connectedOnly := sendOf(t, "publish.counted", scope, nil)
	connectedOnly.DeliveryMode = native.RoleDeliveryConnectedOnly
	as := func(kind, identity string) func(*Endpoint, *Pass, *lateRequest) {
		return func(_ *Endpoint, _ *Pass, message *lateRequest) {
			own := behind(kind+":"+identity, scope)
			if kind == native.RoleCallerDispatch {
				own = behind(kind+":"+identity, everyProject())
			}
			contextID := ""
			if kind == native.RoleCallerListener {
				var err error
				contextID, err = native.ListenerContextID(identity, own)
				require.NoError(t, err)
			}
			subject, err := native.RoleSendSubject(kind, identity, contextID)
			require.NoError(t, err)
			replies, err := native.RoleServiceReplyPrefix(kind, identity, contextID)
			require.NoError(t, err)
			fields := map[string]any{"source_session": nil}
			if kind == native.RoleCallerDispatch {
				fields["source"] = "dispatch"
			}
			message.subject, message.reply, message.data = subject, replies+".a", send(own, fields)
		}
	}
	zeros := registryText(func(*Sends) {})
	covered := map[string]bool{}
	for _, row := range []struct {
		name, kind, outcome, reason string
		alone                       bool
		answer                      *native.RolePassAnswer
		change                      func(e *Endpoint, pass *Pass, message *lateRequest)
	}{
		{name: "no listener", outcome: "unavailable", reason: "no_listener", alone: true},
		{name: "no connection", outcome: "unavailable", reason: "no_connection", change: func(_ *Endpoint, pass *Pass, _ *lateRequest) { pass.conn = closed }},
		{name: "silent listener", outcome: "unavailable", reason: "no_answer", change: func(_ *Endpoint, pass *Pass, _ *lateRequest) { pass.wait = 50 * time.Millisecond }},
		{name: "too many at once", outcome: "unavailable", reason: "too_many_sends", change: func(e *Endpoint, _ *Pass, _ *lateRequest) { e.slots = make(chan struct{}) }},
		{name: "acceptance that names no message", outcome: "unavailable", reason: "unreadable_answer", answer: says(200, map[string]any{})},
		{name: "acceptance that no send answer can carry", outcome: "unavailable", reason: "unreadable_answer", answer: says(200, listenerwire.PublishResponse{Envelope: listenerwire.Envelope{EventID: strings.Repeat("e", native.RoleServiceTextMaxBytes+1), Source: "agent"}})},
		{name: "sender's limit", outcome: "unavailable", reason: "sender_rate_limited", answer: says(429, listenerwire.SenderRateLimited{Error: "limited"})},
		{name: "listener's maybe stored", outcome: "unavailable", reason: "listener_maybe_stored", answer: says(503, listenerwire.APIError{Error: "not acknowledged", Code: listenerwire.CodeMaybeStored})},
		{name: "listener's bound, stop or bus", outcome: "unavailable", reason: "listener_unavailable", answer: says(503, listenerwire.APIError{Error: "this listener is stopping"})},
		{name: "listener's unreadable claim", outcome: "unavailable", reason: "listener_failed", answer: says(500, listenerwire.APIError{Error: "the claim record is unreadable"})},
		{name: "listener's spent window", outcome: "unavailable", reason: "listener_failed", answer: says(504, listenerwire.RoleSendFailure{Error: "not stored within 4s", Reason: "delivery_failed"})},
		{name: "listener's denied publish", outcome: "unavailable", reason: "listener_publish_denied", answer: says(403, listenerwire.APIError{Error: listenerwire.PublishDeniedPrefix + ": denied"})},
		{name: "stopped session", outcome: "refused", reason: "session_stopped", answer: says(409, listenerwire.APIError{Error: "no live holder"}), change: func(_ *Endpoint, _ *Pass, message *lateRequest) { message.data = encoded(t, connectedOnly) }},
		{name: "no holder", outcome: "refused", reason: "unclaimed", answer: says(404, listenerwire.RoleRefusal{Reason: "unclaimed"})},
		{name: "lapsed holder", outcome: "refused", reason: "holder_lapsed", answer: says(404, listenerwire.RoleRefusal{Reason: "holder_lapsed", Holder: "ses_holder", HolderState: "gone"})},
		{name: "another session as the source", outcome: "refused", reason: "sender_mismatch", change: func(_ *Endpoint, _ *Pass, message *lateRequest) {
			message.data = send(scope, map[string]any{"source_session": "ses_other"})
		}},
		{name: "scope that may only read", outcome: "refused", reason: "forbidden_caller", change: func(_ *Endpoint, _ *Pass, message *lateRequest) {
			message.subject, message.reply, message.data = reader.subject, reader.replies+".a", send(readOnly, nil)
		}},
		{name: "private project", outcome: "refused", reason: "topic_not_in_project", answer: says(403, listenerwire.EdgeRefusal{Reason: "topic_not_in_project"})},
		{name: "delivery mode", outcome: "refused", reason: "forbidden_mode", answer: says(403, listenerwire.CapabilityRefusal{Reason: "capability"})},
		{name: "no source session", outcome: "refused", reason: "no_source_session", answer: says(404, listenerwire.RoleRefusal{Code: listenerwire.CodeRoleNotKept, Reason: "unclaimed"})},
		{name: "too large", outcome: "refused", reason: "too_large", answer: says(413, listenerwire.APIError{Error: "too large"})},
		{name: "key of another sender", outcome: "refused", reason: "key_taken", answer: says(200, listenerwire.PublishResponse{Envelope: listenerwire.Envelope{EventID: "event-other"}, Duplicate: true})},
		{name: "unreadable request", outcome: "error", reason: "invalid_request", change: func(_ *Endpoint, _ *Pass, message *lateRequest) { message.data = []byte("{}") }},
		{name: "source of another publisher", outcome: "error", reason: "invalid_request", change: func(_ *Endpoint, _ *Pass, message *lateRequest) {
			message.data = send(scope, map[string]any{"source": "github"})
		}},
		{name: "forged scope", outcome: "refused", reason: "forbidden_caller", change: func(_ *Endpoint, _ *Pass, message *lateRequest) { message.data = send(everyProject(), nil) }},
		{name: "authority with a member that is missing", outcome: "refused", reason: "forbidden_caller", change: func(_ *Endpoint, _ *Pass, message *lateRequest) {
			message.data = bytes.Replace(message.data, []byte(`,"on_behalf_of":"`+person+`"`), nil, 1)
		}},
		{name: "authority at fault with every place taken", outcome: "refused", reason: "forbidden_caller", change: func(e *Endpoint, _ *Pass, message *lateRequest) {
			e.slots, message.data = make(chan struct{}), send(everyProject(), nil)
		}},
		{name: "message at fault with every place taken", outcome: "error", reason: "invalid_request", change: func(e *Endpoint, _ *Pass, message *lateRequest) {
			e.slots, message.data = make(chan struct{}), send(scope, map[string]any{"source": "github"})
		}},
		{name: "refusal that cannot be read", outcome: "unavailable", reason: "unreadable_answer", answer: says(404, map[string]any{"error": "no holder", "reason": 7})},
		{name: "foreign reply", outcome: "error", reason: "foreign_reply", change: func(_ *Endpoint, _ *Pass, message *lateRequest) { message.reply = "elsewhere" }},
		{name: "refusal in the listener's own words", outcome: "error", reason: "listener_refused", answer: says(404, listenerwire.RoleRefusal{Error: "a text", Reason: "a word of the listener"})},
		{name: "delivered", outcome: "delivered", answer: says(200, listenerwire.PublishResponse{Envelope: storedMessage(), Holder: "ses_holder"})},
		{name: "stored", outcome: "stored", answer: says(202, listenerwire.PublishResponse{Envelope: storedMessage(), Kept: true})},
		{name: "Dispatch with the scope of one project", kind: "dispatch", outcome: "refused", reason: "forbidden_caller", change: func(e *Endpoint, pass *Pass, message *lateRequest) {
			as("dispatch", "dispatch-a")(e, pass, message)
			message.data = send(behind("dispatch:dispatch-a", scope), map[string]any{"source": "dispatch", "source_session": nil})
		}},
		{name: "Dispatch delivered", kind: "dispatch", outcome: "delivered", answer: says(200, listenerwire.PublishResponse{Envelope: storedMessage(), Holder: "ses_holder"}), change: as("dispatch", "dispatch-a")},
		{name: "daemon delivered", kind: "daemon", outcome: "delivered", answer: says(200, listenerwire.PublishResponse{Envelope: storedMessage(), Holder: "ses_holder"}), change: as("daemon", "infra")},
		{name: "listener that states no caller", kind: "listener", outcome: "refused", reason: "forbidden_caller", change: as("listener", "listener-a")},
		{name: "subject that names no caller", kind: "unknown", outcome: "error", reason: "foreign_reply", change: func(_ *Endpoint, _ *Pass, message *lateRequest) {
			message.subject = native.RoleServicePrefix + "send.nobody.at-all"
		}},
	} {
		kind := cmp.Or(row.kind, "session")
		series := seriesOf(kind, row.outcome, row.reason)
		if kind == "session" {
			covered[series] = true
		}
		t.Run(row.name, func(t *testing.T) {
			if !row.alone {
				listen()
			}
			next.Store(row.answer)
			counted := registryText(func(sends *Sends) {
				logger := slog.New(slog.DiscardHandler)
				pass := NewPass(conn, logger, sends)
				endpoint := &Endpoint{conn: conn, sender: pass, trusted: trustedHere(), logger: logger, sends: sends, slots: make(chan struct{}, 1)}
				message := &lateRequest{subject: session.subject, reply: session.replies + ".a", data: send(scope, nil)}
				if row.change != nil {
					row.change(endpoint, pass, message)
				}
				endpoint.take(message)
				testwait.Eventually(t, "the send to end", func() bool { return len(endpoint.slots) == 0 })
			})
			require.Contains(t, zeros, series+"0\n")
			require.Equal(t, strings.Replace(zeros, series+"0\n", series+"1\n", 1), counted)
		})
	}
	require.Len(t, covered, strings.Count(zeros, `{caller_kind="session",`)-len(engineSends), "one row or more for each reason of a hand-over")
}

func registryText(count func(*Sends)) string {
	registry := metrics.New()
	count(NewSends(registry))
	return string(registry.Text(SendsMetric))
}
