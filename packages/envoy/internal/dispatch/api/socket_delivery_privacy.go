package api

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

func socketViewerKey(viewer model.Viewer) string {
	if viewerSeesEveryRow(viewer) {
		return ""
	}
	encoded, _ := json.Marshal(viewer)
	return string(encoded)
}

func (h *deliveryHub) refreshSocketReaders(g *hubGeneration, kept map[*deliverySub]struct{}) {
	epoch := h.server.socketAccess.Epoch()
	h.mu.Lock()
	maps.DeleteFunc(kept, func(sub *deliverySub, _ struct{}) bool { return g.conns[sub.conn][sub.id] != sub })
	var pending []*deliverySub
	for _, subs := range g.conns {
		for _, sub := range subs {
			if sub.caller.Credential != nil && sub.readerEpoch != epoch {
				pending = append(pending, sub)
			}
		}
	}
	h.mu.Unlock()
	for _, sub := range pending {
		check, cancel := h.server.socketReadContext(g.readContext())
		viewer, unread, err := h.server.socketViewer(check, sub.caller, epoch)
		cancel()
		if err != nil || epochEnded(epoch) {
			return
		}
		if unread {
			kept[sub] = struct{}{}
			continue
		}
		h.mu.Lock()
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
			sub.view.spec.reader, sub.view.spec.readerEpoch = &reader, epoch
			if relisted || spec.isScopedDelivery() && sub.view.bodyEpoch != epoch {
				h.markDirtyLocked(g, sub.view, h.clock.Now(), deliveryCauseSubscribe)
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
		h.markDirtyLocked(g, view, h.clock.Now(), deliveryCauseSubscribe)
		h.mu.Unlock()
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
		if sub.view.spec.reader != nil && sub.view.spec.reader.Viewer != nil {
			viewer = socketViewerKey(*sub.view.spec.reader.Viewer)
		}
		_, freshness := frame.(DeliveryLiveFreshness)
		isDelivery := sub.view.spec.classes().reads == viewReadsDelivery
		epoch := sub.readerEpoch
		if !freshness && isDelivery && sub.view.bodyEpoch != nil {
			epoch = sub.view.bodyEpoch
		}
		_, snapshot := frame.(DeliveryLiveSnapshot)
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

func (h *deliveryHub) resendSnapshot(socket *liveSocket, id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if g := h.generation; g != nil {
		if sub := g.conns[socket][id]; sub != nil {
			sub.needsSnapshot, sub.needsVerdict = true, true
			h.markDirtyLocked(g, sub.view, h.clock.Now(), deliveryCauseSubscribe)
		}
	}
}

func (socket *liveSocket) writeDeliveryFrame(ctx context.Context, frame queuedDeliveryFrame) bool {
	_, freshness := frame.wire.(DeliveryLiveFreshness)
	if (!freshness || frame.viewer == "") && !epochEnded(frame.epoch) && !socket.deliveryDiscard[frame.sub] {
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
		newKey := socketViewerKey(*reader.Viewer)
		if !freshness && (epochEnded(epoch) || newKey != frame.viewer || (frame.deliveryBody && newKey != "" && epochEnded(frame.epoch))) {
			if socket.deliveryDiscard == nil {
				socket.deliveryDiscard = map[string]bool{}
			}
			socket.deliveryDiscard[frame.sub] = true
			frame.hub.resendSnapshot(socket, frame.sub)
			return true
		}
		if !freshness && socket.deliveryDiscard[frame.sub] && !frame.snapshot {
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
	if _, freshness := frame.wire.(DeliveryLiveFreshness); !freshness && socket.deliveryDiscard[frame.sub] {
		if !frame.snapshot {
			return true
		}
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
	if viewerSeesEveryRow(viewer) {
		return frame.wire, nil
	}
	if err := s.projectDeliveryFreshness(ctx, &fresh.Freshness); err != nil {
		return nil, err
	}
	if fresh.Freshness.UnfetchableCount, err = s.countVisibleUnfetchablePullRequests(ctx); err != nil {
		return nil, err
	}
	return fresh, nil
}
