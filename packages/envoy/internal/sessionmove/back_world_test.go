package sessionmove_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash"
	"hash/fnv"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	followed   = "notifications.github.example.app.pull.9"
	everything = "notifications.>"
	logID      = "log-one.a1"
	stayStart  = 480
	ownUnread  = "stays behind: its own unread mail since 2026-03-02T09:12:22Z, as far as it is on topics that it no longer follows\n"
)

type nativeSide struct {
	*world

	id, before string
	through    uint64
	renamed    time.Time
	stored     map[uint64]time.Time
	gone       map[uint64]bool
	refilled   uint64
	mine       []uint64
	direct     []uint64
	entries    []sessionmove.ListEntry

	slice, look uint64
	sliceLog    string
	written     time.Time
	copies      []uint64
	copyStay    uint64
	finished    int
	mark        *sessionmove.Mark
	noRecord    bool
	mailbox     string
	lostOf      uint64
	replacer    bool
	subagents   map[string]uint64

	logErr, storesErr, subagentsErr error

	answers     func(native.MoveEndRequest) (native.MoveEndResult, error)
	left        native.MoveEndLeft
	countsAfter time.Duration
	endedAt     time.Time
	wentTo      *native.MoveEndWentTo
	lost        *native.MoveEndLost
	asked       []native.MoveEndRequest
	ends        int

	comesAfter time.Duration
	servesFrom time.Time
	servedFrom []uint64
}

func onNative(t testing.TB) *nativeSide {
	w := newWorld(t)
	n := &nativeSide{
		world: w, id: logID, stored: map[uint64]time.Time{}, gone: map[uint64]bool{}, mine: []uint64{470, 520, 610, 700, 880},
		slice: 900, look: 890, written: morning.Add(-time.Minute), copies: []uint64{520, 610, 700, 880}, copyStay: 1, finished: 2, mailbox: "box.b1",
		left: native.MoveEndLeft{Known: true, Sessions: []string{}, Senders: []string{}}, comesAfter: 20 * time.Second,
	}
	for seq := w.first; seq <= w.last; seq++ {
		n.stored[seq] = morning.Add(time.Duration(seq) * time.Second).Add(-time.Hour)
	}
	n.stored[w.first] = morning.Add(-48 * time.Hour)
	w.newSide, w.consumer, w.always = n, false, n.watch
	w.Move(otherMove, native.SideNative)
	w.Changes[0].At = morning.Add(-24 * time.Hour)
	w.store(native.Transfer{
		State: native.TransferClosed, SessionID: session, TransferID: otherMove, To: native.SideNative, OpenedAt: morning.Add(-25 * time.Hour), Run: otherMove, Log: w.log,
		Change: &native.TransferChange{
			TransferID: otherMove, Place: 1, Link: w.Link, At: morning.Add(-24 * time.Hour), Side: native.SideNative,
			Start: &native.TransferStart{Seq: stayStart, Source: native.StartSourceServer, Log: w.log, Topics: []string{taken}},
		},
	})
	n.states(500, 1, taken, followed)
	return n
}

func begunOnNative(t testing.TB) *nativeSide {
	n := onNative(t)
	n.Changes, n.raw, n.revision, n.decodedAt, n.decoded = nil, nil, 0, 0, native.Transfer{}
	n.entries, n.copyStay = nil, 0
	n.states(500, 0, taken, followed)
	return n
}

func (n *nativeSide) entry(seq uint64, list listentry.List) {
	n.entries = append(n.entries, sessionmove.ListEntry{
		LogMessage: sessionmove.LogMessage{Seq: seq, StoredAt: n.stored[seq]}, Entry: listentry.Entry{Write: fmt.Sprintf("%032x", seq), Count: uint64(len(n.entries) + 1), List: list},
	})
}

func cameBy(stay uint64) *uint64 {
	if stay == 0 {
		return nil
	}
	return &stay
}

func (n *nativeSide) states(seq, stay uint64, topics ...string) {
	list := listentry.List{Topics: topics, SignIn: true, CameBy: cameBy(stay)}
	if stay > 0 {
		list.From = &listentry.Position{LogID: n.id, LogSeq: stayStart}
	}
	n.entry(seq, list)
}

func (n *nativeSide) handsOver(seq uint64) {
	list := n.last().List
	list.Handover = &listentry.HandoverTo{To: "ses_other", Since: n.stored[seq].UnixMilli(), OfList: n.last().Seq}
	n.entry(seq, list)
}

func (n *nativeSide) last() *sessionmove.ListEntry {
	if len(n.entries) == 0 {
		return nil
	}
	return &n.entries[len(n.entries)-1]
}

func (n *nativeSide) ended() bool { return n.last() != nil && n.last().Kind() == listentry.MoveEnd }

func (n *nativeSide) handedOver() bool {
	return n.last() != nil && n.last().Kind() == listentry.Handover
}

func (n *nativeSide) append() uint64 {
	n.world.last++
	n.stored[n.world.last] = n.clock.Now()
	return n.world.last
}

func (n *nativeSide) fanOutPasses() uint64 {
	seq := n.append()
	n.slice, n.look, n.written = seq, seq, n.clock.Now()
	n.mine = append(n.mine, seq)
	return seq
}

func (n *nativeSide) logIsLost(stream string) {
	n.world.log, n.id = stream, stream+".c3"
	n.slice, n.look = n.world.last, n.world.last
}

func (n *nativeSide) watch() {
	record := n.record()
	serves := n.raw != nil && record.State == native.TransferClosed && record.Change != nil && record.Change.Side == native.SideLegacy && n.Path != string(native.SideNative)
	if !serves {
		n.servesFrom, n.consumer = time.Time{}, n.consumer && record.To == native.SideNative
		return
	}
	if !n.servesFrom.IsZero() {
		n.consumer = n.comesAfter >= 0 && n.clock.Now().Sub(n.servesFrom) >= n.comesAfter
		n.stay = record.Change.Stay()
		return
	}
	n.servesFrom = n.clock.Now()
	n.servedFrom = append(n.servedFrom, record.Change.Start.Seq)
	if since := n.clock.Now().Sub(record.Change.At); since < n.OldLogins {
		n.t.Errorf("the old side serves %s after the change, while logins of the native side can live", since)
	}
	if n.handedOver() {
		n.t.Error("the old side serves while another session gets its mail")
	}
}

func (n *nativeSide) look1(name string, err *error, do func()) error {
	lost := n.call(name, func() {
		if *err == nil {
			do()
		}
	})
	if lost != nil {
		return lost
	}
	return *err
}

func (n *nativeSide) Log(context.Context) (log sessionmove.LogState, err error) {
	err = n.look1("read the log", &n.logErr, func() {
		log = sessionmove.LogState{ID: n.id, Before: n.before, Through: n.through, Since: n.renamed, First: n.first, FirstAt: n.stored[n.first]}
		if n.storesErr != nil {
			log = sessionmove.LogState{ID: n.world.log, First: n.first, FirstAt: n.stored[n.first], Unread: n.storesErr}
		}
	})
	return log, err
}

func (n *nativeSide) Entries(context.Context, string) (entries sessionmove.ListEntries, err error) {
	err = n.look1("read the list", &n.logErr, func() {
		entries = sessionmove.ListEntries{LogID: n.id, Each: slices.Clone(n.entries)}
		if n.storesErr != nil {
			entries.LogID = n.world.log
		}
	})
	return entries, err
}

func (n *nativeSide) Places(context.Context, string) (places sessionmove.Places, err error) {
	err = n.look1("read the places", &n.storesErr, func() {
		sum := n.NewLookSum()
		for seq := n.look + 1; seq <= n.slice; seq++ {
			sum.Add(sessionmove.LogMessage{Seq: seq, StoredAt: n.stored[seq]})
		}
		place := sessionmove.SlicePlace{LogID: cmp.Or(n.sliceLog, n.id), Seq: n.slice, At: n.stored[n.slice], LookSeq: n.look, LookAt: n.stored[n.look], LookSum: sum.String(), StoredAt: n.clock.Now()}
		places = sessionmove.Places{Own: 3, Each: slices.Repeat([]sessionmove.SlicePlace{place}, 8)}
		places.Each[5].StoredAt = n.written
		places.Each[0].LookSeq, places.Each[0].LookAt, places.Each[0].LookSum = n.slice, n.stored[n.slice], n.NewLookSum().String()
	})
	return places, err
}

func (n *nativeSide) Mark(context.Context, string) (mark *sessionmove.Mark, err error) {
	err = n.look1("read the mark", &n.storesErr, func() { mark = n.mark })
	return mark, err
}

func (n *nativeSide) Newest(context.Context, string) (newest *sessionmove.NewestCopy, err error) {
	err = n.look1("read the row", &n.storesErr, func() {
		if len(n.copies) > 0 {
			newest = &sessionmove.NewestCopy{MailboxID: "box.b1", Copy: uint64(len(n.copies)), LogID: n.id, Stay: n.copyStay}
		}
	})
	return newest, err
}

func (n *nativeSide) Session(context.Context, string) (record *sessionmove.SessionRecord, err error) {
	err = n.look1("read the session's record", &n.storesErr, func() {
		if n.noRecord {
			return
		}
		record = &sessionmove.SessionRecord{MailboxID: n.mailbox, Place: uint64(n.finished), LostOf: n.lostOf, ReplacedNone: !n.replacer}
		if n.finished > 0 {
			record.LogID, record.LogSeq = n.id, n.copies[n.finished-1]
		}
	})
	return record, err
}

func (n *nativeSide) NextMessage(_ context.Context, after uint64) (next *sessionmove.LogMessage, err error) {
	err = n.look1("read a message", &n.logErr, func() {
		for seq := max(after+1, n.first); seq <= n.world.last; seq++ {
			if !n.gone[seq] {
				next = &sessionmove.LogMessage{Seq: seq, StoredAt: n.stored[seq]}
				if n.refilled > 0 && seq >= n.refilled {
					next.StoredAt = next.StoredAt.Add(time.Minute)
				}
				return
			}
		}
	})
	return next, err
}

func (n *nativeSide) NextDirect(_ context.Context, _ string, after uint64) (next *sessionmove.LogMessage, err error) {
	err = n.look1("read a direct message", &n.logErr, func() {
		for _, seq := range n.direct {
			if seq > after && !n.gone[seq] {
				next = &sessionmove.LogMessage{Seq: seq, StoredAt: n.stored[seq]}
				return
			}
		}
	})
	return next, err
}

func (n *nativeSide) Subagents(_ context.Context, _ string, after uint64) (names []string, err error) {
	err = n.look1("read the subagents", &n.subagentsErr, func() {
		for _, name := range slices.Sorted(maps.Keys(n.subagents)) {
			if n.subagents[name] > after {
				names = append(names, name)
			}
		}
	})
	return names, err
}

type lookSum struct{ hash.Hash64 }

func (s lookSum) Add(m sessionmove.LogMessage) {
	fmt.Fprintf(s, "%d@%d ", m.Seq, m.StoredAt.UnixNano())
}

func (s lookSum) String() string { return fmt.Sprintf("%016x", s.Sum64()) }

func (n *nativeSide) NewLookSum() sessionmove.LookSum { return lookSum{fnv.New64a()} }

func (n *nativeSide) wellFormed(request native.MoveEndRequest) bool {
	text, err := json.Marshal(request)
	if err != nil {
		n.t.Fatal(err)
	}
	right := native.ValidTransferID(request.RequestID) && (request.Move > 0 || request.CountOnly)
	for _, at := range []*native.LogPlace{request.Entry, request.OldSideFrom} {
		right = right && (at == nil || at.LogID != "" && at.LogSeq > 0)
	}
	if !right {
		n.t.Errorf("the read service refuses the request %s", text)
	}
	return right
}

func (n *nativeSide) MoveEnd(_ context.Context, _ string, request native.MoveEndRequest) (result native.MoveEndResult, err error) {
	name := "ask for the end"
	if request.CountOnly {
		name = "ask for the count"
	}
	n.asked = append(n.asked, request)
	lost := n.call(name, func() {
		if !n.wellFormed(request) {
			err = &sessionmove.MoveEndRefused{Code: native.SessionCallRefusalBadRequest}
			return
		}
		if n.answers != nil {
			if result, err = n.answers(request); err != nil || result.Status != "" {
				return
			}
		}
		result = n.judge(request)
	})
	if lost != nil {
		return native.MoveEndResult{}, lost
	}
	return result, err
}

func (n *nativeSide) judge(request native.MoveEndRequest) native.MoveEndResult {
	last := n.last()
	if last == nil {
		return n.counted(request, nil)
	}
	at := native.LogPlace{LogID: n.id, LogSeq: last.Seq}
	stay := uint64(0)
	if last.List.CameBy != nil {
		stay = *last.List.CameBy
	}
	switch {
	case request.Move > 0 && last.Kind() == listentry.MoveEnd && *last.List.LeftBy == request.Move:
		return n.counted(request, &at)
	case request.Move > 0 && stay > request.Move:
		return native.MoveEndResult{Status: native.MoveEndStatusLaterStay}
	case request.Entry == nil || *request.Entry != at:
		return native.MoveEndResult{Status: native.MoveEndStatusChanged, Newer: &at}
	case request.CountOnly:
		return n.counted(request, nil)
	}
	topics := last.List.Topics
	if topics == nil {
		topics = []string{}
	}
	move := request.Move
	at.LogSeq = n.append()
	n.entry(at.LogSeq, listentry.List{Topics: topics, Ended: "move", CameBy: last.List.CameBy, LeftBy: &move})
	n.ends++
	n.endedAt = n.clock.Now()
	return n.counted(request, &at)
}

func (n *nativeSide) counted(request native.MoveEndRequest, end *native.LogPlace) native.MoveEndResult {
	from := n.world.last
	if request.OldSideFrom != nil {
		from = request.OldSideFrom.LogSeq
	}
	left := n.left
	for _, seq := range n.unfinished(from) {
		if left.Messages++; left.OldestAt == 0 {
			left.OldestAt = uint64(n.stored[seq].UnixMilli())
		}
	}
	result := native.MoveEndResult{Status: native.MoveEndStatusEnded, End: end, Left: &left, WentTo: n.wentTo, Lost: n.lost}
	if request.CountOnly {
		result.Status, result.End, result.Lost = native.MoveEndStatusCounted, nil, nil
	}
	if !request.CountOnly && n.clock.Now().Sub(n.endedAt) < n.countsAfter {
		result.Left = &native.MoveEndLeft{}
	}
	return result
}

func (n *nativeSide) start() native.TransferStart {
	record := n.record()
	if record.Change == nil || record.Change.Start == nil {
		n.t.Fatalf("the record has no start:\n%s", n.raw)
	}
	return *record.Change.Start
}

func (n *nativeSide) unfinished(upTo uint64) []uint64 {
	var seqs []uint64
	for _, seq := range n.mine {
		if at := slices.Index(n.copies, seq); seq > stayStart && seq <= upTo && (at < 0 || at >= n.finished) && !n.elsewhere(seq) {
			seqs = append(seqs, seq)
		}
	}
	return seqs
}

func (n *nativeSide) requireNoMailLost() {
	n.t.Helper()
	start := n.start()
	missed := n.unfinished(start.Seq)
	isTold := start.Reason != "" || len(start.Lost) > 0
	handed := slices.ContainsFunc(n.entries, func(e sessionmove.ListEntry) bool { return e.Kind() == listentry.Handover })
	if back := start.Back; handed && back != nil && back.Left != nil {
		isTold = isTold || !back.Left.Known || back.Left.Messages >= uint64(len(missed))
	}
	if len(missed) > 0 && !isTold {
		n.t.Errorf("the session has not finished the messages %v, and the old side starts after %d without a word:\n%s", missed, start.Seq, n.raw)
	}
}

func (n *nativeSide) elsewhere(seq uint64) bool {
	var from uint64
	for _, e := range n.entries {
		switch {
		case e.Kind() == listentry.Handover:
			from = e.Seq
		case from > 0:
			if seq > from && seq < e.Seq {
				return true
			}
			from = 0
		}
	}
	return from > 0 && seq > from
}
