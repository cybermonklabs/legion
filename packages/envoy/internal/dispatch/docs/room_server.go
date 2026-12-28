package docs

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

type roomServer struct {
	*websocket.Server
	beforeClose       func(room string)
	afterClose        func(room string)
	awaitingCloseGate func(room string)
	gatesMu           sync.Mutex
	gates             map[string]*closeGate
}

type closeGate struct {
	sem       *semaphore.Weighted
	holders   int
	fenceLoad bool
}

func (g *closeGate) LockContext(ctx context.Context) error { return g.sem.Acquire(ctx, math.MaxInt64) }
func (g *closeGate) TryLock() bool                         { return g.sem.TryAcquire(math.MaxInt64) }
func (g *closeGate) Unlock()                               { g.sem.Release(math.MaxInt64) }
func (g *closeGate) TryRLock() bool                        { return g.sem.TryAcquire(1) }
func (g *closeGate) RUnlock()                              { g.sem.Release(1) }

func newRoomServer(server *websocket.Server) *roomServer {
	if server != nil {
		server.CancelRoomCloseWaits = true
	}
	return &roomServer{Server: server, gates: make(map[string]*closeGate)}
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
		if err := r.lockCloseGate(ctx, room, gate); err != nil {
			return err
		}
		err := func() error {
			defer gate.Unlock()
			if err := ctx.Err(); err != nil {
				return err
			}
			return try()
		}()
		if !errors.Is(err, websocket.ErrRoomInUse) {
			return err
		}
		wait = roomInUseBackoff.Next(wait)
		if err := clock.Real().Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (r *roomServer) lockCloseGate(ctx context.Context, room string, gate *closeGate) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if gate.TryLock() {
		return nil
	}
	if r.awaitingCloseGate != nil {
		r.awaitingCloseGate(room)
	}
	return gate.LockContext(ctx)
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

func (r *roomServer) closeInstance(ctx context.Context, room string, target websocket.RoomHandle, held *websocket.RoomHold) (bool, error) {
	gate := r.acquireGate(room)
	defer r.releaseGate(room, gate)
	if err := r.lockCloseGate(ctx, room, gate); err != nil {
		return false, err
	}
	defer gate.Unlock()
	if r.LookupRoom(room) != target {
		return false, nil
	}
	return r.closeWithin(ctx, room, target, held)
}

func (r *roomServer) closeWithin(ctx context.Context, room string, target websocket.RoomHandle, held *websocket.RoomHold) (bool, error) {
	if err := r.closeHeld(room, func() error { return held.Close(true) }); err != nil {
		if errors.Is(err, websocket.ErrRoomNotFound) {
			return false, nil
		}
		return ctx.Err() != nil && r.LookupRoom(room) != target, err
	}
	return true, nil
}

func (r *roomServer) retireInstance(ctx context.Context, room string, target websocket.RoomHandle, held *websocket.RoomHold, unadopted func() bool) (bool, error) {
	gate := r.acquireGate(room)
	defer r.releaseGate(room, gate)
	if err := r.lockCloseGate(ctx, room, gate); err != nil {
		return false, err
	}
	defer gate.Unlock()
	if r.LookupRoom(room) != target || !unadopted() {
		return false, nil
	}
	err := held.Close(false)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, websocket.ErrRoomHasPeers), errors.Is(err, websocket.ErrRoomInUse), errors.Is(err, websocket.ErrRoomNotFound):
		return false, nil
	}
	return false, err
}

func (r *roomServer) closeOwned(ctx context.Context, room string, target websocket.RoomHandle, owns func() bool, after func(error) error) error {
	return r.closeWhenFree(ctx, room, func() error {
		fenced := target != (websocket.RoomHandle{}) && r.LookupRoom(room) == target
		if fenced {
			r.fenceRoomLoad(room, true)
		}
		unfence := func() {
			if fenced {
				r.fenceRoomLoad(room, false)
				fenced = false
			}
		}
		defer unfence()
		if !owns() {
			return nil
		}
		err := websocket.ErrRoomNotFound
		if fenced && r.LookupRoom(room) == target {
			err = r.closeHeld(room, func() error {
				unfence()
				return target.Close(ctx, true)
			})
		}
		unfence()
		if ctx.Err() != nil && r.LookupRoom(room) != target {
			err = nil
		}
		if errors.Is(err, websocket.ErrRoomInUse) {
			return err
		}
		return after(err)
	})
}

func (r *roomServer) holdOpen(room string, doc *crdt.Doc) (release func(), open bool) {
	gate := r.acquireGate(room)
	if !gate.TryRLock() {
		r.releaseGate(room, gate)
		return nil, false
	}
	release = func() {
		gate.RUnlock()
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
		gate = &closeGate{sem: semaphore.NewWeighted(math.MaxInt64)}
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

func (r *roomServer) fenceRoomLoad(room string, fenced bool) {
	r.gatesMu.Lock()
	defer r.gatesMu.Unlock()
	r.gates[room].fenceLoad = fenced
}

func (r *roomServer) roomLoadFenced(room string) bool {
	r.gatesMu.Lock()
	defer r.gatesMu.Unlock()
	gate := r.gates[room]
	return gate != nil && gate.fenceLoad
}
