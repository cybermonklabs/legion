package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

// liveReaderKey tells the readers of a live view apart: empty for one who sees every row, else what the reader sees and
// the credential it reads with. Two credentials of one person can see the same now and differ after the next grant.
func liveReaderKey(reader model.Actor) string {
	if reader.Viewer == nil {
		return ""
	}
	key := socketViewerKey(*reader.Viewer)
	if key == "" {
		return ""
	}
	return key + access.CallerKey(reader)
}

func socketViewerKey(viewer model.Viewer) string {
	if access.SeesEveryRow(viewer) {
		return ""
	}
	encoded, _ := json.Marshal(viewer)
	return string(encoded)
}

// missedAccessChange reports whether a page on a view that people share may see less than the one it was just read for,
// though no notice has told it. It then ends the access epoch as that notice would, so each page is given a view of its
// own before it is sent anything more. While nothing is restricted it sends no statement.
func (h *deliveryHub) missedAccessChange(ctx context.Context, view *deliveryView, spec deliveryLiveSpec) (bool, error) {
	if h.server.nothingRestricted() {
		return false, nil
	}
	h.mu.Lock()
	callers := make([]model.Actor, 0, len(view.subs))
	for sub := range view.subs {
		// A socket reads its caller again before it writes a frame of an ended epoch.
		if sub.caller.Credential != nil && !epochEnded(sub.readerEpoch) {
			callers = append(callers, sub.caller)
		}
	}
	h.mu.Unlock()
	for _, caller := range callers {
		viewer, err := h.server.readSocketViewer(ctx, caller)
		if err != nil {
			return false, fmt.Errorf("read what a shared view's subscriber sees: %w", err)
		}
		if !spec.answers(caller, viewer) {
			h.server.socketAccess.Invalidate()
			return true, nil
		}
	}
	return false, nil
}

// readCallerAgainLocked has the worker read each subscriber of caller again, as after a notice of an access change. A view
// that was read for caller found such a change before its notice, and each of these subscribers has it too.
func (g *hubGeneration) readCallerAgainLocked(caller model.Actor) {
	key := access.CallerKey(caller)
	for _, subs := range g.conns {
		for _, sub := range subs {
			if sub.caller.Credential != nil && access.CallerKey(sub.caller) == key {
				sub.readerEpoch = endedEpoch
			}
		}
	}
	signal(g.wakeWork)
}

func (h *deliveryHub) refreshSocketReaders(g *hubGeneration, kept map[*deliverySub]struct{}) {
	epoch := h.server.socketAccess.Epoch()
	now := h.clock.Now()
	h.mu.Lock()
	maps.DeleteFunc(kept, func(sub *deliverySub, _ struct{}) bool { return g.conns[sub.conn][sub.id] != sub })
	var pending []*deliverySub
	for _, subs := range g.conns {
		for _, sub := range subs {
			if sub.caller.Credential != nil && sub.readerEpoch != epoch && !sub.rereadAt.After(now) {
				pending = append(pending, sub)
			}
		}
	}
	h.mu.Unlock()
	for _, sub := range pending {
		check, cancel := h.server.socketReadContext(g.readContext())
		viewer, unread, err := h.server.socketViewer(check, sub.caller, epoch)
		cancel()
		if err != nil {
			h.mu.Lock()
			sub.rereadAt = h.clock.Now().Add(deliveryLiveRetry)
			if g.ctx.Err() == nil && g.conns[sub.conn][sub.id] == sub {
				sub.tellUnreadLocked()
			}
			h.mu.Unlock()
			continue
		}
		if epochEnded(epoch) {
			return
		}
		h.mu.Lock()
		sub.rereadAt = time.Time{}
		if unread {
			sub.keptEpoch = epoch
			h.mu.Unlock()
			kept[sub] = struct{}{}
			continue
		}
		if g.conns[sub.conn][sub.id] != sub {
			h.mu.Unlock()
			continue
		}
		_, wasKept := kept[sub]
		delete(kept, sub)
		// Row security hides the rows of a project that the list lacks, so a body made from the older list is short.
		relisted := wasKept && !slices.Equal(sub.caller.Viewer.Sees, viewer.Sees)
		reader := sub.caller
		reader.Viewer = &viewer
		spec := sub.view.spec
		if spec.classes().reads == viewReadsDelivery && viewer.Restricted {
			sub.conn.Send(liveRefusal(sub.id, apicode.RestrictedMember.V1Name(), restrictedDeliveryViewMessage))
			h.dropLocked(sub.conn, sub.id)
			h.mu.Unlock()
			continue
		}
		if spec.kind == legionBoardView {
			spec.key, spec.visible = legionBoardView+"|"+spec.project+"|", nil
			if refusal := spec.seenBy(viewer.Sees); refusal != nil {
				sub.conn.Send(liveRefusal(sub.id, apicode.ProjectNotFound.V1Name(), "project not found"))
				h.dropLocked(sub.conn, sub.id)
				h.mu.Unlock()
				continue
			}
		}
		spec.forReader(reader, epoch)
		sub.caller, sub.readerEpoch = reader, epoch
		if spec.key == sub.view.spec.key {
			switch {
			case relisted:
				h.markDirtyLocked(g, sub.view, h.clock.Now(), deliveryCauseSubscribe)
			case sub.needsSnapshot || sub.view.staleEpoch():
				h.answerOwedLocked(g, sub)
			}
			h.mu.Unlock()
			continue
		}
		g.leaveLocked(sub)
		view := g.views[spec.key]
		if view == nil {
			view = &deliveryView{spec: spec, subs: map[*deliverySub]struct{}{}}
			g.views[spec.key] = view
		}
		sub.view = view
		view.subs[sub] = struct{}{}
		// A verdict goes to the whole connection and stands in no delta, so a page of any kind would keep the one that it
		// was sent under its earlier access.
		sub.needsVerdict = true
		h.answerOwedLocked(g, sub)
		h.mu.Unlock()
	}
}

// proveBodies moves a scoped body that was made for an ended epoch to the present one where each input that it was made
// from is still the same, and has it made again where one is not. One read serves every view. While that read fails,
// such a body goes to nobody before the next try, and the hub goes on with each view that is dirty.
func (h *deliveryHub) proveBodies(g *hubGeneration) {
	h.mu.Lock()
	if g.proveAt.After(h.clock.Now()) {
		h.mu.Unlock()
		return
	}
	g.proveAt = time.Time{}
	unproven := map[*deliveryView]<-chan struct{}{}
	sessions, pulls, repositories := map[string]string{}, map[string]string{}, map[string]string{}
	for _, view := range g.views {
		if view.body == nil || view.dirty || !view.staleEpoch() {
			continue
		}
		if reader := view.presentReader(); reader != nil && !epochEnded(reader.readerEpoch) {
			unproven[view] = reader.readerEpoch
			maps.Copy(sessions, view.inputs.sessions)
			maps.Copy(pulls, view.inputs.pulls)
			maps.Copy(repositories, view.inputs.repositories)
		}
	}
	h.mu.Unlock()
	if len(unproven) == 0 {
		return
	}
	check, cancel := h.server.socketReadContext(g.readContext())
	inputs, err := readDeliveryInputs(check, h.server.deps.Store.Pool, deliveryInputNames{
		sessions: slices.Collect(maps.Keys(sessions)), pulls: slices.Collect(maps.Keys(pulls)), readers: slices.Collect(maps.Keys(repositories)),
	})
	cancel()
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live inputs could not be read; retrying", "views", len(unproven), "error", err)
		}
		g.proveAt = h.clock.Now().Add(deliveryLiveRetry)
		return
	}
	for view, epoch := range unproven {
		if view.dirty {
			continue
		}
		if !view.inputs.sameIn(inputs) {
			h.markDirtyLocked(g, view, h.clock.Now(), deliveryCauseSubscribe)
			continue
		}
		view.bodyEpoch = epoch
		for sub := range view.subs {
			if !epochEnded(sub.readerEpoch) {
				h.answerLocked(g, sub)
			}
		}
	}
}

type queuedDeliveryFrame struct {
	wire               any
	epoch              <-chan struct{}
	viewer             string
	sub                string
	hub                *deliveryHub
	snapshot           bool
	deliveryBody       bool
	deliverySnapshot   bool
	verdictOnSubscribe bool
}

func (h *deliveryHub) sendForViewer(sub *deliverySub, frame any) bool {
	return h.sendFreshnessForViewer(sub, frame, false)
}

func (h *deliveryHub) sendFreshnessForViewer(sub *deliverySub, frame any, verdictOnSubscribe bool) bool {
	if socket, ok := sub.conn.(*liveSocket); ok {
		viewer := ""
		if sub.view.spec.reader != nil {
			viewer = liveReaderKey(*sub.view.spec.reader)
		}
		_, freshness := frame.(DeliveryLiveFreshness)
		isDelivery := sub.view.spec.classes().reads == viewReadsDelivery
		epoch := sub.readerEpoch
		if !freshness && isDelivery && sub.view.bodyEpoch != nil {
			epoch = sub.view.bodyEpoch
		}
		_, snapshot := frame.(DeliveryLiveSnapshot)
		if snapshot {
			sub.snapshotEpoch = epoch
		}
		return socket.Send(queuedDeliveryFrame{
			wire:               frame,
			epoch:              epoch,
			viewer:             viewer,
			sub:                sub.id,
			hub:                h,
			snapshot:           snapshot,
			deliveryBody:       !freshness && isDelivery,
			deliverySnapshot:   snapshot && isDelivery,
			verdictOnSubscribe: verdictOnSubscribe,
		})
	}
	return sub.conn.Send(frame)
}

func (h *deliveryHub) answerOwedLocked(g *hubGeneration, sub *deliverySub) {
	view := sub.view
	switch {
	case view.computing:
	case view.body == nil || view.dirty:
		h.markDirtyLocked(g, view, h.clock.Now(), deliveryCauseSubscribe)
	case view.staleEpoch():
		signal(g.wakeWork)
	default:
		h.answerLocked(g, sub)
	}
}

// resendSnapshot answers a frame that the socket threw away, from the view's body once that is proven for the present
// epoch. A snapshot sent under an access that still lasts is behind that frame in the queue, and the socket writes it.
// A reader whose own access has ended is answered when the worker has read it again.
func (h *deliveryHub) resendSnapshot(socket *liveSocket, id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.generation
	if g == nil {
		return
	}
	sub := g.conns[socket][id]
	if sub == nil || sub.snapshotEpoch != nil && !epochEnded(sub.snapshotEpoch) {
		return
	}
	sub.needsSnapshot, sub.needsVerdict = true, true
	if epochEnded(sub.readerEpoch) {
		signal(g.wakeWork)
		return
	}
	h.answerOwedLocked(g, sub)
}

func (socket *liveSocket) writeDeliveryFrame(ctx context.Context, frame queuedDeliveryFrame) bool {
	_, freshness := frame.wire.(DeliveryLiveFreshness)
	discarding := socket.deliveryDiscard[frame.sub]
	if discarding && !freshness && !frame.snapshot {
		frame.hub.resendSnapshot(socket, frame.sub)
		return true
	}
	if (!freshness || frame.viewer == "") && !epochEnded(frame.epoch) && (!discarding || frame.snapshot) {
		delete(socket.deliveryDiscard, frame.sub)
		if frame.deliverySnapshot && frame.viewer != "" {
			socket.noteSnapshotFreshness(frame)
		}
		return socket.writeFrame(ctx, frame.wire)
	}
	server := frame.hub.server
	if server.nothingRestricted() {
		return socket.writeOpenDeliveryFrame(ctx, frame)
	}
	check, cancel := server.socketReadContext(poolguard.ForConcurrentWorker(ctx))
	defer cancel()
	for {
		reader, epoch, err := server.liveSocketReader(check, socket)
		if err != nil || reader.Viewer == nil {
			return socket.writeUnreadDeliveryFrame(ctx, frame)
		}
		if freshness && reader.Viewer.Restricted {
			return true
		}
		newKey := liveReaderKey(reader)
		if !freshness && (epochEnded(epoch) || newKey != frame.viewer || (frame.deliveryBody && newKey != "" && epochEnded(frame.epoch))) {
			if epoch == frame.epoch && !epochEnded(epoch) {
				// The hub has read a change of access that no notice told. This socket would refuse each frame made for the
				// present access until one did, and the hub counts those frames as sent.
				server.socketAccess.Invalidate()
			}
			if socket.deliveryDiscard == nil {
				socket.deliveryDiscard = map[string]bool{}
			}
			socket.deliveryDiscard[frame.sub] = true
			frame.hub.resendSnapshot(socket, frame.sub)
			return true
		}
		projected, err := server.projectDeliveryFrame(server.requestContext(socketReaderContext(check, reader)), frame)
		if err != nil {
			return socket.writeUnreadDeliveryFrame(ctx, frame)
		}
		if epochEnded(epoch) {
			if check.Err() != nil {
				return socket.writeUnreadDeliveryFrame(ctx, frame)
			}
			continue
		}
		if fresh, ok := projected.(DeliveryLiveFreshness); ok {
			if newKey == "" {
				socket.deliveryFreshnessSent = nil
			} else {
				verdict := deliveryFreshnessVerdict{
					lastError:   fresh.Freshness.LastError,
					stale:       fresh.Stale,
					unfetchable: fresh.Freshness.UnfetchableCount,
				}
				if !frame.verdictOnSubscribe && socket.deliveryFreshnessSent != nil && freshnessVerdictEqual(*socket.deliveryFreshnessSent, verdict) {
					return true
				}
				socket.deliveryFreshnessSent = &verdict
			}
		}
		if !freshness {
			delete(socket.deliveryDiscard, frame.sub)
			if frame.deliverySnapshot && newKey != "" {
				socket.noteSnapshotFreshness(frame)
			}
		}
		return socket.writeFrame(ctx, projected)
	}
}

func (socket *liveSocket) writeUnreadDeliveryFrame(ctx context.Context, frame queuedDeliveryFrame) bool {
	if frame.hub.server.nothingRestricted() {
		return socket.writeOpenDeliveryFrame(ctx, frame)
	}
	socket.close(gws.CloseTryAgainLater, "")
	return false
}

func (socket *liveSocket) writeOpenDeliveryFrame(ctx context.Context, frame queuedDeliveryFrame) bool {
	if _, freshness := frame.wire.(DeliveryLiveFreshness); !freshness {
		delete(socket.deliveryDiscard, frame.sub)
	}
	// The page now holds this frame's freshness, so the next one projected for it differs from what was last sent.
	socket.deliveryFreshnessSent = nil
	return socket.writeFrame(ctx, frame.wire)
}

func (socket *liveSocket) noteSnapshotFreshness(frame queuedDeliveryFrame) {
	if socket.deliveryFreshnessSent != nil {
		return
	}
	snap, ok := frame.wire.(DeliveryLiveSnapshot)
	if !ok {
		return
	}
	var decoded struct {
		Freshness delivery.DeliveryFreshnessView `json:"freshness"`
	}
	if err := json.Unmarshal(snap.Body, &decoded); err != nil {
		return
	}
	verdict := verdictForFreshness(decoded.Freshness, frame.hub.clock.Now())
	socket.deliveryFreshnessSent = &verdict
}

func (s *server) projectDeliveryFrame(ctx context.Context, frame queuedDeliveryFrame) (any, error) {
	fresh, ok := frame.wire.(DeliveryLiveFreshness)
	if !ok {
		return frame.wire, nil
	}
	viewer, err := s.currentViewer(ctx)
	if err != nil {
		return nil, err
	}
	if access.SeesEveryRow(viewer) {
		return frame.wire, nil
	}
	if err := s.projectDeliveryFreshness(ctx, &fresh.Freshness); err != nil {
		return nil, err
	}
	if fresh.Freshness.UnfetchableCount, err = delivery.CountUnfetchablePullRequests(ctx, s.deps.Store.Pool); err != nil {
		return nil, err
	}
	return fresh, nil
}
