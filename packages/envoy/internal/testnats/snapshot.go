package testnats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

type StreamSnapshot struct {
	config, state json.RawMessage
	chunks        [][]byte
}

// UnansweredRequest reports that a snapshot or restore received no initial API answer.
type UnansweredRequest struct {
	err error
}

func (e *UnansweredRequest) Error() string { return e.err.Error() }

func (e *UnansweredRequest) Unwrap() error { return e.err }

func SnapshotStream(ctx context.Context, conn *natsgo.Conn, stream string) (StreamSnapshot, error) {
	inbox := natsgo.NewInbox()
	chunks, err := conn.SubscribeSync(inbox)
	if err != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: subscribe: %w", stream, err)
	}
	defer func() { _ = chunks.Unsubscribe() }()
	request, err := json.Marshal(map[string]any{"deliver_subject": inbox, "no_consumers": true})
	if err != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: %w", stream, err)
	}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.SNAPSHOT."+stream, request)
	if err != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: request: %w", stream, &UnansweredRequest{err: err})
	}
	var started struct {
		Config json.RawMessage  `json:"config"`
		State  json.RawMessage  `json:"state"`
		Error  *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: read the initial answer: %w", stream, err)
	}
	if started.Error != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: request: %w", stream, started.Error)
	}
	snap := StreamSnapshot{config: started.Config, state: started.State}
	for {
		chunk, err := chunks.NextMsgWithContext(ctx)
		if err != nil {
			return StreamSnapshot{}, fmt.Errorf("snapshot %s: chunk %d: %w", stream, len(snap.chunks), err)
		}
		if len(chunk.Data) == 0 {
			status := chunk.Header.Get("Status")
			if status != "" && status != "204" {
				return StreamSnapshot{}, fmt.Errorf("snapshot %s: chunk %d: status %s %s", stream, len(snap.chunks), status, chunk.Header.Get("Description"))
			}
			return snap, nil
		}
		snap.chunks = append(snap.chunks, append([]byte(nil), chunk.Data...))
		if chunk.Reply != "" {
			_ = conn.Publish(chunk.Reply, nil)
		}
	}
}

// RestoreStream restores stream from snap. The server that takes the chunks subscribes their subject
// before it answers the request, and a client on another server of a cluster can send the first one
// before that server knows of the subscription. No server took a chunk that had no responder, so it is
// sent again until ctx ends. If ctx ends during a retry, the error preserves both the no-responder
// cause and the context error.
func RestoreStream(ctx context.Context, conn *natsgo.Conn, stream string, snap StreamSnapshot) error {
	request, err := json.Marshal(map[string]any{"config": snap.config, "state": snap.state})
	if err != nil {
		return fmt.Errorf("restore %s: %w", stream, err)
	}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.RESTORE."+stream, request)
	if err != nil {
		return fmt.Errorf("restore %s: request: %w", stream, &UnansweredRequest{err: err})
	}
	var started struct {
		DeliverSubject string           `json:"deliver_subject"`
		Error          *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil {
		return fmt.Errorf("restore %s: read the initial answer: %w", stream, err)
	}
	if started.Error != nil {
		return fmt.Errorf("restore %s: request: %w", stream, started.Error)
	}
	for i, chunk := range snap.chunks {
		answer, err := requestOnceTaken(ctx, conn, started.DeliverSubject, chunk)
		if err != nil {
			return fmt.Errorf("restore %s: chunk %d: %w", stream, i, err)
		}
		if len(answer.Data) != 0 {
			var ack struct {
				Error *natsgo.APIError `json:"error"`
			}
			if json.Unmarshal(answer.Data, &ack) == nil && ack.Error != nil {
				return fmt.Errorf("restore %s: chunk %d: %w", stream, i, ack.Error)
			}
		}
	}
	end, err := requestOnceTaken(ctx, conn, started.DeliverSubject, nil)
	if err != nil {
		return fmt.Errorf("restore %s: end of data: %w", stream, err)
	}
	var done struct {
		Error *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(end.Data, &done); err != nil {
		return fmt.Errorf("restore %s: read the server's answer to the end of the data, %s: %w", stream, end.Data, err)
	}
	if done.Error != nil {
		return fmt.Errorf("restore %s: the server did not restore the snapshot: %w", stream, done.Error)
	}
	return nil
}

func requestOnceTaken(ctx context.Context, conn *natsgo.Conn, subject string, data []byte) (*natsgo.Msg, error) {
	again := time.NewTicker(10 * time.Millisecond)
	defer again.Stop()
	var untaken error
	for {
		answer, err := conn.RequestWithContext(ctx, subject, data)
		if !errors.Is(err, natsgo.ErrNoResponders) {
			if untaken != nil && err != nil && errors.Is(err, ctx.Err()) {
				return nil, fmt.Errorf("%w until %w", untaken, err)
			}
			return answer, err
		}
		untaken = err
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w until %w", err, ctx.Err())
		case <-again.C:
		}
	}
}
