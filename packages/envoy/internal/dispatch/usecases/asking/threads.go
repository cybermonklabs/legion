package asking

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Held queues the refusal of the issue or the document that a request names, where it is not there or
// its caller may not see it. seen is given what the caller may see by the same snapshot.
type Held func(b *store.ReadBatch, seen func(model.Viewer)) error

// Check refuses what held refuses, in a round trip of its own, for a request that has another rule to
// check before it reads the asks.
func (a *Asks) Check(ctx context.Context, held Held) error {
	alone := &store.ReadBatch{}
	if err := held(alone, func(model.Viewer) {}); err != nil {
		return err
	}
	return a.Reads.Send(ctx, alone)
}

// Showing is what a request reads of asks beside what each holds.
type Showing struct {
	// Held queues the refusal that the request reads before the asks in the same round trip. Its error
	// wins over theirs. It may be nil.
	Held Held
	AsOf *time.Time
	// Beside queues what else the request reads of the asks that were found. It may be nil.
	Beside func(b *store.ReadBatch, answer *asks.Answer)
	// Threads asks for what followed each ask, and Answers for every answer that it was given.
	Threads, Answers bool
	// MovedTo, where set, asks for the address of the item that each ask became where its kind changed
	// and its reader, who sees the projects it holds, may see that item (refs.QueueItemMovedTo).
	MovedTo *model.Viewer
	// AskAt and ThreadAt are the JSON pointers of each ask and of its thread in the answer, by the
	// number of the ask, for a read at a past time: what no record gives then is left out there, with
	// its trees where Trees is set.
	AskAt, ThreadAt func(index int) string
	Trees           bool
	// WithoutRoutes leaves the routes of the threads out. Snapshot tells its read so.
	WithoutRoutes bool
}

// Shown are the asks of a case. Where Showing.Held judged the request now, Viewer is what it judged by.
type Shown struct {
	asks.Answer
	// Threads is nil where the request asked for none, and can be nil where no ask was found.
	Threads *Threads
	// UndatedBlocks are the asks whose anchor names no block and no record says that of it.
	UndatedBlocks map[string]bool
	// MovedTo is, by the id of each ask whose kind changed, the address of the item it became, where
	// the request asked for it.
	MovedTo map[string]string
}

// Show reads the asks of a case for reader, in tx, which writes nothing, or outside a transaction
// where tx is nil: a list is then of one snapshot (asks.Reads.OverSnapshot). However many asks there
// are, each stage is one round trip: their rows, what hangs on them, and what else the replies to them
// show.
func (a *Asks) Show(ctx context.Context, tx store.Tx, reader asks.Reader, c asks.Case, show Showing) (Shown, error) {
	if tx != nil {
		return a.show(ctx, a.Reads.InRead(tx), reader, c, show)
	}
	if show.Held != nil {
		c = c.Judged()
	}
	var shown Shown
	err := againWithoutRefusedRoutes(func(withoutRoutes bool) error {
		show.WithoutRoutes = withoutRoutes
		return a.Reads.OverSnapshot(ctx, c, show.Threads, func(reads *asks.Reads) (err error) {
			shown, err = a.show(ctx, reads, reader, c, show)
			return err
		})
	})
	if shown.Threads.endedTransaction() {
		err = nil
	}
	return shown, err
}

func (a *Asks) show(ctx context.Context, reads *asks.Reads, reader asks.Reader, c asks.Case, show Showing) (Shown, error) {
	first := &store.ReadBatch{}
	if show.AsOf != nil {
		queueAsOf(ctx, first, show.AsOf)
	}
	var seen *model.Viewer
	if show.Held != nil {
		if err := show.Held(first, func(viewer model.Viewer) { seen = &viewer }); err != nil {
			return Shown{}, err
		}
	}
	shown := Shown{UndatedBlocks: map[string]bool{}}
	leaveOut := func(model.Ask, string) bool { return false }
	var movedIDs, moved []string
	var movedErr error
	var err error
	shown.Answer, err = reads.ReadWith(ctx, first, reader, c, func(b *store.ReadBatch, answer *asks.Answer, ids []string) {
		if show.Threads {
			shown.Threads = &Threads{
				ids: ids, histories: reads.QueueHistoriesUnchecked(ctx, b, ids, show.Answers), Replies: a.Server.QueueReplies(b, ids),
			}
		}
		if show.AskAt != nil {
			leaveOut = reads.QueueLeaveOut(ctx, b, ids, show.Trees)
		}
		if show.MovedTo != nil {
			who := reader.Who
			who.Viewer = show.MovedTo
			movedIDs, moved = ids, make([]string, len(ids))
			for index, id := range ids {
				if movedErr = refs.QueueItemMovedTo(b, who, graphstore.KindAsk, id, &moved[index]); movedErr != nil {
					break
				}
			}
		}
		if show.Beside != nil {
			show.Beside(b, answer)
		}
	})
	if err == nil {
		err = movedErr
	}
	if err != nil {
		return Shown{}, err
	}
	for index, id := range movedIDs {
		if moved[index] != "" {
			if shown.MovedTo == nil {
				shown.MovedTo = map[string]string{}
			}
			shown.MovedTo[id] = moved[index]
		}
	}
	viewer := shown.Viewer
	if viewer == nil {
		viewer = seen
	}
	shown.Viewer = viewer
	if viewer != nil {
		access.KeepReader(ctx, *viewer)
	}
	if show.AskAt != nil {
		for index, ask := range shown.Asks {
			shown.UndatedBlocks[ask.ID] = leaveOut(ask.Wire(), show.AskAt(index))
		}
	}
	if shown.Threads != nil {
		err = a.completeThreads(ctx, reads.Tx(), Completing{Who: reader.Who, Viewer: viewer, OfOne: c.IsOne(), Trees: show.Trees}, shown.Threads, show)
	}
	return shown, err
}

func queueAsOf(ctx context.Context, first *store.ReadBatch, at *time.Time) {
	if cut, past := asof.CutFrom(ctx); past {
		*at = cut.Time()
		return
	}
	asks.QueueSnapshotTime(first, at)
}

// Thread is what followed an ask: its history and the replies to it.
type Thread struct {
	asks.History
	Replies []model.Comment
}

// Threads are what followed each of several asks.
type Threads struct {
	Replies   *Replies
	ids       []string
	histories func() map[string]*asks.History
	of        map[string]*asks.History
	routes    Routes
}

// Of is what followed the ask with the id.
func (t *Threads) Of(id string) Thread {
	thread := Thread{Replies: t.Replies.Of(id)}
	if history := t.of[id]; history != nil {
		thread.History = *history
	}
	return thread
}

// GiveReach gives the reach of a thread who holds the role of its route now. It can ask the listener,
// so no transaction is open by then.
func (t *Threads) GiveReach(ctx context.Context, reach *displaymodel.AskReach) {
	if t.routes != nil && reach.Route != nil {
		t.routes.GiveReach(ctx, reach)
	}
}

// endedTransaction says that the look-up of the routes failed and ended the read's transaction with
// it. All else was read by then, so the read stands although the transaction cannot commit.
func (t *Threads) endedTransaction() bool {
	return t != nil && t.routes != nil && t.routes.Failed()
}

// Routes knows who holds the roles that issues are routed to.
type Routes interface {
	// Failed says that the look-up failed. GiveReach then says that nobody knows.
	Failed() bool
	GiveReach(ctx context.Context, reach *displaymodel.AskReach)
}

// Replies are the replies to several asks: those to one ask stand together, the oldest first.
type Replies struct {
	All []model.Comment
	// Spans holds where in All the replies to an ask start and end, for each ask that has one.
	Spans map[string][2]int
}

// Of are the replies to the ask with the id.
func (r *Replies) Of(id string) []model.Comment {
	span, held := r.Spans[id]
	if !held {
		return []model.Comment{}
	}
	return r.All[span[0]:span[1]:span[1]]
}

// RoutesRefused is a look-up of the routes that PostgreSQL does not prepare. None of its round trip
// ran then, and a transaction that it was sent in has ended.
type RoutesRefused struct{ Err error }

func (e *RoutesRefused) Error() string { return e.Err.Error() }

func (e *RoutesRefused) Unwrap() error { return e.Err }

func againWithoutRefusedRoutes(read func(withoutRoutes bool) error) error {
	err := read(false)
	if _, refused := errors.AsType[*RoutesRefused](err); !refused {
		return err
	}
	return read(true)
}

// Snapshot runs read, which shows asks in tx, over one snapshot of the database. Where PostgreSQL
// does not prepare the look-up of the routes, read runs again over a new snapshot without them, so
// that all it answers is of one time.
func (a *Asks) Snapshot(ctx context.Context, read func(tx store.Tx, withoutRoutes bool) (Shown, error)) (Shown, error) {
	var shown Shown
	err := againWithoutRefusedRoutes(func(withoutRoutes bool) error {
		return a.Reads.Snapshot(ctx, func(tx store.Tx) error {
			var err error
			shown, err = read(tx, withoutRoutes)
			return err
		})
	})
	if shown.Threads.endedTransaction() {
		err = nil
	}
	return shown, err
}

// Completing says how the replies to asks are completed.
type Completing struct {
	Who model.Actor
	// Viewer, where it is not nil, is the access that chose the asks, or that the request was judged
	// by beside them. The replies are shown by it, and otherwise by what the request read of its caller.
	Viewer *model.Viewer
	// OfOne says that the replies are those to one ask. Then nothing is read where there is none. A
	// list reads all the same, so that what it sends does not follow from what it holds.
	OfOne bool
	// Routed are the routes of the asks' issues whose holders the Routes of the answer know.
	Routed []string
	// At is the JSON pointer of each reply, by its number in Replies.All, for a read at a past time.
	At    func(index int) string
	Trees bool
}

func (a *Asks) completeThreads(ctx context.Context, tx store.Tx, completing Completing, threads *Threads, show Showing) (err error) {
	threads.of = threads.histories()
	followers := make([]*[]model.AskFollower, 0, len(threads.of))
	for _, history := range threads.of {
		followers = append(followers, &history.Followers)
	}
	if err := a.Server.LeaveOutHiddenFollowers(ctx, tx, completing.Viewer, followers...); err != nil {
		return err
	}
	completing.At = func(int) string { return "" }
	var routed []string
	if _, past := asof.CutFrom(ctx); past && show.ThreadAt != nil {
		places := make([]string, len(threads.Replies.All))
		for index, id := range threads.ids {
			thread := show.ThreadAt(index)
			asof.LeaveOutReach(ctx, threads.of[id].Route, thread)
			reply, span := asof.ElementsOf(thread+"/replies"), threads.Replies.Spans[id]
			for number := span[0]; number < span[1]; number++ {
				places[number] = reply(number - span[0])
			}
		}
		completing.At = func(index int) string { return places[index] }
	} else if !past {
		for _, history := range threads.of {
			if history.Route != nil {
				routed = append(routed, *history.Route)
			}
		}
	}
	complete := func(withoutRoutes bool) error {
		if completing.Routed = routed; withoutRoutes {
			completing.Routed = nil
		}
		threads.routes, err = a.Server.CompleteReplies(ctx, tx, threads.Replies, completing)
		return err
	}
	if tx != nil {
		return complete(show.WithoutRoutes)
	}
	return againWithoutRefusedRoutes(complete)
}

// PositionOf is docs.PositionOf for the anchor of an ask.
func (a *Asks) PositionOf(ctx context.Context, anchor *model.Anchor, place string, undated bool) (model.AnchorPosition, error) {
	return docs.PositionOf(ctx, a.Docs, anchor, place, undated)
}
