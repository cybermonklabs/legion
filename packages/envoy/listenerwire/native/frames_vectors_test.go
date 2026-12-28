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
		ReadStreamID string `json:"read_stream_id"`
		RequestID    string `json:"request_id"`
		LastSequence uint64 `json:"last_sequence,string"`
		RetentionGap bool   `json:"retention_gap"`
		Withheld     bool   `json:"withheld"`
	} `json:"input"`
	Headers [][2]string   `json:"headers"`
	Refused *frameRefusal `json:"refused"`
}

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
		ReadStreamID: in.ReadStreamID,
		RequestID:    in.RequestID,
		LastSequence: in.LastSequence,
		RetentionGap: in.RetentionGap,
		Withheld:     in.Withheld,
	}
}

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
	CatchupGaps        []struct {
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
	ServiceFrameHeaderBounds           []struct {
		ContextCap                 int `json:"context_cap"`
		ServiceFrameHeaderMaxBytes int `json:"service_frame_header_max_bytes"`
	} `json:"service_frame_header_bounds"`
}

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

func contextIDsOf(headers native.Headers) int {
	for _, field := range headers {
		if field.Name == native.HeaderSessionContexts {
			return strings.Count(field.Value, native.SessionContextsSeparator) + 1
		}
	}
	return 0
}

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

func TestFrameVectors(t *testing.T) {
	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "builds", len(vectors.Builds), 14)
	atLeast(t, "decodes", len(vectors.Decodes), 70)
	atLeast(t, "catch-up gaps", len(vectors.CatchupGaps), 17)
	atLeast(t, "service frame header bounds", len(vectors.ServiceFrameHeaderBounds), 4)
	largestSession, largestSessionBase := 0, 0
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
			if ids == 64 {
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
			if frame.MailboxStreamID != in.ReadStreamID || frame.LastSequence != in.LastSequence {
				t.Fatalf("Envoy-Mailbox-Stream-Id = %s and Nats-Last-Sequence = %d, want the read's %s and %d", frame.MailboxStreamID, frame.LastSequence, in.ReadStreamID, in.LastSequence)
			}
			if in.RetentionGap {
				if frame.GapBefore == nil || frame.GapBefore.Kind != native.GapKindRetention || frame.GapBefore.FirstSeq == nil || *frame.GapBefore.FirstSeq != in.Stored.Sequence || frame.Item.Type != native.ItemTypeCopy {
					t.Fatalf("the frame gives the gap %+v before its %s item, want retention at its own sequence %d before a copy", frame.GapBefore, frame.Item.Type, in.Stored.Sequence)
				}
				if got := pairsOf(headers[len(headers)-2:]); !slices.Equal(got, [][2]string{{native.HeaderGapKind, native.GapKindRetention}, {native.HeaderGapFirstSeq, strconv.FormatUint(in.Stored.Sequence, 10)}}) {
					t.Fatalf("the frame ends with %q, want the retention gap's two headers", got)
				}
			}
		})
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

func TestGapMarkerHeaderVectors(t *testing.T) {
	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "gap marker headers", len(vectors.GapMarkerHeaders), 14)
	atLeast(t, "gap marker decodes", len(vectors.GapMarkerDecodes), 23)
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

func TestWithheldGapItemVectors(t *testing.T) {
	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "withheld gap builds", len(vectors.WithheldGapBuilds), 4)
	atLeast(t, "withheld gap decodes", len(vectors.WithheldGapDecodes), 13)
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
