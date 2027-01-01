//go:build natslive

package oldlog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/look"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/slice"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

type originLists struct{ fanouttest.FixtureLists }

func (originLists) ListOrigin(string, map[string][]string, []byte) (slice.ListOrigin, error) {
	return slice.ListOrigin{}, nil
}

type endedMark struct {
	session string
	row     native.FanoutRow
	last    uint64
}

// settledLeader gives the lead of the log as older than it is, since a test's servers have only just chosen it.
type settledLeader struct{ *look.StreamLeader }

func (l settledLeader) Leader(ctx context.Context) (look.Leadership, error) {
	lead, err := l.StreamLeader.Leader(ctx)
	lead.Since -= int64(2 * look.LeadSettles)
	return lead, err
}

type watchedRun struct {
	*state.State
	*slice.Runner
	stores slice.Stores
	start  slice.Start
	rows   chan struct{}
	ended  chan endedMark

	mu       sync.Mutex
	owed     map[string][]uint64
	through  map[string]uint64
	events   []string
	underWay map[string]int
	most     int
}

func newWatchedRun(r *liveRig, n, marks int) *watchedRun {
	r.t.Helper()
	kv, err := bus.OpenKeyValue(r.ctx, r.conn, r.legacy(), native.FanoutBucket)
	if err != nil {
		r.t.Fatal(err)
	}
	states := state.New(kv)
	w := &watchedRun{
		State: states, rows: make(chan struct{}), ended: make(chan endedMark, marks),
		stores: slice.Stores{
			Log:       r.drawn(states, native.FanoutLossStoreLog, bus.Stream, r.loss),
			Mailboxes: r.drawn(states, native.FanoutLossStoreMailboxes, native.MailboxStream, id.New()),
		},
		owed: map[string][]uint64{}, through: map[string]uint64{}, underWay: map[string]int{},
	}
	owner, answer, err := w.TakeOwner(r.ctx, n, "process", 0)
	if err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("claim: %+v %v", answer, err)
	}
	w.start = slice.Start{
		Owner: owner, Stores: w.stores, Place: native.FanoutPlace{LogID: r.logID, MailboxID: w.stores.Mailboxes.ID(), Began: &native.FanoutBegan{LogID: r.logID}},
		Behind: map[string]native.FanoutBehind{},
	}
	return w
}

// standsAt has the run begin at a place that stands at message seq, as an owner leaves it: the marks stand no
// higher, and each session has the row of its list.
func (w *watchedRun) standsAt(r *liveRig, n int, seq uint64) {
	r.t.Helper()
	at := func(seq uint64) int64 {
		stored, err := r.storedAt(r.ctx, seq)
		if err != nil {
			r.t.Fatal(err)
		}
		return stored.UnixNano()
	}
	w.start.Place.LogSeq, w.start.Place.LogAt, w.start.Rows = seq, at(seq), map[string]slice.Row{}
	for name, mark := range w.start.Behind {
		entry, err := fanouttest.FixtureLists{}.DecodeList(name, map[string][]string{fanouttest.FixtureListWriteHeader: {mark.ListWriteID}}, mark.List)
		if err != nil {
			r.t.Fatal(err)
		}
		entry.Seq, entry.StoredAt = mark.ListLogSeq, at(mark.ListLogSeq)
		w.start.Lists = append(w.start.Lists, slice.StoredList{Entry: entry, Raw: mark.List})
		row := native.FanoutRow{}
		state.ApplyList(&row, native.FanoutListEntry{
			LogSeq: entry.Seq, WriteID: entry.WriteID, FirstSeq: entry.Seq, StoredAt: entry.StoredAt, LogID: r.logID, RecordsID: fanouttest.FixtureRecordsID,
		})
		answer, err := w.State.WriteRow(r.ctx, n, name, row, 0)
		if err != nil || answer.Outcome != state.Stored {
			r.t.Fatalf("row of %s: %+v %v", name, answer, err)
		}
		w.start.Rows[name] = slice.Row{Row: row, Revision: answer.Seq}
	}
}

func (w *watchedRun) PlaceWritten(context.Context, int) (time.Time, error) { return time.Now(), nil }

func (w *watchedRun) markStands(r *liveRig, session string, mark native.FanoutBehind) {
	r.t.Helper()
	w.start.Behind[session] = mark
	if answer, err := w.WriteBehind(r.ctx, topology.FanoutSliceOf(session), session, mark, w.start.Owner); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("mark of %s: %+v %v", session, answer, err)
	}
}

func (w *watchedRun) passes(r *liveRig, cfg Config, window int) *Pass {
	r.t.Helper()
	cfg.LogID = r.logID
	open := r.open(cfg.Slice, window, new(atomic.Int64))
	pass := New(cfg, Dependencies{
		Open: func(ctx context.Context, from uint64) (Reader, error) {
			w.note(fmt.Sprintf("pass from %d", from))
			return open(ctx, from)
		},
		StoredAt: r.storedAt, Lists: fanouttest.FixtureLists{}, Visible: fanouttest.FixtureVisibility{}, History: fixtureHistory{},
		Slice: w, RightsReadable: func() bool { return true },
		Lost: func(session string, _ uint64, hole *logread.Hole) { r.t.Errorf("%s lost %v", session, hole) },
	})
	writer := copywrite.New(r.js, copywrite.Config{MailboxID: w.stores.Mailboxes.ID(), QuietOpen: 4})
	r.t.Cleanup(func() {
		ended, cancel := context.WithCancel(context.Background())
		cancel()
		_ = writer.Close(ended)
	})
	leader, copies := settledLeader{look.NewStreamLeader(r.js, bus.Stream)}, look.NewStreamLeader(r.js, native.MailboxStream)
	w.Runner = slice.New(slice.Config{Slice: cfg.Slice, RecordsID: fanouttest.FixtureRecordsID}, slice.Dependencies{
		Log: r.js, Mailboxes: r.js, State: w, Writer: watchedWriter{writer, w}, Lists: originLists{}, Visible: fanouttest.FixtureVisibility{},
		OwnCopies: look.NewMailboxes(copies, copies, look.Config{Loss: w.stores.Mailboxes.Now.Loss}),
		Look:      look.NewLog(leader, leader, look.Config{Loss: w.stores.Log.Now.Loss}),
		Renew: func(context.Context, int) (state.Owner, error) {
			return state.Owner{}, errors.New("not renewed in this test")
		},
		Marked: func(session string, mark native.FanoutBehind, turn uint64) {
			if err := pass.Join(session, mark, turn); err != nil {
				r.t.Error(err)
			}
		},
	})
	return pass
}

func (w *watchedRun) note(event string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.events) == 0 || w.events[len(w.events)-1] != event {
		w.events = append(w.events, event)
	}
}

func (w *watchedRun) noted(event string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Contains(w.events, event)
}

func (w *watchedRun) owes(session string, seq uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.owed[session] = append(w.owed[session], seq)
}

func (w *watchedRun) want(session string) []uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.owed[session])
}

func (w *watchedRun) Owed(session string, turn uint64, m route.Message, copies []route.Copy, done func(error)) {
	w.note("owed " + session)
	w.Runner.Owed(session, turn, m, copies, done)
}

func (w *watchedRun) CaughtUp(ctx context.Context, session string, turn, through uint64) (bool, uint64, error) {
	w.mu.Lock()
	w.through[session] = through
	w.mu.Unlock()
	joined, read, err := w.Runner.CaughtUp(ctx, session, turn, through)
	if joined {
		w.note("live " + session)
	}
	return joined, read, err
}

func (w *watchedRun) WriteRow(ctx context.Context, n int, session string, row native.FanoutRow, revision uint64) (state.Answer, error) {
	select {
	case <-w.rows:
		return w.State.WriteRow(ctx, n, session, row, revision)
	case <-ctx.Done():
		return state.Answer{}, ctx.Err()
	}
}

func (w *watchedRun) EndBehind(ctx context.Context, n int, session string, owner state.Owner) (state.Answer, error) {
	row, _, err := w.ReadRow(ctx, n, session)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return state.Answer{}, err
	}
	end := endedMark{session: session, row: row}
	w.mu.Lock()
	for _, seq := range w.owed[session] {
		if seq <= w.through[session] {
			end.last = seq
		}
	}
	w.mu.Unlock()
	answer, err := w.State.EndBehind(ctx, n, session, owner)
	if err == nil && answer.Outcome == state.Stored {
		w.ended <- end
	}
	return answer, err
}

type watchedWriter struct {
	*copywrite.Writer
	run *watchedRun
}

func (w watchedWriter) Send(c route.Copy, m route.Message, done func(copywrite.Result)) {
	w.run.mu.Lock()
	w.run.underWay[c.Session]++
	w.run.most = max(w.run.most, w.run.underWay[c.Session])
	w.run.mu.Unlock()
	w.Writer.Send(c, m, func(result copywrite.Result) {
		w.run.mu.Lock()
		w.run.underWay[c.Session]--
		w.run.mu.Unlock()
		done(result)
	})
}

func (r *liveRig) drawn(states *state.State, store, stream, value string) slice.Store {
	r.t.Helper()
	at := time.Now().Add(-6 * 24 * time.Hour).Truncate(time.Millisecond)
	loss := native.FanoutLoss{Value: value, At: uint64(at.UnixMilli()), StreamID: r.stream(stream).Config.Metadata[bus.StreamIDMetadataKey]}
	if answer, err := states.WriteLoss(r.ctx, store, loss, 0); err != nil || answer.Outcome != state.Stored {
		r.t.Fatalf("the loss value of the %s: %+v %v", store, answer, err)
	}
	return slice.Store{Ancestry: look.Ancestry{Now: look.Identity{Stream: loss.StreamID, Loss: value}}, At: at}
}

func (r *liveRig) copiesOf(session string) []uint64 {
	r.t.Helper()
	legacy := r.legacy()
	var sources []uint64
	for seq := uint64(1); seq <= r.stream(native.MailboxStream).State.LastSeq; seq++ {
		raw, err := legacy.GetMsg(native.MailboxStream, seq, nats.Context(r.ctx))
		if err != nil {
			r.t.Fatal(err)
		}
		if !strings.HasPrefix(raw.Subject, native.SessionMailboxPrefix+session+".") {
			continue
		}
		header, err := native.ParseCopyHeader(raw.Header)
		if err != nil {
			r.t.Fatal(err)
		}
		sources = append(sources, header.LogSeq)
	}
	return sources
}

func TestLiveNearJoinsAndFarGetsItsOwnPass(t *testing.T) {
	const n = 3
	r := newLiveRig(t)
	clock := clocktest.New(time.Now().Add(time.Hour))
	first, near, far := sessionOf(n, 0), sessionOf(n, 1), sessionOf(n, 2)
	names := []string{first, near, far}
	w := newWatchedRun(r, n, len(names))
	for name, reason := range map[string]string{
		first: native.FanoutBehindMailWaited, near: native.FanoutBehindCopiesInLine, far: native.FanoutBehindMailWaited,
	} {
		w.start.Behind[name] = r.list(name, reason)
	}
	mail := func(name string) { w.owes(name, r.mail(name, fmt.Sprintf("mail %d of %s", len(w.want(name)), name))) }
	for _, name := range []string{first, first, near, near} {
		mail(name)
	}
	for range 20 {
		r.send(&nats.Msg{Subject: "notifications.slack.filler", Data: []byte("filler")})
	}
	for _, name := range []string{far, far, near, far, first} {
		mail(name)
	}
	for name, mark := range w.start.Behind {
		mark.LogSeq = w.want(name)[0]
		w.markStands(r, name, mark)
	}
	w.standsAt(r, n, r.stream(bus.Stream).State.LastSeq)
	pass := w.passes(r, Config{Slice: n, JoinDistance: 10, Clock: clock}, 100)
	ctx, cancel := context.WithCancel(t.Context())
	var running sync.WaitGroup
	t.Cleanup(running.Wait)
	t.Cleanup(cancel)
	begin := func(what string, run func() error) {
		running.Go(func() {
			if err := run(); !errors.Is(err, context.Canceled) {
				t.Errorf("the %s ended with %v", what, err)
			}
		})
	}
	begin("slice", func() error { return w.Run(ctx, w.start) })
	testwait.Eventually(t, "the marks to reach the passes", func() bool { return pass.Values().Behind == 3 })
	begin("passes", func() error { return pass.Run(ctx) })
	drive(t, clock, "the first pass to hand its sessions over with their copies unwritten", func() bool {
		return w.noted("live "+first) && w.noted("live "+near)
	})
	at, err := r.storedAt(r.ctx, w.want(near)[0])
	if err != nil {
		t.Fatal(err)
	}
	if v := pass.Values(); v.Late != at.UnixNano() {
		t.Fatalf("mail that waited changed the late-copy value: %s, want the %s of the copies in line", time.Unix(0, v.Late), at)
	}
	for _, name := range names {
		mail(name)
	}
	close(w.rows)
	for range names {
		var end endedMark
		drive(t, clock, "each mark to end", func() bool {
			select {
			case end = <-w.ended:
				return true
			default:
				return false
			}
		})
		if end.row.LogSeq == 0 {
			t.Fatalf("a session outside the joining distance got no copy from any pass: %s, owed %v", end.session, w.want(end.session))
		}
		if end.row.LogSeq < end.last {
			t.Fatalf("a mark ended before the row of its last owed copy: %s, row at %d, owed %d", end.session, end.row.LogSeq, end.last)
		}
	}
	for _, name := range names {
		mail(name)
		want := w.want(name)
		got := testwait.Until(t, "each session to have its live mail", func() ([]uint64, bool) {
			got := r.copiesOf(name)
			return got, len(got) >= len(want)
		})
		if !slices.Equal(got, want) {
			t.Fatalf("%s has copies of %v, want each of %v once and in order", name, got, want)
		}
		if _, _, err := w.ReadBehind(r.ctx, n, name); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("the mark of %s stands: %v", name, err)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.most != 1 {
		t.Errorf("a session had %d copies under way at once", w.most)
	}
	passes := slices.DeleteFunc(slices.Clone(w.events), func(event string) bool { return strings.HasPrefix(event, "owed ") })
	want := []string{fmt.Sprintf("pass from %d", w.owed[first][0]), "live " + min(first, near), "live " + max(first, near), fmt.Sprintf("pass from %d", w.owed[far][0]), "live " + far}
	if !slices.Equal(passes, want) || slices.Index(w.events, "owed "+far) < slices.Index(w.events, want[3]) {
		t.Errorf("passes went %q, want %q with nothing for the far session before its own", w.events, want)
	}
}
