package testnats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const (
	restoreInterestPoll = 10 * time.Millisecond
	restoreInterestWait = 5 * time.Second
)

type StreamSnapshot struct {
	config, state json.RawMessage
	chunks        [][]byte
}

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
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: request: %w", stream, err)
	}
	var started struct {
		Config json.RawMessage  `json:"config"`
		State  json.RawMessage  `json:"state"`
		Error  *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil || started.Error != nil {
		return StreamSnapshot{}, fmt.Errorf("snapshot %s: %v %s", stream, err, answer.Data)
	}
	snap := StreamSnapshot{config: started.Config, state: started.State}
	for {
		chunk, err := chunks.NextMsgWithContext(ctx)
		if err != nil {
			return StreamSnapshot{}, fmt.Errorf("snapshot %s: chunk %d: %w", stream, len(snap.chunks), err)
		}
		if len(chunk.Data) == 0 {
			return snap, nil
		}
		snap.chunks = append(snap.chunks, append([]byte(nil), chunk.Data...))
		if chunk.Reply != "" {
			_ = conn.Publish(chunk.Reply, nil)
		}
	}
}

// RestoreStream restores snap as stream through conn. The server that runs a restore subscribes to
// its deliver subject and then answers the restore request from the system account (nats-server
// v2.15.4 server/jetstream_api.go 4612-4622, 1192-1198), and a cluster's routes carry each account
// on the pool connection its name picks (server/route.go 2694-2697, server/server.go 2773): the
// answer can reach conn's server before the subscription's interest does, and the first piece of
// data then meets no responders and reaches no one. So the first piece goes again until a server
// answers it, for at most the 5 seconds after which the server ends a restore that received
// nothing (activityInterval, server/jetstream_api.go 4636); a later piece's no responders is
// returned.
func RestoreStream(ctx context.Context, conn *natsgo.Conn, stream string, snap StreamSnapshot) error {
	request, err := json.Marshal(map[string]any{"config": snap.config, "state": snap.state})
	if err != nil {
		return fmt.Errorf("restore %s: %w", stream, err)
	}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.RESTORE."+stream, request)
	if err != nil {
		return fmt.Errorf("restore %s: request: %w", stream, err)
	}
	var started struct {
		DeliverSubject string           `json:"deliver_subject"`
		Error          *natsgo.APIError `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil || started.Error != nil {
		return fmt.Errorf("restore %s: %v %s", stream, err, answer.Data)
	}
	send := restoreSender(ctx, conn, started.DeliverSubject)
	for i, chunk := range snap.chunks {
		if _, err := send(chunk); err != nil {
			return fmt.Errorf("restore %s: chunk %d: %w", stream, i, err)
		}
	}
	end, err := send(nil)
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
		return fmt.Errorf("restore %s: the server did not restore the snapshot: %s", stream, end.Data)
	}
	return nil
}

func restoreSender(ctx context.Context, conn *natsgo.Conn, subject string) func([]byte) (*natsgo.Msg, error) {
	interestBy := time.Now().Add(restoreInterestWait)
	answered := false
	return func(data []byte) (*natsgo.Msg, error) {
		for {
			answer, err := conn.RequestWithContext(ctx, subject, data)
			if answered || !errors.Is(err, natsgo.ErrNoResponders) || time.Now().After(interestBy) {
				answered = true
				return answer, err
			}
			select {
			case <-ctx.Done():
				return nil, err
			case <-time.After(restoreInterestPoll):
			}
		}
	}
}
