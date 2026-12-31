//go:build unix

package roombus_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const askWait = 500 * time.Millisecond

func TestAnAskOfAGoneOwnerEndsAtOnce(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	a, b := startProcess(t, url, "process-a", receiver{}), startProcess(t, url, "process-b", receiver{})
	require.NoError(t, a.rooms.Close())

	ctx := testwait.Context(t)
	err := b.bus.Ask(ctx, "process-a", roombus.Query{Room: document, Kind: roombus.QueryHolds}, func(answer roombus.Answer) {
		t.Errorf("an answer came from %q, and no process holds the document", answer.Process)
	})
	require.ErrorIs(t, err, roombus.ErrOwnerGone)
	bus := roombus.New(roombus.Over(b.rooms), "process-b", roombus.Options{Clock: clocktest.New(time.Now())})
	require.ErrorIs(t, bus.Probe(ctx, "process-a"), roombus.ErrOwnerGone)
}

func TestAnAskEndsAtItsOwnersAnswer(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	othersHeard := make(chan struct{}, 1)
	var queried [2]atomic.Int32
	holder := func(self string, count *atomic.Int32) receiver {
		return receiver{queried: func(ctx context.Context, query roombus.Query) (roombus.Answer, bool) {
			count.Add(1)
			if query.Owner == self {
				if query.Fence != 19 {
					t.Errorf("the owner's query fence = %d, want 19", query.Fence)
				}
				select {
				case <-othersHeard:
				case <-ctx.Done():
				}
			}
			return roombus.Answer{Holds: query.Kind == roombus.QueryShare, HearsRemote: true, Updates: []byte(self + query.Room)}, true
		}}
	}
	startProcess(t, url, "process-a", holder("process-a", &queried[0]))
	startProcess(t, url, "process-c", holder("process-c", &queried[1]))
	b := startProcess(t, url, "process-b", receiver{queried: func(_ context.Context, query roombus.Query) (roombus.Answer, bool) {
		t.Errorf("the asker was asked its own query %+v", query)
		return roombus.Answer{}, false
	}})

	ask := func(owner, other string) {
		t.Helper()
		var from []string
		err := b.bus.Ask(testwait.Context(t), owner, roombus.Query{Room: document, Kind: roombus.QueryShare, Fence: 19}, func(answer roombus.Answer) {
			from = append(from, answer.Process)
			assert.True(t, answer.Holds)
			assert.True(t, answer.HearsRemote)
			assert.Equal(t, answer.Process+document, string(answer.Updates))
			if answer.Process == other {
				othersHeard <- struct{}{}
			}
		})
		require.NoError(t, err)
		require.Equal(t, []string{other, owner}, from)
	}
	ask("process-a", "process-c")
	ask("process-c", "process-a")
	require.EqualValues(t, 2, queried[0].Load(), "process A was asked once as the owner and once as a holder")
	require.EqualValues(t, 2, queried[1].Load(), "process C was asked once as a holder and once as the owner")
}

type scripted struct {
	roombus.Transport
	query, owner func(ctx context.Context, answer func(body string) (done bool)) error
}

func (s scripted) Request(ctx context.Context, subject string, data []byte, _ envoybus.QueueBound, each func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
	var query struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(data, &query); err != nil {
		return envoybus.Replies{}, err
	}
	leg := s.query
	if strings.HasSuffix(subject, ".owner") {
		leg = s.owner
	}
	return envoybus.Replies{}, leg(ctx, func(body string) bool {
		return each(envoybus.RoomMessage{Subject: subject + ".reply", Data: []byte(strings.ReplaceAll(body, "$ID", query.ID))})
	})
}

func TestAnAskTakesOnlyItsOwnAnswers(t *testing.T) {
	t.Parallel()
	const (
		owners       = `{"id":"$ID","p":"process-a","holds":true}`
		others       = `{"id":"$ID","p":"process-c"}`
		ownerRefuses = `{"id":"$ID","p":"process-a","refused":true}`
		otherRefuses = `{"id":"$ID","p":"process-c","refused":true}`
		replayed     = `{"id":"an earlier query","p":"process-a","holds":true}`
	)
	for _, row := range []struct {
		name          string
		before, owner []string
		after         string
		ownerErr      error
		want          []string
		err           error
	}{
		{name: "each answer", before: []string{others}, owner: []string{owners}, want: []string{"process-c", "process-a"}},
		{name: "an answer to another query", before: []string{replayed}, owner: []string{replayed, "not JSON", owners}, want: []string{"process-a"}},
		{name: "an answer after the owner's", owner: []string{owners}, after: others, want: []string{"process-a"}},
		{name: "a refusal of the owner", before: []string{others}, owner: []string{ownerRefuses}, want: []string{"process-c"}, err: roombus.ErrRefused},
		{name: "a refusal of another process", before: []string{otherRefuses}, owner: []string{owners}, want: []string{"process-a"}},
		{name: "a silent owner", before: []string{others}, owner: []string{replayed}, want: []string{"process-c"}, err: context.DeadlineExceeded},
		{name: "a gone owner", before: []string{others}, ownerErr: envoybus.ErrNoResponders, want: []string{"process-c"}, err: roombus.ErrOwnerGone},
		{name: "a lost connection", before: []string{others}, ownerErr: envoybus.ErrLostWithConnection, want: []string{"process-c"}, err: envoybus.ErrLostWithConnection},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			ctx, cancel := testwait.Context(t), context.CancelFunc(func() {})
			if row.err == context.DeadlineExceeded {
				ctx, cancel = fake.WithTimeout(ctx, askWait)
			}
			defer cancel()
			othersDone, queryEnded := make(chan struct{}), make(chan struct{})
			transport := scripted{
				Transport: roombus.None(),
				query: func(ctx context.Context, answer func(string) bool) error {
					defer close(queryEnded)
					for _, body := range row.before {
						answer(body)
					}
					close(othersDone)
					<-ctx.Done()
					if row.after != "" {
						answer(row.after)
					}
					return ctx.Err()
				},
				owner: func(ctx context.Context, answer func(string) bool) error {
					<-othersDone
					for _, body := range row.owner {
						if answer(body) {
							return nil
						}
					}
					if row.ownerErr != nil {
						return row.ownerErr
					}
					if row.err == context.DeadlineExceeded {
						fake.Advance(askWait)
					}
					<-ctx.Done()
					return ctx.Err()
				},
			}
			var from []string
			err := roombus.New(transport, "process-b", roombus.Options{}).
				Ask(ctx, "process-a", roombus.Query{Room: document, Kind: roombus.QueryHolds}, func(answer roombus.Answer) {
					from = append(from, answer.Process)
				})
			testwait.Receive(t, "the request to the document's subject to end", queryEnded)
			if row.err == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, row.err)
			}
			if row.err != roombus.ErrOwnerGone {
				require.NotErrorIs(t, err, roombus.ErrOwnerGone)
			}
			require.Equal(t, row.want, from)
		})
	}
}

func TestOnlyADeploymentWithoutABusHasNoOwners(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, roombus.New(roombus.None(), "process-b", roombus.Options{}).Probe(t.Context(), "process-a"), roombus.ErrOwnerGone)
	unreachable := roombus.New(roombus.Unreachable(), "process-b", roombus.Options{}).Probe(t.Context(), "process-a")
	require.ErrorIs(t, unreachable, envoybus.ErrReconnecting)
	require.NotErrorIs(t, unreachable, roombus.ErrOwnerGone)
}

//nolint:paralleltest // it publishes and asks before the client finds its frozen socket cut, about 2 s after the freeze, and it reads every goroutine of the process.
func TestAFrozenServerHoldsNoPublishAndNoAsk(t *testing.T) {
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url, testnats.ProxySmallClientWindow())
	a := startProcess(t, proxy.URL(), "process-a", receiver{})
	proxy.Freeze()
	defer proxy.Restore()

	big := roombus.Relay{Room: document, Generation: 1, First: 1, Head: 1, Updates: [][]byte{make([]byte, 512<<10)}}
	for range 40 {
		a.bus.PublishRelay(big)
	}
	require.True(t, a.bus.Connected(), "the large publishes waited until the client left the frozen connection")
	read := make(chan struct{}, 1)
	readUnderTheLock := func() (reader uint64) {
		started := make(chan uint64, 1)
		go func() {
			started <- goroutinetest.ID()
			a.rooms.MaxPayload()
			read <- struct{}{}
		}()
		return <-started
	}
	reader := readUnderTheLock()
	testwait.Until(t, "a write to the frozen socket to hold the connection's lock", func() (held struct{ Writing, Waiting bool }, holds bool) {
		require.True(t, a.bus.Connected(), "the client left the frozen connection before a write to it was seen to hold its lock")
		select {
		case <-read:
			reader = readUnderTheLock()
		default:
		}
		waiting := fmt.Sprintf("goroutine %d [sync.RWMutex.RLock", reader)
		for _, trace := range goroutinetest.Traces() {
			header, frames, _ := strings.Cut(trace, "\n")
			held.Writing = held.Writing || strings.Contains(header, " [IO wait") && strings.Contains(frames, ".(*natsWriter).flush(")
			held.Waiting = held.Waiting || strings.HasPrefix(header, waiting) && strings.Contains(frames, ".(*Conn).MaxPayload(")
		}
		return held, held.Writing && held.Waiting
	})
	for n := range 2000 {
		a.bus.PublishRelay(roombus.Relay{Room: document, Generation: 1, Head: uint64(n)})
		a.bus.PublishSignal(roombus.Signal{Room: document, Change: roombus.ChangeHead, Head: uint64(n)})
		a.bus.PublishAwareness(document, fmt.Appendf(nil, `{"s":"process-a","n":%d}`, n))
	}
	require.True(t, a.bus.Connected(), "the publishes waited until the client left the frozen connection")
	require.Positive(t, counted(t, a.registry, drops("relay")))

	require.ErrorIs(t, a.bus.Probe(t.Context(), "process-b"), context.DeadlineExceeded)
	ctx, cancelAsk := context.WithTimeout(t.Context(), askWait)
	defer cancelAsk()
	require.ErrorIs(t, a.bus.Ask(ctx, "process-b", roombus.Query{Room: document, Kind: roombus.QueryHolds}, func(answer roombus.Answer) {
		t.Errorf("the query on the frozen socket received an answer from %q", answer.Process)
	}), context.DeadlineExceeded)

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	a.bus.Flush(ended)
}
