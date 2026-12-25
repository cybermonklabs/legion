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
// JSONSequenceMax, a holder of FanoutHolderMaxBytes and the phase damaged with its damaged record at
// its longest, the kind skipped_sequence, the stream ENVOY_NOTIFICATIONS, a stream identity of
// StreamIDMaxBytes and a sequence of JSONSequenceMax, encodes to exactly FanoutOwnerMaxBytes, and a
// holder or a stream identity one byte longer is refused.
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

// largestFanoutOwner is the owner key's value with every field at its longest.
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
	}
}

// An owner key's value and a checkpoint of a later release, each past its record's stated bytes
// only by fields this release does not know, decode and encode again to the same text, so a
// rollback to this release still reads the owner key and the checkpoint a later release wrote and
// writes their fields back unchanged. Each holds every field this release knows at its longest and
// beside them the later release's field at its longest: on the owner key the marks gate record,
// two stream identities of StreamIDMaxBytes and a reconcile_gen, a count of held sessions and a term
// of JSONSequenceMax; on the checkpoint ends_frontier_at, a time with nine fraction digits.
func TestAFanoutValuePastItsBoundOnlyByUnknownFieldsRoundTrips(t *testing.T) {
	t.Parallel()
	seq := strconv.FormatUint(maximalSeq, 10)
	owner := largestFanoutOwner()
	gated := owner
	gated.Unknown = listenerwire.FanoutUnknown{
		"gate": `{"fanout_stream_id":"` + maximalStreamID + `","reconcile_gen":` + seq + `,"held_sessions":` + seq +
			`,"marks_stream_id":"` + maximalStreamID + `","term":` + seq + `}`,
	}
	requireFanoutRoundTripPastBound(t, owner, gated, listenerwire.FanoutOwnerMaxBytes)

	checkpoint := largestFanoutCheckpoint()
	framed := checkpoint
	framed.Unknown = listenerwire.FanoutUnknown{"ends_frontier_at": `"` + maximalTime.Format(time.RFC3339Nano) + `"`}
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

// TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes measures the version 3 checkpoint with
// every field at its longest, including its maximum partition count and eleven stream identities
// (the source, the mailboxes, the cut, the applied pass's two, the lowest held source, the first
// unlinked position, the first withheld source, both readers' buckets and the cursor's head source),
// thirteen sequences of JSONSequenceMax, a recovery id of FanoutRecoveryIDMaxBytes each one JSON
// writes as two, a last pass time and a start wait time with nine fraction digits, the cursor's
// longest phase rebuild_complete and a mailbox hash of 64 characters, and an open rebuild at its
// longest: a stream identity, three sequences, a wait time with nine fraction digits,
// FanoutRebuildRestoresMax recovery ids as wide as the checkpoint's, and FanoutRebuildGapsMax
// stream_replaced gaps, each with a stream identity and a sequence. A recovery id one byte longer,
// a fourth restore and a fourth gap are each refused.
func TestTheLargestFanoutCheckpointEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	checkpoint := largestFanoutCheckpoint()
	size := fanoutEncodedSize(t, checkpoint)
	t.Logf("the largest checkpoint encodes to %d bytes", size)
	if size != listenerwire.FanoutCheckpointMaxBytes {
		t.Errorf("the largest checkpoint encodes to %d bytes, want FanoutCheckpointMaxBytes = %d", size, listenerwire.FanoutCheckpointMaxBytes)
	}
	overRecovery := checkpoint
	overPartitions := uint64(listenerwire.FanoutMaxPartitions + 1)
	tooMany := checkpoint
	tooMany.Partitions = &overPartitions
	requireFanoutRefused(t, "a checkpoint naming one partition past its bound", tooMany)
	zeroPartitions := uint64(0)
	noPartitions := checkpoint
	noPartitions.Partitions = &zeroPartitions
	requireFanoutRefused(t, "a checkpoint naming zero partitions", noPartitions)
	overRecovery.RecoveryID += "r"
	requireFanoutRefused(t, "a checkpoint whose recovery id is one byte past its bound", overRecovery)
	fourthRestore := largestFanoutCheckpoint()
	fourthRestore.OpenRebuild.RecoveryIDs = append(fourthRestore.OpenRebuild.RecoveryIDs, "restore-4")
	requireFanoutRefused(t, "an open rebuild that owes a fourth restore's rebuild_complete", fourthRestore)
	fourthGap := largestFanoutCheckpoint()
	fourthGap.OpenRebuild.Gaps = append(fourthGap.OpenRebuild.Gaps, listenerwire.FanoutRebuildGap{
		Kind: listenerwire.FanoutRebuildGapKindRetention, StreamID: "src-4", FirstSeq: 1,
	})
	requireFanoutRefused(t, "an open rebuild that owes a fourth gap", fourthGap)
}

// largestFanoutCheckpoint is the checkpoint with every field at its longest.
func largestFanoutCheckpoint() listenerwire.FanoutCheckpoint {
	open := &listenerwire.FanoutOpenRebuild{StreamID: maximalStreamID, After: maximalSeq, Through: &maximalSeq, Progress: &maximalSeq, WaitSince: maximalTime}
	open.RecoveryIDs = largestRecoveryIDs()
	for i := range listenerwire.FanoutRebuildGapsMax {
		open.Gaps = append(open.Gaps, listenerwire.FanoutRebuildGap{
			Kind:     listenerwire.FanoutRebuildGapKindStreamReplaced,
			StreamID: maximalStreamID[:len(maximalStreamID)-1] + strconv.Itoa(i),
			FirstSeq: maximalSeq,
		})
	}
	partitions := uint64(listenerwire.FanoutMaxPartitions)
	return listenerwire.FanoutCheckpoint{
		SourceStreamID:      maximalStreamID,
		SourceSeq:           maximalSeq,
		MailboxStreamID:     maximalStreamID,
		Partitions:          &partitions,
		CoveredCopySeq:      &maximalSeq,
		OpenCopyFloorSeq:    &maximalSeq,
		RecoveryID:          wideText(listenerwire.FanoutRecoveryIDMaxBytes),
		RestoredThrough:     &maximalSeq,
		CutStreamID:         maximalStreamID,
		CutSeq:              &maximalSeq,
		PassStreamID:        maximalStreamID,
		PassControlStreamID: maximalStreamID,
		LastPassSeq:         &maximalSeq,
		LastPassAt:          maximalTime,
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
		OpenRebuild:         open,
		StartWaitSince:      maximalTime,
		CursorStreamID:      maximalStreamID,
		CursorSeq:           &maximalSeq,
		CursorPhase:         listenerwire.FanoutCursorPhaseRebuildComplete,
		CursorMailboxHash:   strings.Repeat("f", 64),
		BackfillThrough:     &maximalSeq,
		RetentionFirstSeq:   &maximalSeq,
	}
}

// largestRecoveryIDs is FanoutRebuildRestoresMax recovery ids of FanoutRecoveryIDMaxBytes bytes each
// one JSON writes as two, each its own.
func largestRecoveryIDs() []string {
	ids := make([]string, 0, listenerwire.FanoutRebuildRestoresMax)
	for i := range listenerwire.FanoutRebuildRestoresMax {
		ids = append(ids, wideToken(i, 2, listenerwire.FanoutRecoveryIDMaxBytes))
	}
	return ids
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

// A nonce key's value with a 32-character nonce, a settling sequence of JSONSequenceMax, an owning
// source of a stream identity of StreamIDMaxBytes and a sequence of JSONSequenceMax, the longest
// phase rebuild_complete and a mailbox hash of 64 characters encodes to exactly
// FanoutNonceMaxBytes, and a nonce one character longer and a mailbox hash one character longer
// are each refused.
func TestTheLargestFanoutNonceEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	largest := func() listenerwire.FanoutNonce {
		return listenerwire.FanoutNonce{
			Nonce: strings.Repeat("f", 32), SettleSeq: maximalSeq,
			SourceStreamID: maximalStreamID, SourceSeq: &maximalSeq,
			Phase: listenerwire.FanoutCursorPhaseRebuildComplete, MailboxHash: strings.Repeat("f", 64),
		}
	}
	nonce := largest()
	size := fanoutEncodedSize(t, nonce)
	t.Logf("the largest nonce encodes to %d bytes", size)
	if size != listenerwire.FanoutNonceMaxBytes {
		t.Errorf("the largest nonce encodes to %d bytes, want FanoutNonceMaxBytes = %d", size, listenerwire.FanoutNonceMaxBytes)
	}
	nonce.Nonce += "f"
	requireFanoutRefused(t, "a nonce one character past its length", nonce)
	nonce = largest()
	nonce.MailboxHash += "f"
	requireFanoutRefused(t, "a mailbox hash one character past its length", nonce)
}

// The held context state with every field at its longest, the status registered, a change id, a
// cut, its registration marker's stream identity and registration origin of StreamIDMaxBytes each
// and registration revision, a retirement sequence, a revision, an epoch, a count of authority
// parts and an absence clock of JSONSequenceMax, FanoutContextTopicsMax accepted and as many
// followed topic digests, a presence time with nine fraction digits, a hold position of a stream
// identity of StreamIDMaxBytes and a sequence of JSONSequenceMax with a hold time of nine fraction
// digits, an owed end phase of a stream identity of StreamIDMaxBytes, a sequence of JSONSequenceMax
// and FanoutRebuildRestoresMax recovery ids of FanoutRecoveryIDMaxBytes bytes each one JSON writes
// as two, and a writer record of the kind backfill, two stream identities of StreamIDMaxBytes,
// three sequences of JSONSequenceMax and a settled time of nine fraction digits, encodes to exactly
// FanoutContextStateMaxBytes, which holds no topic's text. One digest more in either set is
// refused, and so is a digest that is not 64 lowercase hexadecimal characters. A held value whose
// head is not in force holds the hold position and no cut, and a hold sequence without its stream
// identity is refused, as is a registration marker's identity without its revision, an owed end
// phase without its recovery ids, with an empty list of them or with a fourth, a writer record
// without its last sequence and one of a kind outside its closed list.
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
		Status:                listenerwire.FanoutContextStatusRegistered,
		Change:                strings.Repeat("f", 32),
		Cut:                   &maximalSeq,
		CutStreamID:           maximalStreamID,
		RegistrationOrigin:    maximalStreamID,
		RegistrationRevision:  &maximalSeq,
		RetiredSeq:            &maximalSeq,
		Revision:              &maximalSeq,
		Epoch:                 &maximalSeq,
		Parts:                 &maximalSeq,
		Accepted:              digests(listenerwire.FanoutContextTopicsMax),
		Follows:               digests(listenerwire.FanoutContextTopicsMax),
		PresenceAt:            maximalTime,
		AbsenceMs:             maximalSeq,
		HoldStreamID:          maximalStreamID,
		HoldSeq:               &maximalSeq,
		HoldAt:                maximalTime,
		RebuildEndStreamID:    maximalStreamID,
		RebuildEndSeq:         &maximalSeq,
		RebuildEndRecoveryIDs: largestRecoveryIDs(),
		WriterKind:            listenerwire.FanoutWriterKindBackfill,
		WriterStreamID:        maximalStreamID,
		WriterStartSeq:        &maximalSeq,
		WriterMailboxStreamID: maximalStreamID,
		WriterFirstSeq:        &maximalSeq,
		WriterLastSeq:         &maximalSeq,
		WriterSettledAt:       maximalTime,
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
	unresolved.Cut, unresolved.CutStreamID, unresolved.RegistrationOrigin, unresolved.RegistrationRevision = nil, "", "", nil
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
	halfRegistration := state
	halfRegistration.RegistrationRevision = nil
	requireFanoutRefused(t, "a context state whose registration marker's identity has no revision", halfRegistration)
	halfWriter := state
	halfWriter.WriterLastSeq = nil
	requireFanoutRefused(t, "a context state whose writer record has no last sequence", halfWriter)
	halfEnd := state
	halfEnd.RebuildEndRecoveryIDs = nil
	requireFanoutRefused(t, "a context state whose owed end phase has no recovery ids", halfEnd)
	emptyEnd := state
	emptyEnd.RebuildEndRecoveryIDs = []string{}
	requireFanoutRefused(t, "a context state whose owed end phase has an empty list of recovery ids", emptyEnd)
	fourthEnd := state
	fourthEnd.RebuildEndRecoveryIDs = append(largestRecoveryIDs(), "restore-4")
	requireFanoutRefused(t, "a context state whose owed end phase names a fourth recovery id", fourthEnd)
	otherWriter := state
	otherWriter.WriterKind = "rebuild"
	requireFanoutRefused(t, "a context state whose writer is of a kind outside its closed list", otherWriter)
}

// One project's authority state is bounded by its encoding rather than by a count of keys: a state
// with its pass and its visibility in force at their longest, the visibility private, its revision
// JSONSequenceMax and its covered time with nine fraction digits, and partition 0's floor at its
// longest, a private visibility and two revisions of JSONSequenceMax, whose keys bring it to
// exactly FanoutAuthorityStateMaxBytes, is written and read back, and one key more is refused by
// the encoder, and one byte more by the decoder, each naming the record and its bound.
func TestTheLargestFanoutAuthorityStateEncodesWithinItsStatedBytes(t *testing.T) {
	t.Parallel()
	state := listenerwire.FanoutAuthorityState{
		Project:                "P000000000",
		Keys:                   []string{},
		PassSeq:                &maximalSeq,
		PassAt:                 maximalTime,
		PassVisibility:         listenerwire.FanoutProjectVisibilityPrivate,
		PassVisibilityRevision: &maximalSeq,
		PassVisibilityAt:       maximalTime,
		FloorVisibility:        listenerwire.FanoutProjectVisibilityPrivate,
		FloorRevision:          &maximalSeq,
		EmptiedRevision:        &maximalSeq,
	}
	key := func(i int) string { return fmt.Sprintf("o%07d.r", i) }
	base := fanoutEncodedSize(t, state)
	t.Logf("the authority state with no key encodes to %d bytes", base)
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
