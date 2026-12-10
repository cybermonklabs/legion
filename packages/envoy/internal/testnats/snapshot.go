package testnats

import (
	"context"
	"encoding/json"
	"fmt"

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
			return snap, nil
		}
		snap.chunks = append(snap.chunks, append([]byte(nil), chunk.Data...))
		if chunk.Reply != "" {
			_ = conn.Publish(chunk.Reply, nil)
		}
	}
}

// WithMetadata is s with key set to value in its configuration's metadata, every other field and
// key kept: what a restore request that carries a configuration of its own restores, as
// `envoy-infra store restore` restores a stream under a new stream identity
// (bus.StreamIDMetadataKey) with no update after it.
func (s StreamSnapshot) WithMetadata(key, value string) (StreamSnapshot, error) {
	var config map[string]json.RawMessage
	if err := json.Unmarshal(s.config, &config); err != nil {
		return StreamSnapshot{}, fmt.Errorf("read the snapshot's configuration: %w", err)
	}
	metadata := map[string]string{}
	if raw, ok := config["metadata"]; ok {
		if err := json.Unmarshal(raw, &metadata); err != nil {
			return StreamSnapshot{}, fmt.Errorf("read the snapshot's metadata: %w", err)
		}
	}
	metadata[key] = value
	raw, err := json.Marshal(metadata)
	if err != nil {
		return StreamSnapshot{}, err
	}
	config["metadata"] = raw
	changed, err := json.Marshal(config)
	if err != nil {
		return StreamSnapshot{}, err
	}
	s.config = changed
	return s, nil
}

// RestoreStream restores snap as stream on conn through the raw JetStream API
// ($JS.API.STREAM.RESTORE), each request waiting until ctx ends; the caller sets that bound. It
// returns an error unless the server answers the end of the data with none: a restore the server
// refuses at its start, as it refuses one while a stream of that name exists, and a restore that
// fails later, which can still leave a stream behind (nats-server v2.15.1 stream_backup.go,
// RestoreStreamV2 makes the stream it built active on its way out). nats-server v2.15.1 gives the
// restored stream the time of the restore as its creation time, not the snapshot's; the stream
// keeps the snapshot's configuration, its metadata among it, and the snapshot's sequences.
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
