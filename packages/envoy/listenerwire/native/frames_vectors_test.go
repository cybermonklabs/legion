//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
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

// buildVector is a service frame's builder input and the headers it builds, or its refusal.
type buildVector struct {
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
		RetentionGap     bool   `json:"retention_gap"`
		Withheld         bool   `json:"withheld"`
		Holder           string `json:"holder"`
		HolderGeneration uint64 `json:"holder_generation,string"`
		HolderEpoch      uint64 `json:"holder_epoch,string"`
	} `json:"input"`
	Headers [][2]string   `json:"headers"`
	Refused *frameRefusal `json:"refused"`
}

// serviceFrame is the vector's input as BuildServiceFrame takes it.
func (v buildVector) serviceFrame() native.ServiceFrame {
	in := v.Input
	return native.ServiceFrame{
		Kind: in.Kind,
		Stored: native.StoredCopy{
			Subject:  in.Stored.Subject,
			Sequence: in.Stored.Sequence,
			StoredAt: time.Unix(0, in.Stored.StoredAtNs),
			Headers:  headersOf(in.Stored.Headers).Map(),
		},
		ReadStreamID:     in.ReadStreamID,
		RequestID:        in.RequestID,
		LastSequence:     in.LastSequence,
		RetentionGap:     in.RetentionGap,
		Withheld:         in.Withheld,
		Holder:           in.Holder,
		HolderGeneration: in.HolderGeneration,
		HolderEpoch:      in.HolderEpoch,
	}
}

// decodeVector is a frame's headers, with its message's body as UTF-8 text where it has one, and
// the frame they decode to, or its refusal.
type decodeVector struct {
	Name    string          `json:"name"`
	Headers [][2]string     `json:"headers"`
	Body    string          `json:"body"`
	Frame   json.RawMessage `json:"frame"`
	Refused *frameRefusal   `json:"refused"`
}

type frameVectors struct {
	Builds             []buildVector  `json:"builds"`
	Decodes            []decodeVector `json:"decodes"`
	WithheldGapBuilds  []buildVector  `json:"withheld_gap_builds"`
	WithheldGapDecodes []decodeVector `json:"withheld_gap_decodes"`
	GapMarkerDecodes   []decodeVector `json:"gap_marker_decodes"`
	SameGapDigest      [][]string     `json:"same_gap_digest"`
	DistinctGapDigests [][]string     `json:"distinct_gap_digests"`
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
		Name    string `json:"name"`
		Gap     string `json:"gap"`
		Decoded *struct {
			Kind     string `json:"kind"`
			FirstSeq uint64 `json:"first_seq,string"`
		} `json:"decoded"`
		Refused bool `json:"refused"`
	} `json:"catchup_gaps"`
	GapMarkerHeaders []struct {
		Name   string `json:"name"`
		Header string `json:"header"`
		Value  string `json:"value"`
		OK     bool   `json:"ok"`
	} `json:"gap_marker_headers"`
	GapLossRecordKeys []struct {
		Name    string `json:"name"`
		Loss    string `json:"loss"`
		Key     string `json:"key"`
		Refused bool   `json:"refused"`
	} `json:"gap_loss_record_keys"`
	SessionServiceFrameHeaderBaseBytes int `json:"session_service_frame_header_base_bytes"`
	RoleServiceFrameHeaderMaxBytes     int `json:"role_service_frame_header_max_bytes"`
	ServiceFrameHeaderBounds           []struct {
		ContextCap                 int `json:"context_cap"`
		ServiceFrameHeaderMaxBytes int `json:"service_frame_header_max_bytes"`
	} `json:"service_frame_header_bounds"`
	RefusalMarkerBuilds  []buildVector  `json:"refusal_marker_builds"`
	RefusalMarkerDecodes []decodeVector `json:"refusal_marker_decodes"`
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

// contextIDsOf is how many context ids a header block's Envoy-Session-Contexts names, 0 for none.
func contextIDsOf(headers native.Headers) int {
	for _, field := range headers {
		if field.Name == native.HeaderSessionContexts {
			return strings.Count(field.Value, native.SessionContextsSeparator) + 1
		}
	}
	return 0
}

// checkDecodeVector decodes vector's headers and body: refused as the vector says, or decoded to
// its frame byte for byte, a gap with no data copy a reader could take for a handled message.
func checkDecodeVector(t *testing.T, vector decodeVector) {
	t.Helper()
	frame, err := native.DecodeFrame(headersOf(vector.Headers).Map(), []byte(vector.Body))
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
}

// TestFrameVectors runs the committed frame vectors through the frame builder and decoder: a
// republished, a catch-up and a live role frame, each service frame missing each required header
// in turn, a live role frame without Envoy-Role-Predecessor, a service frame stamped with the read
// stream's identity rather than the stored copy's, a catch-up frame carrying its session copy's
// Envoy-Session-Contexts, role frames carrying the expired, lost and retention gaps (scalar and
// range), Nats-TTL on a republished and on a service frame, the catch-up answer's gap kinds, and a
// session catch-up frame carrying the read's retention gap, which it gives before its copy, with
// a refusal of each header alone and of a first sequence other than its own. Each output is
// byte-equal to the TypeScript twin's, in its field order, and each built frame keeps the bound of
// the cap its copy's contexts were written under; the largest session frame but its
// Envoy-Session-Contexts line, which carries the retention gap, is exactly
// SessionServiceFrameHeaderBaseBytes.
func TestFrameVectors(t *testing.T) {
	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "builds", len(vectors.Builds), 24)
	atLeast(t, "decodes", len(vectors.Decodes), 91)
	atLeast(t, "catch-up gaps", len(vectors.CatchupGaps), 17)
	atLeast(t, "service frame header bounds", len(vectors.ServiceFrameHeaderBounds), 4)
	largestRole, largestSession, largestSessionBase := 0, 0, 0
	for _, vector := range vectors.Builds {
		t.Run("build: "+vector.Name, func(t *testing.T) {
			in := vector.Input
			headers, err := native.BuildServiceFrame(vector.serviceFrame())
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
			ids := contextIDsOf(headers)
			if bound, err := native.ServiceFrameHeaderMaxBytes(max(ids, 1)); err != nil || size > bound {
				t.Fatalf("the frame's header block is %d bytes, past the bound %d of a cap of %d (%v)", size, bound, max(ids, 1), err)
			}
			switch ids {
			case 0:
				largestRole = max(largestRole, size)
			case 64:
				largestSession = max(largestSession, size)
			}
			if ids > 0 {
				base := slices.DeleteFunc(slices.Clone(headers), func(field native.HeaderField) bool { return field.Name == native.HeaderSessionContexts })
				largestSessionBase = max(largestSessionBase, encodedSize(t, base))
			}
			frame, err := native.DecodeFrame(headers.Map(), nil)
			if err != nil {
				t.Fatalf("the built frame does not decode: %v", err)
			}
			if frame.MailboxStreamID != in.ReadStreamID {
				t.Fatalf("Envoy-Mailbox-Stream-Id = %s, want the read stream's %s", frame.MailboxStreamID, in.ReadStreamID)
			}
			if in.RetentionGap {
				if frame.GapBefore == nil || frame.GapBefore.Kind != native.GapKindRetention || frame.GapBefore.FirstSeq == nil || *frame.GapBefore.FirstSeq != in.Stored.Sequence || frame.Item.Type != native.ItemTypeCopy {
					t.Fatalf("the frame gives the gap %+v before its %s item, want retention at its own sequence %d before a copy", frame.GapBefore, frame.Item.Type, in.Stored.Sequence)
				}
				if got := pairsOf(headers[len(headers)-2:]); !slices.Equal(got, [][2]string{{native.HeaderGapKind, native.GapKindRetention}, {native.HeaderGapFirstSeq, strconv.FormatUint(in.Stored.Sequence, 10)}}) {
					t.Fatalf("the frame ends with %q, want the retention gap's two headers", got)
				}
			}
			if in.Kind == native.FrameKindRole {
				stored := headersOf(in.Stored.Headers).Map()[native.HeaderRolePredecessor]
				if len(stored) != 1 || strconv.FormatUint(frame.LastSequence, 10) != stored[0] {
					t.Fatalf("Nats-Last-Sequence = %d, want the copy's stored %s %v", frame.LastSequence, native.HeaderRolePredecessor, stored)
				}
			}
		})
	}
	if largestRole != native.RoleServiceFrameHeaderMaxBytes || native.RoleServiceFrameHeaderMaxBytes != vectors.RoleServiceFrameHeaderMaxBytes {
		t.Errorf("the largest built frame of no contexts is %d bytes, want RoleServiceFrameHeaderMaxBytes %d (committed %d)", largestRole, native.RoleServiceFrameHeaderMaxBytes, vectors.RoleServiceFrameHeaderMaxBytes)
	}
	formula := native.SessionServiceFrameHeaderBaseBytes + len(native.HeaderSessionContexts) + len(": ") + 65*64 - 1 + len("\r\n")
	if largestSessionBase != native.SessionServiceFrameHeaderBaseBytes {
		t.Errorf("the largest built session frame but its %s line is %d bytes, want SessionServiceFrameHeaderBaseBytes %d", native.HeaderSessionContexts, largestSessionBase, native.SessionServiceFrameHeaderBaseBytes)
	}
	if bound, err := native.ServiceFrameHeaderMaxBytes(64); err != nil || largestSession != formula || bound != formula || native.SessionServiceFrameHeaderBaseBytes != vectors.SessionServiceFrameHeaderBaseBytes {
		t.Errorf("the largest built frame of 64 contexts is %d bytes, its bound %d (%v); want both %d", largestSession, bound, err, formula)
	}
	for _, bound := range vectors.ServiceFrameHeaderBounds {
		if got, err := native.ServiceFrameHeaderMaxBytes(bound.ContextCap); err != nil || got != bound.ServiceFrameHeaderMaxBytes || got > native.JetStreamHeaderMaxBytes {
			t.Errorf("ServiceFrameHeaderMaxBytes(%d) = %d (%v), want %d within %d", bound.ContextCap, got, err, bound.ServiceFrameHeaderMaxBytes, native.JetStreamHeaderMaxBytes)
		}
	}

	for _, vector := range vectors.Decodes {
		t.Run("decode: "+vector.Name, func(t *testing.T) {
			checkDecodeVector(t, vector)
		})
	}

	for _, vector := range vectors.CatchupGaps {
		t.Run("catch-up gap: "+vector.Name, func(t *testing.T) {
			gap, err := native.DecodeCatchupGap([]byte(vector.Gap))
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
	readVectors(t, "frames", &vectors)
	atLeast(t, "gap digests", len(vectors.GapDigests), 5)
	atLeast(t, "range digests", len(vectors.RangeDigests), 8)
	atLeast(t, "current history", len(vectors.CurrentHistory), 9)
	frameGap := func(name string) string {
		t.Helper()
		for _, vector := range vectors.Decodes {
			if vector.Name != name {
				continue
			}
			frame, err := native.DecodeFrame(headersOf(vector.Headers).Map(), nil)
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
	readVectors(t, "digest", &publications)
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

// TestGapMarkerHeaderVectors runs the committed vectors of the two headers a context_unknown marker
// alone carries: each value is exactly 64 lowercase hexadecimal characters, and upper case, another
// length, a leading space, a prefix, an empty value and a character past f are refused; and frames
// of a context_unknown marker with both decode with its context and its loss, while one without
// either, with one of another length or alphabet, and every other marker or item kind carrying
// either are refused.
func TestGapMarkerHeaderVectors(t *testing.T) {
	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "gap marker headers", len(vectors.GapMarkerHeaders), 14)
	atLeast(t, "gap marker decodes", len(vectors.GapMarkerDecodes), 32)
	taken := map[string]map[bool]bool{native.HeaderGapContext: {}, native.HeaderGapLoss: {}}
	for _, vector := range vectors.GapMarkerHeaders {
		t.Run(vector.Header+": "+vector.Name, func(t *testing.T) {
			valid := native.ValidGapLossHeader
			if vector.Header == native.HeaderGapContext {
				valid = native.ValidGapContextHeader
			}
			if got := valid(vector.Value); got != vector.OK {
				t.Fatalf("%s %q taken = %v, want %v", vector.Header, vector.Value, got, vector.OK)
			}
		})
		taken[vector.Header][vector.OK] = true
	}
	for header, oks := range taken {
		if !oks[true] || !oks[false] {
			t.Errorf("%s has no taken or no refused vector", header)
		}
	}
	for _, vector := range vectors.GapMarkerDecodes {
		t.Run("decode: "+vector.Name, func(t *testing.T) {
			checkDecodeVector(t, vector)
		})
	}
}

// TestGapLossRecordKeyVectors runs the committed record keys of the loss form: each loss identity
// has its key, a later loss of the same context another, a loss identity that is not 64 lowercase
// hexadecimal characters is refused, and the context_unknown markers of one loss in two mailboxes,
// whose ids differ, decode to one key.
func TestGapLossRecordKeyVectors(t *testing.T) {
	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "gap loss record keys", len(vectors.GapLossRecordKeys), 5)
	for _, vector := range vectors.GapLossRecordKeys {
		t.Run(vector.Name, func(t *testing.T) {
			key, err := native.GapLossRecordKey(vector.Loss)
			if vector.Refused {
				if err == nil {
					t.Fatalf("GapLossRecordKey(%q) = %s, want a refusal", vector.Loss, key)
				}
				return
			}
			if err != nil || key != vector.Key {
				t.Fatalf("GapLossRecordKey(%q) = %s (%v), want %s", vector.Loss, key, err, vector.Key)
			}
		})
	}
	var markers fanoutMarkerVectors
	readVectors(t, "frames", &markers)
	keys, ids := map[string]bool{}, map[string]bool{}
	for _, vector := range markers.FanoutMarkers {
		if vector.Input.Kind != native.GapKindContextUnknown {
			continue
		}
		frame, err := native.DecodeFrame(headersOf(append(slices.Clone(vector.Headers), vector.Republish...)).Map(), nil)
		if err != nil || frame.Item.Gap == nil {
			t.Fatalf("%s: decodes to %+v (%v), want a context_unknown gap", vector.Name, frame.Item, err)
		}
		key, err := native.GapLossRecordKey(frame.Item.Gap.Loss)
		if err != nil {
			t.Fatalf("%s: %v", vector.Name, err)
		}
		keys[key], ids[vector.ID] = true, true
	}
	if len(ids) < 2 || len(keys) != 1 {
		t.Errorf("the context_unknown markers of one loss have %d ids and %d keys, want at least 2 ids and 1 key", len(ids), len(keys))
	}
}

// TestWithheldGapItemVectors runs the committed vectors of the withheld gap a session catch-up
// frame stands as, in the place of a copy of the context's own mailbox that catch-up withholds.
// BuildServiceFrame writes it byte for byte with none of the copy's own Envoy- headers, within
// ServiceFrameHeaderMaxBytes, and DecodeFrame gives it as a gap at the withheld copy's sequence
// with no data copy; a body, each of the copy's own Envoy- headers, another first sequence, and
// withheld on a republished frame, a live role frame, a role catch-up frame and a stored marker are
// refused, and so is a withheld gap built in the place of a marker or a role copy. Each output is
// byte-equal to the TypeScript twin's, and the largest withheld gap keeps the service frame bound.
func TestWithheldGapItemVectors(t *testing.T) {
	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "withheld gap builds", len(vectors.WithheldGapBuilds), 4)
	atLeast(t, "withheld gap decodes", len(vectors.WithheldGapDecodes), 15)
	bound, err := native.ServiceFrameHeaderMaxBytes(1)
	if err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors.WithheldGapBuilds {
		t.Run("build: "+vector.Name, func(t *testing.T) {
			headers, err := native.BuildServiceFrame(vector.serviceFrame())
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
			var envoy []string
			for _, field := range headers {
				if strings.HasPrefix(field.Name, "Envoy-") {
					envoy = append(envoy, field.Name)
				}
			}
			if want := []string{native.HeaderMailboxStreamID, native.HeaderFrame, native.HeaderFrameRequest, native.HeaderGapKind, native.HeaderGapFirstSeq}; !slices.Equal(envoy, want) {
				t.Fatalf("the withheld gap carries the Envoy- headers %q, want %q", envoy, want)
			}
			if size := encodedSize(t, headers); size > bound {
				t.Fatalf("the withheld gap's header block is %d bytes, past the service frame bound %d", size, bound)
			}
			frame, err := native.DecodeFrame(headers.Map(), nil)
			seq := vector.Input.Stored.Sequence
			if gap := frame.Item.Gap; err != nil || frame.GapBefore != nil || frame.Item.Type != native.ItemTypeGap || frame.Item.Copy != nil || gap == nil || gap.Kind != native.GapKindWithheld || gap.FirstSeq == nil || *gap.FirstSeq != seq {
				t.Fatalf("the built withheld gap decodes to %+v after %+v (%v), want a withheld gap at %d", frame.Item, frame.GapBefore, err, seq)
			}
		})
	}
	for _, vector := range vectors.WithheldGapDecodes {
		t.Run("decode: "+vector.Name, func(t *testing.T) {
			checkDecodeVector(t, vector)
		})
	}
	refused := map[string]bool{}
	for _, vector := range vectors.WithheldGapDecodes {
		if vector.Refused != nil && vector.Refused.Reason == native.RefusalForbiddenHeader {
			refused[vector.Refused.Header] = true
		}
	}
	for _, name := range []string{native.HeaderPublicationDigest, native.HeaderOriginSubject, native.HeaderOriginProject, native.HeaderSourceStreamID, native.HeaderSourceSeq, native.HeaderSessionContexts} {
		if !refused[name] {
			t.Errorf("no withheld gap vector is refused for the copy's own %s", name)
		}
	}

	mailbox, err := native.SessionMailboxSubject(strings.Repeat("s", native.NativeSessionIDMaxBytes), strings.Repeat("f", 64))
	if err != nil {
		t.Fatal(err)
	}
	largest, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: mailbox, Sequence: math.MaxUint64, StoredAt: time.Unix(0, math.MaxInt64)},
		ReadStreamID: strings.Repeat("s", native.StreamIDMaxBytes),
		RequestID:    strings.Repeat("b", 32),
		LastSequence: math.MaxUint64 - 1,
		Withheld:     true,
	})
	if err != nil {
		t.Fatalf("BuildServiceFrame(the largest withheld gap): %v", err)
	}
	if size := encodedSize(t, largest); size > bound {
		t.Errorf("the largest withheld gap's header block is %d bytes, past the service frame bound %d", size, bound)
	}
}

// TestRefusalMarkerVectors runs the committed vectors of the refusal marker, a session mailbox's
// alone: BuildServiceFrame writes a catch-up frame of a stored refusal marker byte for byte with
// its four refusal headers, within ServiceFrameHeaderMaxBytes, and DecodeFrame gives the marker's
// refusals, from which FanoutMarkerID gives the id the marker was stored under, whatever stream the
// service read it from. Its frames decode, republished and in a session catch-up frame, while each
// refusal header missing or malformed, a latest refusal before the first, a body,
// Envoy-Mailbox-Predecessor, a role mailbox's frame and every other item carrying a refusal header
// are refused. Each output is byte-equal to the TypeScript twin's.
func TestRefusalMarkerVectors(t *testing.T) {
	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "refusal marker builds", len(vectors.RefusalMarkerBuilds), 6)
	atLeast(t, "refusal marker decodes", len(vectors.RefusalMarkerDecodes), 40)
	refusalHeaders := []string{native.HeaderRefusalCount, native.HeaderRefusalFirst, native.HeaderRefusalLast, native.HeaderRefusalLimit}
	bound, err := native.ServiceFrameHeaderMaxBytes(1)
	if err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors.RefusalMarkerBuilds {
		t.Run("build: "+vector.Name, func(t *testing.T) {
			headers, err := native.BuildServiceFrame(vector.serviceFrame())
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
			if size := encodedSize(t, headers); size > bound {
				t.Fatalf("the refusal marker's frame is %d bytes, past the service frame bound %d", size, bound)
			}
			stored := headersOf(vector.Input.Stored.Headers).Map()
			built := headers.Map()
			for _, name := range refusalHeaders {
				if !slices.Equal(built[name], stored[name]) {
					t.Fatalf("%s = %q, want the stored marker's %q", name, built[name], stored[name])
				}
			}
			frame, err := native.DecodeFrame(built, nil)
			if err != nil {
				t.Fatalf("the built frame does not decode: %v", err)
			}
			refused := frame.Item.Refusal
			if frame.Item.Type != native.ItemTypeMarker || frame.Item.Marker != native.MarkerRefusal || refused == nil {
				t.Fatalf("the built frame decodes to %+v, not a refusal marker", frame.Item)
			}
			// The frame alone gives the id the marker was stored under, from any stream identity.
			id, err := native.FanoutMarkerID(native.FanoutMarker{
				Kind:            native.MarkerRefusal,
				MailboxSubject:  frame.Subject,
				MailboxStreamID: frame.MailboxStreamID,
				RefusalCount:    refused.Count,
				RefusalFirstMs:  refused.FirstMs,
				RefusalLastMs:   refused.LastMs,
				RefusalLimit:    refused.Limit,
			})
			if want := stored[native.HeaderNatsMsgID]; err != nil || len(want) != 1 || native.FanoutMsgIDPrefix+id != want[0] {
				t.Fatalf("FanoutMarkerID of the frame = %s (%v), want the stored %s %q", id, err, native.HeaderNatsMsgID, want)
			}
		})
	}
	for _, vector := range vectors.RefusalMarkerDecodes {
		t.Run("decode: "+vector.Name, func(t *testing.T) {
			checkDecodeVector(t, vector)
		})
	}
	refusals := map[native.FrameError]bool{}
	for _, vector := range vectors.RefusalMarkerDecodes {
		if vector.Refused != nil {
			refusals[native.FrameError{Reason: vector.Refused.Reason, Header: vector.Refused.Header}] = true
		}
	}
	want := []native.FrameError{
		{Reason: native.RefusalForbiddenHeader, Header: native.HeaderMailboxPredecessor},
		{Reason: native.RefusalForbiddenBody, Header: native.HeaderMarker},
		{Reason: native.RefusalInvalidHeader, Header: native.HeaderMarker},
	}
	for _, name := range refusalHeaders {
		for _, reason := range []string{native.RefusalMissingHeader, native.RefusalInvalidHeader, native.RefusalForbiddenHeader} {
			want = append(want, native.FrameError{Reason: reason, Header: name})
		}
	}
	for _, refusal := range want {
		if !refusals[refusal] {
			t.Errorf("no refusal marker vector is refused %s %s", refusal.Reason, refusal.Header)
		}
	}
}
