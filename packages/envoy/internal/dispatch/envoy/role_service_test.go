package envoy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	roleMachine       = "example-dispatch"
	roleConnectionMax = 1 << 20
	roleSendRoom      = 8 << 10

	roleSendsWait     = "dispatch outbox: role sends wait"
	roleSendsNotTaken = "dispatch outbox: role sends are not taken"
)

type toldRoleService struct {
	maxPayload int64
	answer     func(ctx context.Context, body []byte) (envoybus.RoleServiceAnswer, error)
}

func (s toldRoleService) MaxPayload() int64 { return s.maxPayload }

func (s toldRoleService) Request(ctx context.Context, body []byte, _ func() bool) (envoybus.RoleServiceAnswer, error) {
	return s.answer(ctx, body)
}

func roleCaller(t *testing.T) envoy.RoleCaller {
	t.Helper()
	caller, err := envoy.NewRoleCaller(roleMachine)
	require.NoError(t, err)
	return caller
}

func newRoleSender(t *testing.T, service envoy.RoleServiceClient, clk clock.Clock) (*envoy.RoleSender, *logtest.Recorder) {
	t.Helper()
	logged := &logtest.Recorder{}
	return envoy.NewRoleSender(roleCaller(t), service, clk, slog.New(logged)), logged
}

func roleRequest(role, key, payload string) rolesend.Request {
	message := contracts.Message{Source: "dispatch", Text: "look at this", Payload: &payload}
	return rolesend.Request{
		Role: role, PublicationID: key, Projects: rolesend.Projects("INFRA", ""),
		Envelope: contracts.MessageEnvelope(message, contracts.RoleTopicPrefix+role, key),
	}
}

func roleAnswer(t *testing.T, answer native.RoleSendAnswer) envoybus.RoleServiceAnswer {
	t.Helper()
	answer.PublicationID = "publish.example"
	if answer.Outcome == native.RoleSendOutcomeUnavailable {
		answer.RetryAfterMS = native.RoleUnavailableRetryMS
	}
	body, err := native.EncodeRoleSendAnswer(answer)
	require.NoError(t, err)
	return envoybus.RoleServiceAnswer{Headers: map[string][]string{}, Body: body}
}

type roleLine struct {
	level slog.Level
	text  string
	attrs map[string]any
}

func roleLines(logged *logtest.Recorder) []roleLine {
	var lines []roleLine
	for _, record := range logged.Records() {
		line := roleLine{level: record.Level, text: record.Message, attrs: map[string]any{}}
		record.Attrs(func(a slog.Attr) bool {
			line.attrs[a.Key] = a.Value.Any()
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

func requireLastRoleLine(t *testing.T, logged *logtest.Recorder, lines int, reason string, count int, what string) roleLine {
	t.Helper()
	got := roleLines(logged)
	require.Len(t, got, lines, "the lines after %s: %v", what, got)
	last := got[lines-1]
	require.EqualValues(t, count, last.attrs["count"], "the sends that the line counts after %s: %v", what, last)
	if reason == "" {
		require.Equal(t, slog.LevelWarn, last.level, "the level after %s: %v", what, last)
		require.Equal(t, roleSendsWait, last.text)
		return last
	}
	require.Equal(t, slog.LevelError, last.level, "the level after %s: %v", what, last)
	require.Equal(t, roleSendsNotTaken, last.text)
	require.Equal(t, reason, last.attrs["reason"], "the reason after %s: %v", what, last)
	return last
}

func TestARoleSendsRequestIsOneThatTheContractTakes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role, child string
		connectedOnly     bool
		maxPayload        int64
		project, bare     string
		projects          []string
	}{
		{"a post to a role of its project", "INFRA.reviewer", "", false, roleConnectionMax, "INFRA", "reviewer", []string{"INFRA"}},
		{"a post to a role of another project", "ACME.reviewer", "", false, roleConnectionMax, "ACME", "reviewer", []string{"INFRA"}},
		{"a post to a role whose name holds its project", "legion-acme-planner", "", false, roleConnectionMax, "ACME", "legion-acme-planner", []string{"INFRA"}},
		{"a post to a role with no project", "reviewer", "", false, roleConnectionMax, contracts.NoProject, "reviewer", []string{"INFRA"}},
		{"an event with a child in its project", "INFRA.reviewer", "INFRA-7", false, roleConnectionMax, "INFRA", "reviewer", []string{"INFRA"}},
		{"an event with a child in another project", "INFRA.reviewer", "ACME-7", false, roleConnectionMax, "INFRA", "reviewer", []string{"ACME", "INFRA"}},
		{"an event for a running controller", "INFRA.controller", "", true, roleConnectionMax, "INFRA", "controller", []string{"INFRA"}},
		{"a post before the first connection", "INFRA.reviewer", "", false, 0, "INFRA", "reviewer", []string{"INFRA"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var asked []byte
			sender, logged := newRoleSender(t, toldRoleService{row.maxPayload, func(_ context.Context, body []byte) (envoybus.RoleServiceAnswer, error) {
				asked = body
				return roleAnswer(t, native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "evt-stored"}), nil
			}}, clock.Real())
			request := roleRequest(row.role, "publish.a-post", "the whole text")
			request.Projects, request.ConnectedOnly = rolesend.Projects("INFRA", row.child), row.connectedOnly
			require.Equal(t, rolesend.Answer{Outcome: rolesend.Stored, EventID: "evt-stored"}, sender.Send(testwait.Context(t), request))

			sent, err := native.DecodeRoleSendRequest(asked)
			require.NoError(t, err)
			require.Equal(t, row.bare, sent.Role)
			require.Equal(t, row.project, sent.Project)
			require.Equal(t, row.projects, sent.Projects)
			require.Equal(t, request.PublicationID, sent.PublicationID)
			require.Equal(t, row.connectedOnly, sent.DeliveryMode == native.RoleDeliveryConnectedOnly)
			envelope, err := json.Marshal(request.Envelope)
			require.NoError(t, err)
			require.Equal(t, string(envelope), string(sent.Envelope), "the envelope goes whole")

			_, stated, ok := native.ParseRoleServiceSubject(roleCaller(t).Subject)
			require.True(t, ok)
			trusted, err := native.RoleServiceDispatchScope(roleMachine)
			require.NoError(t, err)
			_, _, err = native.ValidateRoleAuthority(stated, sent.Authority, &trusted)
			require.NoError(t, err, "the role service checks the authority so")
			require.Empty(t, roleLines(logged))
		})
	}
}

func TestARoleSendThatIsTooLargeNeverLeaves(t *testing.T) {
	t.Parallel()
	tooLarge := rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}
	for _, row := range []struct {
		name              string
		maxPayload, limit int64
	}{
		{"past what the connection takes", 256 << 10, 256 << 10},
		{"past what the role service takes", 8 << 20, native.RoleServiceRequestMaxBytes},
		{"before the first connection", 0, native.RoleServiceRequestMaxBytes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			left := 0
			sender, logged := newRoleSender(t, toldRoleService{row.maxPayload, func(_ context.Context, body []byte) (envoybus.RoleServiceAnswer, error) {
				left = len(body)
				return roleAnswer(t, native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "evt-stored"}), nil
			}}, clock.Real())
			send := func(quotes int) rolesend.Answer {
				left = 0
				return sender.Send(testwait.Context(t), roleRequest("INFRA.reviewer", "publish.quotes", strings.Repeat(`"`, quotes)))
			}
			const quoteInRequest = len(`\\\"`)
			require.Equal(t, rolesend.Stored, send(1).Outcome)
			most := 1 + (int(row.limit)-roleSendRoom-left)/quoteInRequest

			require.Equal(t, rolesend.Stored, send(most).Outcome)
			require.LessOrEqual(t, left, int(row.limit)-roleSendRoom)
			require.Greater(t, left+quoteInRequest, int(row.limit)-roleSendRoom, "the control: one quote more is past the limit")
			require.Equal(t, tooLarge, send(most+1))
			require.Zero(t, left, "a request that is too large left")
			require.Empty(t, roleLines(logged))
		})
	}

	unsorted := roleRequest("INFRA.reviewer", "publish.unsorted", "")
	unsorted.Projects = []string{"INFRA", "ACME"}
	for name, request := range map[string]rolesend.Request{
		"a request that the contract refuses": unsorted,
		"a role that no session can claim":    roleRequest("ACME.legion-infra-planner", "publish.no-claim", ""),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sender, logged := newRoleSender(t, toldRoleService{roleConnectionMax, func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
				t.Error("the request left")
				return envoybus.RoleServiceAnswer{}, envoybus.ErrClosed
			}}, clock.Real())
			require.Equal(t, tooLarge, sender.Send(testwait.Context(t), request))
			require.Empty(t, roleLines(logged))
		})
	}
}

func TestASendToARoleIsNotedOnItsRequestBeforeTheServiceIsAsked(t *testing.T) {
	t.Parallel()
	asked := 0
	accesslog.HandlerOn("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		sender, _ := newRoleSender(t, toldRoleService{roleConnectionMax, func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
			asked++
			require.True(t, accesslog.TimingOf(r.Context()).CalledOutside(), "a refusal could still say that nothing ran")
			return envoybus.RoleServiceAnswer{}, envoybus.ErrNobodyListens
		}}, clock.Real())
		sender.Send(r.Context(), roleRequest("INFRA.reviewer", "publish.noted", ""))
	}), nil, slog.New(slog.DiscardHandler), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/r", nil))
	require.Equal(t, 1, asked)
}

func TestEachErrorOfTheClientHasItsOutcome(t *testing.T) {
	t.Parallel()
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable}
	maybeStored := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	for _, row := range []struct {
		name string
		err  error
		want rolesend.Answer
	}{
		{"too large", envoybus.ErrTooLarge, rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}},
		{"refused", envoybus.ErrRefused, unavailable},
		{"nobody listens", envoybus.ErrNobodyListens, unavailable},
		{"reconnecting", envoybus.ErrReconnecting, unavailable},
		{"closed", envoybus.ErrClosed, unavailable},
		{"its limit passed before it left", envoybus.ErrLimitPassed, rolesend.Answer{Outcome: rolesend.NotSent}},
		{"no answer in time", context.DeadlineExceeded, maybeStored},
		{"lost with its connection", envoybus.ErrLostWithConnection, maybeStored},
		{"an error that nobody knows", errors.New("a later error"), maybeStored},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			failed := fmt.Errorf("request to %s with reply_subject example: %w", roleCaller(t).Subject, row.err)
			sender, logged := newRoleSender(t, toldRoleService{roleConnectionMax, func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
				return envoybus.RoleServiceAnswer{}, failed
			}}, clock.Real())
			require.Equal(t, row.want, sender.Send(testwait.Context(t), roleRequest("INFRA.reviewer", "publish.failed", "")))
			if row.want.Outcome != rolesend.Unavailable {
				require.Empty(t, roleLines(logged))
				return
			}
			reason := ""
			if row.err == envoybus.ErrRefused {
				reason = "right_refused"
			}
			line := requireLastRoleLine(t, logged, 1, reason, 1, row.name)
			require.Equal(t, failed.Error(), line.attrs["error"])
		})
	}

	t.Run("a refused right, alone and beside other sends", func(t *testing.T) {
		t.Parallel()
		const words = "nats: permissions violation: Permissions Violation for Publish to "
		caller := roleCaller(t)
		seed, public := testnats.User(t)
		hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: []string{"example.unused"}},
			Subscribe: testnats.GrantRules{Allow: []string{caller.ReplyPrefix + ".>"}},
		}})
		service := connectRoleService(t, hub.URL(), seed)
		requireNamed := func(logged *logtest.Recorder, what string) {
			t.Helper()
			line := requireLastRoleLine(t, logged, 1, "right_refused", 1, what)
			require.Equal(t, words+strconv.Quote(caller.Subject), line.attrs["error"])
			require.Equal(t, roleMachine, line.attrs["machine_id"])
		}

		sender, logged := newRoleSender(t, service, clock.Real())
		require.Equal(t, unavailable, sender.Send(testwait.Context(t), roleRequest("INFRA.reviewer", "publish.alone", "")))
		requireNamed(logged, "a send that was refused alone")

		sender, logged = newRoleSender(t, service, clock.Real())
		bounded, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
		defer cancel()
		const sends = 12
		start, answers := make(chan struct{}), make(chan rolesend.Answer, sends)
		for i := range sends {
			go func() {
				<-start
				answers <- sender.Send(bounded, roleRequest("INFRA.reviewer", fmt.Sprintf("publish.%d", i), ""))
			}()
		}
		close(start)
		atDeadline := 0
		for range sends {
			answer := testwait.Receive(t, "a refused send to end", answers)
			if answer == maybeStored {
				atDeadline++
				continue
			}
			require.Equal(t, unavailable, answer)
		}
		require.NotZero(t, atDeadline, "no send ended at its deadline with a refusal beside it")
		requireNamed(logged, "sends that were refused beside each other")
	})
}

func connectRoleService(t *testing.T, url, seed string) *envoybus.RoleService {
	t.Helper()
	caller := roleCaller(t)
	service, err := envoybus.ConnectRoleService(t.Name(), []string{url}, testnats.SeedOnly(seed), caller.ReplyPrefix, caller.Subject)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.AwaitReplies(testwait.Context(t)))
	state, words := service.ReplyState()
	require.Equal(t, envoybus.RepliesConfirmed, state, words)
	return service
}

func TestEachAnswerOfTheRoleServiceHasItsOutcome(t *testing.T) {
	t.Parallel()
	holder := &native.RoleSendHolder{Session: "ses_holder"}
	type row struct {
		name  string
		reply envoybus.RoleServiceAnswer
		want  rolesend.Answer
		line  string
	}
	const none, wait = "no line", ""
	of := func(answer native.RoleSendAnswer, outcome rolesend.Outcome, line string) row {
		want := rolesend.Answer{Outcome: outcome, EventID: answer.EventID, Reason: answer.Reason}
		if answer.Holder != nil {
			want.Holder = answer.Holder.Session
		}
		return row{fmt.Sprintf("%s %s", answer.Outcome, answer.Reason), roleAnswer(t, answer), want, line}
	}
	status := func(code string, want rolesend.Answer, line string) row {
		return row{"status " + code, envoybus.RoleServiceAnswer{Headers: map[string][]string{
			micro.ErrorCodeHeader: {code}, micro.ErrorHeader: {"the service's words"},
		}}, want, line}
	}
	rows := []row{
		of(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeDelivered, EventID: "evt", Holder: holder}, rolesend.Delivered, none),
		of(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "evt"}, rolesend.Stored, none),
		of(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalHolderLapsed, Holder: holder}, rolesend.Refused, none),
		of(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalForbiddenCaller}, rolesend.Refused, native.RoleSendRefusalForbiddenCaller),
		of(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeRefused, Reason: native.RoleSendRefusalTopicNotInProject}, rolesend.Refused, native.RoleSendRefusalTopicNotInProject),
		status("400", rolesend.StatusAnswer(400), none),
		status("409", rolesend.StatusAnswer(409), none),
		status("403", rolesend.StatusAnswer(403), wait),
		status("500", rolesend.StatusAnswer(500), wait),
		status("a later word", rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}, wait),
		{"an answer that cannot be read", envoybus.RoleServiceAnswer{Body: []byte(`{"outcome":"later"}`)},
			rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}, wait},
	}
	for _, reason := range []string{
		native.RoleSendRefusalSessionStopped, native.RoleSendRefusalUnclaimed, native.RoleSendRefusalSenderMismatch,
		native.RoleSendRefusalForbiddenMode, native.RoleSendRefusalNoSourceSession, native.RoleSendRefusalTooLarge,
		native.RoleSendRefusalKeyTaken,
	} {
		rows = append(rows, of(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeRefused, Reason: reason}, rolesend.Refused, none))
	}
	for _, reason := range []string{"", native.RoleUnavailableSenderRateLimited, native.RoleUnavailableMaybeStored} {
		rows = append(rows, of(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeUnavailable, Reason: reason}, rolesend.Unavailable, wait))
	}
	for _, reason := range []string{native.RoleEndedExpired, native.RoleEndedRecipientRefused} {
		rows = append(rows, of(native.RoleSendAnswer{Outcome: native.RoleSendOutcomeEnded, Reason: reason}, rolesend.EndedByEnvoy, none))
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sender, logged := newRoleSender(t, toldRoleService{roleConnectionMax, func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
				return row.reply, nil
			}}, clock.Real())
			require.Equal(t, row.want, sender.Send(testwait.Context(t), roleRequest("INFRA.reviewer", "publish.answered", "")))
			if row.line == none {
				require.Empty(t, roleLines(logged))
				return
			}
			requireLastRoleLine(t, logged, 1, row.line, 1, row.name)
		})
	}
}

type roleScript struct {
	t      *testing.T
	clock  *clocktest.Fake
	sender *envoy.RoleSender
	logged *logtest.Recorder
	reply  envoybus.RoleServiceAnswer
}

func newRoleScript(t *testing.T) *roleScript {
	t.Helper()
	script := &roleScript{t: t, clock: clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))}
	script.sender, script.logged = newRoleSender(t, toldRoleService{roleConnectionMax, func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
		return script.reply, nil
	}}, script.clock)
	return script
}

func (s *roleScript) hears(key, outcome, reason string) {
	s.t.Helper()
	answer := native.RoleSendAnswer{Outcome: outcome, Reason: reason}
	if outcome == native.RoleSendOutcomeStored {
		answer.EventID = "evt-stored"
	}
	s.reply = roleAnswer(s.t, answer)
	s.sender.Send(testwait.Context(s.t), roleRequest("INFRA.reviewer", key, ""))
}

func (s *roleScript) unavailable(key string) {
	s.t.Helper()
	s.hears(key, native.RoleSendOutcomeUnavailable, "")
}

func TestRoleSendsThatWaitAreToldOnceAMinute(t *testing.T) {
	t.Parallel()
	const ten = 10
	script := newRoleScript(t)
	lines := 0
	for _, told := range []struct{ outcome, reason, line string }{
		{native.RoleSendOutcomeRefused, native.RoleSendRefusalForbiddenCaller, native.RoleSendRefusalForbiddenCaller},
		{native.RoleSendOutcomeRefused, native.RoleSendRefusalTopicNotInProject, native.RoleSendRefusalTopicNotInProject},
		{native.RoleSendOutcomeUnavailable, "", ""},
	} {
		for i := range ten {
			script.hears(fmt.Sprintf("publish.%s.%d", told.reason, i), told.outcome, told.reason)
		}
		lines++
		requireLastRoleLine(t, script.logged, lines, told.line, 1, "ten sends in one minute that heard "+told.outcome+" "+told.reason)
	}
	script.clock.Advance(time.Minute - time.Nanosecond)
	script.hears("publish.late", native.RoleSendOutcomeRefused, native.RoleSendRefusalForbiddenCaller)
	require.Len(t, roleLines(script.logged), lines)
	script.clock.Advance(time.Nanosecond)
	script.hears("publish.later", native.RoleSendOutcomeRefused, native.RoleSendRefusalForbiddenCaller)
	requireLastRoleLine(t, script.logged, lines+1, native.RoleSendRefusalForbiddenCaller, ten+1, "the next minute: the ten held back and the send that it tells")
}

func TestAnOutageIsToldAtErrorAfterFiveMinutes(t *testing.T) {
	t.Parallel()
	const outage = "outage"
	t.Run("one message alone", func(t *testing.T) {
		t.Parallel()
		script := newRoleScript(t)
		began := script.clock.Now()
		script.unavailable("publish.waits")
		tries := 0
		for script.clock.Now().Sub(began) < 255*time.Second {
			tries++
			script.clock.Advance(retry.Delay(tries))
			script.unavailable("publish.waits")
		}
		require.Equal(t, 255*time.Second, script.clock.Now().Sub(began))
		for _, line := range roleLines(script.logged) {
			require.Equal(t, slog.LevelWarn, line.level, "the lines of the first 255 seconds: %v", line)
		}
		script.hears("publish.faulty", native.RoleSendOutcomeRefused, native.RoleSendRefusalForbiddenCaller)
		large := roleRequest("INFRA.reviewer", "publish.large", strings.Repeat("a", roleConnectionMax))
		require.Equal(t, rolesend.TooLarge, script.sender.Send(testwait.Context(t), large).Reason)
		before := len(roleLines(script.logged))

		script.clock.Advance(retry.Delay(tries + 1))
		require.Equal(t, 511*time.Second, script.clock.Now().Sub(began))
		script.unavailable("publish.waits")
		line := requireLastRoleLine(t, script.logged, before+1, outage, 1, "the try after 511 seconds")
		require.True(t, began.Equal(line.attrs["since"].(time.Time)), "a fault of the setup and a message that never left end no wait: %v", line)

		script.hears("publish.other", native.RoleSendOutcomeStored, "")
		script.clock.Advance(time.Minute)
		script.unavailable("publish.waits")
		requireLastRoleLine(t, script.logged, before+2, "", 1, "the service took another message")
	})
	t.Run("a message that failed once and never came back", func(t *testing.T) {
		t.Parallel()
		script := newRoleScript(t)
		script.unavailable("publish.deleted")
		script.clock.Advance(330 * time.Second)
		script.unavailable("publish.other")
		requireLastRoleLine(t, script.logged, 2, "", 1, "the first try of another message")
	})
	t.Run("two messages that failed together", func(t *testing.T) {
		t.Parallel()
		script := newRoleScript(t)
		script.unavailable("publish.first")
		script.unavailable("publish.second")
		script.clock.Advance(299 * time.Second)
		script.unavailable("publish.first")
		requireLastRoleLine(t, script.logged, 2, "", 2, "299 seconds")
		script.clock.Advance(2 * time.Second)
		script.unavailable("publish.second")
		requireLastRoleLine(t, script.logged, 3, outage, 1, "301 seconds: the WARN just before holds no ERROR back")
	})
}

type heldRoleService struct {
	asked   chan struct{}
	answers chan envoybus.RoleServiceAnswer
}

func (heldRoleService) MaxPayload() int64 { return roleConnectionMax }

func (s heldRoleService) Request(ctx context.Context, _ []byte, _ func() bool) (envoybus.RoleServiceAnswer, error) {
	s.asked <- struct{}{}
	select {
	case answer := <-s.answers:
		return answer, nil
	case <-ctx.Done():
		return envoybus.RoleServiceAnswer{}, ctx.Err()
	}
}

// slowRoleService takes two seconds to get its connection, and then asks whether the send may still leave.
type slowRoleService struct{ clock *clocktest.Fake }

func (slowRoleService) MaxPayload() int64 { return roleConnectionMax }

func (s slowRoleService) Request(_ context.Context, _ []byte, limitPassed func() bool) (envoybus.RoleServiceAnswer, error) {
	s.clock.Advance(2 * time.Second)
	if limitPassed() {
		return envoybus.RoleServiceAnswer{}, envoybus.ErrLimitPassed
	}
	return envoybus.RoleServiceAnswer{}, envoybus.ErrNobodyListens
}

func TestASendWhoseHoldEndsBeforeItsConnectionStandsDoesNotLeave(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		holds time.Duration
		want  rolesend.Outcome
	}{
		{"the hold ends first", time.Second, rolesend.NotSent},
		{"the hold stands", 3 * time.Second, rolesend.Unavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
			sender, _ := newRoleSender(t, slowRoleService{fake}, fake)
			request, ends := roleRequest("INFRA.reviewer", "publish.slow", ""), fake.Now().Add(row.holds)
			request.Deadline = func() time.Time { return time.Now().Add(ends.Sub(fake.Now())) }
			require.Equal(t, row.want, sender.Send(testwait.Context(t), request).Outcome)
		})
	}
}

func TestABurstOfRoleSendsIsNotTurnedAway(t *testing.T) {
	t.Parallel()
	const (
		places    = 16
		placeWait = 2 * time.Second
	)
	t.Run("a role service that serves 32 at once", func(t *testing.T) {
		t.Parallel()
		const sends, served = 200, 32
		_, url := testnats.Start(t)
		stored := roleAnswer(t, native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "evt-stored"}).Body
		turnedAway := roleAnswer(t, native.RoleSendAnswer{Outcome: native.RoleSendOutcomeUnavailable}).Body
		var arrived atomic.Int64
		serving, release := make(chan struct{}, served), make(chan struct{})
		conn := testnats.Connect(t, url)
		_, err := conn.Subscribe(roleCaller(t).Subject, func(request *nats.Msg) {
			arrived.Add(1)
			select {
			case serving <- struct{}{}:
				go func() {
					<-release
					<-serving
					_ = request.Respond(stored)
				}()
			default:
				_ = request.Respond(turnedAway)
			}
		})
		require.NoError(t, err)
		require.NoError(t, conn.Flush())

		began := time.Now().Add(24 * time.Hour)
		fake := clocktest.New(began)
		sender, logged := newRoleSender(t, connectRoleService(t, url, ""), fake)
		answers := make(chan rolesend.Answer, sends)
		for i := range sends {
			go func() {
				answers <- sender.Send(testwait.Context(t), roleRequest("INFRA.reviewer", fmt.Sprintf("publish.%d", i), ""))
			}()
		}
		testwait.Until(t, "sixteen requests to be with the role service and every other send to wait for a place", func() (string, bool) {
			waiting := 0
			for _, at := range fake.Armed() {
				if at.Equal(began.Add(placeWait)) {
					waiting++
				}
			}
			ended := len(answers)
			return fmt.Sprintf("%d with the service, %d waiting, %d ended", arrived.Load(), waiting, ended),
				ended > 0 || arrived.Load() == places && waiting == sends-places
		})
		require.Empty(t, answers, "a send ended while the role service held every one that it served")
		close(release)
		for range sends {
			require.Equal(t, rolesend.Stored, testwait.Receive(t, "each send of the burst to be stored", answers).Outcome)
		}
		require.EqualValues(t, sends, arrived.Load())
		require.Empty(t, roleLines(logged))
	})

	hold := func(t *testing.T) (service heldRoleService, fake *clocktest.Fake, sender *envoy.RoleSender, logged *logtest.Recorder, end func()) {
		t.Helper()
		service = heldRoleService{make(chan struct{}, places+1), make(chan envoybus.RoleServiceAnswer)}
		fake = clocktest.New(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
		sender, logged = newRoleSender(t, service, fake)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		ended := make(chan rolesend.Answer, places)
		for i := range places {
			go func() { ended <- sender.Send(ctx, roleRequest("INFRA.reviewer", fmt.Sprintf("publish.%d", i), "")) }()
		}
		for range places {
			testwait.Receive(t, "the send to reach the role service", service.asked)
		}
		return service, fake, sender, logged, func() {
			cancel()
			for range places {
				testwait.Receive(t, "the send to end", ended)
			}
		}
	}
	t.Run("a role service that does not answer", func(t *testing.T) {
		t.Parallel()
		service, fake, sender, logged, end := hold(t)
		due := fake.Now().Add(placeWait)
		answer := make(chan rolesend.Answer, 1)
		go func() { answer <- sender.Send(testwait.Context(t), roleRequest("INFRA.reviewer", "publish.last", "")) }()
		fake.AwaitArmedAt(t, "the send that finds no place", due)
		fake.Set(due)
		require.Equal(t, rolesend.Answer{Outcome: rolesend.Unavailable}, testwait.Receive(t, "the send without a place to end", answer))
		require.Empty(t, service.asked, "a send without a place went out")
		requireLastRoleLine(t, logged, 1, "", 1, "a send that found no place")
		end()
		require.Len(t, roleLines(logged), 1, "a send that its caller stopped is no wait for the role service")
	})
	t.Run("a hold that ends while a send waits for its place", func(t *testing.T) {
		t.Parallel()
		service, fake, sender, logged, end := hold(t)
		defer end()
		began := fake.Now()
		request := roleRequest("INFRA.reviewer", "publish.last", "")
		var passed atomic.Bool
		request.Deadline = func() time.Time {
			if passed.Load() {
				return time.Now().Add(-time.Minute)
			}
			return time.Now().Add(time.Hour)
		}
		answer := make(chan rolesend.Answer, 1)
		go func() { answer <- sender.Send(testwait.Context(t), request) }()
		fake.AwaitArmedAt(t, "the send that finds no place", began.Add(placeWait))
		passed.Store(true)
		service.answers <- roleAnswer(t, native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "evt-stored"})
		require.Equal(t, rolesend.Answer{Outcome: rolesend.NotSent}, testwait.Receive(t, "the send to end once it has its place", answer))
		require.Empty(t, service.asked, "a send went out after its hold had ended")
		require.Empty(t, roleLines(logged))
	})
}

func TestARoleSendJudgesItsLimitOnTheProcessClock(t *testing.T) {
	t.Parallel()
	for _, offset := range []time.Duration{-24 * time.Hour, 24 * time.Hour} {
		for _, passed := range []bool{false, true} {
			t.Run(fmt.Sprintf("wait clock offset %s, limit passed %t", offset, passed), func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int32
				service := toldRoleService{roleConnectionMax, func(context.Context, []byte) (envoybus.RoleServiceAnswer, error) {
					requests.Add(1)
					return roleAnswer(t, native.RoleSendAnswer{Outcome: native.RoleSendOutcomeStored, EventID: "evt-stored"}), nil
				}}
				sender, _ := newRoleSender(t, service, clocktest.New(time.Now().Add(offset)))
				request := roleRequest("INFRA.reviewer", "publish.example", "")
				limit := time.Now().Add(time.Hour)
				if passed {
					limit = time.Now().Add(-time.Hour)
				}
				request.Deadline = func() time.Time { return limit }
				answer := sender.Send(testwait.Context(t), request)
				if passed {
					require.Equal(t, rolesend.Answer{Outcome: rolesend.NotSent}, answer)
					require.Zero(t, requests.Load())
				} else {
					require.Equal(t, rolesend.Stored, answer.Outcome)
					require.EqualValues(t, 1, requests.Load())
				}
			})
		}
	}
}

func TestARoleCallerIsOneSubjectToken(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"dispatch", "a/b"} {
		caller, err := envoy.NewRoleCaller(id)
		require.NoError(t, err)
		require.Equal(t, "envoy.roles.v1.send.dispatch."+id, caller.Subject)
		require.Equal(t, "_INBOX_envoy.dispatch."+id+".roles", caller.ReplyPrefix)
	}
	for _, id := range []string{"", "example.dispatch", "example dispatch", "*"} {
		_, err := envoy.NewRoleCaller(id)
		require.Error(t, err, "the machine id %q", id)
	}
}
