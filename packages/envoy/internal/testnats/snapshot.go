package testnats

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

type StreamSnapshot struct {
	config, state json.RawMessage
	chunks        [][]byte
}

// SnapshotStream snapshots stream on conn through the raw JetStream API
// ($JS.API.STREAM.SNAPSHOT), which nats.go does not wrap, acknowledging each chunk. Each request
// and each chunk waits until ctx ends; the caller sets that bound.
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
			if status := chunk.Header.Get("Status"); status != "" && status != "204" {
				return StreamSnapshot{}, fmt.Errorf("snapshot %s: terminal status %s %s", stream, status, chunk.Header.Get("Description"))
			}
			return snap, nil
		}
		snap.chunks = append(snap.chunks, chunk.Data)
		if chunk.Reply != "" {
			if err := conn.Publish(chunk.Reply, nil); err != nil {
				return StreamSnapshot{}, fmt.Errorf("snapshot %s: acknowledge chunk %d: %w", stream, len(snap.chunks), err)
			}
		}
	}
}

// RestoreStream restores snap as stream on conn through the raw JetStream API
// ($JS.API.STREAM.RESTORE), each request waiting until ctx ends; the caller sets that bound. It
// returns an error unless the server answers the end of the data with none: a restore the server
// refuses at its start, as it refuses one while a stream of that name exists, and a restore that
// fails later, which can still leave a stream behind (nats-server v2.15.1 stream_backup.go,
// RestoreStreamV2 makes the stream it built active on its way out). The creation time STREAM.INFO
// reports for the restored stream depends on the archive format: V2 archives get the restore's
// time, while a legacy archive can retain the producer's time. This helper changes neither archive
// nor identity.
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
	if err := json.Unmarshal(answer.Data, &started); err != nil || started.Error != nil || started.DeliverSubject == "" {
		return fmt.Errorf("restore %s: %v %s", stream, err, answer.Data)
	}
	for i, chunk := range snap.chunks {
		ack, err := conn.RequestWithContext(ctx, started.DeliverSubject, chunk)
		if err != nil {
			return fmt.Errorf("restore %s: chunk %d: %w", stream, i, err)
		}
		if len(ack.Data) != 0 || ack.Header.Get("Status") != "" {
			return fmt.Errorf("restore %s: chunk %d refused: status %s %s", stream, i, ack.Header.Get("Status"), ack.Data)
		}
	}
	end, err := conn.RequestWithContext(ctx, started.DeliverSubject, nil)
	if err != nil {
		return fmt.Errorf("restore %s: end of data: %w", stream, err)
	}
	var done struct {
		Config  *natsgo.StreamConfig `json:"config"`
		State   *natsgo.StreamState  `json:"state"`
		Created time.Time            `json:"created"`
		Error   *natsgo.APIError     `json:"error"`
	}
	if err := json.Unmarshal(end.Data, &done); err != nil {
		return fmt.Errorf("restore %s: read the server's answer to the end of the data, %s: %w", stream, end.Data, err)
	}
	if done.Error != nil {
		return fmt.Errorf("restore %s: the server did not restore the snapshot: %s", stream, end.Data)
	}
	if done.Config == nil || done.Config.Name != stream || done.State == nil || done.Created.IsZero() {
		return fmt.Errorf("restore %s: the end-of-data answer has no complete stream information: %s", stream, end.Data)
	}
	return nil
}
