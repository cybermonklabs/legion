package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

// liveReaderKey tells the readers of a live view apart: empty for one who sees every row, else what the reader sees and
// the credential it reads with. Two credentials of one person can see the same now and differ after the next grant.
func liveReaderKey(reader model.Actor) string {
	if reader.Viewer == nil || access.SeesEveryRow(*reader.Viewer) {
		return ""
	}
	viewer, _ := json.Marshal(reader.Viewer)
	return string(viewer) + access.CallerKey(reader)
}

// readerContext resolves the view's reader again for each read, and answers the key of what that reader sees. Creating a
// project ends no access epoch, so the viewer of the subscription would hide a new public project from an open page.
func (h *deliveryHub) readerContext(ctx context.Context, spec deliveryLiveSpec) (context.Context, string, error) {
	reader := *spec.reader
	if reader.Credential != nil {
		viewer, err := h.server.eventReaderViewer(ctx, reader)
		if err != nil {
			return nil, "", err
		}
		reader.Viewer = &viewer
	}
	if reader.Viewer == nil {
		return nil, "", errNoRequestViewer
	}
	return h.server.requestContext(socketReaderContext(ctx, reader)), liveReaderKey(reader), nil
}

// missedAccessChange reports whether a page on a view that people share may see less than the one the view was just read
// for, though no notice has told it. It then ends the access epoch as that notice would, so each page is given a view of
// its own before it is sent anything more. While nothing is restricted it sends no statement (eventReaderViewer).
func (h *deliveryHub) missedAccessChange(ctx context.Context, view *deliveryView, spec deliveryLiveSpec) (bool, error) {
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
		viewer, err := h.server.eventReaderViewer(ctx, caller)
		if err != nil {
			return false, fmt.Errorf("read what a shared view's subscriber sees: %w", err)
		}
		if !spec.answers(caller, viewer) {
			h.server.hearAccessChange("")
			return true, nil
		}
	}
	return false, nil
}

func (h *deliveryHub) refreshSocketReaders(g *hubGeneration) {
	epoch, now := h.server.socketAccess.Epoch(), h.clock.Now()
	h.mu.Lock()
	var pending []*deliverySub
	for _, subs := range g.conns {
		for _, sub := range subs {
			if sub.caller.Credential != nil && sub.readerEpoch != epoch && !sub.rereadAt.After(now) {
				pending = append(pending, sub)
			}
		}
	}
	h.mu.Unlock()
	failed := false
	for _, sub := range pending {
		epoch, kept := epoch, sub.caller.Viewer
		var viewer model.Viewer
		var current <-chan struct{}
		keeps := false
		if failed {
			// One failed read answers for each reader who may go on without one: a wait for each one's own would hold up
			// every view.
			current, keeps = h.server.keepSocketAccess(kept)
		}
		if !keeps {
			check, cancel := h.server.socketReadContext(g.readContext())
			var err error
			viewer, err = h.server.socketViewer(check, sub.caller, epoch)
			cancel()
			if err == nil && epochEnded(epoch) {
				return
			}
			if err != nil {
				failed = true
				if current, keeps = h.server.keepSocketAccess(kept); !keeps {
					h.rereadLater(g, sub, err)
					continue
				}
			}
		}
		if keeps {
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
		spec.forReader(reader)
		sub.caller, sub.readerEpoch, sub.rereadAt = reader, epoch, time.Time{}
		if view := sub.view; spec.key == view.spec.key {
			switch {
			case kept != nil && !slices.Equal(kept.Sees, viewer.Sees):
				h.markDirtyLocked(g, view, h.clock.Now(), deliveryCauseSubscribe)
			case view.body != nil && (sub.needsSnapshot || view.bodyReader != view.spec.readerKey()):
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
		h.answerOwedLocked(g, sub)
		h.mu.Unlock()
	}
}

func (h *deliveryHub) rereadLater(g *hubGeneration, sub *deliverySub, err error) {
	h.mu.Lock()
	sub.rereadAt = h.clock.Now().Add(deliveryLiveRetry)
	kind := sub.view.spec.kind
	if g.ctx.Err() == nil && g.conns[sub.conn][sub.id] == sub {
		sub.tellUnreadLocked()
	}
	h.mu.Unlock()
	if g.ctx.Err() == nil {
		slog.Warn("dispatch: delivery live could not read what a view's reader sees; retrying", "view", kind, "error", err)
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
		_, snapshot := frame.(DeliveryLiveSnapshot)
		if snapshot {
			sub.snapshotEpoch = sub.readerEpoch
		}
		return socket.Send(queuedDeliveryFrame{
			wire: frame, epoch: sub.readerEpoch, viewer: sub.view.spec.readerKey(), sub: sub.id, hub: h, snapshot: snapshot,
		})
	}
	return sub.conn.Send(frame)
}

func (h *deliveryHub) answerOwedLocked(g *hubGeneration, sub *deliverySub) {
	switch view := sub.view; {
	case view.computing:
	case view.answers():
		h.answerLocked(g, sub)
	default:
		h.markDirtyLocked(g, view, h.clock.Now(), deliveryCauseSubscribe)
	}
}

// resendSnapshot answers a frame that the socket threw away, and costs a recompute only where the view has not been
// made again since. A snapshot sent under an access that still lasts is behind that frame in the queue, and the socket
// writes it. A reader whose own access has ended is answered when the worker has read it again.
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
		if !freshness && (epochEnded(epoch) || liveReaderKey(reader) != frame.viewer) {
			if epoch == frame.epoch && !epochEnded(epoch) {
				// The hub has read a change of access that no notice told. This socket would refuse each frame made for the
				// present access until one did, and the hub counts those frames as sent.
				server.hearAccessChange("")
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
