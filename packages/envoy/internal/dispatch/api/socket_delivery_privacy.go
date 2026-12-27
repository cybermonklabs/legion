package api

import (
	"context"
	"encoding/json"
	"slices"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

// readerContext resolves the view's reader again for each read. Creating a project ends no access
// epoch, so the viewer of the subscription would hide a new public project from an open page.
func (h *deliveryHub) readerContext(ctx context.Context, spec deliveryLiveSpec) (context.Context, error) {
	if spec.reader == nil || spec.reader.Viewer == nil {
		return ctx, nil
	}
	reader := *spec.reader
	if reader.Credential != nil {
		viewer, err := h.server.eventReaderViewer(ctx, reader)
		if err != nil {
			return nil, err
		}
		reader.Viewer = &viewer
	}
	return h.server.requestContext(socketReaderContext(ctx, reader)), nil
}

func (h *deliveryHub) refreshSocketReaders(g *hubGeneration) {
	epoch := h.server.socketAccess.Epoch()
	h.mu.Lock()
	var pending []*deliverySub
	for _, subs := range g.conns {
		for _, sub := range subs {
			if sub.caller.Credential != nil && sub.readerEpoch != epoch {
				pending = append(pending, sub)
			}
		}
	}
	h.mu.Unlock()
	var failed error
	for _, sub := range pending {
		epoch, kept := epoch, sub.caller.Viewer
		var viewer model.Viewer
		if failed == nil {
			check, cancel := h.server.socketReadContext(g.readContext())
			viewer, failed = h.server.socketViewer(check, sub.caller, epoch)
			cancel()
			if failed == nil && epochEnded(epoch) {
				return
			}
		}
		if failed != nil {
			// One failed read answers for the rest: a wait for each caller's own would hold up every view.
			current, keeps := h.server.keepSocketAccess(kept)
			if !keeps {
				continue
			}
			viewer, epoch = *kept, current
		}
		h.mu.Lock()
		if g.conns[sub.conn][sub.id] != sub {
			h.mu.Unlock()
			continue
		}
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
			if kept != nil && !slices.Equal(kept.Sees, viewer.Sees) {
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
	wire     any
	epoch    <-chan struct{}
	viewer   string
	sub      string
	hub      *deliveryHub
	snapshot bool
}

func (h *deliveryHub) sendForViewer(sub *deliverySub, frame any) bool {
	if socket, ok := sub.conn.(*liveSocket); ok {
		viewer := ""
		if sub.view.spec.reader != nil && sub.view.spec.reader.Viewer != nil {
			viewer = socketViewerKey(*sub.view.spec.reader.Viewer)
		}
		_, snapshot := frame.(DeliveryLiveSnapshot)
		return socket.Send(queuedDeliveryFrame{
			wire: frame, epoch: sub.readerEpoch, viewer: viewer, sub: sub.id, hub: h, snapshot: snapshot,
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
		return socket.writeFrame(ctx, frame.wire)
	}
	server := frame.hub.server
	worker := poolguard.ForConcurrentWorker(ctx)
	check, cancel := server.socketReadContext(worker)
	defer cancel()
	for {
		reader, epoch, err := server.liveSocketReader(worker, socket)
		if err != nil || reader.Viewer == nil {
			socket.close(gws.CloseTryAgainLater, "")
			return false
		}
		if freshness && reader.Viewer.Restricted {
			return true
		}
		if !freshness && (epochEnded(epoch) || socketViewerKey(*reader.Viewer) != frame.viewer) {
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
			socket.close(gws.CloseTryAgainLater, "")
			return false
		}
		if epochEnded(epoch) {
			if check.Err() != nil && !server.keepsSocketAccess(reader.Viewer) {
				socket.close(gws.CloseTryAgainLater, "")
				return false
			}
			continue
		}
		if !freshness {
			delete(socket.deliveryDiscard, frame.sub)
		}
		return socket.writeFrame(ctx, projected)
	}
}

func (s *server) projectDeliveryFrame(ctx context.Context, frame queuedDeliveryFrame) (any, error) {
	fresh, ok := frame.wire.(DeliveryLiveFreshness)
	if !ok || !viewerHidesRows(ctx) || fresh.Freshness.LastError == nil {
		return frame.wire, nil
	}
	lastError := *fresh.Freshness.LastError
	if err := s.projectRelationshipText(ctx, s.deps.Store.Pool, &lastError); err != nil {
		return nil, err
	}
	fresh.Freshness.LastError = &lastError
	return fresh, nil
}
