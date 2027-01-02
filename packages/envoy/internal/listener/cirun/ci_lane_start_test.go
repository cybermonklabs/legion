package cirun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/ciruntest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

const (
	startClusterStateLine = "start refused by the NATS cluster's state; retrying"
	startUnansweredWait   = "2s"
)

const ciStreamCreateSubject = "$JS.API.STREAM.CREATE." + ciruntest.StreamName

type failingReads struct {
	reconcile.Requester
	failures    int32
	answer      func() (*natsgo.Msg, error)
	reads       atomic.Int32
	lifted      atomic.Bool
	dropCreates int32
	creates     atomic.Int32
}

func (f *failingReads) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bus.RequestTimeout)
		defer cancel()
	}
	if subject == ciruntest.StreamInfoSubject && f.reads.Add(1) <= f.failures && !f.lifted.Load() {
		return f.answer()
	}
	if subject == ciStreamCreateSubject && f.creates.Add(1) <= f.dropCreates {
		if _, err := f.Requester.RequestWithContext(ctx, subject, data); err != nil {
			return nil, err
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.Requester.RequestWithContext(ctx, subject, data)
}

func errorAnswer(code int, errCode uint16, description string) func() (*natsgo.Msg, error) {
	return func() (*natsgo.Msg, error) {
		return &natsgo.Msg{Subject: ciruntest.StreamInfoSubject, Data: fmt.Appendf(nil, `{"error":{"code":%d,"err_code":%d,"description":%q}}`, code, errCode, description)}, nil
	}
}

func grantDenial() (*natsgo.Msg, error) {
	violation := fmt.Errorf("%w: Permissions Violation for Publish to %q", natsgo.ErrPermissionViolation, ciruntest.StreamInfoSubject)
	return nil, fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, ciruntest.StreamInfoSubject, violation)
}

func startCILane(t *testing.T, conn reconcile.Requester, logs *logtest.Buffer) <-chan struct{} {
	t.Helper()
	row := ciruntest.DeclaredRow(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := OpenEventsStream(context.Background(), conn, false, row, logging.NewWithWriter("test", logs)); err != nil {
			t.Errorf("the CI lane's start step ended: %v", err)
		}
	}()
	return done
}

func ciLaneLines(logs *logtest.Buffer, line string, where map[string]any) []map[string]any {
	held := map[string]any{"stream": ciruntest.StreamName}
	for key, value := range where {
		held[key] = value
	}
	return parttest.Lines(logs.String(), line, held)
}

// one of the hub's servers restarts, does not end the listener's start: the start rule logs each
// try, the first two at WARN every startUnansweredWait and the cluster's answers on its own line with the
// copies the row declares, reads again, and creates the stream once the hub answers.
func TestTheCILaneStartReadsAgainAfterAReadThatFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func() (*natsgo.Msg, error)
		line   string
		where  map[string]any
	}{
		{"no answer within the read's bound", func() (*natsgo.Msg, error) { return nil, context.DeadlineExceeded },
			ciEventsStreamFailedLine, map[string]any{"level": "WARN", "retry_in": startUnansweredWait}},
		{"no responders", func() (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders },
			ciEventsStreamFailedLine, map[string]any{"level": "WARN", "retry_in": startUnansweredWait}},
		{"temporarily unavailable", errorAnswer(503, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable"),
			startClusterStateLine, map[string]any{"level": "WARN", "declared_replicas": float64(3), "code": float64(reconcile.ErrCodeTemporarilyUnavailable)}},
		{"no suitable peers", errorAnswer(400, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement"),
			startClusterStateLine, map[string]any{"level": "ERROR", "declared_replicas": float64(3), "code": float64(reconcile.ErrCodeNoSuitablePeers)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := ciruntest.StartHub(t)
			reads := &failingReads{Requester: hub.Conn, failures: 2, answer: row.answer}
			var logs logtest.Buffer
			testwait.Receive(t, "the CI lane's start step to make the stream after two failed reads", startCILane(t, reads, &logs))
			if got := reads.reads.Load(); got <= reads.failures {
				t.Fatalf("the start read the stream %d times, want a read after the %d that failed", got, reads.failures)
			}
			if ciruntest.StreamAbsent(t, hub.JS, ciruntest.StreamName) {
				t.Fatalf("the start made no %s", ciruntest.StreamName)
			}
			if lines := ciLaneLines(&logs, row.line, row.where); len(lines) != int(reads.failures) {
				t.Fatalf("the start logged %d lines %q with %v, want one at each of the %d failed tries:\n%s", len(lines), row.line, row.where, reads.failures, logs.String())
			}
		})
	}
}

// A read of ENVOY_CI_EVENTS that the hub refuses does not end the start either: every pod of the
// machine connects as one NATS user and would be refused alike, so an exit would only send each
// into a crash loop. A call the grant denies, an answer from the cluster's state other than the
// two above (insufficient resources), and an answer to the read itself are each logged at each
// try on their own line, the wait doubling from 1 s, and the start reads again until the hub lets
// the read through.
func TestTheCILaneStartNamesARefusedReadAndReadsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func() (*natsgo.Msg, error)
		line   string
		where  map[string]any
	}{
		{"denied by the grant", grantDenial,
			ciEventsStreamRefusedLine, map[string]any{"level": "ERROR", "grant": startup.WebhookListenerGrant, "subject": ciruntest.StreamInfoSubject}},
		{"an error answer", errorAnswer(503, 10023, "insufficient resources"),
			startClusterStateLine, map[string]any{"level": "WARN", "declared_replicas": float64(3), "code": float64(10023)}},
		{"an answer to the read itself", errorAnswer(400, 10039, "jetstream not enabled for account"),
			ciEventsStreamFailedLine, map[string]any{"level": "ERROR"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := ciruntest.StartHub(t)
			reads := &failingReads{Requester: hub.Conn, failures: 2, answer: row.answer}
			var logs logtest.Buffer
			testwait.Receive(t, "the CI lane's start step to make the stream after two refused reads", startCILane(t, reads, &logs))
			if got := reads.reads.Load(); got <= reads.failures {
				t.Fatalf("the start read the stream %d times, want a read after the %d refused", got, reads.failures)
			}
			if ciruntest.StreamAbsent(t, hub.JS, ciruntest.StreamName) {
				t.Fatalf("the start made no %s", ciruntest.StreamName)
			}
			lines := ciLaneLines(&logs, row.line, row.where)
			if len(lines) != int(reads.failures) {
				t.Fatalf("the start logged %d lines %q with %v, want one at each of the %d refused tries:\n%s", len(lines), row.line, row.where, reads.failures, logs.String())
			}
			for index, wait := range []string{"1s", "2s"} {
				if lines[index]["retry_in"] != wait {
					t.Fatalf("refusal %d = %v, want retry_in %s", index+1, lines[index], wait)
				}
			}
		})
	}
}

// A stream that answers no read for as long as its election lasts, or a hub with too few servers
// up to place it, is waited out: the start goes on trying, logging each try, for as long as the
// hub answers so, and makes the stream at the first try after.
func TestTheCILaneStartWaitsOutAStreamWithNoLeader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func() (*natsgo.Msg, error)
		line   string
		level  string
	}{
		{"no responders", func() (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders }, ciEventsStreamFailedLine, "WARN"},
		{"no suitable peers", errorAnswer(400, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement"), startClusterStateLine, "ERROR"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := ciruntest.StartHub(t)
			reads := &failingReads{Requester: hub.Conn, failures: 1 << 30, answer: row.answer}
			var logs logtest.Buffer
			done := startCILane(t, reads, &logs)
			testwait.Until(t, fmt.Sprintf("the start to log %q at three tries while the hub answers %s", row.line, row.name), func() (int, bool) {
				select {
				case <-done:
					t.Fatalf("the start returned while the hub answered %s to every read:\n%s", row.name, logs.String())
				default:
				}
				tries := len(ciLaneLines(&logs, row.line, map[string]any{"level": row.level}))
				return tries, tries >= 3
			})
			reads.lifted.Store(true)
			testwait.Receive(t, "the CI lane's start step to make the stream once the hub answers", done)
			if ciruntest.StreamAbsent(t, hub.JS, ciruntest.StreamName) {
				t.Fatalf("the start made no %s", ciruntest.StreamName)
			}
		})
	}
}

// refuses as existing and after it. The start logs that try at ERROR and reads again.
func TestTheCILaneStartReadsAgainWhenTheReadAfterACreateStillFindsNothing(t *testing.T) {
	t.Parallel()
	hub := ciruntest.StartHub(t)
	differing := ciruntest.DeclaredRow(t).Config()
	differing.MaxBytes = 1 << 30
	testnats.CreateStreamOn(t, hub.Conn, differing)
	testnats.AwaitStreamCopies(t, hub.JS, ciruntest.StreamName, 3)
	reads := &failingReads{Requester: hub.Conn, failures: 2, answer: errorAnswer(404, 10059, "stream not found")}
	var logs logtest.Buffer
	testwait.Receive(t, "the CI lane's start step to read the held stream again", startCILane(t, reads, &logs))
	if got := reads.reads.Load(); got <= reads.failures {
		t.Fatalf("the start read the stream %d times, want a read after the %d that found nothing", got, reads.failures)
	}
	if lines := ciLaneLines(&logs, ciEventsStreamFailedLine, map[string]any{"level": "ERROR"}); len(lines) != 1 {
		t.Fatalf("the start logged %d lines %q at ERROR, want one, for the try whose second read still found nothing:\n%s", len(lines), ciEventsStreamFailedLine, logs.String())
	}
	info, err := hub.JS.StreamInfo(ciruntest.StreamName, testnats.MaxWait(t))
	if err != nil || info.Config.MaxBytes != 1<<30 {
		t.Fatalf("the stream after the start is %+v (%v), want the held byte limit %d", info, err, 1<<30)
	}
}

// The hub makes the stream but its answer to the create never comes, as a reply lost under load is.
// The create is a try that drew no answer within the request's bound: the start logs it at WARN,
// reads again, finds the stream it made, and goes on, rather than waiting on the lost reply.
func TestTheCILaneStartReadsAgainAfterACreateWhoseAnswerNeverCame(t *testing.T) {
	t.Parallel()
	hub := ciruntest.StartHub(t)
	reads := &failingReads{Requester: hub.Conn, dropCreates: 1}
	var logs logtest.Buffer
	testwait.Receive(t, "the CI lane's start step to go on after a create whose answer never came", startCILane(t, reads, &logs))
	if got := reads.creates.Load(); got != 1 {
		t.Fatalf("the start sent %d creates of the stream, want the one whose answer never came, then a read that found it", got)
	}
	if lines := ciLaneLines(&logs, ciEventsStreamFailedLine, map[string]any{"level": "WARN", "retry_in": startUnansweredWait}); len(lines) != 1 {
		t.Fatalf("the start logged %d lines %q at WARN, want one, for the create whose answer never came:\n%s", len(lines), ciEventsStreamFailedLine, logs.String())
	}
	if ciruntest.StreamAbsent(t, hub.JS, ciruntest.StreamName) {
		t.Fatalf("the hub holds no %s after the start", ciruntest.StreamName)
	}
}

func TestTheCIEventsStreamsStartWaitsWhileAnotherStreamHoldsItsSubjects(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const overlapText = "subjects overlap with an existing stream"
		var logs logtest.Buffer
		refusal := fmt.Errorf("%s create: %w", ciruntest.StreamName, &reconcile.APIError{Code: http.StatusBadRequest, ErrCode: 10065, Description: overlapText})
		waits := []string{"1s", "2s", "4s", "8s", "16s", "30s", "30s"}
		tries := 0
		opened := startup.Run(ciEventsStreamStep(logging.NewWithWriter("test", &logs), 3), func() (string, error) {
			if tries++; tries <= len(waits) {
				return "", refusal
			}
			return "opened", nil
		})
		if opened != "opened" || tries != len(waits)+1 {
			t.Fatalf("the start returned %q after %d tries, want what try %d opened", opened, tries, len(waits)+1)
		}
		refusals := ciLaneLines(&logs, ciEventsStreamFailedLine, map[string]any{"level": "ERROR"})
		if len(refusals) != len(waits) {
			t.Fatalf("the start logged %d %q lines at ERROR naming the stream for %d refusals, want one each:\n%s", len(refusals), ciEventsStreamFailedLine, len(waits), logs.String())
		}
		for i, wait := range waits {
			if text := fmt.Sprint(refusals[i]["error"]); refusals[i]["retry_in"] != wait || !strings.Contains(text, overlapText) {
				t.Fatalf("refusal %d = %v, want retry_in %s and the server's text", i+1, refusals[i], wait)
			}
		}
	})
}

type creates struct {
	reconcile.Requester
	sent atomic.Int32
}

func (c *creates) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if strings.HasPrefix(subject, "$JS.API.STREAM.CREATE.") {
		c.sent.Add(1)
	}
	return c.Requester.RequestWithContext(ctx, subject, data)
}

// A start with ENVOY_STREAMS_OPERATOR_MADE=1 (bus.StreamsOperatorMadeEnvVar) makes no stream: on a
// hub that lacks ENVOY_CI_EVENTS it sends no create and ends, where the start of a process that
// makes its stores tries again, with the *bus.StoreNotMadeError of the stream itself, which names
// its maker's repair, the topology Job that applies its row, followed by the hub's "not found"
// answer to the start's read of the stream; once the stream exists it starts on it. The start
// writes one JetStream API error line, of that read, and none of a create, which it did not send.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheCILaneStartMakesNoStreamWhenStreamsAreOperatorMade(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "operator-made-start", time.Hour)
	hub := ciruntest.StartHub(t)
	sent := &creates{Requester: hub.Conn}
	row := ciruntest.DeclaredRow(t)
	start := func() error {
		t.Helper()
		ended := make(chan error, 1)
		go func() { ended <- OpenEventsStream(context.Background(), sent, true, row, logging.New("test")) }()
		return testwait.Receive(t, "the operator-made CI lane's start step to end", ended)
	}
	err := start()
	var notMade *bus.StoreNotMadeError
	if !errors.Is(err, bus.ErrStreamNotMade) || !errors.As(err, &notMade) || notMade.Stream != ciruntest.StreamName {
		t.Fatalf("the operator-made start on a hub with no %s = %v, want a *bus.StoreNotMadeError of the stream", ciruntest.StreamName, err)
	}
	const want = "ENVOY_CI_EVENTS is missing, and ENVOY_STREAMS_OPERATOR_MADE=1 makes no store: the topology Job makes it from its table, and a change to the Job's pod template runs the Job again (stream not found (status 404, error code 10059))"
	if err.Error() != want {
		t.Fatalf("the operator-made start on a hub with no %s ended with\n%s\nwant\n%s", ciruntest.StreamName, err, want)
	}
	if got := sent.sent.Load(); got != 0 {
		t.Fatalf("the operator-made start sent %d stream creates, want none", got)
	}
	if !ciruntest.StreamAbsent(t, hub.JS, ciruntest.StreamName) {
		t.Fatalf("the operator-made start made %s", ciruntest.StreamName)
	}
	var answers []string
	for _, line := range lines.Entries(t) {
		if line["event"] == "envoy.jetstream_api_error" {
			answers = append(answers, fmt.Sprintf("%v %v by %v", line["family"], line["code"], line["caller"]))
		}
	}
	if want := []string{"STREAM.INFO 10059 by CreateOnly"}; !slices.Equal(answers, want) {
		t.Fatalf("the operator-made start on a hub with no %s wrote the error lines %q, want %q", ciruntest.StreamName, answers, want)
	}
	testnats.CreateStreamOn(t, hub.Conn, row.Config())
	testnats.AwaitStreamCopies(t, hub.JS, ciruntest.StreamName, 3)
	if err := start(); err != nil {
		t.Fatalf("the operator-made start on the stream the hub holds = %v, want it to start", err)
	}
	if got := sent.sent.Load(); got != 0 {
		t.Fatalf("the operator-made start sent %d stream creates, want none", got)
	}
}

const (
	ciStreamCreate   = "$JS.API.STREAM.CREATE." + ciruntest.StreamName
	ciDurableCreate  = "$JS.API.CONSUMER.CREATE." + ciruntest.StreamName + "." + ciruntest.ClickHouseDurable
	ciDurableInfo    = "$JS.API.CONSUMER.INFO." + ciruntest.StreamName + "." + ciruntest.ClickHouseDurable
	ciMadeStream     = "github ci lane: made stream " + ciruntest.StreamName + " as its topology row declares it"
	ciMadeDurable    = "github ci lane: made consumer " + ciruntest.ClickHouseDurable + " on stream " + ciruntest.StreamName + " as its topology row declares it"
	ciAckWaitDiffers = "consumer " + ciruntest.ClickHouseDurable + " on stream " + ciruntest.StreamName + ": ack_wait is"
)

type answerFunc func(subject string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error)

type scriptedHub struct {
	reconcile.Requester
	script     map[string][]answerFunc
	sent       map[string]int
	hubAnswers []hubAnswer
}

type hubAnswer struct {
	subject string
	msg     *natsgo.Msg
}

func (s *scriptedHub) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	for prefix, answers := range s.script {
		if subject != prefix && !strings.HasPrefix(subject, prefix+".") {
			continue
		}
		n := s.sent[prefix]
		s.sent[prefix]++
		if n < len(answers) {
			return answers[n](subject, func() (*natsgo.Msg, error) {
				msg, err := s.Requester.RequestWithContext(ctx, subject, data)
				if err == nil {
					s.hubAnswers = append(s.hubAnswers, hubAnswer{subject, msg})
				}
				return msg, err
			})
		}
	}
	return s.Requester.RequestWithContext(ctx, subject, data)
}

func (s *scriptedHub) requireCreatesAccepted(t *testing.T) {
	t.Helper()
	for _, answer := range s.hubAnswers {
		if !strings.Contains(answer.subject, ".CREATE.") {
			continue
		}
		var decoded struct{ Error any }
		if err := json.Unmarshal(answer.msg.Data, &decoded); err != nil || decoded.Error != nil {
			t.Errorf("the hub answered the create on %s with %s (%v), want it carried out", answer.subject, answer.msg.Data, err)
		}
	}
}

func pass(_ string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error) { return hub() }

func after(answer func(subject string) (*natsgo.Msg, error)) answerFunc {
	return func(subject string, hub func() (*natsgo.Msg, error)) (*natsgo.Msg, error) {
		if _, err := hub(); err != nil {
			return nil, err
		}
		return answer(subject)
	}
}

func instead(answer func(subject string) (*natsgo.Msg, error)) answerFunc {
	return func(subject string, _ func() (*natsgo.Msg, error)) (*natsgo.Msg, error) { return answer(subject) }
}

func lostAnswer(subject string) (*natsgo.Msg, error) {
	return nil, fmt.Errorf("bus: request to %q: %w", subject, bus.ErrRequestLostWithConnection)
}

func temporarilyUnavailable(string) (*natsgo.Msg, error) {
	return errorAnswer(503, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable")()
}

func peerOffline(string) (*natsgo.Msg, error) {
	return errorAnswer(400, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement, peer offline")()
}

type madeLine struct {
	count int
	lost  bool
}

func requireMadeLines(t *testing.T, output string, stream, durable madeLine) {
	t.Helper()
	for _, store := range []struct {
		msg  string
		want madeLine
	}{{ciMadeStream, stream}, {ciMadeDurable, durable}} {
		wantLost := 0
		if store.want.lost {
			wantLost = store.want.count
		}
		lines, lost := parttest.Lines(output, store.msg, nil), parttest.Lines(output, store.msg, map[string]any{"create_answer_lost": true})
		if len(lines) != store.want.count || len(lost) != wantLost {
			t.Errorf("the start logged %q %d times, %d of them with create_answer_lost; want %d, %d:\n%s", store.msg, len(lines), len(lost), store.want.count, wantLost, output)
		}
	}
	if s, d := strings.Index(output, `"msg":"`+ciMadeStream+`"`), strings.Index(output, `"msg":"`+ciMadeDurable+`"`); s >= 0 && d >= 0 && d < s {
		t.Errorf("the start logged its durable's line before its stream's:\n%s", output)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCILaneStartLogsAKeptCreateAsMadeOnceTheHubHoldsItAsDeclared(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		script          map[string][]answerFunc
		creates         int
		stream, durable madeLine
	}{
		{
			name:    "the hub made the durable",
			script:  map[string][]answerFunc{ciDurableCreate: {after(lostAnswer)}},
			creates: 1, stream: madeLine{1, false}, durable: madeLine{1, true},
		},
		{
			name:    "the hub did not make the durable",
			script:  map[string][]answerFunc{ciDurableCreate: {instead(lostAnswer)}},
			creates: 2, stream: madeLine{1, false}, durable: madeLine{1, false},
		},
		{
			name:    "the hub made the stream",
			script:  map[string][]answerFunc{ciStreamCreate: {after(lostAnswer)}},
			creates: 1, stream: madeLine{1, true}, durable: madeLine{1, false},
		},
		{
			name:    "a member that sees no meta leader answers, and the leader made the durable",
			script:  map[string][]answerFunc{ciDurableCreate: {after(temporarilyUnavailable)}},
			creates: 1, stream: madeLine{1, false}, durable: madeLine{1, true},
		},
		{
			name:    "a member that finds a peer offline answers, and the hub made the stream",
			script:  map[string][]answerFunc{ciStreamCreate: {after(peerOffline)}},
			creates: 1, stream: madeLine{1, true}, durable: madeLine{1, false},
		},
		{
			name:    "two creates of the durable lose their answers, and the hub made the second",
			script:  map[string][]answerFunc{ciDurableCreate: {instead(lostAnswer), after(lostAnswer)}},
			creates: 2, stream: madeLine{1, false}, durable: madeLine{1, true},
		},
		{
			name: "the hub made the durable, and the next read of it fails once",
			script: map[string][]answerFunc{
				ciDurableCreate: {after(lostAnswer)},
				ciDurableInfo:   {pass, instead(temporarilyUnavailable)},
			},
			creates: 1, stream: madeLine{1, false}, durable: madeLine{1, true},
		},
		{
			name:    "no responders, and another writer made the durable",
			script:  map[string][]answerFunc{ciDurableCreate: {after(func(string) (*natsgo.Msg, error) { return nil, natsgo.ErrNoResponders })}},
			creates: 1, stream: madeLine{1, false}, durable: madeLine{0, false},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := ciruntest.StartHub(t)
			conn := &scriptedHub{Requester: hub.Conn, script: row.script, sent: map[string]int{}}
			var output logtest.Buffer
			testwait.Receive(t, "the CI lane to finish reconciling the unanswered create", startCILane(t, conn, &output))
			conn.requireCreatesAccepted(t)
			create := ciDurableCreate
			if _, ok := row.script[ciStreamCreate]; ok {
				create = ciStreamCreate
			}
			if got := conn.sent[create]; got != row.creates {
				t.Fatalf("the start sent %d creates on %s, want %d", got, create, row.creates)
			}
			ciruntest.RequireClickHousesDurable(t, hub.JS, 3)
			requireMadeLines(t, output.String(), row.stream, row.durable)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCILaneStartLogsAKeptCreateTheHubHoldsAtOtherSettingsAsADifference(t *testing.T) {
	t.Parallel()
	otherAckWait := 2 * ciruntest.ClickHouseAckWait
	for _, row := range []struct {
		name   string
		create string
		change func(hub *ciruntest.Hub) error
		stream madeLine
	}{
		{
			name:   "the durable's create, and the hub changes its ack wait",
			create: ciDurableCreate,
			change: func(hub *ciruntest.Hub) error {
				info, err := hub.JS.ConsumerInfo(ciruntest.StreamName, ciruntest.ClickHouseDurable, testnats.MaxWait(t))
				if err != nil {
					return err
				}
				config := info.Config
				config.AckWait = otherAckWait
				_, err = hub.JS.UpdateConsumer(ciruntest.StreamName, &config, testnats.MaxWait(t))
				return err
			},
			stream: madeLine{1, false},
		},
		{
			name:   "the stream's create, and another writer makes the durable at another ack wait",
			create: ciStreamCreate,
			change: func(hub *ciruntest.Hub) error {
				for _, consumer := range ciruntest.DeclaredRow(t).Consumers {
					if consumer.Config.Durable == ciruntest.ClickHouseDurable {
						config := consumer.Config
						config.AckWait = otherAckWait
						_, err := hub.JS.AddConsumer(ciruntest.StreamName, &config, testnats.MaxWait(t))
						return err
					}
				}
				return fmt.Errorf("the topology row declares no %s", ciruntest.ClickHouseDurable)
			},
			stream: madeLine{1, true},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := ciruntest.StartHub(t)
			changeThenLose := after(func(subject string) (*natsgo.Msg, error) {
				if err := row.change(hub); err != nil {
					return nil, err
				}
				return lostAnswer(subject)
			})
			conn := &scriptedHub{Requester: hub.Conn, script: map[string][]answerFunc{row.create: {changeThenLose}}, sent: map[string]int{}}
			var output logtest.Buffer
			testwait.Receive(t, "the CI lane to finish reconciling the changed resource", startCILane(t, conn, &output))
			conn.requireCreatesAccepted(t)
			info, err := hub.JS.ConsumerInfo(ciruntest.StreamName, ciruntest.ClickHouseDurable, testnats.MaxWait(t))
			if err != nil || info.Config.AckWait != otherAckWait {
				t.Fatalf("the hub's %s after the start is %+v (%v), want its ack wait left at %s", ciruntest.ClickHouseDurable, info, err, otherAckWait)
			}
			requireMadeLines(t, output.String(), row.stream, madeLine{0, false})
			if !strings.Contains(output.String(), ciAckWaitDiffers) {
				t.Errorf("the start logged no %q:\n%s", ciAckWaitDiffers, output.String())
			}
		})
	}
}
