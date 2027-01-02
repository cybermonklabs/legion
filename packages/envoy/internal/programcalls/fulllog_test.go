package programcalls

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type limit = func(log *nats.StreamConfig, holds nats.StreamState)

var fullLimits = map[string]limit{
	"bytes": func(log *nats.StreamConfig, holds nats.StreamState) { log.MaxBytes = int64(holds.Bytes) },
}

type askedCall struct {
	path string
	body fields
}

var messageCalls = map[string]askedCall{
	"a send":       {sendRoute, fields{"source": "agent", "source_session": "ses_a", "target_session": "ses_b", "message": "hello"}},
	"a keyed send": {sendRoute, fields{"source": "agent", "source_session": "ses_a", "target_session": "ses_b", "message": "hello", "idempotency_key": "k1"}},
	"a publish":    {publishRoute, fields{"source": "agent", "source_session": "ses_a", "topic": widgets, "message": "hello"}},
}

// limitedLog is a hub whose log has limits, and a listener on it with a clock that only the test moves.
type limitedLog struct {
	*hub
	now   *clocktest.Fake
	began time.Time
}

func newLimitedLog(t *testing.T, limits limit) *limitedLog {
	t.Helper()
	h := newHub(t)
	h.heard()
	h.privateProjects()
	h.follows("ses_a", nil)
	h.follows("ses_b", nil)
	h.runs("ses_b", "the reader")
	l := &limitedLog{hub: h, now: clocktest.New(time.Now())}
	l.began = l.now.Now()
	h.open(func(config *Config) { config.Clock = l.now })
	l.limits(limits)
	return l
}

func (l *limitedLog) limits(set limit) {
	l.t.Helper()
	info, err := l.js.StreamInfo(bus.Stream)
	require.NoError(l.t, err)
	log := info.Config
	log.Discard, log.MaxBytes, log.MaxMsgs, log.MaxMsgSize = nats.DiscardNew, -1, -1, -1
	set(&log, info.State)
	_, err = l.js.UpdateStream(&log)
	require.NoError(l.t, err)
}

func (l *limitedLog) takesAll() {
	l.t.Helper()
	l.limits(func(*nats.StreamConfig, nats.StreamState) {})
}

// asks sends call, whose body takes bodyTakes to arrive.
func (l *limitedLog) asks(ctx context.Context, call askedCall, bodyTakes time.Duration) <-chan answer {
	l.t.Helper()
	encoded, err := json.Marshal(call.body)
	require.NoError(l.t, err)
	body := io.MultiReader(slowStart(func() { l.now.Advance(bodyTakes) }), bytes.NewReader(encoded))
	request := httptest.NewRequestWithContext(context.WithValue(ctx, callerKey{}, agent("ses_a")), http.MethodPost, call.path, body)
	answered := make(chan answer, 1)
	go func() { answered <- l.serve(request) }()
	return answered
}

type slowStart func()

func (wait slowStart) Read([]byte) (int, error) {
	wait()
	return 0, io.EOF
}

func (l *limitedLog) refusedAt(after time.Duration) {
	l.t.Helper()
	l.now.AwaitArmedAt(l.t, "the pause after a refused try", l.began.Add(after+fullPause))
}

// staysFull moves the clock from one time after the start to another, and each try between the two is refused.
func (l *limitedLog) staysFull(from, to time.Duration) {
	l.t.Helper()
	for ; from < to; from += fullPause {
		l.refusedAt(from)
		l.now.Advance(min(fullPause, to-from))
	}
}

func TestAMessageWaitsForAFullLogToTakeIt(t *testing.T) {
	for limited, limits := range fullLimits {
		for name, call := range messageCalls {
			t.Run(limited+"/"+name, func(t *testing.T) {
				l := newLimitedLog(t, limits)
				answered := l.asks(t.Context(), call, 0)
				l.staysFull(0, 3*time.Second)
				l.refusedAt(3 * time.Second)
				require.Empty(t, l.messages())
				l.takesAll()
				l.now.Advance(fullPause)

				got := testwait.Receive(t, "the answer", answered).says(t, http.StatusOK)
				require.False(t, got.Duplicate)
				held := l.messages()
				require.Len(t, held, 1)
				require.Equal(t, held[0].EventID, got.EventID)
			})
		}
	}
}

func TestAMessageForALogThatStaysFullIsNotSent(t *testing.T) {
	const window = 4 * time.Second
	require.NotZero(t, window%fullPause, "no pause may end with the request, or this test takes the one for the other")
	for limited, limits := range fullLimits {
		for name, call := range messageCalls {
			for body, bodyTakes := range map[string]time.Duration{"at once": 0, "late": 3 * time.Second} {
				t.Run(limited+"/"+name+"/body "+body, func(t *testing.T) {
					l := newLimitedLog(t, limits)
					answered := l.asks(t.Context(), call, bodyTakes)
					l.staysFull(bodyTakes, window)

					got := testwait.Receive(t, "the answer", answered)
					require.Equal(t, listenerwire.CodeNotSent, got.says(t, http.StatusServiceUnavailable).Code, got.body)
					require.True(t, strings.HasPrefix(got.says(t, http.StatusServiceUnavailable).Error, contracts.MessageNotSentPrefix+": "), got.body)
					require.Equal(t, "1", got.header.Get("Retry-After"))
					require.Equal(t, window, l.now.Now().Sub(l.began))

					l.takesAll()
					l.now.Advance(time.Minute / 2)
					later := l.send(script, fields{"target_session": "ses_b", "message": "the next one"}).says(t, http.StatusOK)
					held := l.messages()
					require.Len(t, held, 1)
					require.Equal(t, later.EventID, held[0].EventID)
				})
			}
		}
	}
}

func TestATryThatGotNoAnswerMayHaveStoredTheMessage(t *testing.T) {
	l := newLimitedLog(t, fullLimits["bytes"])
	answered := l.asks(t.Context(), messageCalls["a publish"], 0)
	l.refusedAt(0)
	l.takesAll()
	thaw := l.server.FreezeReplies(t)
	t.Cleanup(thaw)
	l.now.Advance(fullPause)
	testwait.Until(t, "the log to hold the message", func() (uint64, bool) {
		stored := l.server.StoredOn(t, testwait.Context(t), bus.Stream, widgets)
		return stored, stored == 1
	})
	l.now.Advance(4*time.Second - fullPause)

	got := testwait.Receive(t, "the answer", answered)
	require.Equal(t, listenerwire.CodeMaybeStored, got.says(t, http.StatusServiceUnavailable).Code, got.body)
	require.True(t, strings.HasPrefix(got.says(t, http.StatusServiceUnavailable).Error, contracts.BusUnansweredPrefix+": "), got.body)
	require.NotContains(t, got.body, bus.ErrStreamFull.Error(), "the last try found room, so the log was full no more")
}

func TestACallerThatGoesAwayEndsTheWaitForAFullLog(t *testing.T) {
	for name, call := range messageCalls {
		t.Run(name, func(t *testing.T) {
			l := newLimitedLog(t, fullLimits["bytes"])
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			answered := l.asks(ctx, call, 0)
			l.refusedAt(0)
			leave()

			require.Equal(t, listenerwire.CodeNotSent, testwait.Receive(t, "the end of the request", answered).says(t, http.StatusServiceUnavailable).Code)
			l.takesAll()
			l.now.Advance(fullPause)
			require.Empty(t, l.messages())
		})
	}
}

func TestAMessageThatTheLogRefusesForAnotherReasonDoesNotWait(t *testing.T) {
	for name, call := range messageCalls {
		t.Run(name, func(t *testing.T) {
			l := newLimitedLog(t, func(log *nats.StreamConfig, _ nats.StreamState) { log.MaxMsgSize = 1 })
			testwait.Receive(t, "the answer", l.asks(t.Context(), call, 0)).says(t, http.StatusServiceUnavailable)
			require.Equal(t, l.began, l.now.Now())
			require.Empty(t, l.messages())
		})
	}
}
