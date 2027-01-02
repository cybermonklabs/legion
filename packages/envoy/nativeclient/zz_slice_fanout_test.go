//go:build natslive

package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/records"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type anyFanout interface {
	failed() error
	hasPassed(seq uint64) bool
	names(ctx context.Context, session string, seq uint64) bool
}

func fanoutFor(m *realMail) anyFanout {
	if strings.HasPrefix(m.t.Name(), "TestStopped") {
		return startSliceFanout(m)
	}
	return startRealFanout(m)
}

const sliceTurn = 20 * time.Millisecond

type sliceFanout struct {
	m      *realMail
	js     jetstream.JetStream
	log    *look.StreamLeader
	mail   *look.StreamLeader
	states *state.State
	lists  *records.Reader
	stop   func()

	mu  sync.Mutex
	err error
}

func startSliceFanout(m *realMail) *sliceFanout {
	t := m.t
	t.Helper()
	ctx := testnats.Context(t)
	raw, err := bus.JetStreamOn(m.admin, nats.MaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for _, reader := range topology.FanoutReaders() {
		if _, err := raw.AddConsumer(reader.Stream, &reader.Consumer.Config); err != nil {
			t.Fatalf("make fan-out's reader %s: %v", reader.Consumer.Config.Durable, err)
		}
	}
	kv, err := bus.OpenKeyValue(ctx, m.admin, raw, native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	js, err := jetstream.New(m.admin, jetstream.WithDefaultTimeout(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	storesConn, err := nats.Connect(strings.Join(m.urls, ","), testnats.SeedOption(t, m.adminSeed), nats.ReconnectBufSize(-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(storesConn.Close)
	f := &sliceFanout{m: m, js: js, log: look.NewStreamLeader(js, bus.Stream), mail: look.NewStreamLeader(js, native.MailboxStream), states: state.New(kv)}
	places := stores.NewPlaces()
	store := func() (*stores.Store, error) {
		return stores.New(stores.Conns{Log: storesConn, Native: storesConn}, places, stores.SignIn, new(bus.LeaderAsks))
	}
	f.lists = records.New(records.Config{Records: store, LogLists: store, Log: f.log, State: f.states})
	running, end := context.WithCancel(context.Background())
	var all sync.WaitGroup
	for number := range native.FanoutSlices {
		all.Go(func() {
			if err := f.runs(running, number); !errors.Is(err, context.Canceled) {
				f.mu.Lock()
				f.err = errors.Join(f.err, fmt.Errorf("slice %d of fan-out ended: %w", number, err))
				f.mu.Unlock()
			}
		})
	}
	f.stop = func() { end(); all.Wait() }
	t.Cleanup(f.stop)
	return f
}

func (f *sliceFanout) runs(ctx context.Context, number int) error {
	cfg := slice.Config{Slice: number, RecordsID: recordsID, PlaceEvery: sliceTurn, RetryEvery: sliceTurn}
	history := oldlog.NewWalker(f.lists)
	start, err := slice.Take(ctx, cfg, slice.Takeover{
		Claim: f.claims, Kept: f.states, Look: f.looks, History: history, AnyEntry: f.log,
		Entries: f.lists, Lists: records.Decoder{}, Log: f.js, Mailboxes: f.js,
	})
	if err != nil {
		return fmt.Errorf("take over: %w", err)
	}
	writer := copywrite.New(f.js, copywrite.Config{MailboxID: start.Stores.Mailboxes.ID(), QuietOpen: 4})
	defer func() { _ = writer.Close(ctx) }()
	sees := route.NewVisibility(func() visible.PrivateList {
		return visible.PrivateList{State: visible.ListWhole, Projects: []string{"OPS"}}
	}, records.ReaderOf)
	var pass *oldlog.Pass
	run := slice.New(cfg, slice.Dependencies{
		Log: f.js, Mailboxes: f.js, State: f.states, Writer: writer, Lists: records.Decoder{}, Visible: sees, History: history,
		OwnCopies: look.NewMailboxes(f.mail, f.mail, look.Config{Loss: start.Stores.Mailboxes.Now.Loss, LeadSettles: time.Nanosecond}), Look: f.looks(start.Stores), Renew: f.renews,
		Marked: func(session string, mark native.FanoutBehind, turn uint64) {
			if err := pass.Join(session, mark, turn); err != nil {
				f.m.t.Errorf("the old log is not read for %s: %v", session, err)
			}
		},
	})
	pass = oldlog.New(oldlog.Config{Slice: number, LogID: start.Stores.Log.ID(), HubBlocks: 1e6, RetryEvery: sliceTurn}, oldlog.Dependencies{
		Open: func(ctx context.Context, from uint64) (oldlog.Reader, error) {
			return logread.OpenDurable(ctx, f.js, bus.Stream, topology.FanoutOldLogReaderName(number), from)
		},
		StoredAt: func(ctx context.Context, seq uint64) (time.Time, error) {
			return logread.StoredAt(ctx, f.js, bus.Stream, seq)
		},
		Lists: records.Decoder{}, Visible: sees, History: history, Slice: run, RightsReadable: func() bool { return true }, Lost: run.Lost,
	})
	both, ctx := errgroup.WithContext(ctx)
	both.Go(func() error { return run.Run(ctx, start) })
	both.Go(func() error { return pass.Run(ctx) })
	return both.Wait()
}

func (f *sliceFanout) looks(at slice.Stores) slice.Look {
	return look.NewLog(f.log, f.log, look.Config{Loss: at.Log.Now.Loss, SignPause: 50 * time.Millisecond, LeadSettles: time.Nanosecond})
}

func (f *sliceFanout) claims(ctx context.Context, number int) (state.Owner, error) {
	standing, err := f.states.ReadOwner(ctx, number)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return state.Owner{}, err
	}
	owner, answer, err := f.states.TakeOwner(ctx, number, id.New(), standing.Revision)
	if err == nil && answer.Outcome != state.Stored {
		err = fmt.Errorf("the claim has the answer %+v", answer)
	}
	return owner, err
}

func (f *sliceFanout) renews(ctx context.Context, number int) (state.Owner, error) {
	standing, err := f.states.ReadOwner(ctx, number)
	if err != nil {
		return state.Owner{}, err
	}
	owner, _, err := f.states.RenewOwner(ctx, number, standing)
	return owner, err
}

func (f *sliceFanout) failed() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *sliceFanout) hasPassed(seq uint64) bool {
	for number := range native.FanoutSlices {
		if place, _, err := f.states.ReadPlace(testnats.Context(f.m.t), number); err != nil || place.LogSeq < seq {
			return false
		}
	}
	return true
}

func (f *sliceFanout) names(ctx context.Context, session string, seq uint64) bool {
	for ctx.Err() == nil {
		if row, _, err := f.states.ReadRow(ctx, topology.FanoutSliceOf(session), session); err == nil && row.Copy >= seq {
			return true
		}
		testwait.Pause(sliceTurn)
	}
	return false
}
