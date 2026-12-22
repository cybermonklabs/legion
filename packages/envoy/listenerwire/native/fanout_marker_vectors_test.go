//go:build natslive

// The fan-out marker vectors of packages/contracts/fixtures/envoy-native/frames.json, which the
// TypeScript twin runs too (src/envoy-native-frames.test.ts). The file sits behind the natslive tag
// because the contracts' checks name the envoy-go natslive run as their proof.

package native_test

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// fanoutMarkerInput is a vector's builder input, each sequence and time a decimal string and "" for
// none, so a value no uint64 or int64 holds reaches the test, which refuses it as the Go type does.
type fanoutMarkerInput struct {
	Kind            string `json:"kind"`
	MailboxSubject  string `json:"mailbox_subject"`
	MailboxStreamID string `json:"mailbox_stream_id"`
	SourceStreamID  string `json:"source_stream_id"`
	SourceSeq       string `json:"source_seq"`
	// RegistrationOrigin, RegistrationRevision and NotificationsStreamID are a registration
	// marker's registration identity and the ENVOY_NOTIFICATIONS identity it was resolved under.
	RegistrationOrigin    string `json:"registration_origin"`
	RegistrationRevision  string `json:"registration_revision"`
	NotificationsStreamID string `json:"notifications_stream_id"`
	RecoveryID            string `json:"recovery_id"`
	GapStreamID           string `json:"gap_stream_id"`
	GapFirstSeq           string `json:"gap_first_seq"`
	GapContext            string `json:"gap_context"`
	GapLoss               string `json:"gap_loss"`
	RefusalCount          string `json:"refusal_count"`
	RefusalFirstMs        string `json:"refusal_first_ms"`
	RefusalLastMs         string `json:"refusal_last_ms"`
	RefusalLimit          string `json:"refusal_limit"`
	FencePartition        string `json:"fence_partition"`
	FenceSeq              string `json:"fence_seq"`
	ExpectedSeq           string `json:"expected_seq"`
	Nonce                 string `json:"nonce"`
}

// fanoutMarker is in as the builder takes it, or an error naming a sequence no uint64 holds or a
// time no int64 holds.
func (in fanoutMarkerInput) fanoutMarker() (native.FanoutMarker, error) {
	var seqs [7]uint64
	for i, text := range []string{in.SourceSeq, in.GapFirstSeq, in.FencePartition, in.FenceSeq, in.RegistrationRevision, in.ExpectedSeq, in.RefusalCount} {
		if text == "" {
			continue
		}
		seq, err := strconv.ParseUint(text, 10, 64)
		if err != nil {
			return native.FanoutMarker{}, err
		}
		seqs[i] = seq
	}
	var times [2]int64
	for i, text := range []string{in.RefusalFirstMs, in.RefusalLastMs} {
		if text == "" {
			continue
		}
		ms, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return native.FanoutMarker{}, err
		}
		times[i] = ms
	}
	return native.FanoutMarker{
		Kind:                  in.Kind,
		MailboxSubject:        in.MailboxSubject,
		MailboxStreamID:       in.MailboxStreamID,
		SourceStreamID:        in.SourceStreamID,
		SourceSeq:             seqs[0],
		RegistrationOrigin:    in.RegistrationOrigin,
		RegistrationRevision:  seqs[4],
		NotificationsStreamID: in.NotificationsStreamID,
		RecoveryID:            in.RecoveryID,
		GapStreamID:           in.GapStreamID,
		GapFirstSeq:           seqs[1],
		GapContext:            in.GapContext,
		GapLoss:               in.GapLoss,
		RefusalCount:          seqs[6],
		RefusalFirstMs:        times[0],
		RefusalLastMs:         times[1],
		RefusalLimit:          in.RefusalLimit,
		FencePartition:        seqs[2],
		FenceSeq:              seqs[3],
		ExpectedSeq:           seqs[5],
		Nonce:                 in.Nonce,
	}, nil
}

// idInputs is in without the inputs a marker's id does not read: its fence, a term marker's
// expected sequence, its mailbox stream identity, its nonce, and a refusal marker's latest time and
// limit.
func (in fanoutMarkerInput) idInputs() fanoutMarkerInput {
	in.FencePartition, in.FenceSeq, in.ExpectedSeq, in.MailboxStreamID, in.Nonce = "", "", "", "", ""
	in.RefusalLastMs, in.RefusalLimit = "", ""
	return in
}

// markerIDVector is a marker's committed id. The stream_replaced marker of a restore names the
// restore, and its input names no gap of its own (input).
type markerIDVector struct {
	Name    string `json:"name"`
	Restore *struct {
		StreamID        string `json:"stream_id"`
		RestoredThrough string `json:"restored_through"`
	} `json:"restore"`
	Input fanoutMarkerInput `json:"input"`
	ID    string            `json:"id"`
}

// input is the vector's builder input. The stream_replaced marker of a restore takes its gap from
// the restore: the restore's new stream identity, and restored_through + 1 as its first sequence,
// in every mailbox.
func (v markerIDVector) input() (fanoutMarkerInput, error) {
	if v.Restore == nil {
		return v.Input, nil
	}
	through, err := strconv.ParseUint(v.Restore.RestoredThrough, 10, 64)
	if err != nil {
		return fanoutMarkerInput{}, err
	}
	in := v.Input
	in.GapStreamID, in.GapFirstSeq = v.Restore.StreamID, strconv.FormatUint(through+1, 10)
	return in, nil
}

type fanoutMarkerVectors struct {
	FanoutMarkers []struct {
		Name      string            `json:"name"`
		Input     fanoutMarkerInput `json:"input"`
		ID        string            `json:"id"`
		Headers   [][2]string       `json:"headers"`
		Republish [][2]string       `json:"republish"`
		Frame     json.RawMessage   `json:"frame"`
	} `json:"fanout_markers"`
	FanoutMarkerIDs        []markerIDVector `json:"fanout_marker_ids"`
	FanoutMarkerIDRefusals []struct {
		Name  string            `json:"name"`
		Input fanoutMarkerInput `json:"input"`
	} `json:"fanout_marker_id_refusals"`
	FanoutMarkerRefusals []struct {
		Name  string            `json:"name"`
		Input fanoutMarkerInput `json:"input"`
	} `json:"fanout_marker_refusals"`
	FanoutMarkerFrameRefusals []struct {
		Name    string        `json:"name"`
		Marker  string        `json:"marker"`
		Headers [][2]string   `json:"headers"`
		Refused *frameRefusal `json:"refused"`
	} `json:"fanout_marker_frame_refusals"`
}

// withoutSourceLines is pairs without Envoy-Source-Stream-Id and Envoy-Source-Seq.
func withoutSourceLines(pairs [][2]string) [][2]string {
	return slices.DeleteFunc(slices.Clone(pairs), func(pair [2]string) bool {
		return pair[0] == native.HeaderSourceStreamID || pair[0] == native.HeaderSourceSeq
	})
}

// TestFanoutMarkerHeaderVectors runs the committed fan-out marker vectors. Each marker of every
// kind fan-out writes is built byte for byte: its block opens with the lines BuildFanoutCopyHeader
// opens a copy with (Nats-TTL 72h, or never on a refusal marker, Nats-Msg-Id envoy-fanout: and the
// marker's id, the mailbox fence pair, or a term marker's condition on its own mailbox subject),
// keeps CopyHeaderMaxBytes(1), and with the vector's republish lines decodes as the marker of its
// kind, a registration marker naming its registration's resolved pair, a refusal marker its
// refusals and a context_unknown marker its context and loss. Each refused input is refused, and a
// marker's frame without a registration marker's source, or with a source on a rebuild_complete
// marker, is refused for that source alone.
// TestRegistrationMarkerIDVectors runs the marker ids.
func TestFanoutMarkerHeaderVectors(t *testing.T) {
	t.Parallel()
	var vectors fanoutMarkerVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "fan-out markers", len(vectors.FanoutMarkers), 10)
	atLeast(t, "fan-out marker refusals", len(vectors.FanoutMarkerRefusals), 52)
	atLeast(t, "fan-out marker frame refusals", len(vectors.FanoutMarkerFrameRefusals), 3)
	kinds := map[string]bool{}
	received := map[string][][2]string{}
	for _, vector := range vectors.FanoutMarkers {
		t.Run("marker: "+vector.Name, func(t *testing.T) {
			marker, err := vector.Input.fanoutMarker()
			if err != nil {
				t.Fatalf("the vector's input: %v", err)
			}
			headers, err := native.BuildFanoutMarkerHeader(marker)
			if err != nil {
				t.Fatalf("BuildFanoutMarkerHeader: %v", err)
			}
			if got := pairsOf(headers); !slices.Equal(got, vector.Headers) {
				t.Fatalf("headers = %q,\nwant %q", got, vector.Headers)
			}
			id, err := native.FanoutMarkerID(marker)
			if err != nil || id != vector.ID {
				t.Fatalf("FanoutMarkerID = %s (%v), want %s", id, err, vector.ID)
			}
			msgID := native.FanoutMsgIDPrefix + id
			if marker.Nonce != "" {
				msgID += ":" + marker.Nonce
			}
			ttl := native.FanoutCopyTTL
			if marker.Kind == native.MarkerRefusal {
				ttl = native.RefusalMarkerTTL
			}
			writer := [][2]string{
				{native.HeaderNatsTTL, ttl},
				{native.HeaderNatsMsgID, msgID},
				{native.HeaderNatsExpectedLastSubjectSequence, native.FormatSequence(marker.FenceSeq)},
				{native.HeaderNatsExpectedLastSubjectSequenceSubject, native.MailboxFenceSubject(marker.FencePartition)},
			}
			if marker.Kind == native.MarkerTerm {
				writer[2] = [2]string{native.HeaderNatsExpectedLastSubjectSequence, native.FormatSequence(marker.ExpectedSeq)}
				writer[3] = [2]string{native.HeaderNatsExpectedLastSubjectSequenceSubject, marker.MailboxSubject}
			}
			if got := pairsOf(headers); len(got) < len(writer) || !slices.Equal(got[:len(writer)], writer) {
				t.Fatalf("the block opens with %q, want the writer lines %q", got, writer)
			}
			if size := encodedSize(t, headers); !native.CopyHeaderFits(size, 1) {
				t.Fatalf("the block is %d bytes, past the copy header bound of a context cap of 1", size)
			}

			frameHeaders := append(slices.Clone(vector.Headers), vector.Republish...)
			frame, err := native.DecodeFrame(headersOf(frameHeaders).Map(), nil)
			if err != nil {
				t.Fatalf("DecodeFrame(the block and its republish lines): %v", err)
			}
			if got, want := frameJSON(t, frame), compactJSON(t, vector.Frame); !bytes.Equal(got, want) {
				t.Fatalf("frame = %s,\nwant %s", got, want)
			}
			item := frame.Item
			switch marker.Kind {
			case native.MarkerRegistration:
				want := native.MarkerSource{StreamID: marker.SourceStreamID, Seq: marker.SourceSeq}
				if item.Type != native.ItemTypeMarker || item.Marker != native.MarkerRegistration || item.MarkerSource == nil || *item.MarkerSource != want {
					t.Fatalf("the registration marker decodes to %+v, want a registration marker of %+v", item, want)
				}
			case native.MarkerRebuildComplete, native.MarkerTerm:
				if item.Type != native.ItemTypeMarker || item.Marker != marker.Kind || item.MarkerSource != nil {
					t.Fatalf("the %s marker decodes to %+v, want one naming no source", marker.Kind, item)
				}
			case native.MarkerRefusal:
				want := native.RefusedCopies{Count: marker.RefusalCount, FirstMs: marker.RefusalFirstMs, LastMs: marker.RefusalLastMs, Limit: marker.RefusalLimit}
				if item.Type != native.ItemTypeMarker || item.Marker != native.MarkerRefusal || item.Refusal == nil || *item.Refusal != want || item.MarkerSource != nil {
					t.Fatalf("the refusal marker decodes to %+v, want a refusal marker of %+v", item, want)
				}
			case native.GapKindContextUnknown:
				if item.Type != native.ItemTypeGap || item.Gap == nil || item.Gap.Kind != marker.Kind || item.Gap.Context != marker.GapContext || item.Gap.Loss != marker.GapLoss || item.Gap.Digest != "" {
					t.Fatalf("the context_unknown marker decodes to %+v, want a gap naming its context and its loss", item)
				}
			default:
				if item.Type != native.ItemTypeGap || item.Gap == nil || item.Gap.Kind != marker.Kind || item.Gap.Digest != "" || item.Gap.Context != "" || item.Gap.Loss != "" {
					t.Fatalf("the %s marker decodes to %+v, want a gap of that kind", marker.Kind, item)
				}
			}
			kinds[marker.Kind] = true
			received[vector.Name] = frameHeaders
		})
	}
	for _, kind := range []string{native.MarkerRegistration, native.MarkerRebuildComplete, native.MarkerTerm, native.MarkerRefusal, native.GapKindRetention, native.GapKindStreamReplaced, native.GapKindRepositoryWithheld, native.GapKindContextUnknown} {
		if !kinds[kind] {
			t.Errorf("no fan-out marker vector of kind %s was built", kind)
		}
	}

	for _, vector := range vectors.FanoutMarkerRefusals {
		t.Run("refused: "+vector.Name, func(t *testing.T) {
			marker, err := vector.Input.fanoutMarker()
			if err != nil {
				return
			}
			if headers, err := native.BuildFanoutMarkerHeader(marker); err == nil {
				t.Fatalf("BuildFanoutMarkerHeader = %q, want a refusal", pairsOf(headers))
			}
		})
	}

	for _, vector := range vectors.FanoutMarkerFrameRefusals {
		t.Run("frame refused: "+vector.Name, func(t *testing.T) {
			_, err := native.DecodeFrame(headersOf(vector.Headers).Map(), nil)
			checkRefusal(t, err, vector.Refused)
			base, ok := received[vector.Marker]
			if !ok {
				t.Fatalf("no fan-out marker vector %q decoded", vector.Marker)
			}
			if got, want := withoutSourceLines(vector.Headers), withoutSourceLines(base); !slices.Equal(got, want) {
				t.Fatalf("the refused frame differs from %q's in more than its source lines:\n%q\nwant\n%q", vector.Marker, got, want)
			}
		})
	}
}

// TestRegistrationMarkerIDVectors runs the committed marker-id vectors: a registration marker
// resolved under two ENVOY_NOTIFICATIONS identities and one at two revisions, each with an id of
// its own, and the refused registration identities, a revision of 0 among them; the
// stream_replaced marker of one restore in two mailboxes, named at restored_through + 1 in each; a
// context_unknown marker of one loss in two mailboxes; a refusal marker that keeps its id under a
// later latest refusal and another limit, and takes a new one when it counts more refusals; and
// each other kind's id. Each id is the vector's and the one BuildFanoutMarkerHeader stores the
// marker under, and two markers share an id exactly when they differ only in fence, mailbox stream
// identity, nonce, and a refusal marker's latest time and limit.
func TestRegistrationMarkerIDVectors(t *testing.T) {
	t.Parallel()
	var vectors fanoutMarkerVectors
	readVectors(t, "frames", &vectors)
	atLeast(t, "fan-out marker ids", len(vectors.FanoutMarkerIDs), 46)
	atLeast(t, "fan-out marker id refusals", len(vectors.FanoutMarkerIDRefusals), 9)

	idsOf := map[fanoutMarkerInput]string{}
	restores, restoredMailboxes, restoredIDs := map[string]bool{}, map[string]bool{}, map[string]bool{}
	restored := 0
	for _, vector := range vectors.FanoutMarkerIDs {
		in, err := vector.input()
		if err != nil {
			t.Fatalf("%s: the vector's restore: %v", vector.Name, err)
		}
		t.Run("id: "+vector.Name, func(t *testing.T) {
			marker, err := in.fanoutMarker()
			if err != nil {
				t.Fatalf("the vector's input: %v", err)
			}
			id, err := native.FanoutMarkerID(marker)
			if err != nil || id != vector.ID {
				t.Fatalf("FanoutMarkerID = %s (%v), want %s", id, err, vector.ID)
			}
			headers, err := native.BuildFanoutMarkerHeader(marker)
			if err != nil {
				t.Fatalf("BuildFanoutMarkerHeader: %v", err)
			}
			msgID := native.FanoutMsgIDPrefix + id
			if marker.Nonce != "" {
				msgID += ":" + marker.Nonce
			}
			if got := headers.Map()[native.HeaderNatsMsgID]; len(got) != 1 || got[0] != msgID {
				t.Fatalf("Nats-Msg-Id = %q, want %q", got, msgID)
			}
		})
		key := in.idInputs()
		if id, seen := idsOf[key]; seen && id != vector.ID {
			t.Errorf("%s: id %s, while another marker of the same kind's inputs and mailbox has %s", vector.Name, vector.ID, id)
		}
		idsOf[key] = vector.ID
		if vector.Restore != nil {
			if vector.Input.Kind != native.GapKindStreamReplaced || vector.Input.GapStreamID != "" || vector.Input.GapFirstSeq != "" {
				t.Errorf("%s: a restore's marker is a stream_replaced marker that takes its gap from the restore alone", vector.Name)
			}
			restored++
			restores[vector.Restore.StreamID+":"+vector.Restore.RestoredThrough] = true
			restoredMailboxes[vector.Input.MailboxSubject], restoredIDs[vector.ID] = true, true
		}
	}
	owners := map[string]fanoutMarkerInput{}
	for key, id := range idsOf {
		if other, taken := owners[id]; taken {
			t.Errorf("id %s belongs to the inputs %+v and %+v", id, other, key)
		}
		owners[id] = key
	}
	if restored < 2 || len(restores) != 1 || len(restoredMailboxes) != restored || len(restoredIDs) != restored {
		t.Errorf("%d restore vectors of %d restores in %d mailboxes with %d ids, want one restore's marker in at least two mailboxes, an id in each", restored, len(restores), len(restoredMailboxes), len(restoredIDs))
	}

	for _, vector := range vectors.FanoutMarkerIDRefusals {
		t.Run("refused: "+vector.Name, func(t *testing.T) {
			marker, err := vector.Input.fanoutMarker()
			if err != nil {
				return
			}
			if id, err := native.FanoutMarkerID(marker); err == nil {
				t.Fatalf("FanoutMarkerID = %s, want a refusal", id)
			}
			if headers, err := native.BuildFanoutMarkerHeader(marker); err == nil {
				t.Fatalf("BuildFanoutMarkerHeader = %q, want a refusal", pairsOf(headers))
			}
		})
	}
}

// The largest legal context_unknown marker, built with the real builder: the longest session
// mailbox subject, a fence partition and sequence at 20 digits, a re-store nonce, the longest
// mailbox stream identity, and Envoy-Gap-Context and Envoy-Gap-Loss at their 64 characters, stored
// with the Envoy-Mailbox-Predecessor line at its longest that fan-out writes beside the builder's
// lines. Its header block keeps the copy header bound of the smallest context cap, so with any
// body up to the least source limit it fits ENVOY_MAILBOXES' max_msg_size as MailboxMaxMsgSize
// states it; republished, and in a catch-up frame that carries both of its headers, it keeps those
// frames' bounds too.
func TestTheLargestContextUnknownMarkerFitsTheMailboxLimit(t *testing.T) {
	t.Parallel()
	mailbox, err := native.SessionMailboxSubject(strings.Repeat("s", native.NativeSessionIDMaxBytes), strings.Repeat("f", 64))
	if err != nil {
		t.Fatal(err)
	}
	gapContext, gapLoss := strings.Repeat("e", 64), strings.Repeat("d", 64)
	headers, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{
		Kind:            native.GapKindContextUnknown,
		MailboxSubject:  mailbox,
		MailboxStreamID: strings.Repeat("s", native.StreamIDMaxBytes),
		GapContext:      gapContext,
		GapLoss:         gapLoss,
		FencePartition:  math.MaxUint64,
		FenceSeq:        math.MaxUint64,
		Nonce:           strings.Repeat("c", 32),
	})
	if err != nil {
		t.Fatalf("BuildFanoutMarkerHeader: %v", err)
	}
	want := [][2]string{{native.HeaderGapKind, native.GapKindContextUnknown}, {native.HeaderGapContext, gapContext}, {native.HeaderGapLoss, gapLoss}}
	if got := pairsOf(headers); !slices.Equal(got[len(got)-3:], want) {
		t.Fatalf("the marker ends with %q, want %q", got[len(got)-3:], want)
	}
	predecessor, err := native.FormatMailboxPredecessor(native.MailboxPredecessor{Seq: math.MaxUint64 - 1, UnixMs: native.MailboxPredecessorTimeMaxMs})
	if err != nil {
		t.Fatal(err)
	}
	stored := append(slices.Clone(headers), native.HeaderField{Name: native.HeaderMailboxPredecessor, Value: predecessor})
	const sourceLimit int64 = native.NotificationsSourceLimitMinBytes
	limit, err := native.MailboxMaxMsgSize(sourceLimit, 1)
	if err != nil {
		t.Fatal(err)
	}
	size := encodedSize(t, stored)
	if bound, err := native.CopyHeaderMaxBytes(1); err != nil || size > bound || int64(size)+sourceLimit > limit {
		t.Fatalf("the largest context_unknown marker's header block is %d bytes, past the copy header bound %d (%v) or, with a body of the source limit %d, past max_msg_size %d", size, bound, err, sourceLimit, limit)
	}

	const sequence = math.MaxUint64
	storedAt := time.Unix(0, math.MaxInt64)
	stamp, err := native.FormatNatsTimeStamp(storedAt)
	if err != nil {
		t.Fatal(err)
	}
	republished := append(slices.Clone(stored),
		native.HeaderField{Name: native.HeaderNatsStream, Value: native.MailboxStream},
		native.HeaderField{Name: native.HeaderNatsSubject, Value: mailbox},
		native.HeaderField{Name: native.HeaderNatsSequence, Value: native.FormatSequence(sequence)},
		native.HeaderField{Name: native.HeaderNatsTimeStamp, Value: stamp},
		native.HeaderField{Name: native.HeaderNatsLastSequence, Value: native.FormatSequence(sequence - 1)},
	)
	frame, err := native.DecodeFrame(republished.Map(), nil)
	if err != nil {
		t.Fatalf("DecodeFrame(the republished marker): %v", err)
	}
	if gap := frame.Item.Gap; frame.Item.Type != native.ItemTypeGap || gap == nil || gap.Kind != native.GapKindContextUnknown || gap.Context != gapContext || gap.Loss != gapLoss {
		t.Fatalf("the republished marker decodes to %+v, want its context_unknown gap", frame.Item)
	}
	if bound, err := native.RepublishedFrameMaxBytes(sourceLimit, 1); err != nil || int64(encodedSize(t, republished))+sourceLimit > bound {
		t.Fatalf("the republished marker is %d bytes, past the republished frame bound %d (%v)", encodedSize(t, republished), bound, err)
	}
	service, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: mailbox, Sequence: sequence, StoredAt: storedAt, Headers: stored.Map()},
		ReadStreamID: strings.Repeat("s", native.StreamIDMaxBytes),
		RequestID:    strings.Repeat("b", 32),
		LastSequence: sequence - 1,
	})
	if err != nil {
		t.Fatalf("BuildServiceFrame: %v", err)
	}
	if got := pairsOf(service); !slices.Equal(got[len(got)-2:], want[1:]) {
		t.Fatalf("the catch-up frame ends with %q, want %q", got[len(got)-2:], want[1:])
	}
	if bound, err := native.ServiceFrameHeaderMaxBytes(1); err != nil || encodedSize(t, service) > bound {
		t.Fatalf("the catch-up frame of the marker is %d bytes, past the service frame bound %d (%v)", encodedSize(t, service), bound, err)
	}
}
