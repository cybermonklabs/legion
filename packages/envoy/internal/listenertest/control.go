package listenertest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	BarrierRelayBeforeRestart                    = "relay-before-restart"
	BarrierRelayAfterRestartBeforePull           = "relay-after-restart-before-pull"
	BarrierRelayBeforePull                       = "relay-before-pull"
	BarrierRelayBeforeMoveHeard                  = "relay-before-move-heard"
	BarrierListenerBeforeBind                    = "listener-before-bind"
	BarrierListenerBeforeHealthCheck             = "listener-before-health-check"
	BarrierListenerBeforeOwnershipDrain          = "listener-before-ownership-drain"
	BarrierRelayStartAfterJudgmentBeforeRecord   = "relay-start-after-judgment-before-record"
	BarrierRegistrationAfterMarkBeforeEntryWrite = "registration-after-mark-before-entry-write"
)

var Barriers = []string{
	BarrierRelayBeforeRestart,
	BarrierRelayAfterRestartBeforePull,
	BarrierRelayBeforePull,
	BarrierRelayBeforeMoveHeard,
	BarrierListenerBeforeBind,
	BarrierListenerBeforeHealthCheck,
	BarrierListenerBeforeOwnershipDrain,
	BarrierRelayStartAfterJudgmentBeforeRecord,
	BarrierRegistrationAfterMarkBeforeEntryWrite,
}

const (
	EventReached        = "reached"
	EventReleased       = "released"
	EventCanceled       = "canceled"
	EventLoopPass       = "loop-pass"
	EventStopAll        = "stop-all"
	EventGainStart      = "gain-start"
	EventPullRequest    = "pull-request"
	EventRunExit        = "run-exit"
	EventBindHolderRead = "bind-holder-read"
)

type Point struct {
	SessionID   string `json:"session_id,omitempty"`
	RelayID     string `json:"relay_id,omitempty"`
	RunID       string `json:"run_id,omitempty"`
	BindID      string `json:"bind_id,omitempty"`
	Acquisition uint64 `json:"acquisition,omitempty"`
}

type Selector = Point

type Hold struct {
	ID       string   `json:"id"`
	Barrier  string   `json:"barrier"`
	Selector Selector `json:"selector"`
	Reached  []Point  `json:"reached"`
}

type Boundary struct {
	LastSeq  uint64 `json:"last_seq"`
	StartSeq uint64 `json:"start_seq"`
	AckFloor uint64 `json:"ack_floor"`
	Created  bool   `json:"created"`
	Kept     bool   `json:"kept"`
	StreamID string `json:"stream_id,omitempty"`
}

type PullRequest struct {
	Consumer string `json:"consumer"`
	Inbox    string `json:"inbox"`
	Ordinal  uint64 `json:"ordinal"`
	Kind     string `json:"kind"`
	Error    string `json:"error,omitempty"`
}

type Event struct {
	Seq     uint64 `json:"seq"`
	Kind    string `json:"kind"`
	Barrier string `json:"barrier,omitempty"`
	Hold    string `json:"hold,omitempty"`
	Point
	Boundary *Boundary    `json:"boundary,omitempty"`
	Request  *PullRequest `json:"request,omitempty"`
	Owned    *bool        `json:"owned,omitempty"`
	Reason   string       `json:"reason,omitempty"`
	Sessions *int         `json:"sessions,omitempty"`
}

type Clock struct {
	Now   time.Time   `json:"now"`
	Armed []time.Time `json:"armed"`
}

type Control struct {
	base   string
	client *http.Client
}

func NewControl(t testing.TB, addr string) *Control {
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &Control{base: "http://" + addr, client: &http.Client{Transport: transport}}
}

func (c *Control) Arm(t testing.TB, barrier string, selector Selector) Hold {
	t.Helper()
	body, err := json.Marshal(struct {
		Barrier string `json:"barrier"`
		Selector
	}{barrier, selector})
	if err != nil {
		t.Fatalf("listenertest: encode a hold of %s: %v", barrier, err)
	}
	var hold Hold
	c.call(t, http.MethodPost, "/test/holds", body, http.StatusCreated, &hold)
	return hold
}

func (c *Control) Holds(t testing.TB) []Hold {
	t.Helper()
	var answer struct {
		Holds []Hold `json:"holds"`
	}
	c.call(t, http.MethodGet, "/test/holds", nil, http.StatusOK, &answer)
	return answer.Holds
}

func (c *Control) Release(t testing.TB, id string) {
	t.Helper()
	c.call(t, http.MethodPost, "/test/holds/"+url.PathEscape(id)+"/release", nil, http.StatusNoContent, nil)
}

func (c *Control) Events(t testing.TB, after uint64) []Event {
	t.Helper()
	return c.events(t, testwait.Context(t), after, 0)
}

func (c *Control) Seq(t testing.TB) uint64 {
	t.Helper()
	var seq uint64
	for {
		events := c.Events(t, seq)
		if len(events) == 0 {
			return seq
		}
		seq = events[len(events)-1].Seq
	}
}

func (c *Control) Await(t testing.TB, after uint64, what string, match func(Event) bool) Event {
	t.Helper()
	event, found := c.AwaitWithin(t, testwait.Context(t), after, what, match)
	if !found {
		t.Fatalf("listenertest: the listener never recorded %s", what)
	}
	return event
}

func (c *Control) AwaitWithin(t testing.TB, ctx context.Context, after uint64, what string, match func(Event) bool) (Event, bool) {
	t.Helper()
	var seen []string
	for {
		events := c.events(t, ctx, after, time.Second)
		for _, event := range events {
			if match(event) {
				return event, true
			}
			seen = append(seen, fmt.Sprintf("%+v", event))
			after = event.Seq
		}
		if ctx.Err() != nil {
			t.Logf("listenertest: the listener never recorded %s; the events it recorded meanwhile:\n%s", what, strings.Join(seen, "\n"))
			return Event{}, false
		}
	}
}

func (c *Control) AwaitReached(t testing.TB, after uint64, hold Hold) Event {
	t.Helper()
	return c.Await(t, after, fmt.Sprintf("a reach of %s caught by hold %s (%+v)", hold.Barrier, hold.ID, hold.Selector), func(event Event) bool {
		return event.Kind == EventReached && event.Hold == hold.ID
	})
}

func (c *Control) events(t testing.TB, ctx context.Context, after uint64, wait time.Duration) []Event {
	t.Helper()
	path := "/test/events?after=" + strconv.FormatUint(after, 10)
	if wait > 0 {
		path += "&wait=" + wait.String()
	}
	var answer struct {
		Events []Event `json:"events"`
	}
	if !c.callWithin(t, ctx, http.MethodGet, path, nil, http.StatusOK, &answer) {
		return nil
	}
	return answer.Events
}

func (c *Control) Clock(t testing.TB) Clock {
	t.Helper()
	var clock Clock
	c.call(t, http.MethodGet, "/test/clock", nil, http.StatusOK, &clock)
	return clock
}

func (c *Control) Advance(t testing.TB, d time.Duration) Clock {
	t.Helper()
	return c.moveClock(t, map[string]any{"advance": d.String()})
}

func (c *Control) SetClock(t testing.TB, at time.Time) Clock {
	t.Helper()
	return c.moveClock(t, map[string]any{"set": at})
}

func (c *Control) moveClock(t testing.TB, move map[string]any) Clock {
	t.Helper()
	body, err := json.Marshal(move)
	if err != nil {
		t.Fatalf("listenertest: encode the clock's move %v: %v", move, err)
	}
	var clock Clock
	c.call(t, http.MethodPost, "/test/clock", body, http.StatusOK, &clock)
	return clock
}

func (c *Control) call(t testing.TB, method, path string, body []byte, want int, answer any) {
	t.Helper()
	if !c.callWithin(t, testwait.Context(t), method, path, body, want, answer) {
		t.Fatalf("listenertest: %s %s had no answer by the shared wait's give-up", method, path)
	}
}

func (c *Control) callWithin(t testing.TB, ctx context.Context, method, path string, body []byte, want int, answer any) bool {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("listenertest: %s %s: %v", method, path, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		t.Fatalf("listenertest: %s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		t.Fatalf("listenertest: %s %s: read the answer: %v", method, path, err)
	}
	if response.StatusCode != want {
		t.Fatalf("listenertest: %s %s answered %d, want %d: %s", method, path, response.StatusCode, want, raw)
	}
	if answer != nil {
		if err := json.Unmarshal(raw, answer); err != nil {
			t.Fatalf("listenertest: %s %s: decode %s: %v", method, path, raw, err)
		}
	}
	return true
}
