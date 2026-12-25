package testnats

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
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

// RestoreStream restores snap as stream. A transfer that fails after the server named its delivery
// subject is aborted there, since the server otherwise keeps the attempt's workers until its
// inactivity limit, past a deletion of the stream.
func RestoreStream(ctx context.Context, conn *natsgo.Conn, stream string, snap StreamSnapshot) (err error) {
	request, err := json.Marshal(map[string]any{"config": snap.config, "state": snap.state})
	if err != nil {
		return fmt.Errorf("restore %s: %w", stream, err)
	}
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.RESTORE."+stream, request)
	if err != nil {
		return fmt.Errorf("restore %s: request: %w", stream, err)
	}
	var started natsserver.JSApiStreamRestoreResponse
	if err := json.Unmarshal(answer.Data, &started); err != nil || started.Error != nil {
		return fmt.Errorf("restore %s: %v %s", stream, err, answer.Data)
	}
	attempt, matches := strings.CutPrefix(started.DeliverSubject, "$JS.SNAPSHOT.RESTORE."+stream+".")
	if started.Type != natsserver.JSApiStreamRestoreResponseType || !matches || attempt == "" || strings.ContainsAny(attempt, ".*> \t\r\n") {
		return fmt.Errorf("restore %s: the initial response does not identify a restore attempt for this stream: %s", stream, answer.Data)
	}
	defer func() {
		if err != nil {
			abortRestore(conn, started.DeliverSubject)
		}
	}()
	for i, chunk := range snap.chunks {
		if _, err := conn.RequestWithContext(ctx, started.DeliverSubject, chunk); err != nil {
			return fmt.Errorf("restore %s: chunk %d: %w", stream, i, err)
		}
	}
	end, err := conn.RequestWithContext(ctx, started.DeliverSubject, nil)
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

func abortRestore(conn *natsgo.Conn, subject string) {
	if err := conn.Publish(subject, nil); err != nil {
		return
	}
	_ = conn.FlushTimeout(natsgo.DefaultTimeout)
}
