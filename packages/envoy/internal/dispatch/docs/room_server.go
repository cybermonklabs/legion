package docs

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

type roomServer struct {
	*websocket.Server
	beforeClose       func(room string)
	afterClose        func(room string)
	afterUse          func(room string)
	awaitingCloseGate func(room string)
	gatesMu           sync.Mutex
	gates             map[string]*closeGate
}

const wholeCloseGate = math.MaxInt64

type closeGate struct {
	*semaphore.Weighted
	holders int
}

func (g *closeGate) acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g.TryAcquire(wholeCloseGate) {
		return nil
	}
	return roomwork.Wait(ctx, func() error { return g.Acquire(ctx, wholeCloseGate) })
}

func newRoomServer(server *websocket.Server) *roomServer {
	return &roomServer{Server: server, gates: make(map[string]*closeGate)}
}

// Apply, like Inject, keeps the room open until it returns. A close for the limit that meets it
// gives way, so the limit is checked again then.
func (r *roomServer) Apply(ctx context.Context, room string, fn func(doc *crdt.Doc, transact func(func(*crdt.Transaction)))) error {
	defer r.used(room)
	return r.Server.Apply(ctx, room, fn)
}

func (r *roomServer) Inject(ctx context.Context, in cluster.Inbound) error {
	defer r.used(in.Room)
	return r.Server.Inject(ctx, in)
}

func (r *roomServer) used(room string) {
	if r.afterUse != nil {
		r.afterUse(room)
	}
}

func (r *roomServer) CloseRoom(room string, force bool) error {
	return r.closeRoom(context.Background(), room, force)
}

func (r *roomServer) closeRoom(ctx context.Context, room string, force bool) error {
	return r.closeWhenFree(ctx, room, func() error {
		return r.closeHeld(room, func() error { return r.Server.CloseRoomContext(ctx, room, force) })
	})
}

const (
	roomInUseFirstWait   = time.Millisecond
	roomInUseLongestWait = 50 * time.Millisecond
)

var roomInUseBackoff = retry.Backoff{Base: roomInUseFirstWait, Cap: roomInUseLongestWait}

func (r *roomServer) closeWhenFree(ctx context.Context, room string, try func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	gate := r.acquireGate(room)
	defer r.releaseGate(room, gate)
	var wait time.Duration
	for {
		if !gate.TryAcquire(wholeCloseGate) {
			if r.awaitingCloseGate != nil {
				r.awaitingCloseGate(room)
			}
			if err := gate.acquire(ctx); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			gate.Release(wholeCloseGate)
			return err
		}
		err := try()
		gate.Release(wholeCloseGate)
		if !errors.Is(err, websocket.ErrRoomInUse) {
			return err
		}
		wait = roomInUseBackoff.Next(wait)
		if err := roomwork.Wait(ctx, func() error { return clock.Real().Sleep(ctx, wait) }); err != nil {
			return err
		}
	}
}

func (r *roomServer) closeHeld(room string, attempt func() error) error {
	if r.beforeClose != nil {
		r.beforeClose(room)
	}
	err := attempt()
	if err == nil && r.afterClose != nil {
		r.afterClose(room)
	}
	return err
}

func (r *roomServer) closeInstance(ctx context.Context, room string, doc *crdt.Doc) (bool, error) {
	gate := r.acquireGate(room)
	defer r.releaseGate(room, gate)
	if err := gate.acquire(ctx); err != nil {
		return false, err
	}
	defer gate.Release(wholeCloseGate)
	if r.GetDoc(room) != doc {
		return false, nil
	}
	return r.closeWithin(room, doc)
}

func (r *roomServer) closeWithin(room string, doc *crdt.Doc) (bool, error) {
	err := r.closeHeld(room, func() error { return r.Server.CloseRoomWithin(room, doc, true) })
	if errors.Is(err, websocket.ErrRoomNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (r *roomServer) retireInstance(ctx context.Context, room string, doc *crdt.Doc, tryGate bool, unadopted func() bool) (bool, error) {
	gate := r.acquireGate(room)
	defer r.releaseGate(room, gate)
	if !tryGate {
		if err := gate.acquire(ctx); err != nil {
			return false, err
		}
	} else if !gate.TryAcquire(wholeCloseGate) {
		return false, nil
	}
	defer gate.Release(wholeCloseGate)
	if r.GetDoc(room) != doc || !unadopted() {
		return false, nil
	}
	err := r.Server.CloseRoomWithin(room, doc, false)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, websocket.ErrRoomHasPeers), errors.Is(err, websocket.ErrRoomInUse), errors.Is(err, websocket.ErrRoomNotFound):
		return false, nil
	}
	return false, err
}

func (r *roomServer) closeOwned(room string, owns func() bool, after func(error) error) error {
	return r.closeWhenFree(context.Background(), room, func() error {
		if !owns() {
			return nil
		}
		err := r.closeHeld(room, func() error { return r.Server.CloseRoom(room, true) })
		if errors.Is(err, websocket.ErrRoomInUse) {
			return err
		}
		return after(err)
	})
}

func (r *roomServer) holdOpen(room string, doc *crdt.Doc) (release func(), open bool) {
	gate := r.acquireGate(room)
	if !gate.TryAcquire(1) {
		r.releaseGate(room, gate)
		return nil, false
	}
	release = func() {
		gate.Release(1)
		r.releaseGate(room, gate)
	}
	if r.GetDoc(room) != doc {
		release()
		return nil, false
	}
	return release, true
}

func (r *roomServer) acquireGate(room string) *closeGate {
	r.gatesMu.Lock()
	defer r.gatesMu.Unlock()
	gate := r.gates[room]
	if gate == nil {
		gate = &closeGate{Weighted: semaphore.NewWeighted(wholeCloseGate)}
		r.gates[room] = gate
	}
	gate.holders++
	return gate
}

func (r *roomServer) releaseGate(room string, gate *closeGate) {
	r.gatesMu.Lock()
	defer r.gatesMu.Unlock()
	gate.holders--
	if gate.holders == 0 {
		delete(r.gates, room)
	}
}
