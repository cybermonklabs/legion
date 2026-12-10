package streamset_test

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
)

// recordingStreams is a JetStream context that holds one stream, deployed (nil for none), and
// records each create and update Ensure sends. Ensure sends no other request for the notification
// stream, so every other method is the nil context's and panics if called.
type recordingStreams struct {
	nats.JetStreamContext
	deployed *nats.StreamConfig
	created  []nats.StreamConfig
	updated  []nats.StreamConfig
}

func (r *recordingStreams) StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error) {
	if r.deployed == nil {
		return nil, nats.ErrStreamNotFound
	}
	return &nats.StreamInfo{Config: *r.deployed}, nil
}

func (r *recordingStreams) AddStream(config *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	r.created = append(r.created, *config)
	return &nats.StreamInfo{Config: *config}, nil
}

func (r *recordingStreams) UpdateStream(config *nats.StreamConfig, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	r.updated = append(r.updated, *config)
	return &nats.StreamInfo{Config: *config}, nil
}

// notificationStream is the declared notification stream at one copy.
func notificationStream(t *testing.T) streamset.Stream {
	t.Helper()
	stream, ok := streamset.Find(streamset.Declared(streamset.Settings{Replicas: 1}), bus.Stream)
	require.True(t, ok, "the declared set holds no %s", bus.Stream)
	return stream
}

// The operator's update adds to an existing notification stream each subject its row declares that
// the stream lacks, after the subjects the stream carries, and removes none: a subject the build
// does not compile stays, and so does the stream's id (bus.StreamIDMetadataKey). Control: a stream
// that already carries every declared subject, and is otherwise as declared, is sent no update.
func TestStreamsUpdateAddsADeclaredSubjectAndKeepsTheStreamID(t *testing.T) {
	t.Parallel()
	stream := notificationStream(t)
	declared := stream.Config.Subjects
	require.NotEmpty(t, declared)
	missing := declared[len(declared)-1]
	const foreign = "envoy.foreign.subject"

	deployed := stream.Config
	deployed.Subjects = append(slices.Clone(declared[:len(declared)-1]), foreign)
	deployed.Metadata = map[string]string{bus.StreamIDMetadataKey: "deployed-id"}
	streams := &recordingStreams{deployed: &deployed}
	require.NoError(t, streamset.Ensure(t.Context(), nil, streams, stream))
	require.Empty(t, streams.created, "the update made a stream the server holds")
	require.Len(t, streams.updated, 1, "the update sent %d updates, want one", len(streams.updated))
	sent := streams.updated[0]
	require.Equal(t, append(slices.Clone(deployed.Subjects), missing), sent.Subjects,
		"the update's subjects, want the deployed ones, then %s", missing)
	require.Equal(t, "deployed-id", sent.Metadata[bus.StreamIDMetadataKey], "the update changed the stream's id")

	complete := stream.Config
	complete.Subjects = append(slices.Clone(declared), foreign)
	complete.Metadata = map[string]string{bus.StreamIDMetadataKey: "deployed-id"}
	control := &recordingStreams{deployed: &complete}
	require.NoError(t, streamset.Ensure(t.Context(), nil, control, stream))
	require.Empty(t, control.updated, "a stream that carries every declared subject was sent an update")
}

// The operator's update makes a missing notification stream with its row's configuration and a
// fresh stream id (bus.StreamIDMetadataKey), keeping every metadata key the row declares, its
// topology stamps among them.
func TestStreamsUpdateMakesTheNotificationStreamWithAStreamID(t *testing.T) {
	t.Parallel()
	stream := notificationStream(t)
	streams := &recordingStreams{}
	require.NoError(t, streamset.Ensure(t.Context(), nil, streams, stream))
	require.Len(t, streams.created, 1, "the update made %d streams, want one", len(streams.created))
	made := streams.created[0]
	require.NotEmpty(t, made.Metadata[bus.StreamIDMetadataKey], "the stream was made with no id")
	for key, value := range stream.Config.Metadata {
		require.Equal(t, value, made.Metadata[key], "the stream was made without the row's %s", key)
	}
	require.Equal(t, stream.Config.Subjects, made.Subjects)
	require.Empty(t, stream.Config.Metadata[bus.StreamIDMetadataKey], "the make wrote its id into the declared row")
}
