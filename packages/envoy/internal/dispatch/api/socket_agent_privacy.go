package api

import (
	"context"

	"github.com/sjawhar/envoy/poolguard"
)

type socketAgentReader struct {
	server  *server
	stream  liveStreamer
	session string
	ctx     context.Context
	epoch   <-chan struct{}
}

func (reader *socketAgentReader) refresh(ctx context.Context) (bool, error) {
	check, cancel := reader.server.socketReadContext(ctx)
	defer cancel()
	for {
		current, epoch, err := reader.server.socketViewContext(check, reader.stream)
		if err != nil {
			return false, err
		}
		allowed, err := reader.server.socketReadsSession(current, reader.session)
		if err != nil || !epochEnded(epoch) {
			reader.ctx, reader.epoch = ctx, epoch
			if _, socket := reader.stream.(*liveSubscriptionStream); socket {
				reader.ctx = socketReaderContext(ctx, socketReaderActor(current))
			}
			return allowed, err
		}
		if check.Err() != nil && !reader.server.nothingRestricted() {
			return false, check.Err()
		}
	}
}

func (reader *socketAgentReader) send(ctx context.Context, frame LiveAgentFrame) error {
	if _, socket := reader.stream.(*liveSubscriptionStream); !socket {
		return reader.stream.SendWait(ctx, frame)
	}
	return reader.stream.SendWait(ctx, queuedAgentFrame{
		wire: frame, server: reader.server, session: reader.session,
	})
}

func (reader *socketAgentReader) withheld(ctx context.Context, sub string) {
	if reader.stream.SendWait(ctx, liveAgentFrame(sub, agentEventResponder, responderEvent(false))) != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-reader.epoch:
		}
		allowed, err := reader.refresh(ctx)
		if err != nil || allowed {
			_ = reader.stream.SendWait(ctx, liveEnded(sub, liveEndedBehind))
			return
		}
	}
}

type queuedAgentFrame struct {
	wire    LiveAgentFrame
	server  *server
	session string
}

func (socket *liveSocket) writeAgentFrame(ctx context.Context, from *liveSubscriptionStream, frame queuedAgentFrame) bool {
	if frame.server.nothingRestricted() {
		return socket.writeFrame(ctx, frame.wire)
	}
	check, cancel := frame.server.socketReadContext(poolguard.ForConcurrentWorker(ctx))
	defer cancel()
	for {
		reader, epoch, err := frame.server.liveSocketReader(check, socket)
		if err != nil {
			return socket.writeUnreadAgentFrame(ctx, frame)
		}
		allowed, err := frame.server.socketReadsSession(socketReaderContext(check, reader), frame.session)
		if err != nil {
			return socket.writeUnreadAgentFrame(ctx, frame)
		}
		if epochEnded(epoch) {
			if check.Err() != nil {
				return socket.writeUnreadAgentFrame(ctx, frame)
			}
			continue
		}
		if !allowed {
			from.stopped.Store(true)
			return socket.writeFrame(ctx, liveEnded(frame.wire.Sub, liveEndedBehind))
		}
		return socket.writeFrame(ctx, frame.wire)
	}
}

func (socket *liveSocket) writeUnreadAgentFrame(ctx context.Context, frame queuedAgentFrame) bool {
	if frame.server.nothingRestricted() {
		return socket.writeFrame(ctx, frame.wire)
	}
	socket.closeForCaller(ctx)
	return false
}
