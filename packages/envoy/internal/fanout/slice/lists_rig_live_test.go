//go:build natslive && unix

package slice

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const topic = "notifications.team.build"

type rigStores struct{ r *rig }

func (s rigStores) Row(ctx context.Context, session string) (native.FanoutRow, error) {
	row, revision, err := s.r.states.ReadRow(ctx, topology.FanoutSliceOf(session), session)
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return native.FanoutRow{}, nil
	case err != nil && revision != 0:
		err = errors.Join(oldlog.ErrListUnreadable, err)
	}
	return row, err
}

func (s rigStores) listed(list StoredList) oldlog.Listed {
	return oldlog.Listed{Entry: list.Entry, LogID: s.r.logID, Before: list.Origin.Before, From: list.Origin.From}
}

func (s rigStores) Recorded(_ context.Context, session string, _ look.Ancestry) ([]oldlog.Listed, error) {
	var recorded []oldlog.Listed
	for _, list := range slices.Backward(s.r.entriesNow()) {
		if list.Entry.Session == session && len(recorded) < 2 {
			recorded = append(recorded, s.listed(list))
		}
	}
	return recorded, nil
}

func (s rigStores) Leads(_ context.Context, session string) ([]string, error) {
	var names []string
	for _, list := range s.r.entriesNow() {
		if name := list.Entry.Session; name != session && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

func (s rigStores) Marked(session string, mark native.FanoutBehind) (route.ListEntry, error) {
	for _, list := range s.r.entriesNow() {
		if entry := list.Entry; entry.Session == session && entry.WriteID == mark.ListWriteID {
			entry.StoredAt = 0
			return entry, nil
		}
	}
	return route.ListEntry{}, errors.New("no such list")
}

func (s rigStores) Entry(ctx context.Context, seq uint64) (oldlog.Listed, error) {
	raw, err := s.r.raw.GetMsg(bus.Stream, seq, nats.Context(ctx))
	if err != nil {
		return oldlog.Listed{}, err
	}
	list, err := storedList(raw)
	return s.listed(list), err
}

func (s rigStores) First(ctx context.Context) (uint64, error) {
	log, err := storeOf(ctx, s.r.js, bus.Stream)
	return log.first, err
}

func (s rigStores) Ancestry(context.Context) (look.Ancestry, error) {
	return s.r.stores.Log.Ancestry, nil
}

type served struct {
	*running
	pass     *oldlog.Pass
	passes   context.CancelFunc
	hold     chan struct{}
	readable func() bool
	asked    func()
}

func (s *served) CaughtUp(ctx context.Context, session string, turn, through uint64) (joined bool, read uint64, err error) {
	joined, read, err = s.Runner.CaughtUp(ctx, session, turn, through)
	s.asked()
	return joined, read, err
}

func (r *rig) served(start Start, set func(*Config, *Dependencies)) *served {
	r.t.Helper()
	s := &served{hold: make(chan struct{}), readable: func() bool { return true }, asked: func() {}}
	s.running = r.runner(start, func(cfg *Config, d *Dependencies) {
		d.Marked = func(session string, mark native.FanoutBehind, turn uint64) {
			if err := s.pass.Join(session, mark, turn); err != nil {
				r.t.Error(err)
			}
		}
		if set != nil {
			set(cfg, d)
		}
	})
	s.pass = oldlog.New(oldlog.Config{Slice: r.slice, LogID: r.logID, HubBlocks: 1e6, RetryEvery: 20 * time.Millisecond}, oldlog.Dependencies{
		Open: func(ctx context.Context, from uint64) (oldlog.Reader, error) {
			return logread.Open(ctx, r.js, bus.Stream, from)
		},
		StoredAt: func(ctx context.Context, seq uint64) (time.Time, error) {
			return logread.StoredAt(ctx, r.js, bus.Stream, seq)
		},
		Lists: s.d.Lists, Visible: s.d.Visible, Routing: s.d.Routing, History: oldlog.NewWalker(rigStores{r}),
		Own: s.OwnMail(), Slice: s, RightsReadable: func() bool { return s.readable() },
		Lost: func(session string, _ uint64, hole *logread.Hole) {
			r.t.Errorf("the pass lost %v for %s", hole, session)
		},
	})
	return s
}

func (s *served) begin() {
	s.running.begin()
	s.beginPass()
}

func (s *served) beginPass() {
	ctx, cancel := context.WithCancel(s.r.ctx)
	s.passes = cancel
	var running sync.WaitGroup
	running.Go(func() {
		if err := s.pass.Run(ctx); !errors.Is(err, context.Canceled) {
			s.r.t.Errorf("the passes ended with %v", err)
		}
	})
	s.r.t.Cleanup(func() {
		cancel()
		running.Wait()
	})
}

func (s *served) stop() {
	if s.passes != nil {
		s.passes()
	}
	s.running.stop()
}

type heldWriter struct {
	Writer
	holds func(route.Copy) bool
	held  chan route.Copy
}

func (w heldWriter) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	if w.holds(c) {
		w.held <- c
		return
	}
	w.Writer.Send(c, m, done)
}

type heldRows struct {
	State
	holds func(session string, row native.FanoutRow) bool
	held  chan struct{}
}

func (s heldRows) WriteRow(ctx context.Context, slice int, session string, row native.FanoutRow, revision uint64) (state.Answer, error) {
	if s.holds(session, row) {
		select {
		case s.held <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return state.Answer{}, ctx.Err()
	}
	return s.State.WriteRow(ctx, slice, session, row, revision)
}

type heldMarks struct {
	State
	held chan struct{}
}

func (s heldMarks) WriteBehind(ctx context.Context, _ int, _ string, _ native.FanoutBehind, _ state.Owner) (state.Answer, error) {
	select {
	case s.held <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return state.Answer{}, ctx.Err()
}

func (r *rig) loseList(session string) { r.writes[session]++ }

const streamBefore = "stream-before"

var lossNow, lossBefore = id.New(), id.New()

func (r *rig) identities(streamThrough, lossThrough uint64) (now string) {
	r.t.Helper()
	info, err := r.raw.StreamInfo(bus.Stream, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	info.Config.Metadata[recoveryBefore], info.Config.Metadata[recoveryThrough] = streamBefore, jsonNumber(streamThrough)
	if _, err := r.raw.UpdateStream(&info.Config, nats.Context(r.ctx)); err != nil {
		r.t.Fatal(err)
	}
	drawn, revision := r.loss(native.FanoutLossStoreLog)
	at := time.Now()
	if lossThrough > 0 {
		at = r.lastAt(bus.Stream, lossThrough)
	}
	loss := native.FanoutLoss{Value: lossNow, Before: lossBefore, Through: lossThrough, At: uint64(at.UnixMilli()), StreamID: drawn.StreamID}
	if answer, err := r.states.WriteLoss(r.ctx, native.FanoutLossStoreLog, loss, revision); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the log's loss value: %+v %v", answer, err)
	}
	r.stores.Log = Store{At: time.UnixMilli(int64(loss.At)), Ancestry: look.Ancestry{
		Now: look.Identity{Stream: loss.StreamID, Loss: lossNow}, StreamBefore: streamBefore, StreamThrough: streamThrough, LossBefore: lossBefore, LossThrough: lossThrough,
	}}
	r.logID = r.stores.Log.ID()
	return r.logID
}

func (r *rig) moved(session string, change uint64, from look.Known, topics ...string) uint64 {
	r.t.Helper()
	return r.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Topics: topics, Change: change},
		nats.Header{fromHeader: {from.LogID + "/" + jsonNumber(from.Seq)}})
}

func (r *rig) begins(process string) *served {
	r.t.Helper()
	run := r.served(r.take(process), nil)
	run.begin()
	return run
}

func (s *served) untilSession(name, what string, holds func(*session) bool) {
	s.r.t.Helper()
	testwait.Until(s.r.t, what, func() (bool, bool) {
		answer := make(chan bool, 1)
		s.queue.put(func() {
			of := s.core.sessions[name]
			answer <- of != nil && holds(of)
		})
		got := testwait.Receive(s.r.t, "the slice's answer", answer)
		return got, got
	})
}

func (r *rig) untilEntries(session string, want ...string) {
	r.t.Helper()
	got := testwait.Until(r.t, "the mailbox of "+session+" to hold what it is owed or another entry", func() ([]string, bool) {
		got := r.entriesOf(session)
		return got, len(got) >= len(want) || !slices.Equal(got, want[:len(got)]) || r.t.Failed()
	})
	if !slices.Equal(got, want) {
		r.t.Errorf("the mailbox of %s holds %v, want %v", session, got, want)
	}
}

func childOf(parent string) string {
	return contracts.AgentTopicPrefix + contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(parent)) + "~child"
}

func (r *rig) handover(session, to string, header nats.Header) uint64 {
	r.t.Helper()
	header = headerWith(header, successorHeader, to)
	return r.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryHandover, Change: 1}, header)
}

func headerWith(header nats.Header, name, value string) nats.Header {
	with := nats.Header{name: {value}}
	for name, values := range header {
		with[name] = values
	}
	return with
}

func (r *rig) writeBack(list StoredList, header nats.Header) uint64 {
	r.t.Helper()
	msg := &nats.Msg{Subject: native.SessionListPrefix + list.Entry.Session, Header: headerWith(header, fanouttest.FixtureListWriteHeader, list.Entry.WriteID), Data: list.Raw}
	if list.Entry.Successor != "" {
		msg.Header.Set(successorHeader, list.Entry.Successor)
	}
	seq := r.send(msg)
	raw, err := r.raw.GetMsg(bus.Stream, seq, nats.Context(r.ctx))
	if err != nil {
		r.t.Fatal(err)
	}
	stored, err := storedList(raw)
	if err != nil {
		r.t.Fatal(err)
	}
	r.keep(stored)
	return seq
}

func (r *rig) newest(session string) StoredList {
	r.t.Helper()
	for _, list := range slices.Backward(r.entriesNow()) {
		if list.Entry.Session == session {
			return list
		}
	}
	r.t.Fatalf("%s has no list", session)
	return StoredList{}
}

func reasonsOf(t testing.TB, r *rig, session string) []string {
	t.Helper()
	var reasons []string
	for _, gap := range gapsOf(t, r, session) {
		reasons = append(reasons, gap.Reason)
	}
	return reasons
}

func (r *rig) untilCopied(session string, message uint64) {
	r.t.Helper()
	testwait.Until(r.t, fmt.Sprintf("the copy of message %d", message), func() ([]uint64, bool) {
		sources := sourcesOf(r.copies(session))
		return sources, slices.Contains(sources, message)
	})
}

func (r *rig) entriesOf(session string) []string {
	r.t.Helper()
	var entries []string
	for _, c := range r.copies(session) {
		if c.header.Kind == native.SessionLiveGap {
			entries = append(entries, r.gapAt(c.seq).Reason)
			continue
		}
		entries = append(entries, jsonNumber(c.header.LogSeq))
	}
	return entries
}

func jsonNumber(n uint64) string {
	text, _ := json.Marshal(n)
	return string(text)
}

func (r *rig) markOf(session string) native.FanoutBehind {
	r.t.Helper()
	return testwait.Until(r.t, "the mark of "+session, func() (native.FanoutBehind, bool) {
		mark, _, err := r.states.ReadBehind(r.ctx, r.slice, session)
		return mark, err == nil
	})
}

type signEnds struct{ Kept }

func (signEnds) WriteSign(_ context.Context, _ int, sign native.FanoutSign, _ state.Owner) (state.Answer, error) {
	return state.Answer{}, fmt.Errorf("%w: a sign at message %d of %s", ErrClaimLost, sign.Seq, sign.Store)
}

func (r *rig) takeWith(process string, entries Entries) (Start, error) {
	r.t.Helper()
	takeover := r.takeover(process)
	takeover.Entries, takeover.Kept = entries, signEnds{r.states}
	return Take(r.ctx, Config{Slice: r.slice, RecordsID: fanouttest.FixtureRecordsID, RetryEvery: 20 * time.Millisecond}, takeover)
}

func (r *rig) settled(seq uint64) uint64 {
	r.t.Helper()
	run := r.runner(r.take("settles the first messages"), nil)
	run.begin()
	r.passed(seq)
	run.stop()
	return seq
}

type unreadLists struct {
	*rig
	sessions []string
}

func (r unreadLists) Entries(ctx context.Context, slice int, logID string, place uint64) ([]StoredList, error) {
	lists, err := r.rig.Entries(ctx, slice, logID, place)
	return lists, errors.Join(err, notRead(r.sessions))
}

type notRead []string

func (n notRead) Error() string { return "an earlier list is not readable" }

func (n notRead) Unread() []string { return n }
