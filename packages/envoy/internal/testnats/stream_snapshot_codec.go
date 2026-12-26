package testnats

import (
	"encoding/json"
	"fmt"
	"io"
)

type streamSnapshotEnvelope struct {
	Version int      `json:"version"`
	Config  []byte   `json:"config"`
	State   []byte   `json:"state"`
	Chunks  [][]byte `json:"chunks"`
}

// WriteStreamSnapshot transfers a snapshot without interpreting its configuration, state or archive.
func WriteStreamSnapshot(dst io.Writer, snap StreamSnapshot) error {
	chunks := snap.chunks
	if chunks == nil {
		chunks = [][]byte{}
	}
	if err := checkStreamSnapshotChunks(chunks); err != nil {
		return err
	}
	if err := json.NewEncoder(dst).Encode(streamSnapshotEnvelope{Version: 1, Config: snap.config, State: snap.state, Chunks: chunks}); err != nil {
		return fmt.Errorf("encode stream snapshot: %w", err)
	}
	return nil
}

// ReadStreamSnapshot reads one versioned snapshot envelope, retaining every embedded byte.
func ReadStreamSnapshot(src io.Reader) (StreamSnapshot, error) {
	decoder := json.NewDecoder(src)
	decoder.DisallowUnknownFields()
	var envelope streamSnapshotEnvelope
	if err := decoder.Decode(&envelope); err != nil {
		return StreamSnapshot{}, fmt.Errorf("decode stream snapshot: %w", err)
	}
	if envelope.Version != 1 {
		return StreamSnapshot{}, fmt.Errorf("unsupported stream snapshot version %d", envelope.Version)
	}
	if envelope.Config == nil || envelope.State == nil || envelope.Chunks == nil {
		return StreamSnapshot{}, fmt.Errorf("stream snapshot is missing configuration, state or chunks")
	}
	if err := checkStreamSnapshotChunks(envelope.Chunks); err != nil {
		return StreamSnapshot{}, err
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return StreamSnapshot{}, fmt.Errorf("stream snapshot has trailing input: %v", err)
	}
	return StreamSnapshot{config: envelope.Config, state: envelope.State, chunks: envelope.Chunks}, nil
}

func checkStreamSnapshotChunks(chunks [][]byte) error {
	for i, chunk := range chunks {
		if len(chunk) == 0 {
			return fmt.Errorf("stream snapshot chunk %d is empty", i)
		}
	}
	return nil
}
