//go:build natslive

// Fan-out's records: the committed vectors of every one, which packages/contracts'
// src/envoy-fanout.test.ts runs too, and the encoded maximum of each. None of these needs a server;
// the file carries the natslive tag because fan-out's checks rely on its tests, and each such test
// runs in the natslive step.

package listenerwire_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

type fanoutVectors struct {
	Type    string             `json:"type"`
	Valid   []catchupVectorRow `json:"valid"`
	Refused []catchupVectorRow `json:"refused"`
}

func readFanoutVectors(name string) (fanoutVectors, error) {
	raw, err := os.ReadFile(filepath.Join("testdata", "fanout", name+".json"))
	if err != nil {
		return fanoutVectors{}, err
	}
	var vectors fanoutVectors
	if err := json.Unmarshal(raw, &vectors); err != nil {
		return fanoutVectors{}, fmt.Errorf("decode testdata/fanout/%s.json: %w", name, err)
	}
	return vectors, nil
}

// fanoutRoundTrip decodes raw as a T, encodes it and decodes that again, and answers the encoding,
// refusing when the two decodes differ.
func fanoutRoundTrip[T listenerwire.FanoutWireType](raw []byte) ([]byte, error) {
	first, err := listenerwire.DecodeFanout[T](raw)
	if err != nil {
		return nil, err
	}
	encoded, err := listenerwire.EncodeFanout(first)
	if err != nil {
		return nil, fmt.Errorf("encode the decoded value: %w", err)
	}
	second, err := listenerwire.DecodeFanout[T](encoded)
	if err != nil {
		return nil, fmt.Errorf("decode the encoding %s: %w", encoded, err)
	}
	if !reflect.DeepEqual(first, second) {
		return nil, fmt.Errorf("decoded %+v, then %+v from its encoding %s", first, second, encoded)
	}
	return encoded, nil
}

// fanoutCodecs is the round trip of each record by its name. A record of AllFanoutWireTypes
// missing here fails TestEveryFanoutWireTypeRoundTripsItsCommittedVector.
var fanoutCodecs = map[string]func([]byte) ([]byte, error){
	"FanoutOwner":          fanoutRoundTrip[listenerwire.FanoutOwner],
	"FanoutFence":          fanoutRoundTrip[listenerwire.FanoutFence],
	"FanoutCheckpoint":     fanoutRoundTrip[listenerwire.FanoutCheckpoint],
	"FanoutNonce":          fanoutRoundTrip[listenerwire.FanoutNonce],
	"FanoutContextState":   fanoutRoundTrip[listenerwire.FanoutContextState],
	"FanoutAuthorityState": fanoutRoundTrip[listenerwire.FanoutAuthorityState],
	"FanoutLiveness":       fanoutRoundTrip[listenerwire.FanoutLiveness],
	"FanoutWake":           fanoutRoundTrip[listenerwire.FanoutWake],
}

// Each fan-out record has its committed vector file, every valid value of it decodes, encodes to
// its own text, the fields it does not know kept after its own, and decodes again to the same
// value, and every refused value is refused. This is the first release of these records, so no
// earlier release's record is read: the vectors are the records of this one.
func TestEveryFanoutWireTypeRoundTripsItsCommittedVector(t *testing.T) {
	t.Parallel()
	if len(listenerwire.AllFanoutWireTypes) == 0 {
		t.Fatal("UNKNOWN: AllFanoutWireTypes names no type")
	}
	for name := range fanoutCodecs {
		if !slices.Contains(listenerwire.AllFanoutWireTypes, name) {
			t.Errorf("the round trip of %s names no type of AllFanoutWireTypes", name)
		}
	}
	for _, name := range listenerwire.AllFanoutWireTypes {
		t.Run(name, func(t *testing.T) {
			roundTrip, ok := fanoutCodecs[name]
			if !ok {
				t.Fatalf("%s has no round trip in fanoutCodecs", name)
			}
			vectors, err := readFanoutVectors(name)
			if err != nil {
				t.Fatalf("%s has no committed vector: %v", name, err)
			}
			if vectors.Type != name || len(vectors.Valid) == 0 || len(vectors.Refused) == 0 {
				t.Fatalf("testdata/fanout/%s.json names type %q with %d valid and %d refused values; want %s with at least one of each",
					name, vectors.Type, len(vectors.Valid), len(vectors.Refused), name)
			}
			for _, row := range vectors.Valid {
				encoded, err := roundTrip([]byte(row.Value))
				if err != nil {
					t.Errorf("valid %q: %v", row.Name, err)
				} else if string(encoded) != row.canonical() {
					t.Errorf("valid %q encodes to\n%s\nwant\n%s", row.Name, encoded, row.canonical())
				}
			}
			for _, row := range vectors.Refused {
				if encoded, err := roundTrip([]byte(row.Value)); err == nil {
					t.Errorf("refused %q decodes, and encodes to %s", row.Name, encoded)
				}
			}
		})
	}
}

var maximalHolder = strings.Repeat("h", listenerwire.FanoutHolderMaxBytes)

func fanoutEncodedSize[T listenerwire.FanoutWireType](t *testing.T, v T) int {
	t.Helper()
	raw, err := listenerwire.EncodeFanout(v)
	if err != nil {
		t.Fatalf("EncodeFanout(maximal %T): %v", v, err)
	}
	return len(raw)
}

// requireFanoutRefused fails the test when v encodes: it is one past a bound of its record.
func requireFanoutRefused[T listenerwire.FanoutWireType](t *testing.T, what string, v T) {
	t.Helper()
	if raw, err := listenerwire.EncodeFanout(v); err == nil {
		t.Errorf("%s encodes to %d bytes, want a refusal", what, len(raw))
	}
}

// The owner key's value with every field at its longest, a term and three fence sequences of
// JSONSequenceMax, a holder of FanoutHolderMaxBytes, the phase damaged with its damaged record at
// its longest, the kind skipped_sequence, the stream ENVOY_NOTIFICATIONS, a stream identity of
// StreamIDMaxBytes and a sequence of JSONSequenceMax, and its gate at its longest, two stream
// identities of StreamIDMaxBytes and three sequences of JSONSequenceMax, encodes to exactly
// FanoutOwnerMaxBytes, and a holder or a stream identity one byte longer is refused.
func TestTheLargestFanoutOwnerEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	owner := largestFanoutOwner()
	if size := fanoutEncodedSize(t, owner); size != listenerwire.FanoutOwnerMaxBytes {
		t.Errorf("the largest owner encodes to %d bytes, want FanoutOwnerMaxBytes = %d", size, listenerwire.FanoutOwnerMaxBytes)
	}
	longer := owner
	longer.Holder += "h"
	requireFanoutRefused(t, "an owner whose holder is one byte past its bound", longer)
	damaged := *owner.Damaged
	damaged.StreamID += "s"
	longer = owner
	longer.Damaged = &damaged
	requireFanoutRefused(t, "an owner whose damaged stream identity is one byte past its bound", longer)
}

// The largest owner with no gate encodes to exactly 587 bytes, and FanoutOwnerMaxBytes is those
// bytes and the gate field at its longest, written out here: the bound rises by the gate alone, and
// the owner with its gate encodes to the owner without it and that field. A gate whose
// envoy_session_marks or envoy_fanout identity is one byte past StreamIDMaxBytes, or whose term is
// 0, is refused.
func TestTheLargestFanoutOwnerWithAGateEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	const withoutGateMaxBytes = 587
	gateField := fmt.Sprintf(`,"gate":{"marks_stream_id":%q,"fanout_stream_id":%q,"reconcile_gen":%d,"held_sessions":%d,"term":%d}`,
		maximalStreamID, maximalStreamID, maximalSeq, maximalSeq, maximalSeq)
	withGate, err := listenerwire.EncodeFanout(largestFanoutOwner())
	if err != nil {
		t.Fatalf("EncodeFanout(the largest owner): %v", err)
	}
	owner := largestFanoutOwner()
	owner.Gate = nil
	withoutGate, err := listenerwire.EncodeFanout(owner)
	if err != nil {
		t.Fatalf("EncodeFanout(the largest owner with no gate): %v", err)
	}
	if len(withoutGate) != withoutGateMaxBytes {
		t.Errorf("the largest owner with no gate encodes to %d bytes, want %d", len(withoutGate), withoutGateMaxBytes)
	}
	if want := withoutGateMaxBytes + len(gateField); listenerwire.FanoutOwnerMaxBytes != want {
		t.Errorf("FanoutOwnerMaxBytes = %d, want %d: %d bytes with no gate and %d of the largest gate field", listenerwire.FanoutOwnerMaxBytes, want, withoutGateMaxBytes, len(gateField))
	}
	if want := string(withoutGate[:len(withoutGate)-1]) + gateField + "}"; string(withGate) != want {
		t.Errorf("the largest owner encodes to\n%s\nwant the owner with no gate and the largest gate field\n%s", withGate, want)
	}
	for _, over := range []struct {
		what   string
		change func(*listenerwire.FanoutGate)
	}{
		{"an owner whose gate's envoy_session_marks identity is one byte past its bound", func(g *listenerwire.FanoutGate) { g.MarksStreamID += "s" }},
		{"an owner whose gate's envoy_fanout identity is one byte past its bound", func(g *listenerwire.FanoutGate) { g.FanoutStreamID += "s" }},
		{"an owner whose gate's term is 0", func(g *listenerwire.FanoutGate) { g.Term = 0 }},
	} {
		refused := largestFanoutOwner()
		over.change(refused.Gate)
		requireFanoutRefused(t, over.what, refused)
	}
}

// largestFanoutOwner is the owner key's value with every field at its longest, its gate among them.
func largestFanoutOwner() listenerwire.FanoutOwner {
	return listenerwire.FanoutOwner{
		Term:            maximalSeq,
		Holder:          maximalHolder,
		Phase:           listenerwire.FanoutPhaseDamaged,
		CopyFenceSeq:    maximalSeq,
		MailboxFenceSeq: maximalSeq,
		ControlFenceSeq: &maximalSeq,
		Damaged: &listenerwire.FanoutDamage{
			Kind:     listenerwire.FanoutDamageKindSkippedSequence,
			Stream:   listenerwire.FanoutDamageStreamNotifications,
			StreamID: maximalStreamID,
			Seq:      maximalSeq,
		},
		Gate: &listenerwire.FanoutGate{
			MarksStreamID:  maximalStreamID,
			FanoutStreamID: maximalStreamID,
			ReconcileGen:   maximalSeq,
			HeldSessions:   maximalSeq,
			Term:           maximalSeq,
		},
	}
}

// An owner key's value and a checkpoint of a later release, each past its record's stated bytes
// only by fields this release does not know, decode and encode again to the same text, so a
// rollback to this release still reads the owner key and the checkpoint a later release wrote and
// writes their fields back unchanged. Each holds every field this release knows at its longest and
// beside them a later release's field: on the owner key a record of two stream identities of
// StreamIDMaxBytes and three sequences of JSONSequenceMax; on the checkpoint a time with nine
// fraction digits.
func TestAFanoutValuePastItsBoundOnlyByUnknownFieldsRoundTrips(t *testing.T) {
	t.Parallel()
	seq := strconv.FormatUint(maximalSeq, 10)
	owner := largestFanoutOwner()
	extended := owner
	extended.Unknown = listenerwire.FanoutUnknown{
		"later_gate": `{"fanout_stream_id":"` + maximalStreamID + `","reconcile_gen":` + seq + `,"held_sessions":` + seq +
			`,"marks_stream_id":"` + maximalStreamID + `","term":` + seq + `}`,
	}
	requireFanoutRoundTripPastBound(t, owner, extended, listenerwire.FanoutOwnerMaxBytes)

	checkpoint := largestFanoutCheckpoint()
	framed := checkpoint
	framed.Unknown = listenerwire.FanoutUnknown{"later_frontier_at": `"` + maximalTime.Format(time.RFC3339Nano) + `"`}
	requireFanoutRoundTripPastBound(t, checkpoint, framed, listenerwire.FanoutCheckpointMaxBytes)
}

// requireFanoutRoundTripPastBound fails the test unless known encodes within maxBytes, and v, known
// with the fields this release does not know, encodes past maxBytes, decodes to v, and encodes again
// to the same text.
func requireFanoutRoundTripPastBound[T listenerwire.FanoutWireType](t *testing.T, known, v T, maxBytes int) {
	t.Helper()
	if size := fanoutEncodedSize(t, known); size > maxBytes {
		t.Fatalf("the known fields of %T encode to %d bytes, past its bound %d", known, size, maxBytes)
	}
	raw, err := listenerwire.EncodeFanout(v)
	if err != nil {
		t.Fatalf("EncodeFanout(%T with the fields of a later release): %v", v, err)
	}
	if len(raw) <= maxBytes {
		t.Fatalf("%T with the fields of a later release encodes to %d bytes, within its bound %d", v, len(raw), maxBytes)
	}
	decoded, err := listenerwire.DecodeFanout[T](raw)
	if err != nil {
		t.Fatalf("DecodeFanout of %T at %d bytes, past its bound %d only by the fields of a later release: %v", v, len(raw), maxBytes, err)
	}
	if !reflect.DeepEqual(decoded, v) {
		t.Fatalf("%s decodes to %+v, want %+v", raw, decoded, v)
	}
	again, err := listenerwire.EncodeFanout(decoded)
	if err != nil || string(again) != string(raw) {
		t.Fatalf("the decoded %T encodes to %s, %v; want %s", v, again, err, raw)
	}
}

// A fence's body with every field at its longest encodes to exactly FanoutFenceMaxBytes.
func TestTheLargestFanoutFenceEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	fence := listenerwire.FanoutFence{Term: maximalSeq, Holder: maximalHolder, Phase: listenerwire.FanoutPhaseAcquiring, FenceSeq: maximalSeq}
	if size := fanoutEncodedSize(t, fence); size != listenerwire.FanoutFenceMaxBytes {
		t.Errorf("the largest fence encodes to %d bytes, want FanoutFenceMaxBytes = %d", size, listenerwire.FanoutFenceMaxBytes)
	}
}

// The liveness bucket's value with a holder of FanoutHolderMaxBytes and a term of JSONSequenceMax
// encodes to exactly FanoutLivenessMaxBytes, and a holder one byte longer is refused.
func TestTheLargestFanoutLivenessEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	liveness := listenerwire.FanoutLiveness{Holder: maximalHolder, Term: maximalSeq}
	if size := fanoutEncodedSize(t, liveness); size != listenerwire.FanoutLivenessMaxBytes {
		t.Errorf("the largest liveness encodes to %d bytes, want FanoutLivenessMaxBytes = %d", size, listenerwire.FanoutLivenessMaxBytes)
	}
	liveness.Holder += "h"
	requireFanoutRefused(t, "a liveness whose holder is one byte past its bound", liveness)
}

// The checkpoint's codec is version 3, and the checkpoint with every field at its longest encodes
// to exactly FanoutCheckpointMaxBytes: ten stream identities of StreamIDMaxBytes (the source, the
// mailboxes, the cut, the applied pass's two, the lowest held source, the first unlinked position,
// the first withheld source and both readers' buckets), ten sequences of JSONSequenceMax, a
// recovery id of FanoutRecoveryIDMaxBytes each one JSON writes as two, and a last pass time and an
// ends frontier with nine fraction digits each. The ends frontier adds exactly 52 bytes, its name
// and a time of nine fraction digits in UTC in quotes. A recovery id one byte longer is refused.
func TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	if listenerwire.FanoutCheckpointCodecVersion != 3 {
		t.Errorf("FanoutCheckpointCodecVersion = %d, want 3", listenerwire.FanoutCheckpointCodecVersion)
	}
	checkpoint := largestFanoutCheckpoint()
	size := fanoutEncodedSize(t, checkpoint)
	t.Logf("the largest checkpoint encodes to %d bytes", size)
	if size != listenerwire.FanoutCheckpointMaxBytes {
		t.Errorf("the largest checkpoint encodes to %d bytes, want FanoutCheckpointMaxBytes = %d", size, listenerwire.FanoutCheckpointMaxBytes)
	}
	noFrontier := checkpoint
	noFrontier.EndsFrontierAt = time.Time{}
	if added := size - fanoutEncodedSize(t, noFrontier); added != 52 {
		t.Errorf("the ends frontier at its widest adds %d bytes to the largest checkpoint, want 52", added)
	}
	overRecovery := checkpoint
	overRecovery.RecoveryID += "r"
	requireFanoutRefused(t, "a checkpoint whose recovery id is one byte past its bound", overRecovery)
}

// largestFanoutCheckpoint is the checkpoint with every field at its longest.
func largestFanoutCheckpoint() listenerwire.FanoutCheckpoint {
	return listenerwire.FanoutCheckpoint{
		SourceStreamID:      maximalStreamID,
		SourceSeq:           maximalSeq,
		MailboxStreamID:     maximalStreamID,
		CoveredCopySeq:      &maximalSeq,
		RecoveryID:          wideText(listenerwire.FanoutRecoveryIDMaxBytes),
		RestoredThrough:     &maximalSeq,
		CutStreamID:         maximalStreamID,
		CutSeq:              &maximalSeq,
		PassStreamID:        maximalStreamID,
		PassControlStreamID: maximalStreamID,
		LastPassSeq:         &maximalSeq,
		LastPassAt:          maximalTime,
		EndsFrontierAt:      maximalTime,
		LowestHeldStreamID:  maximalStreamID,
		LowestHeldSeq:       &maximalSeq,
		UnlinkedStreamID:    maximalStreamID,
		UnlinkedSeq:         &maximalSeq,
		WithheldStreamID:    maximalStreamID,
		WithheldSeq:         &maximalSeq,
		PresenceStreamID:    maximalStreamID,
		PresenceSeq:         &maximalSeq,
		PositionsStreamID:   maximalStreamID,
		PositionsSeq:        &maximalSeq,
	}
}

// A checkpoint holds each of its pairs whole or not at all: the identity and the sequence of the
// lowest held source, of the first unlinked position, of the first withheld source and of each
// reader's position, and the applied pass's identity, sequence and stored time. With every field
// at its longest it decodes, and with one member of a pair taken out it is refused.
func TestAFanoutCheckpointRefusesOneHalfOfAPair(t *testing.T) {
	t.Parallel()
	raw, err := listenerwire.EncodeFanout(largestFanoutCheckpoint())
	if err != nil {
		t.Fatalf("EncodeFanout(the largest checkpoint): %v", err)
	}
	var whole map[string]json.RawMessage
	if err := json.Unmarshal(raw, &whole); err != nil {
		t.Fatalf("read the largest checkpoint back: %v", err)
	}
	for _, pair := range [][]string{
		{"lowest_held_stream_id", "lowest_held_seq"},
		{"unlinked_stream_id", "unlinked_seq"},
		{"withheld_stream_id", "withheld_seq"},
		{"presence_stream_id", "presence_seq"},
		{"positions_stream_id", "positions_seq"},
		{"pass_stream_id", "last_pass_seq", "last_pass_at"},
	} {
		for _, out := range pair {
			half := maps.Clone(whole)
			delete(half, out)
			text, err := json.Marshal(half)
			if err != nil {
				t.Fatalf("write the checkpoint without %s: %v", out, err)
			}
			if got, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](text); err == nil {
				t.Errorf("a checkpoint holding %v without %s decodes, to %+v", pair, out, got)
			}
		}
		none := maps.Clone(whole)
		for _, out := range pair {
			delete(none, out)
		}
		text, err := json.Marshal(none)
		if err != nil {
			t.Fatalf("write the checkpoint without %v: %v", pair, err)
		}
		if _, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](text); err != nil {
			t.Errorf("a checkpoint holding none of %v is refused: %v", pair, err)
		}
	}
}

// A nonce key's value with a 32-character nonce and a settling sequence of JSONSequenceMax encodes
// to exactly FanoutNonceMaxBytes, and a nonce one character longer is refused.
func TestTheLargestFanoutNonceEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	nonce := listenerwire.FanoutNonce{Nonce: strings.Repeat("f", 32), SettleSeq: maximalSeq}
	size := fanoutEncodedSize(t, nonce)
	t.Logf("the largest nonce encodes to %d bytes", size)
	if size != listenerwire.FanoutNonceMaxBytes {
		t.Errorf("the largest nonce encodes to %d bytes, want FanoutNonceMaxBytes = %d", size, listenerwire.FanoutNonceMaxBytes)
	}
	nonce.Nonce += "f"
	requireFanoutRefused(t, "a nonce one character past its length", nonce)
}

// The held context state with every field at its longest, the status registered, a change id, a
// cut, a retirement sequence, a revision, an epoch, a count of authority parts and an absence clock
// of JSONSequenceMax, FanoutContextTopicsMax accepted and as many followed topic digests, a presence
// time with nine fraction digits, and a hold position of a stream identity of StreamIDMaxBytes and
// a sequence of JSONSequenceMax with a hold time of nine fraction digits, encodes to exactly
// FanoutContextStateMaxBytes, which holds no topic's text. One digest more in either set is
// refused, and so is a digest that is not 64 lowercase hexadecimal characters. A held value whose
// head is not in force holds the hold position and no cut, and a hold sequence without its stream
// identity is refused.
func TestTheLargestFanoutContextStateEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	digests := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("%064x", i)
		}
		return out
	}
	state := listenerwire.FanoutContextState{
		Status:       listenerwire.FanoutContextStatusRegistered,
		Change:       strings.Repeat("f", 32),
		Cut:          &maximalSeq,
		RetiredSeq:   &maximalSeq,
		Revision:     maximalSeq,
		Epoch:        maximalSeq,
		Parts:        maximalSeq,
		Accepted:     digests(listenerwire.FanoutContextTopicsMax),
		Follows:      digests(listenerwire.FanoutContextTopicsMax),
		PresenceAt:   maximalTime,
		AbsenceMs:    maximalSeq,
		HoldStreamID: maximalStreamID,
		HoldSeq:      &maximalSeq,
		HoldAt:       maximalTime,
	}
	size := fanoutEncodedSize(t, state)
	t.Logf("the largest context state encodes to %d bytes", size)
	if size != listenerwire.FanoutContextStateMaxBytes {
		t.Errorf("the largest context state encodes to %d bytes, want FanoutContextStateMaxBytes = %d", size, listenerwire.FanoutContextStateMaxBytes)
	}
	overAccepted := state
	overAccepted.Accepted = digests(listenerwire.FanoutContextTopicsMax + 1)
	requireFanoutRefused(t, "a context state of one accepted digest past its bound", overAccepted)
	overFollows := state
	overFollows.Follows = digests(listenerwire.FanoutContextTopicsMax + 1)
	requireFanoutRefused(t, "a context state of one followed digest past its bound", overFollows)
	upper := state
	upper.Follows = []string{strings.Repeat("A", 64)}
	requireFanoutRefused(t, "a context state whose followed digest is in upper case", upper)
	unresolved := state
	unresolved.Cut = nil
	raw, err := listenerwire.EncodeFanout(unresolved)
	if err != nil {
		t.Fatalf("EncodeFanout(a held value with no cut): %v", err)
	}
	if back, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](raw); err != nil || back.Cut != nil || back.HoldSeq == nil || *back.HoldSeq != maximalSeq {
		t.Errorf("a held value with no cut reads back as %+v, %v; want its hold position and no cut", back, err)
	}
	half := state
	half.HoldStreamID = ""
	requireFanoutRefused(t, "a context state whose hold sequence has no stream identity", half)
}

// One project's authority state is bounded by its encoding rather than by a count of keys: a state
// with partition 0's floor at its longest, a private visibility and two revisions of
// JSONSequenceMax, whose keys bring it to exactly FanoutAuthorityStateMaxBytes, is written and read
// back, and one key more is refused by the encoder, and one byte more by the decoder, each naming
// the record and its bound.
func TestTheLargestFanoutAuthorityStateEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	state := listenerwire.FanoutAuthorityState{
		Project:         "P000000000",
		Keys:            []string{},
		PassSeq:         &maximalSeq,
		PassAt:          maximalTime,
		FloorVisibility: listenerwire.FanoutProjectVisibilityPrivate,
		FloorRevision:   &maximalSeq,
		EmptiedRevision: &maximalSeq,
	}
	key := func(i int) string { return fmt.Sprintf("o%07d.r", i) }
	base := fanoutEncodedSize(t, state)
	state.Keys = []string{key(0)}
	one := fanoutEncodedSize(t, state) - base
	// Each key after the first adds its encoding and a comma; the room left after the last whole
	// one is filled by the last key's repository token: '"', each one JSON writes as two, and one
	// 'x' for an odd byte.
	count := 1 + (listenerwire.FanoutAuthorityStateMaxBytes-base-one)/(one+1)
	room := listenerwire.FanoutAuthorityStateMaxBytes - base - one - (count-1)*(one+1)
	state.Keys = make([]string, count)
	for i := range count {
		state.Keys[i] = key(i)
	}
	state.Keys[count-1] += wideText(room/2) + strings.Repeat("x", room%2)
	raw, err := listenerwire.EncodeFanout(state)
	if err != nil {
		t.Fatalf("EncodeFanout(the largest authority state): %v", err)
	}
	t.Logf("the largest authority state holds %d keys and encodes to %d bytes", count, len(raw))
	if len(raw) != listenerwire.FanoutAuthorityStateMaxBytes {
		t.Fatalf("the largest authority state encodes to %d bytes, want FanoutAuthorityStateMaxBytes = %d", len(raw), listenerwire.FanoutAuthorityStateMaxBytes)
	}
	if _, err := listenerwire.DecodeFanout[listenerwire.FanoutAuthorityState](raw); err != nil {
		t.Errorf("DecodeFanout(the largest authority state): %v", err)
	}
	bound := strconv.Itoa(listenerwire.FanoutAuthorityStateMaxBytes)
	over := state
	over.Keys = append(slices.Clone(state.Keys), key(count))
	if raw, err := listenerwire.EncodeFanout(over); err == nil {
		t.Errorf("an authority state of one key past its bound encodes to %d bytes, want a refusal", len(raw))
	} else if !strings.Contains(err.Error(), "FanoutAuthorityState") || !strings.Contains(err.Error(), bound) {
		t.Errorf("an authority state past its bound is refused with %q, want the refusal to name FanoutAuthorityState and %s", err, bound)
	}
	longer := strings.Replace(string(raw), `,"pass_seq"`, ` ,"pass_seq"`, 1)
	if _, err := listenerwire.DecodeFanout[listenerwire.FanoutAuthorityState]([]byte(longer)); err == nil {
		t.Errorf("an authority state one byte past FanoutAuthorityStateMaxBytes decodes")
	} else if !strings.Contains(err.Error(), "FanoutAuthorityState") || !strings.Contains(err.Error(), bound) {
		t.Errorf("an authority state one byte past its bound is refused with %q, want the refusal to name FanoutAuthorityState and %s", err, bound)
	}
}

// wakeKeyValueMaxBytes is the value bytes envoy_fanout's wake-key capacity row counts for a key,
// rB(90, 597, 4,099), which a wake key's largest value stays within.
const wakeKeyValueMaxBytes = 4099

// A wake key's value with every field at its longest, a session id of NativeSessionIDMaxBytes, a
// stream identity of StreamIDMaxBytes and FanoutWakeProjectsMax owed wakes, each a project key of
// ProjectKeyMaxBytes, the kind followed_topic and a sequence of JSONSequenceMax, encodes to exactly
// FanoutWakeMaxBytes, within the wake-key row's value bytes; one wake more, a session id one byte
// longer, a project named twice and projects out of order are refused.
func TestTheLargestFanoutWakeEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	wakes := func(n int) []listenerwire.FanoutOwedWake {
		out := make([]listenerwire.FanoutOwedWake, n)
		for i := range out {
			out[i] = listenerwire.FanoutOwedWake{Project: fmt.Sprintf("P%09d", i), Kind: listenerwire.FanoutWakeKindFollowedTopic, SourceSeq: maximalSeq}
		}
		return out
	}
	wake := listenerwire.FanoutWake{Session: maximalSessionID, SourceStreamID: maximalStreamID, Wakes: wakes(listenerwire.FanoutWakeProjectsMax)}
	size := fanoutEncodedSize(t, wake)
	t.Logf("the largest wake key value encodes to %d bytes", size)
	if size != listenerwire.FanoutWakeMaxBytes {
		t.Errorf("the largest wake key value encodes to %d bytes, want FanoutWakeMaxBytes = %d", size, listenerwire.FanoutWakeMaxBytes)
	}
	if listenerwire.FanoutWakeMaxBytes > wakeKeyValueMaxBytes {
		t.Errorf("FanoutWakeMaxBytes = %d, past the wake-key row's %d value bytes", listenerwire.FanoutWakeMaxBytes, wakeKeyValueMaxBytes)
	}
	more := wake
	more.Wakes = wakes(listenerwire.FanoutWakeProjectsMax + 1)
	requireFanoutRefused(t, "a wake key value with one wake past FanoutWakeProjectsMax", more)
	longer := wake
	longer.Session += "s"
	requireFanoutRefused(t, "a wake key value whose session id is one byte past its bound", longer)
	twice := wake
	twice.Wakes = slices.Clone(wake.Wakes[:2])
	twice.Wakes[1].Project = twice.Wakes[0].Project
	requireFanoutRefused(t, "a wake key value that names a project twice", twice)
	reversed := wake
	reversed.Wakes = []listenerwire.FanoutOwedWake{wake.Wakes[1], wake.Wakes[0]}
	requireFanoutRefused(t, "a wake key value whose projects are out of order", reversed)
}
