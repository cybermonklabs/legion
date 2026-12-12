//go:build natslive

package positions_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/positions"
)

// positionVector is a valid position vector of packages/contracts/fixtures/envoy-native/
// position.json, which listenerwire/native's tests and the TypeScript decoders run too: its
// session, its context for a native position, its key, the exact bytes Go's encoder writes and the
// record a decoder reads.
type positionVector struct {
	Name   string          `json:"name"`
	SID    string          `json:"sid"`
	Ctx    string          `json:"ctx"`
	Key    string          `json:"key"`
	Value  string          `json:"value"`
	Record json.RawMessage `json:"record"`
}

// record is the vector's record as plain JSON values.
func (v positionVector) record(t *testing.T) map[string]any {
	t.Helper()
	var record map[string]any
	require.NoError(t, json.Unmarshal(v.Record, &record))
	return record
}

// legacyRecordOf is p as a legacy vector's record holds it.
func legacyRecordOf(p native.LegacyPosition) map[string]any {
	return map[string]any{"protocol": float64(native.PositionProtocol), "source_stream_id": p.SourceStreamID, "source_seq": float64(p.SourceSeq)}
}

// nativeRecordOf is p as a native vector's record holds it.
func nativeRecordOf(p native.NativePosition) map[string]any {
	record := map[string]any{
		"protocol":          float64(native.PositionProtocol),
		"mailbox_stream_id": p.MailboxStreamID,
		"mailbox_subject":   p.MailboxSubject,
		"mailbox_seq":       float64(p.MailboxSeq),
		"registration_seq":  float64(p.RegistrationSeq),
		"read_seq":          float64(p.ReadSeq),
		"source_stream_id":  p.SourceStreamID,
		"source_seq":        float64(p.SourceSeq),
		"accounted_seq":     float64(p.AccountedSeq),
		"outcome":           string(p.Outcome),
		"repeats":           float64(p.Repeats),
	}
	if !p.AccountedAt.IsZero() {
		record["accounted_at"] = p.AccountedAt.UTC().Format(time.RFC3339Nano)
	}
	return record
}

// sharedVectors are the valid vectors of position.json: the legacy positions and the native ones.
type sharedVectors struct {
	Legacy []positionVector `json:"legacy"`
	Native []positionVector `json:"native"`
}

// positionVectors are the shared position vectors, at least the two legacy ones and the four
// native ones the tests rely on.
func positionVectors(t *testing.T) sharedVectors {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "fixtures", "envoy-native", "position.json"))
	require.NoError(t, err)
	var vectors sharedVectors
	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.GreaterOrEqual(t, len(vectors.Legacy), 2, "the shared legacy positions")
	require.GreaterOrEqual(t, len(vectors.Native), 4, "the shared native positions")
	return vectors
}

// The position writes, each a publish to its key's subject on the admin's connection, on a
// three-server cluster store each shared position vector's record under the vector's key as its
// exact bytes, which native's codec decodes back to the vector's record, every field, outcome,
// repeats, accounted_seq and accounted_at included: the legacy positions under <sid>.legacy, and
// the native positions of a session's two contexts under two keys, each <sid>.<ctx>. The move
// tool's writes of <sid>.legacy compare and set: a write and a delete at the revision the key
// holds are taken, at a revision it has moved past are refused as jetstream.ErrKeyRevisionMismatch
// with the key unchanged, a write at revision 0 creates a key whose subject holds nothing and is
// refused once it holds one, and a delete at revision 0 is refused before it is sent. Each read is
// the stream leader's, so it follows the writes at once.
func TestPositionWritesMatchTheSharedVectors(t *testing.T) {
	vectors := positionVectors(t)

	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: native.PositionsBucket, Replicas: 3})
	ctx := testnats.Context(t)
	legacyJS, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	// last is key's last message, read by a stream message get, which the stream's leader alone
	// answers, so it holds every write the stream took where nats.go's KeyValue reads by a direct
	// get, which a copy behind the leader may answer.
	last := func(t *testing.T, key string) *natsgo.RawStreamMsg {
		t.Helper()
		message, err := legacyJS.GetLastMsg("KV_"+native.PositionsBucket, "$KV."+native.PositionsBucket+"."+key, natsgo.Context(ctx))
		require.NoError(t, err, "the bucket holds no message under %s", key)
		return message
	}
	// stored is key's value, which must be its last message, stored at revision.
	stored := func(t *testing.T, key string, revision uint64) string {
		t.Helper()
		message := last(t, key)
		require.Equal(t, revision, message.Sequence, "the last message under %s", key)
		require.Empty(t, message.Header.Get("KV-Operation"), "the last message under %s is a marker", key)
		return string(message.Data)
	}

	for _, v := range vectors.Legacy {
		t.Run(v.Name, func(t *testing.T) {
			position, err := native.DecodeLegacyPosition([]byte(v.Value))
			require.NoError(t, err)
			revision, err := positions.WriteLegacy(ctx, conn, v.SID, position)
			require.NoError(t, err)
			value := stored(t, v.Key, revision)
			require.Equal(t, v.Value, value)
			read, err := native.DecodeLegacyPosition([]byte(value))
			require.NoError(t, err)
			require.Equal(t, v.record(t), legacyRecordOf(read))
		})
	}
	contexts := map[string]map[string]bool{}
	for _, v := range vectors.Native {
		t.Run(v.Name, func(t *testing.T) {
			position, err := native.DecodeNativePosition([]byte(v.Value))
			require.NoError(t, err)
			revision, err := positions.WriteNative(ctx, conn, position)
			require.NoError(t, err)
			value := stored(t, v.Key, revision)
			require.Equal(t, v.Value, value)
			read, err := native.DecodeNativePosition([]byte(value))
			require.NoError(t, err)
			require.Equal(t, v.record(t), nativeRecordOf(read))
			if contexts[v.SID] == nil {
				contexts[v.SID] = map[string]bool{}
			}
			contexts[v.SID][v.Key] = true
		})
	}
	session := vectors.Native[0].SID
	require.Len(t, contexts[session], 2, "the native vectors hold two contexts of session %s", session)
	for key := range contexts[session] {
		last(t, key)
	}

	t.Run("the move tool's legacy writes compare and set", func(t *testing.T) {
		from, to := vectors.Legacy[0], vectors.Legacy[1]
		position, err := native.DecodeLegacyPosition([]byte(to.Value))
		require.NoError(t, err)
		current := last(t, from.Key).Sequence
		moved, err := positions.UpdateLegacy(ctx, conn, from.SID, position, current)
		require.NoError(t, err)
		require.Equal(t, to.Value, stored(t, from.Key, moved))

		_, err = positions.UpdateLegacy(ctx, conn, from.SID, position, current)
		require.ErrorIs(t, err, jetstream.ErrKeyRevisionMismatch, "a write at a revision the key moved past")
		require.ErrorIs(t, positions.DeleteLegacy(ctx, conn, from.SID, current), jetstream.ErrKeyRevisionMismatch,
			"a delete at a revision the key moved past")
		require.Equal(t, to.Value, stored(t, from.Key, moved), "the refused writes changed the key")

		require.Error(t, positions.DeleteLegacy(ctx, conn, from.SID, 0), "a delete at revision 0, which DeleteLegacy refuses")
		require.Equal(t, to.Value, stored(t, from.Key, moved), "a delete at revision 0 changed the key")

		require.NoError(t, positions.DeleteLegacy(ctx, conn, from.SID, moved))
		require.Equal(t, "DEL", last(t, from.Key).Header.Get("KV-Operation"), "the delete left the key's value last")

		created, err := positions.UpdateLegacy(ctx, conn, "ses_new", position, 0)
		require.NoError(t, err, "a write at revision 0 of a key whose subject holds nothing")
		require.Equal(t, to.Value, stored(t, "ses_new."+native.LegacyPositionToken, created))
		_, err = positions.UpdateLegacy(ctx, conn, "ses_new", position, 0)
		require.ErrorIs(t, err, jetstream.ErrKeyRevisionMismatch, "a write at revision 0 of a key that holds one")
	})
}
