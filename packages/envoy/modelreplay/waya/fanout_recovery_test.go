//go:build natslive

package waya

//ci:reads tests/models/way-a/way_a_recovery.qnt the trace of testdata/fanout_recovery.qnt imports it

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/oldlog"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/slice"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// recovery is the state of module wayARecovery.
type recovery struct {
	X recoveryState `model:"x"`
}

type recoveryState struct {
	Log         map[int]recoveryEntry  `model:"log"`
	First       int                    `model:"lo"`
	Last        int                    `model:"last"`
	LogID       int                    `model:"lid"`
	Recovered   bool                   `model:"recovered"`
	PlaceOwed   bool                   `model:"prep"`
	Rows        map[string]recoveryRow `model:"rows"`
	Mark        recoveryMark           `model:"mark"`
	Mailboxes   map[string]Set[copyOf] `model:"mbox"`
	Place       int                    `model:"sl"`
	Noted       Set[string]            `model:"noted"`
	ResolvedAt  map[string]int         `model:"heldAt"`
	Pass        int                    `model:"pp"`
	Published   int                    `model:"pubs"`
	WrittenBack bool                   `model:"wb"`
	Takeovers   int                    `model:"tk"`
	Answer      followersAnswer        `model:"ans"`
	Taken       Set[listTaken]         `model:"picks"`
}

type recoveryEntry struct {
	Kind       string      `model:"kind"`
	Session    string      `model:"sess"`
	Topics     Set[string] `model:"tps"`
	LogID      int         `model:"lid"`
	CountsFrom int         `model:"cnt"`
	First      int         `model:"first"`
	Renewal    bool        `model:"ren"`
	OwedTo     Set[string] `model:"to"`
}

type recoveryList struct {
	Number     int         `model:"num"`
	LogID      int         `model:"lid"`
	CountsFrom int         `model:"cnt"`
	First      int         `model:"first"`
	Renewal    bool        `model:"ren"`
	Topics     Set[string] `model:"tps"`
}

type recoveryRow struct {
	Newest   recoveryList `model:"newest"`
	Previous recoveryList `model:"prev"`
}

type recoveryMark struct {
	OwedFrom int          `model:"owed"`
	LogID    int          `model:"olid"`
	List     recoveryList `model:"lst"`
}

type (
	copyOf          struct{ LogID, Message int }
	followersAnswer struct {
		Session, Answer string
		Unresolved      bool
	}
	listTaken struct {
		LogID int
		List  recoveryList
	}
)

// The log keeps its entries through keptThrough, and the mailboxes the copies of what stands through resumePoint.
const (
	keptThrough = 6
	resumePoint = 3
)

// recoveryArm recovers the stores and lets a slice start on them, with its pass over old mail. Only copies wait at the
// gate: the model of a recovery has no write of a row or of a place as a step of its own, so the arm waits for them.
type recoveryArm struct {
	*fanoutRig
	kept  map[string]testnats.StreamSnapshot
	lost  map[string]slice.StoredList
	owner *replica
	runs  bool
}

func newRecoveryArm(t *testing.T, start recoveryState) *recoveryArm {
	t.Helper()
	a := &recoveryArm{fanoutRig: newFanoutRig(t), kept: map[string]testnats.StreamSnapshot{}, lost: map[string]slice.StoredList{}}
	a.session("U")
	a.session("M")
	copied := map[int]string{}
	for session, copies := range start.Mailboxes {
		for _, c := range copies {
			copied[c.Message] = session
		}
	}
	rows, newest := map[string]native.FanoutRow{}, uint64(0)
	copyUntil := func(through int) {
		for _, message := range slices.Sorted(maps.Keys(copied)) {
			if message <= through {
				rows[copied[message]] = a.copies(a.session(copied[message]), message)
				delete(copied, message)
			}
		}
	}
	for seq := start.First; seq <= start.Last; seq++ {
		if seq == keptThrough {
			testwait.Pause(replayMargin + 100*time.Millisecond)
		}
		require.NoError(t, a.publish(seq, entryOf(seq, start.Log[seq])))
		switch seq {
		case resumePoint:
			a.nextMillisecond(seq)
			copyUntil(seq)
		case keptThrough:
			// A store's loss begins at the last entry that is the margin older than the last one kept. A copy of another
			// slice is the last one kept here, so the loss begins at the copies through the resume point.
			a.copies(a.elsewhere(), resumePoint+1)
			for _, stream := range []string{bus.Stream, native.MailboxStream} {
				kept, err := testnats.SnapshotStream(a.ctx, a.conn, stream)
				require.NoError(t, err)
				a.kept[stream] = kept
			}
		}
	}
	copyUntil(start.Last)
	for session, row := range rows {
		names := start.Rows[session]
		row.List, row.PreviousList = a.named(names.Newest.Number), a.named(names.Previous.Number)
		require.NoError(t, a.storeRow(a.session(session), row))
		newest = max(newest, row.Copy)
	}
	a.marks(start.Mark)
	log := a.stores.Log.ID()
	require.NoError(t, a.storePlace(native.FanoutPlace{
		LogID: log, LogSeq: uint64(start.Place), LogAt: a.storedAt(start.Place).UnixNano(), MailboxID: a.stores.Mailboxes.ID(),
		MailboxSeq: newest, Began: &native.FanoutBegan{LogID: log},
	}))
	return a
}

func entryOf(seq int, entry recoveryEntry) Entry {
	real := Entry{UID: seq, Kind: entry.Kind, Session: entry.Session, Topics: entry.Topics, FirstSeq: entry.First, Generation: 1}
	if entry.Kind == "msg" {
		real.Topic = entry.Topics[0]
	}
	return real
}

func (r *fanoutRig) storedAt(seq int) time.Time {
	r.t.Helper()
	raw, err := r.raw.GetMsg(bus.Stream, uint64(seq), nats.Context(r.ctx))
	require.NoError(r.t, err)
	return raw.Time
}

// nextMillisecond keeps what comes next out of the millisecond of a log entry. The time of a loss counts in whole
// milliseconds, and the first entry stored at it or later is the first that is copied again.
func (r *fanoutRig) nextMillisecond(seq int) {
	time.Sleep(time.Until(r.storedAt(seq).Add(5 * time.Millisecond)))
}

func (*fanoutRig) elsewhere() string {
	for i := 0; ; i++ {
		if name := "session-" + strconv.Itoa(i); topology.FanoutSliceOf(name) != replayedSlice {
			return name
		}
	}
}

// copies stores a session's copy of a message as an owner before the loss did, and gives the row for it.
func (r *fanoutRig) copies(name string, message int) native.FanoutRow {
	r.t.Helper()
	at := r.storedAt(message).UnixNano()
	header := native.CopyHeader{
		MailboxID: r.stores.Mailboxes.ID(), LogID: r.stores.Log.ID(), LogSeq: uint64(message), LogTime: at, ListSeq: 1,
		MessageID: fmt.Sprintf("%064x", message), Kind: native.SessionMailCopyKindMessage, Change: 1,
	}
	lines, err := header.Encode()
	require.NoError(r.t, err)
	subject, err := native.SessionMailboxSubject(name, fanouttest.FixtureContext(name))
	require.NoError(r.t, err)
	ack, err := r.js.PublishMsg(r.ctx, &nats.Msg{Subject: subject, Header: nats.Header(lines), Data: []byte("{}")})
	require.NoError(r.t, err)
	return native.FanoutRow{
		Copy: ack.Sequence, StoredAt: time.Now().UnixNano(), MailboxID: header.MailboxID, MessageID: header.MessageID,
		LogID: header.LogID, LogSeq: header.LogSeq, LogTime: at, Change: 1,
	}
}

func (r *fanoutRig) list(seq int) slice.StoredList {
	r.t.Helper()
	lists := r.standing()
	at := slices.IndexFunc(lists, func(list slice.StoredList) bool { return list.Entry.Seq == uint64(seq) })
	require.GreaterOrEqual(r.t, at, 0, "no list at %d", seq)
	return lists[at]
}

func (r *fanoutRig) named(seq int) *native.FanoutListEntry {
	r.t.Helper()
	list := r.list(seq).Entry
	return &native.FanoutListEntry{
		LogSeq: list.Seq, WriteID: list.WriteID, FirstSeq: cmp.Or(list.FirstSeq, list.Seq), WriteBefore: list.WriteBefore, StoredAt: list.StoredAt,
		LogID: r.stores.Log.ID(), RecordsID: fanouttest.FixtureRecordsID,
	}
}

func (r *fanoutRig) marks(mark recoveryMark) {
	r.t.Helper()
	list := r.list(mark.List.Number)
	owner, err := r.claim("the owner before the loss")(r.ctx, replayedSlice)
	require.NoError(r.t, err)
	_, err = r.states.WriteBehind(r.ctx, replayedSlice, list.Entry.Session, native.FanoutBehind{
		LogID: r.stores.Log.ID(), LogSeq: uint64(mark.OwedFrom), LogAt: r.storedAt(mark.OwedFrom).UnixNano(), List: list.Raw,
		ListLogSeq: list.Entry.Seq, ListLogID: r.stores.Log.ID(), ListWriteID: list.Entry.WriteID, ListCountFrom: uint64(mark.List.CountsFrom),
		Change: 1, Reason: native.FanoutBehindCopiesInLine,
	}, owner)
	require.NoError(r.t, err)
}

func (*recoveryArm) Name() string { return "a slice after a recovery" }

func (*recoveryArm) Actions() []string {
	return []string{"recover", "placeWrite", "takeover", "answer", "resolve", "sliceStep", "passStep", "publish", "writeBack"}
}

func (a *recoveryArm) Carry(ctx context.Context, step StepOf[recovery]) error {
	before, after := step.Before.X, step.After.X
	switch step.Action {
	case "recover":
		if after.Last != keptThrough {
			return fmt.Errorf("the rig keeps the log through %d, and the model through %d", keptThrough, after.Last)
		}
		return a.recovers(ctx, after)
	case "placeWrite":
		start, err := a.take("the first owner after it")
		if err != nil {
			return err
		}
		a.stores = start.Stores
		return beginsAt(start, after)
	case "takeover":
		start, err := a.take("the second owner after it")
		if err != nil {
			return err
		}
		a.owner = a.withPass(start)
		return beginsAt(start, after)
	case "answer":
		return a.answers(ctx, after.Answer)
	case "resolve":
		if !a.runs {
			a.runs = true
			a.owner.begin()
		}
		return nil
	case "publish":
		return a.publish(after.Last, entryOf(after.Last, after.Log[after.Last]))
	case "writeBack":
		for seq := before.Last + 1; seq <= after.Last; seq++ {
			if err := a.writesBack(seq, after.Log[seq]); err != nil {
				return err
			}
		}
		return nil
	case "sliceStep":
		return a.passes(ctx, before, after)
	default:
		return a.makes(ctx, before, after)
	}
}

func beginsAt(start slice.Start, want recoveryState) error {
	if start.Place.LogSeq != uint64(want.Place) {
		return fmt.Errorf("the slice begins at log number %d, and in the model at %d", start.Place.LogSeq, want.Place)
	}
	return nil
}

// recovers puts both streams back as they were at the recovery point, and gives them the metadata that the recovery tool
// writes.
func (a *recoveryArm) recovers(ctx context.Context, after recoveryState) error {
	members := make([]*nats.Conn, len(a.cluster.Servers))
	for i, server := range a.cluster.Servers {
		members[i] = testnats.Connect(a.t, server.URL())
		defer members[i].Close()
	}
	for stream, kept := range a.kept {
		if err := a.raw.DeleteStream(stream, nats.Context(ctx)); err != nil {
			return err
		}
		if err := testnats.RestoreStream(ctx, a.conn, stream, kept, members...); err != nil {
			return err
		}
		if err := a.renames(ctx, stream); err != nil {
			return err
		}
	}
	a.reader(bus.Stream, topology.FanoutLogReaderName(replayedSlice))
	a.keeping.Lock()
	a.lists = slices.DeleteFunc(a.lists, func(list slice.StoredList) bool {
		gone := list.Entry.Seq > keptThrough
		if gone {
			a.lost[list.Entry.Session] = list
		}
		return gone
	})
	a.keeping.Unlock()
	return a.holds(ctx, after)
}

func (a *recoveryArm) renames(ctx context.Context, stream string) error {
	info, err := a.raw.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		return err
	}
	of := info.Config.Metadata
	of["envoy_recovery.before"], of["envoy_recovery.through"] = of[bus.StreamIDMetadataKey], strconv.FormatUint(info.State.LastSeq, 10)
	of["envoy_recovery.at"], of[bus.StreamIDMetadataKey] = info.State.LastTime.Format(time.RFC3339Nano), id.New()
	_, err = a.raw.UpdateStream(&info.Config, nats.Context(ctx))
	return err
}

// writesBack writes a session's lost list again, as the read service does: with its own write id, the id of its first
// writing, and its new number as the place from which it counts.
func (a *recoveryArm) writesBack(seq int, entry recoveryEntry) error {
	lost := a.lost[a.session(entry.Session)]
	return a.appendList(seq, &nats.Msg{Subject: native.SessionListPrefix + lost.Entry.Session, Data: lost.Raw, Header: nats.Header{
		fanouttest.FixtureListWriteHeader: {lost.Entry.WriteID},
		replayFirstWrite:                  {writeID(Entry{UID: entry.First})},
		replayBefore:                      {strconv.FormatUint(lost.Origin.Before, 10)},
	}})
}

func (a *recoveryArm) withPass(start slice.Start) *replica {
	var pass *oldlog.Pass
	owner := a.fanoutRig.runs("the second owner after it", start, func(d *slice.Dependencies, _ *gate) {
		d.Marked = func(session string, mark native.FanoutBehind, turn uint64) {
			if err := pass.Join(session, mark, turn); err != nil {
				a.t.Error(err)
			}
		}
	})
	pass = oldlog.New(oldlog.Config{Slice: replayedSlice, LogID: start.Stores.Log.ID(), HubBlocks: 1e6, RetryEvery: soon}, oldlog.Dependencies{
		Open: func(ctx context.Context, from uint64) (oldlog.Reader, error) {
			return logread.Open(ctx, a.js, bus.Stream, from)
		},
		StoredAt: func(ctx context.Context, seq uint64) (time.Time, error) {
			return logread.StoredAt(ctx, a.js, bus.Stream, seq)
		},
		Lists: replayLists{}, Visible: fanouttest.FixtureVisibility{}, History: oldlog.NewWalker(passStores{a.fanoutRig, start.Stores.Log}),
		Own: owner.OwnMail(), Slice: owner.Runner, RightsReadable: func() bool { return true },
		Lost: func(session string, _ uint64, hole *logread.Hole) {
			a.t.Errorf("the pass lost %v for %s", hole, session)
		},
	})
	ctx, stop := context.WithCancel(a.ctx)
	var running sync.WaitGroup
	running.Go(func() { a.t.Logf("the pass ends: %v", pass.Run(ctx)) })
	a.t.Cleanup(func() {
		stop()
		running.Wait()
	})
	return owner
}

// passStores gives the pass the rows of the replayed slice and the lists that stand in the log.
type passStores struct {
	r   *fanoutRig
	log slice.Store
}

func (s passStores) Row(ctx context.Context, session string) (native.FanoutRow, error) {
	row, _, err := s.r.states.ReadRow(ctx, replayedSlice, session)
	if errors.Is(err, nats.ErrKeyNotFound) {
		return native.FanoutRow{}, nil
	}
	return row, err
}

func (s passStores) listed(list slice.StoredList) oldlog.Listed {
	return oldlog.Listed{Entry: list.Entry, LogID: s.log.ID(), Before: list.Origin.Before, From: list.Origin.From}
}

func (s passStores) Recorded(_ context.Context, session string, _ look.Ancestry) ([]oldlog.Listed, error) {
	var recorded []oldlog.Listed
	for _, list := range slices.Backward(s.r.standing()) {
		if list.Entry.Session == session && len(recorded) < 2 {
			recorded = append(recorded, s.listed(list))
		}
	}
	return recorded, nil
}

func (passStores) Leads(context.Context, string) ([]string, error) { return nil, nil }

func (s passStores) Marked(session string, mark native.FanoutBehind) (route.ListEntry, error) {
	entry, err := replayLists{}.DecodeList(native.SessionListPrefix+session, map[string][]string{fanouttest.FixtureListWriteHeader: {mark.ListWriteID}}, mark.List)
	entry.Seq, entry.FirstSeq = mark.ListLogSeq, mark.ListCountFrom
	return entry, err
}

func (s passStores) Entry(ctx context.Context, seq uint64) (oldlog.Listed, error) {
	raw, err := s.r.raw.GetMsg(bus.Stream, seq, nats.Context(ctx))
	if err != nil {
		return oldlog.Listed{}, err
	}
	list, err := storedList(raw)
	return s.listed(list), err
}

func (s passStores) First(ctx context.Context) (uint64, error) {
	info, err := s.r.raw.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return 0, err
	}
	return info.State.FirstSeq, nil
}

func (s passStores) Ancestry(context.Context) (look.Ancestry, error) { return s.log.Ancestry, nil }

// until asks again until the slice has come to what the model has.
func until(ctx context.Context, what string, reached func() (bool, error)) error {
	for {
		there, err := reached()
		if err != nil || there {
			return err
		}
		select {
		case <-time.After(soon):
		case <-ctx.Done():
			return fmt.Errorf("the slice has not come to %s: %w", what, ctx.Err())
		}
	}
}

// answers compares whether the slice says who follows a topic. It says so for a session once it has the session's list.
func (a *recoveryArm) answers(ctx context.Context, want followersAnswer) error {
	topic := a.topic("T")
	if want.Unresolved {
		if got := a.owner.Followers(topic); !got.Unresolved {
			return fmt.Errorf("the slice names %+v before it has the list of %s", got, want.Session)
		}
		return nil
	}
	return until(ctx, "an answer on the followers", func() (bool, error) { return !a.owner.Followers(topic).Unresolved, nil })
}

// passes lets the slice pass one log number: after the copy that the model makes of it, and with the list that the
// model then has in the row.
func (a *recoveryArm) passes(ctx context.Context, before, after recoveryState) error {
	if len(after.Mailboxes["U"]) > len(before.Mailboxes["U"]) {
		if place, _, err := a.states.ReadPlace(ctx, replayedSlice); err != nil || place.LogSeq >= uint64(after.Place) {
			return fmt.Errorf("the slice stores the place %d before its copy of %d (%v)", place.LogSeq, after.Place, err)
		}
	}
	if err := a.makes(ctx, before, after); err != nil {
		return err
	}
	if named := after.Rows["U"].Newest; named.Number != before.Rows["U"].Newest.Number || named.LogID != before.Rows["U"].Newest.LogID {
		if err := until(ctx, fmt.Sprintf("a row of U with list %d", named.Number), func() (bool, error) {
			row, _, err := a.states.ReadRow(ctx, replayedSlice, a.session("U"))
			return err == nil && row.List.LogSeq == uint64(named.Number) && row.List.LogID == a.stores.Log.ID(), err
		}); err != nil {
			return err
		}
	}
	return until(ctx, fmt.Sprintf("log number %d", after.Place), func() (bool, error) {
		place, _, err := a.states.ReadPlace(ctx, replayedSlice)
		return place.LogSeq >= uint64(after.Place), err
	})
}

// makes lets the copies of one step land, each made by a list that the model's readers took.
func (a *recoveryArm) makes(ctx context.Context, before, after recoveryState) error {
	for _, session := range slices.Sorted(maps.Keys(after.Mailboxes)) {
		for _, c := range after.Mailboxes[session] {
			if slices.Contains(before.Mailboxes[session], c) {
				continue
			}
			held, err := a.owner.gate.next(ctx, copyWrite, a.session(session))
			if err != nil {
				return err
			}
			byList := slices.ContainsFunc(after.Taken, func(taken listTaken) bool { return uint64(taken.List.Number) == held.copy.ListSeq })
			if held.copy.Kind != native.SessionMailCopyKindMessage || held.copy.LogSeq != uint64(c.Message) || !byList {
				return fmt.Errorf("the slice sends %s by list %d to %s, and the model a copy of %d by one of %+v", held, held.copy.ListSeq, session, c.Message, after.Taken)
			}
			if err := a.owner.gate.land(ctx, held, true); err != nil {
				return err
			}
		}
	}
	return a.holds(ctx, after)
}

func (a *recoveryArm) holds(ctx context.Context, want recoveryState) error {
	info, err := a.raw.StreamInfo(native.MailboxStream, nats.Context(ctx))
	if err != nil {
		return err
	}
	got := map[string][]int{}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		session, header, _, err := a.entryAt(ctx, seq)
		if err != nil {
			return err
		}
		got[session] = append(got[session], int(header.LogSeq))
	}
	for session, copies := range want.Mailboxes {
		var messages []int
		for _, c := range copies {
			messages = append(messages, c.Message)
		}
		slices.Sort(messages)
		slices.Sort(got[a.session(session)])
		if !slices.Equal(got[a.session(session)], messages) {
			return fmt.Errorf("the mailbox of %s holds copies of %v, and the model's of %v", session, got[a.session(session)], messages)
		}
	}
	return nil
}

// nothingLeft wants the slice to read the log to its end, and M to be marked no more, with no copy that the model lacks.
func (a *recoveryArm) nothingLeft(end recoveryState) error {
	if err := until(a.ctx, "the end of the log with no session marked", func() (bool, error) {
		place, behind, err := a.owner.Standing(a.ctx)
		return place >= uint64(end.Last) && len(behind) == 0, err
	}); err != nil {
		return err
	}
	if left, _ := a.owner.gate.find(func(*heldWrite) bool { return true }); left != nil {
		return fmt.Errorf("the slice sends %s, and the model has nothing left", left)
	}
	return a.holds(a.ctx, end)
}

// TestTheSliceKeepsTheRecoveryModel carries out the history of module wayARecovery: the log and the mailboxes lose their
// ends, and two owners take the slice after one another.
func TestTheSliceKeepsTheRecoveryModel(t *testing.T) {
	t.Parallel()
	trace := tracesOf[recovery](t, "fanout_recovery.qnt", "recoveryRouted", 1, 23)[0]
	arm := newRecoveryArm(t, trace.Start.X)
	require.NoError(t, Replay(arm.ctx, trace, arm))
	require.NoError(t, arm.nothingLeft(trace.Steps[len(trace.Steps)-1].After.X))
}
