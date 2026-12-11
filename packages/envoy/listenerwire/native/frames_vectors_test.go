//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type frameRefusal struct {
	Reason string `json:"reason"`
	Header string `json:"header"`
}

type gapVector struct {
	Name               string `json:"name"`
	RoleMailboxSubject string `json:"role_mailbox_subject"`
	MailboxStreamID    string `json:"mailbox_stream_id"`
}

type frameVectors struct {
	Builds []struct {
		Name  string `json:"name"`
		Input struct {
			Kind   string `json:"kind"`
			Stored struct {
				Subject    string      `json:"subject"`
				Sequence   uint64      `json:"sequence,string"`
				StoredAtNs int64       `json:"stored_at_ns,string"`
				Headers    [][2]string `json:"headers"`
			} `json:"stored"`
			ReadStreamID     string `json:"read_stream_id"`
			RequestID        string `json:"request_id"`
			LastSequence     uint64 `json:"last_sequence,string"`
			Holder           string `json:"holder"`
			HolderGeneration uint64 `json:"holder_generation,string"`
			HolderEpoch      uint64 `json:"holder_epoch,string"`
		} `json:"input"`
		Headers [][2]string   `json:"headers"`
		Refused *frameRefusal `json:"refused"`
	} `json:"builds"`
	Decodes []struct {
		Name    string          `json:"name"`
		Headers [][2]string     `json:"headers"`
		Frame   json.RawMessage `json:"frame"`
		Refused *frameRefusal   `json:"refused"`
	} `json:"decodes"`
	SameGapDigest      [][]string `json:"same_gap_digest"`
	DistinctGapDigests [][]string `json:"distinct_gap_digests"`
	GapDigests         []struct {
		gapVector
		CoveredSeq uint64 `json:"covered_seq,string"`
		Digest     string `json:"digest"`
	} `json:"gap_digests"`
	RangeDigests []struct {
		gapVector
		From    uint64 `json:"from,string"`
		Through uint64 `json:"through,string"`
		Digest  string `json:"digest"`
		Refused bool   `json:"refused"`
	} `json:"range_digests"`
	CurrentHistory []struct {
		gapVector
		Covered struct {
			Seq              uint64  `json:"seq,string"`
			Copy             string  `json:"copy"`
			RecoveredThrough *string `json:"recovered_through"`
			LostMarkerSeq    *string `json:"lost_marker_seq"`
		} `json:"covered"`
		CurrentSeq string `json:"current_seq"`
		Digest     string `json:"digest"`
		Refused    bool   `json:"refused"`
	} `json:"current_history"`
	CatchupGaps []struct {
		Name    string          `json:"name"`
		Gap     json.RawMessage `json:"gap"`
		Decoded *struct {
			Kind     string `json:"kind"`
			FirstSeq uint64 `json:"first_seq,string"`
		} `json:"decoded"`
		Refused bool `json:"refused"`
	} `json:"catchup_gaps"`
	ServiceFrameHeaderMaxBytes int `json:"service_frame_header_max_bytes"`
}

// frameJSON is f as a vector writes a decoded frame, byte for byte: the TypeScript twin's field
// order, sequences as decimal strings.
func frameJSON(t *testing.T, f native.Frame) []byte {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(f); err != nil {
		t.Fatalf("encode the frame: %v", err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

func compactJSON(t *testing.T, raw []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		t.Fatalf("compact %s: %v", raw, err)
	}
	return out.Bytes()
}

func checkRefusal(t *testing.T, err error, want *frameRefusal) {
	t.Helper()
	var refused *native.FrameError
	if !errors.As(err, &refused) {
		t.Fatalf("error = %v, want the refusal %s %s", err, want.Reason, want.Header)
	}
	if refused.Reason != want.Reason || refused.Header != want.Header {
		t.Fatalf("refusal = %s %s, want %s %s", refused.Reason, refused.Header, want.Reason, want.Header)
	}
}

func optionalSeq(t *testing.T, value *string) *uint64 {
	t.Helper()
	if value == nil {
		return nil
	}
	seq, err := strconv.ParseUint(*value, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return &seq
}

// TestFrameVectors runs the committed frame vectors through the frame builder and decoder: a
// republished, a catch-up and a live role frame, each service frame missing each required header
// in turn, a live role frame without Envoy-Role-Predecessor, a service frame stamped with the read
// stream's identity rather than the stored copy's, role frames carrying the expired, lost and
// retention gaps (scalar and range), Nats-TTL on a republished and on a service frame, and the
// catch-up answer's gap kinds. Each output is byte-equal to the TypeScript twin's.
func TestFrameVectors(t *testing.T) {
	var vectors frameVectors
	readDeliveryVectors(t, "frames.json", &vectors)
	if len(vectors.Builds) < 16 || len(vectors.Decodes) < 68 || len(vectors.CatchupGaps) < 12 {
		t.Fatalf("frames.json holds fewer vectors than it did when this was written: %d builds, %d decodes, %d catch-up gaps",
			len(vectors.Builds), len(vectors.Decodes), len(vectors.CatchupGaps))
	}
	largest := 0
	for _, vector := range vectors.Builds {
		t.Run("build: "+vector.Name, func(t *testing.T) {
			in := vector.Input
			headers, err := native.BuildServiceFrame(native.ServiceFrame{
				Kind: in.Kind,
				Stored: native.StoredCopy{
					Subject:  in.Stored.Subject,
					Sequence: in.Stored.Sequence,
					StoredAt: time.Unix(0, in.Stored.StoredAtNs),
					Headers:  headerMap(in.Stored.Headers),
				},
				ReadStreamID:     in.ReadStreamID,
				RequestID:        in.RequestID,
				LastSequence:     in.LastSequence,
				Holder:           in.Holder,
				HolderGeneration: in.HolderGeneration,
				HolderEpoch:      in.HolderEpoch,
			})
			if vector.Refused != nil {
				checkRefusal(t, err, vector.Refused)
				return
			}
			if err != nil {
				t.Fatalf("BuildServiceFrame: %v", err)
			}
			if got := pairsOf(headers); !slices.Equal(got, vector.Headers) {
				t.Fatalf("headers = %q,\nwant %q", got, vector.Headers)
			}
			size := encodedSize(t, headers)
			if size > native.ServiceFrameHeaderMaxBytes {
				t.Fatalf("the frame's header block is %d bytes, past the bound %d", size, native.ServiceFrameHeaderMaxBytes)
			}
			largest = max(largest, size)
			frame, err := native.DecodeFrame(headers.Map())
			if err != nil {
				t.Fatalf("the built frame does not decode: %v", err)
			}
			if frame.MailboxStreamID != in.ReadStreamID {
				t.Fatalf("Envoy-Mailbox-Stream-Id = %s, want the read stream's %s", frame.MailboxStreamID, in.ReadStreamID)
			}
			if in.Kind == native.FrameKindRole {
				stored := headerMap(in.Stored.Headers)[native.HeaderRolePredecessor]
				if len(stored) != 1 || strconv.FormatUint(frame.LastSequence, 10) != stored[0] {
					t.Fatalf("Nats-Last-Sequence = %d, want the copy's stored %s %v", frame.LastSequence, native.HeaderRolePredecessor, stored)
				}
			}
		})
	}
	if largest != native.ServiceFrameHeaderMaxBytes || largest != vectors.ServiceFrameHeaderMaxBytes {
		t.Errorf("the largest built service frame is %d bytes, want the bound %d (committed %d)", largest, native.ServiceFrameHeaderMaxBytes, vectors.ServiceFrameHeaderMaxBytes)
	}

	for _, vector := range vectors.Decodes {
		t.Run("decode: "+vector.Name, func(t *testing.T) {
			frame, err := native.DecodeFrame(headerMap(vector.Headers))
			if vector.Refused != nil {
				checkRefusal(t, err, vector.Refused)
				return
			}
			if err != nil {
				t.Fatalf("DecodeFrame: %v", err)
			}
			if got, want := frameJSON(t, frame), compactJSON(t, vector.Frame); !bytes.Equal(got, want) {
				t.Fatalf("frame = %s,\nwant %s", got, want)
			}
			if frame.Item.Type == native.ItemTypeGap && frame.Item.Copy != nil {
				t.Fatal("a gap decodes with a data copy a reader could take for a handled message")
			}
		})
	}

	for _, vector := range vectors.CatchupGaps {
		t.Run("catch-up gap: "+vector.Name, func(t *testing.T) {
			gap, err := native.DecodeCatchupGap(vector.Gap)
			switch {
			case vector.Refused:
				if err == nil {
					t.Fatalf("taken as %+v, want refused", gap)
				}
			case err != nil:
				t.Fatalf("DecodeCatchupGap: %v", err)
			case vector.Decoded == nil:
				if gap != nil {
					t.Fatalf("gap = %+v, want none", gap)
				}
			case gap == nil || gap.Kind != vector.Decoded.Kind || gap.FirstSeq != vector.Decoded.FirstSeq:
				t.Fatalf("gap = %+v, want %+v", gap, vector.Decoded)
			}
		})
	}
}

// TestGapDigestVectors runs the committed GapDigest vectors of both forms: one message under two
// gap kinds has one digest, messages that differ in sequence, mailbox_stream_id or mailbox
// subject have different ones, no GapDigest equals a PublicationDigest, the retention descriptors
// (10, 30], (15, 30], (10, 35] and (10, 30] under another stream identity and the range (0, 5]
// have their committed range digests while (30, 30] and (35, 30] are refused, and the range
// (29, 30] is another digest than the scalar gap for 30. The current-history vectors use a message's
// own sequence while it is in the current stream history, its lost marker's after a recovery
// lost it, the same sequence after the role service deletes a settled copy, and refuse a sequence
// past a recovered stream's tail.
func TestGapDigestVectors(t *testing.T) {
	var vectors frameVectors
	readDeliveryVectors(t, "frames.json", &vectors)
	if len(vectors.GapDigests) < 5 || len(vectors.RangeDigests) < 8 || len(vectors.CurrentHistory) < 9 {
		t.Fatalf("frames.json holds fewer gap vectors than it did when this was written")
	}
	frameGap := func(name string) string {
		t.Helper()
		for _, vector := range vectors.Decodes {
			if vector.Name != name {
				continue
			}
			frame, err := native.DecodeFrame(headerMap(vector.Headers))
			if err != nil || frame.Item.Gap == nil || frame.Item.Gap.Digest == "" {
				t.Fatalf("%s decodes to no role gap: %v", name, err)
			}
			return frame.Item.Gap.Digest
		}
		t.Fatalf("no decode vector %q", name)
		return ""
	}
	for _, names := range vectors.SameGapDigest {
		first := frameGap(names[0])
		for _, name := range names[1:] {
			if digest := frameGap(name); digest != first {
				t.Errorf("one message under two kinds has two digests: %s for %q, %s for %q", first, names[0], digest, name)
			}
		}
	}
	for _, names := range vectors.DistinctGapDigests {
		seen := map[string]string{}
		for _, name := range names {
			digest := frameGap(name)
			if other, taken := seen[digest]; taken {
				t.Errorf("%q and %q share gap digest %s", other, name, digest)
			}
			seen[digest] = name
		}
	}

	var all []string
	for _, vector := range vectors.GapDigests {
		digest, err := native.GapDigest(vector.RoleMailboxSubject, vector.MailboxStreamID, vector.CoveredSeq)
		if err != nil || digest != vector.Digest {
			t.Errorf("%s: digest %s (%v), want %s", vector.Name, digest, err, vector.Digest)
		}
		all = append(all, digest)
	}
	for _, vector := range vectors.RangeDigests {
		digest, err := native.GapRangeDigest(vector.RoleMailboxSubject, vector.MailboxStreamID, vector.From, vector.Through)
		switch {
		case vector.Refused:
			if err == nil {
				t.Errorf("%s: digest %s, want the interval refused", vector.Name, digest)
			}
		case err != nil || digest != vector.Digest:
			t.Errorf("%s: digest %s (%v), want %s", vector.Name, digest, err, vector.Digest)
		default:
			all = append(all, digest)
		}
	}
	var publications digestVectors
	readDeliveryVectors(t, "digest.json", &publications)
	seen := map[string]bool{}
	for _, digest := range all {
		if seen[digest] {
			t.Errorf("two gap vectors share digest %s", digest)
		}
		seen[digest] = true
	}
	for _, publication := range publications.PublicationDigests {
		if seen[publication.Digest] {
			t.Errorf("a gap digest equals the publication digest of %q", publication.Name)
		}
	}

	for _, vector := range vectors.CurrentHistory {
		t.Run(vector.Name, func(t *testing.T) {
			seq, err := native.CurrentHistorySeq(native.CoveredMessage{
				Seq:              vector.Covered.Seq,
				Copy:             vector.Covered.Copy,
				RecoveredThrough: optionalSeq(t, vector.Covered.RecoveredThrough),
				LostMarkerSeq:    optionalSeq(t, vector.Covered.LostMarkerSeq),
			})
			if vector.Refused {
				if err == nil {
					t.Fatalf("current-history sequence %d, want refused", seq)
				}
				return
			}
			if err != nil || strconv.FormatUint(seq, 10) != vector.CurrentSeq {
				t.Fatalf("current-history sequence %d (%v), want %s", seq, err, vector.CurrentSeq)
			}
			digest, err := native.GapDigest(vector.RoleMailboxSubject, vector.MailboxStreamID, seq)
			if err != nil || digest != vector.Digest {
				t.Fatalf("digest %s (%v), want %s", digest, err, vector.Digest)
			}
		})
	}
}
