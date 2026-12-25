package docs

import "context"

func (s *Service) issueOpenChanged(ctx context.Context, issueKey string) {
	issues := issueRoomSync{service: s}
	handler := issues.handler()
	lane := newRoomSyncLane(handler)
	handler.attach(lane)
	lane.push(func(ctx context.Context) { handler.channels[0].notified(ctx, issueKey) })
	for ctx.Err() == nil {
		work := lane.pop()
		if work == nil {
			return
		}
		work(ctx)
	}
}
