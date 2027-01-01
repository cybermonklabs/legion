package legion

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

func scanProjectReplay(ctx context.Context, client *bus.Client, project string, ceiling bus.NotificationStreamState) (replayScan, error) {
	subject, err := projectStateSubject(project)
	if err != nil {
		return nil, err
	}
	ctx = bus.WithStreamReach(ctx, ceiling.LastSeq)
	return func(after uint64, visit func(replayMessage) error) error {
		for next := max(after+1, ceiling.FirstSeq, 1); next <= ceiling.LastSeq; {
			stored, err := client.NextStoredMessage(ctx, subject, next)
			if errors.Is(err, nats.ErrMsgNotFound) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("read retained Legion state for %s at or after %d: %w", project, next, err)
			}
			if stored.Sequence > ceiling.LastSeq {
				return nil
			}
			next = stored.Sequence + 1
			message, err := decodeStateMessage(nil, stored.Data)
			if err != nil || message.Project != project {
				continue
			}
			if err := visit(replayMessage{streamSeq: stored.Sequence, message: message, bytes: len(stored.Data)}); err != nil {
				return err
			}
		}
		return nil
	}, nil
}
