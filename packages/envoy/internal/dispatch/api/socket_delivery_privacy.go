package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
		viewer, err := h.server.viewerOf(ctx, reader)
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
	pending := map[deliveryLiveConn][]*deliverySub{}
	h.mu.Lock()
	for conn, subs := range g.conns {
		for _, sub := range subs {
			if epochEnded(sub.readerEpoch) {
				pending[conn] = append(pending[conn], sub)
			}
		}
	}
	h.mu.Unlock()
	renewed := true
	for _, subs := range pending {
		viewer, err := h.server.viewerOf(g.readContext(), subs[0].caller)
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
		now := h.clock.Now()
		h.mu.Lock()
		for _, sub := range subs {
			h.renewReaderLocked(g, sub, viewer, epoch, now)
		}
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
