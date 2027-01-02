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
	closeGateSeams
	beforeClose func(room string)
	afterUse    func(room string)
	gatesMu     sync.Mutex
	gates       map[string]*closeGate
}

const wholeCloseGate = math.MaxInt64

type closeGate struct {
	*semaphore.Weighted
	holders   int
	fenceLoad bool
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
	if server != nil {
		server.CancelRoomCloseWaits = true
	}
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
			defer gate.Release(wholeCloseGate)
			if err := ctx.Err(); err != nil {
				return err
			}
			return try()
		}()
		if !errors.Is(err, websocket.ErrRoomInUse) {
			return err
		}
		wait = roomInUseBackoff.Next(wait)
		if err := roomwork.Wait(ctx, func() error { return clock.Real().Sleep(ctx, wait) }); err != nil {
			return err
		}
	}
}

func (r *roomServer) lockCloseGate(ctx context.Context, room string, gate *closeGate) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if gate.TryAcquire(wholeCloseGate) {
		return nil
	}
	r.closeGateSeams.onGateWait(room)
	return gate.acquire(ctx)
}

func (r *roomServer) closeHeld(room string, attempt func() error) error {
	if r.beforeClose != nil {
		r.beforeClose(room)
	}
	return r.closeGateSeams.afterClose(room, attempt())
}

func (r *roomServer) closeInstance(ctx context.Context, room string, target websocket.RoomHandle, held *websocket.RoomHold) (bool, error) {
	gate := r.acquireGate(room)
	defer r.releaseGate(room, gate)
	if err := r.lockCloseGate(ctx, room, gate); err != nil {
		return false, err
	}
	defer gate.Release(wholeCloseGate)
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

func (r *roomServer) retireInstance(ctx context.Context, room string, target websocket.RoomHandle, held *websocket.RoomHold, tryGate bool, unadopted func() bool) (bool, error) {
	gate := r.acquireGate(room)
	defer r.releaseGate(room, gate)
	if !tryGate {
		if err := r.lockCloseGate(ctx, room, gate); err != nil {
			return false, err
		}
	} else if !gate.TryAcquire(wholeCloseGate) {
		return false, nil
	}
	defer gate.Release(wholeCloseGate)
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
