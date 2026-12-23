//go:build natslive

package positions_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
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
		"protocol":            float64(native.PositionProtocol),
		"mailbox_stream_id":   p.MailboxStreamID,
		"mailbox_subject":     p.MailboxSubject,
		"mailbox_seq":         float64(p.MailboxSeq),
		"registration_seq":    float64(p.RegistrationSeq),
		"registration_stream": p.RegistrationStream,
		"read_seq":            float64(p.ReadSeq),
		"source_stream_id":    p.SourceStreamID,
		"source_seq":          float64(p.SourceSeq),
		"accounted_seq":       float64(p.AccountedSeq),
		"outcome":             string(p.Outcome),
		"repeats":             float64(p.Repeats),
	}
	if !p.AccountedAt.IsZero() {
		record["accounted_at"] = p.AccountedAt.UTC().Format(time.RFC3339Nano)
	}
	return record
}

// keptBut reports whether later holds every field of earlier but its outcome and the fields named.
func keptBut(earlier, later native.NativePosition, fields ...string) bool {
	before, after := nativeRecordOf(earlier), nativeRecordOf(later)
	for _, field := range append(fields, "outcome") {
		delete(before, field)
		delete(after, field)
	}
	return reflect.DeepEqual(before, after)
}

// refusedPositionVector is a value of position.json both decoders refuse: a legacy or a native
// position.
type refusedPositionVector struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

// sharedVectors are the vectors of position.json: the legacy positions, the native ones and the
// values both decoders refuse.
type sharedVectors struct {
	Legacy  []positionVector        `json:"legacy"`
	Native  []positionVector        `json:"native"`
	Refused []refusedPositionVector `json:"refused"`
}

// unsourcedHalf is the native position a refused vector's value names when that value differs
// from a position the codec takes only in its source, one half of the no-source pair alone (an
// empty source_stream_id with a source_seq above 0, or a stream identity with source_seq 0), read
// with encoding/json rather than the codec, which refuses it; false for any other vector.
func unsourcedHalf(t *testing.T, v refusedPositionVector) (native.NativePosition, bool) {
	t.Helper()
	var wire struct {
		MailboxStreamID    string                 `json:"mailbox_stream_id"`
		MailboxSubject     string                 `json:"mailbox_subject"`
		MailboxSeq         uint64                 `json:"mailbox_seq"`
		RegistrationSeq    uint64                 `json:"registration_seq"`
		RegistrationStream string                 `json:"registration_stream"`
		ReadSeq            uint64                 `json:"read_seq"`
		SourceStreamID     string                 `json:"source_stream_id"`
		SourceSeq          uint64                 `json:"source_seq"`
		AccountedSeq       uint64                 `json:"accounted_seq"`
		AccountedAt        string                 `json:"accounted_at"`
		Outcome            native.PositionOutcome `json:"outcome"`
		Repeats            uint64                 `json:"repeats"`
	}
	if v.Kind != "native" || json.Unmarshal([]byte(v.Value), &wire) != nil || (wire.SourceStreamID == "") == (wire.SourceSeq == 0) {
		return native.NativePosition{}, false
	}
	position := native.NativePosition{
		MailboxStreamID:    wire.MailboxStreamID,
		MailboxSubject:     wire.MailboxSubject,
		MailboxSeq:         wire.MailboxSeq,
		RegistrationSeq:    wire.RegistrationSeq,
		RegistrationStream: wire.RegistrationStream,
		ReadSeq:            wire.ReadSeq,
		SourceStreamID:     wire.SourceStreamID,
		SourceSeq:          wire.SourceSeq,
		AccountedSeq:       wire.AccountedSeq,
		Outcome:            wire.Outcome,
		Repeats:            wire.Repeats,
	}
	if wire.AccountedAt != "" {
		at, err := time.Parse(time.RFC3339Nano, wire.AccountedAt)
		require.NoError(t, err, v.Name)
		position.AccountedAt = at
	}
	// The same position naming no source, or naming a source in full, is one the codec takes, so
	// the source is all that refuses it.
	for _, source := range []struct {
		id  string
		seq uint64
	}{{"", 0}, {"n7Kd2pQwZr9xLmTa", 1203}} {
		whole := position
		whole.SourceStreamID, whole.SourceSeq = source.id, source.seq
		_, err := native.EncodeNativePosition(whole)
		require.NoError(t, err, "%s with the source %q at %d", v.Name, source.id, source.seq)
	}
	return position, true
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

// The position writes, each a conditional publish to its key's subject on the admin's connection,
// on a three-server cluster store each shared position vector's record under the vector's key as
// its exact bytes, each at the revision the key holds (0 for a key whose subject holds nothing),
// which native's codec decodes back to the vector's record, every field, outcome, repeats,
// registration_stream, accounted_seq and accounted_at included: the legacy positions under
// <sid>.legacy, and the native positions of a session's two contexts under two keys, each n.<pkey>
// of its session and context. The position a context's first registration writes, outcome
// registered and no source yet, is its key's first write, at revision 0; the position a later
// registration writes, outcome registered with the source the context had handled, follows an
// earlier position under its key, at the revision that write answered. An accounted position,
// which handles nothing, follows an earlier position under its key, at the revision that write
// answered, and keeps its source and repeats: the vectors hold one that advances read_seq alone
// past a copy the merged view excludes, before activation and so past mailbox_seq, and one that
// moves only the watermark, accounted_seq and accounted_at. A
// native position whose source names one half of the no-source pair alone (an empty
// source_stream_id with a source_seq above 0, or a stream identity with source_seq 0) is refused
// before it is sent. The move tool's writes of <sid>.legacy compare and set: a write and a delete
// at the revision the key holds are taken, at a revision it has moved past are refused as
// jetstream.ErrKeyRevisionMismatch with the key unchanged, a write at revision 0 creates a key
// whose subject holds nothing and is refused once it holds one, and a delete at revision 0 is
// refused before it is sent. Each read is the stream leader's, so it follows the writes at once.
func TestPositionWritesMatchTheSharedVectors(t *testing.T) {
	vectors := positionVectors(t)

	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	cluster.CreateKeyValue(t, conn, &natsgo.KeyValueConfig{Bucket: subjectspec.PositionsBucket, Replicas: 3})
	ctx := testnats.Context(t)
	legacyJS, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	// last is key's last message, read by a stream message get, which the stream's leader alone
	// answers, so it holds every write the stream took where nats.go's KeyValue reads by a direct
	// get, which a copy behind the leader may answer.
	last := func(t *testing.T, key string) *natsgo.RawStreamMsg {
		t.Helper()
		message, err := legacyJS.GetLastMsg("KV_"+subjectspec.PositionsBucket, "$KV."+subjectspec.PositionsBucket+"."+key, natsgo.Context(ctx))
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

	// revisions is the revision each key holds after this test's writes, 0 before its first.
	revisions := map[string]uint64{}
	for _, v := range vectors.Legacy {
		t.Run(v.Name, func(t *testing.T) {
			position, err := native.DecodeLegacyPosition([]byte(v.Value))
			require.NoError(t, err)
			revision, err := positions.UpdateLegacy(ctx, conn, v.SID, position, revisions[v.Key])
			require.NoError(t, err)
			revisions[v.Key] = revision
			value := stored(t, v.Key, revision)
			require.Equal(t, v.Value, value)
			read, err := native.DecodeLegacyPosition([]byte(value))
			require.NoError(t, err)
			require.Equal(t, v.record(t), legacyRecordOf(read))
		})
	}
	contexts := map[string]map[string]bool{}
	// written is the native position each key holds after this test's writes.
	written := map[string]native.NativePosition{}
	firstRegistrations, laterRegistrations := 0, 0
	pastExcluded, watermarkOnly := 0, 0
	for _, v := range vectors.Native {
		t.Run(v.Name, func(t *testing.T) {
			position, err := native.DecodeNativePosition([]byte(v.Value))
			require.NoError(t, err)
			earlier, followed := written[v.Key]
			switch {
			case position.Outcome == native.OutcomeRegistered && position.SourceStreamID == "":
				// A context's first registration writes its position first, naming no source yet.
				require.Zero(t, revisions[v.Key], "a write before the registration-time position under %s", v.Key)
				firstRegistrations++
			case position.Outcome == native.OutcomeRegistered:
				// A later registration writes over the position of the copies the context handled.
				require.NotZero(t, revisions[v.Key], "no earlier position under %s before the later registration's", v.Key)
				laterRegistrations++
			case position.Outcome == native.OutcomeAccounted:
				// An accounted write handles nothing, so it writes over a position the context holds.
				require.True(t, followed, "no earlier position under %s before the accounted one", v.Key)
			}
			revision, err := positions.UpdateNative(ctx, conn, position, revisions[v.Key])
			require.NoError(t, err)
			revisions[v.Key] = revision
			value := stored(t, v.Key, revision)
			require.Equal(t, v.Value, value)
			read, err := native.DecodeNativePosition([]byte(value))
			require.NoError(t, err)
			require.Equal(t, v.record(t), nativeRecordOf(read))
			written[v.Key] = read
			if read.Outcome == native.OutcomeAccounted {
				switch {
				case keptBut(earlier, read, "read_seq") && read.ReadSeq > earlier.ReadSeq && read.ReadSeq > read.MailboxSeq:
					// Before activation it advances read_seq alone, past a copy the merged view
					// excludes and so past mailbox_seq, which stays.
					pastExcluded++
				case keptBut(earlier, read, "accounted_seq", "accounted_at") && read.AccountedSeq > earlier.AccountedSeq:
					// It moves only the watermark.
					watermarkOnly++
				default:
					t.Errorf("the accounted position under %s neither advances read_seq alone past mailbox_seq nor moves the watermark alone from %v",
						v.Key, nativeRecordOf(earlier))
				}
			}
			if contexts[v.SID] == nil {
				contexts[v.SID] = map[string]bool{}
			}
			contexts[v.SID][v.Key] = true
		})
	}
	require.NotZero(t, firstRegistrations, "the native vectors hold a registration-time position, written at revision 0")
	require.NotZero(t, laterRegistrations, "the native vectors hold a later registration's position, written over an earlier one")
	require.True(t, pastExcluded > 0 && watermarkOnly > 0,
		"the native vectors hold both accounted positions, each written over an earlier one: %d past a copy the merged view excludes, %d moving only the watermark",
		pastExcluded, watermarkOnly)
	session := vectors.Native[0].SID
	require.Len(t, contexts[session], 2, "the native vectors hold two contexts of session %s", session)
	for key := range contexts[session] {
		last(t, key)
	}

	t.Run("a native position naming one half of the no-source pair alone is refused before it is sent", func(t *testing.T) {
		halves := 0
		for _, v := range vectors.Refused {
			position, ok := unsourcedHalf(t, v)
			if !ok {
				continue
			}
			halves++
			// No connection: a write that sent anything would fail as an *Outage, never the
			// *Refused of a position the codec refuses.
			_, err := positions.UpdateNative(ctx, nil, position, 0)
			var refused *positions.Refused
			require.ErrorAs(t, err, &refused, v.Name)
		}
		require.Equal(t, 2, halves, "the shared refusals of each half of the no-source pair alone")
	})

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
