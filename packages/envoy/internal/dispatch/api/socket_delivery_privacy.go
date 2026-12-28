package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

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
	reader := *spec.reader
	if reader.Credential != nil {
		viewer, err := h.server.resolveSocketViewer(ctx, reader)
		if err != nil {
			return nil, err
		}
		reader.Viewer = &viewer
	}
	if reader.Viewer == nil {
		return nil, errNoRequestViewer
	}
	return h.server.requestContext(socketReaderContext(ctx, reader)), nil
}

// refreshSocketReaders moves each subscription whose access epoch ended to the view of what its
// reader sees in epoch, and reports whether it could read every such reader.
func (h *deliveryHub) refreshSocketReaders(g *hubGeneration, epoch <-chan struct{}) bool {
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
	renewed := true
	for _, sub := range pending {
		check, cancel := h.server.socketReadContext(g.readContext())
		viewer, err := h.server.socketViewer(check, sub.caller, epoch)
		cancel()
		if err != nil {
			if g.ctx.Err() == nil {
				slog.Warn("dispatch: a live view's reader could not be read after an access change; retrying", "error", err)
			}
			renewed = false
			continue
		}
		if epochEnded(epoch) {
			return true
		}
		h.mu.Lock()
		h.renewReaderLocked(g, sub, viewer, epoch, h.clock.Now())
		h.mu.Unlock()
	}
	return renewed
}

func (h *deliveryHub) renewReaderLocked(g *hubGeneration, sub *deliverySub, viewer model.Viewer, epoch <-chan struct{}, now time.Time) {
	if g.conns[sub.conn][sub.id] != sub {
		return
	}
	reader := sub.caller
	reader.Viewer = &viewer
	view, spec := sub.view, sub.view.spec
	if spec.classes().reads == viewReadsDelivery && viewer.Restricted {
		sub.conn.Send(liveRefusal(sub.id, apicode.RestrictedMember.V1Name(), restrictedDeliveryViewMessage))
		h.dropLocked(sub.conn, sub.id)
		return
	}
	if spec.kind == legionBoardView {
		spec.key, spec.visible = legionBoardView+"|"+spec.project+"|", nil
		if refusal := spec.seenBy(viewer.Sees); refusal != nil {
			refusal.Sub = sub.id
			sub.conn.Send(*refusal)
			h.dropLocked(sub.conn, sub.id)
			return
		}
	}
	spec.forReader(reader, epoch)
	sub.caller, sub.readerEpoch = reader, epoch
	if spec.key == view.spec.key {
		view.spec.reader, view.spec.readerEpoch = &reader, epoch
		// Who sees every row may have the last read as it is. For another reader, what marked the view since can have
		// hidden a part of it.
		if view.body != nil && (!view.dirty || viewerSeesEveryRow(viewer)) {
			h.answerLocked(g, sub)
		}
		return
	}
	g.leaveLocked(sub)
	if view = g.views[spec.key]; view == nil {
		view = &deliveryView{spec: spec, subs: map[*deliverySub]struct{}{}}
		g.views[spec.key] = view
	}
	sub.view = view
	view.subs[sub] = struct{}{}
	h.markDirtyLocked(g, view, now, deliveryCauseSubscribe)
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
	check, cancel := server.socketReadContext(poolguard.ForConcurrentWorker(ctx))
	defer cancel()
	for {
		reader, epoch, err := server.liveSocketReader(check, socket)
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
			if check.Err() != nil {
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
