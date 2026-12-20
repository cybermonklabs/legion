//go:build natslive

// Fan-out's marker header builder against the native frame contract, and fan-out's partition
// function against its committed vectors. None of these needs a server; the file carries the
// natslive tag because fan-out's checks rely on its tests, and each such test runs in the natslive
// step.

package native_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fanoutMarkerWriterHeaders are the lines of a marker's publish that NATS reads and a frame's
// decoder does not: its age's Nats-TTL stays, and these three are the writer's alone, which the
// frame contract's stored-marker vectors leave out.
var fanoutMarkerWriterHeaders = []string{
	native.HeaderNatsMsgID,
	native.HeaderNatsExpectedLastSubjectSequence,
	native.HeaderNatsExpectedLastSubjectSequenceSubject,
}

// republishHeaders are the lines NATS adds when it republishes a stored copy of ENVOY_MAILBOXES.
var republishHeaders = []string{
	native.HeaderNatsStream,
	native.HeaderNatsSubject,
	native.HeaderNatsSequence,
	native.HeaderNatsTimeStamp,
	native.HeaderNatsLastSequence,
}

// markerOfKind is a marker of kind into mailbox, with the inputs its kind reads and no other.
func markerOfKind(kind, mailbox string) native.FanoutMarker {
	marker := native.FanoutMarker{
		Kind:            kind,
		MailboxSubject:  mailbox,
		MailboxStreamID: "mbx-2026a",
		FencePartition:  3,
		FenceSeq:        4481,
	}
	switch kind {
	case native.MarkerRegistration:
		marker.SourceStreamID, marker.SourceSeq = "src-1", 40
		marker.RegistrationOrigin, marker.RegistrationRevision = "c0ffee00c0ffee00c0ffee00c0ffee00", 7
		marker.NotificationsStreamID = "1f0e2d3c4b5a69788796a5b4c3d2e1f0"
	case native.MarkerRebuildComplete:
		marker.RecoveryID = "restore-2026-12-01T08:00Z"
	case native.MarkerTerm:
		marker.FencePartition, marker.FenceSeq = 0, 0
		marker.ExpectedSeq, marker.Nonce = 4480, "00112233445566778899aabbccddeeff"
	case native.GapKindContextUnknown:
		marker.GapContext, marker.GapLoss = strings.Repeat("e", 64), strings.Repeat("d", 64)
	default:
		marker.GapStreamID, marker.GapFirstSeq = "src-1", 17
	}
	return marker
}

// storedMarker is what NATS keeps of a marker's publish, as the frame contract's vectors hold it:
// the block without the writer's lines.
func storedMarker(headers native.Headers) native.Headers {
	return slices.DeleteFunc(slices.Clone(headers), func(field native.HeaderField) bool {
		return slices.Contains(fanoutMarkerWriterHeaders, field.Name)
	})
}

// markerInputOf is the builder input that a stored marker of the frame contract's vectors names on
// mailbox: its kind from Envoy-Marker and Envoy-Gap-Kind, and its identity, its registration record
// and a context_unknown marker's context and loss from its own lines. The inputs the stored lines do
// not name (a registration's identity, the recovery id, a gap's stream and first sequence, the
// fence) reach only the writer's lines.
func markerInputOf(t *testing.T, stored native.Headers, mailbox string) native.FanoutMarker {
	t.Helper()
	lines := stored.Map()
	kind := lines[native.HeaderMarker]
	if gapKind := lines[native.HeaderGapKind]; len(gapKind) == 1 {
		kind = gapKind
	}
	if len(kind) != 1 {
		t.Fatalf("the vector's stored marker names its kind %q", kind)
	}
	marker := markerOfKind(kind[0], mailbox)
	if id := lines[native.HeaderMailboxStreamID]; len(id) == 1 {
		marker.MailboxStreamID = id[0]
	}
	if marker.Kind == native.MarkerRegistration {
		seq, ok := native.ParseSequence(strings.Join(lines[native.HeaderSourceSeq], ""))
		if !ok {
			t.Fatalf("the vector's registration marker names no %s", native.HeaderSourceSeq)
		}
		marker.SourceStreamID, marker.SourceSeq = strings.Join(lines[native.HeaderSourceStreamID], ""), seq
	}
	if marker.Kind == native.GapKindContextUnknown {
		marker.GapContext = strings.Join(lines[native.HeaderGapContext], "")
		marker.GapLoss = strings.Join(lines[native.HeaderGapLoss], "")
	}
	return marker
}

func encodedBlock(t *testing.T, headers native.Headers) []byte {
	t.Helper()
	block, err := native.EncodeHeaderBlock(headers)
	if err != nil {
		t.Fatalf("EncodeHeaderBlock: %v", err)
	}
	return block
}

// Every kind of marker fan-out writes has its builder: its block carries Nats-TTL 72h, Nats-Msg-Id
// of envoy-fanout: and its marker id, the mailbox fence's condition and Envoy-Mailbox-Stream-Id,
// keeps CopyHeaderMaxBytes of the smallest context cap, and is a frame the contract's decoder takes,
// republished and as a catch-up frame, carrying that marker. Without its three writer lines it is
// byte for byte each stored marker of that kind in the frame contract's shared vectors
// (fixtures/envoy-native/frames.json), whose own builder replaces this one, and a kind with no such
// vector fails.
func TestEveryFanoutMarkerDecodesWithTheContractsDecoder(t *testing.T) {
	t.Parallel()
	if len(listenerwire.FanoutMarkerKinds) == 0 {
		t.Fatal("UNKNOWN: FanoutMarkerKinds names no kind")
	}
	ctx := strings.Repeat("9d3f0c1e", 8)
	mailbox, err := native.SessionMailboxSubject("ses_a", ctx)
	if err != nil {
		t.Fatalf("the session mailbox: %v", err)
	}
	storedAt := time.Date(2026, 12, 12, 4, 0, 0, 123456789, time.UTC)
	stamp, err := native.FormatNatsTimeStamp(storedAt)
	if err != nil {
		t.Fatalf("FormatNatsTimeStamp: %v", err)
	}
	headerMax, err := native.CopyHeaderMaxBytes(1)
	if err != nil {
		t.Fatalf("CopyHeaderMaxBytes(1): %v", err)
	}
	for _, kind := range listenerwire.FanoutMarkerKinds {
		t.Run(kind, func(t *testing.T) {
			marker := markerOfKind(kind, mailbox)
			headers, err := native.BuildFanoutMarkerHeader(marker)
			if err != nil {
				t.Fatalf("BuildFanoutMarkerHeader(%+v): %v", marker, err)
			}
			id, err := native.FanoutMarkerID(marker)
			if err != nil {
				t.Fatalf("FanoutMarkerID: %v", err)
			}
			lines := headers.Map()
			msgID, conditionSeq, conditionSubject := native.FanoutMsgIDPrefix+id, "4481", native.MailboxFenceSubject(3)
			if kind == native.MarkerTerm {
				msgID, conditionSeq, conditionSubject = msgID+":"+marker.Nonce, "4480", mailbox
			}
			for name, want := range map[string]string{
				native.HeaderNatsTTL:                                native.FanoutCopyTTL,
				native.HeaderNatsMsgID:                              msgID,
				native.HeaderNatsExpectedLastSubjectSequence:        conditionSeq,
				native.HeaderNatsExpectedLastSubjectSequenceSubject: conditionSubject,
				native.HeaderMailboxStreamID:                        "mbx-2026a",
			} {
				if got := lines[name]; len(got) != 1 || got[0] != want {
					t.Errorf("the %s marker's %s is %q, want %q", kind, name, got, want)
				}
			}
			if size := len(encodedBlock(t, headers)); size > headerMax {
				t.Errorf("the %s marker's block is %d bytes, past CopyHeaderMaxBytes(1) = %d", kind, size, headerMax)
			}

			republished := slices.Clone(headers)
			for name, value := range map[string]string{
				native.HeaderNatsStream:       native.MailboxStream,
				native.HeaderNatsSubject:      mailbox,
				native.HeaderNatsSequence:     "43",
				native.HeaderNatsTimeStamp:    stamp,
				native.HeaderNatsLastSequence: "42",
			} {
				republished = append(republished, native.HeaderField{Name: name, Value: value})
			}
			frame, err := native.DecodeFrame(republished.Map())
			if err != nil {
				t.Fatalf("DecodeFrame(the republished %s marker): %v", kind, err)
			}
			requireFanoutMarkerItem(t, frame, marker)

			service, err := native.BuildServiceFrame(native.ServiceFrame{
				Kind:         native.FrameKindCatchup,
				Stored:       native.StoredCopy{Subject: mailbox, Sequence: 43, StoredAt: storedAt, Headers: headers.Map()},
				ReadStreamID: "mbx-2026a",
				RequestID:    "5f0c9a7e3b2d4c1f8e6a0b9d7c5e3f21",
				LastSequence: 42,
			})
			if err != nil {
				t.Fatalf("BuildServiceFrame(the stored %s marker): %v", kind, err)
			}
			frame, err = native.DecodeFrame(service.Map())
			if err != nil {
				t.Fatalf("DecodeFrame(the catch-up frame of the %s marker): %v", kind, err)
			}
			requireFanoutMarkerItem(t, frame, marker)
		})
	}

	var vectors frameVectors
	readVectors(t, "frames", &vectors)
	compared := map[string]int{}
	compare := func(name, subject string, stored native.Headers) {
		if !strings.HasPrefix(subject, native.SessionMailboxPrefix) || len(stored.Map()[native.HeaderMarker]) == 0 {
			return
		}
		marker := markerInputOf(t, stored, subject)
		built, err := native.BuildFanoutMarkerHeader(marker)
		if err != nil {
			t.Errorf("%s: BuildFanoutMarkerHeader(%+v): %v", name, marker, err)
			return
		}
		if got, want := encodedBlock(t, storedMarker(built)), encodedBlock(t, storedMarker(stored)); !bytes.Equal(got, want) {
			t.Errorf("%s: the built %s marker without its writer lines is\n%q\nwant the vector's without them\n%q", name, marker.Kind, got, want)
			return
		}
		compared[marker.Kind]++
	}
	for _, row := range vectors.Builds {
		if row.Refused == nil {
			compare(row.Name, row.Input.Stored.Subject, headersOf(row.Input.Stored.Headers))
		}
	}
	for _, row := range vectors.Decodes {
		var frame native.Frame
		if row.Frame == nil || json.Unmarshal(row.Frame, &frame) != nil || frame.Kind != native.FrameKindRepublished {
			continue
		}
		stored := slices.DeleteFunc(headersOf(row.Headers), func(field native.HeaderField) bool {
			return slices.Contains(republishHeaders, field.Name)
		})
		compare(row.Name, frame.Subject, stored)
	}
	for _, kind := range listenerwire.FanoutMarkerKinds {
		if compared[kind] == 0 {
			t.Errorf("no stored %s marker of the frame contract's vectors was compared with the builder's", kind)
		}
	}
}

// requireFanoutMarkerItem fails the test unless frame carries marker's item: a registration or
// rebuild_complete marker, a registration's naming its registration record, or a gap of marker's
// kind with no digest a reader could take for a handled message.
func requireFanoutMarkerItem(t *testing.T, frame native.Frame, marker native.FanoutMarker) {
	t.Helper()
	item := frame.Item
	switch marker.Kind {
	case native.MarkerRegistration:
		want := native.MarkerSource{StreamID: marker.SourceStreamID, Seq: marker.SourceSeq}
		if item.Type != native.ItemTypeMarker || item.Marker != native.MarkerRegistration || item.MarkerSource == nil || *item.MarkerSource != want {
			t.Errorf("the registration marker decodes to %+v (source %+v), want a registration marker of %+v", item, item.MarkerSource, want)
		}
	case native.MarkerRebuildComplete, native.MarkerTerm:
		if item.Type != native.ItemTypeMarker || item.Marker != marker.Kind || item.MarkerSource != nil {
			t.Errorf("the %s marker decodes to %+v, want a marker of that kind naming no source", marker.Kind, item)
		}
	default:
		if item.Type != native.ItemTypeGap || item.Gap == nil || item.Gap.Kind != marker.Kind || item.Gap.Digest != "" {
			t.Errorf("the %s marker decodes to %+v (gap %+v), want a gap of that kind", marker.Kind, item, item.Gap)
		}
	}
	if frame.MailboxStreamID != "mbx-2026a" || item.Copy != nil {
		t.Errorf("the %s marker decodes with mailbox identity %q and copy %+v, want mbx-2026a and none", marker.Kind, frame.MailboxStreamID, item.Copy)
	}
}

// A marker's id is a function of its kind's inputs and its mailbox alone: the same inputs give the
// same id whatever the fence or the nonce, another mailbox, another registration record, another
// recovery or another gap gives another, and a re-store under a nonce carries the same id and the
// nonce. An input its kind does not read is refused, so no caller can believe it names one.
func TestEachFanoutMarkerIDIsAFunctionOfItsKindsInputsAndItsMailbox(t *testing.T) {
	t.Parallel()
	ctx := strings.Repeat("9d3f0c1e", 8)
	mailbox, err := native.SessionMailboxSubject("ses_a", ctx)
	if err != nil {
		t.Fatalf("the session mailbox: %v", err)
	}
	other, err := native.SessionMailboxSubject("ses_b", ctx)
	if err != nil {
		t.Fatalf("the other session mailbox: %v", err)
	}
	idOf := func(m native.FanoutMarker) string {
		t.Helper()
		id, err := native.FanoutMarkerID(m)
		if err != nil {
			t.Fatalf("FanoutMarkerID(%+v): %v", m, err)
		}
		return id
	}
	for _, kind := range listenerwire.FanoutMarkerKinds {
		t.Run(kind, func(t *testing.T) {
			base := native.FanoutMarker{Kind: kind, MailboxSubject: mailbox, MailboxStreamID: "mbx-2026a", FencePartition: 3, FenceSeq: 4481}
			changes := map[string]func(*native.FanoutMarker){"another mailbox": func(m *native.FanoutMarker) { m.MailboxSubject = other }}
			switch kind {
			case native.MarkerRegistration:
				base.SourceStreamID, base.SourceSeq = "src-1", 40
				base.RegistrationOrigin, base.RegistrationRevision = "c0ffee00c0ffee00c0ffee00c0ffee00", 7
				base.NotificationsStreamID = "1f0e2d3c4b5a69788796a5b4c3d2e1f0"
				changes["another record sequence"] = func(m *native.FanoutMarker) { m.SourceSeq = 41 }
				changes["another record stream"] = func(m *native.FanoutMarker) { m.SourceStreamID = "src-2" }
				changes["another registration revision"] = func(m *native.FanoutMarker) { m.RegistrationRevision = 8 }
			case native.MarkerRebuildComplete:
				base.RecoveryID = "restore-1"
				changes["another recovery"] = func(m *native.FanoutMarker) { m.RecoveryID = "restore-2" }
			case native.MarkerTerm:
				base.FencePartition, base.FenceSeq, base.ExpectedSeq = 0, 0, 4480
			case native.GapKindContextUnknown:
				base.GapContext, base.GapLoss = strings.Repeat("e", 64), strings.Repeat("d", 64)
				changes["another loss"] = func(m *native.FanoutMarker) { m.GapLoss = strings.Repeat("c", 64) }
			default:
				base.GapStreamID, base.GapFirstSeq = "src-1", 17
				changes["another first sequence"] = func(m *native.FanoutMarker) { m.GapFirstSeq = 18 }
				changes["another stream"] = func(m *native.FanoutMarker) { m.GapStreamID = "src-2" }
			}
			id := idOf(base)
			again := base
			again.MailboxStreamID = "mbx-2026b"
			if kind == native.MarkerTerm {
				again.ExpectedSeq = 9
			} else {
				again.FenceSeq, again.FencePartition = 9, 1
			}
			if got := idOf(again); got != id {
				t.Errorf("another fence and mailbox identity give id %s, want %s", got, id)
			}
			for name, change := range changes {
				changed := base
				change(&changed)
				if got := idOf(changed); got == id {
					t.Errorf("%s gives the same id %s", name, id)
				}
			}
			retried := base
			retried.Nonce = "0123456789abcdef0123456789abcdef"
			headers, err := native.BuildFanoutMarkerHeader(retried)
			if err != nil {
				t.Fatalf("BuildFanoutMarkerHeader(a re-store): %v", err)
			}
			if got, want := headers.Map()[native.HeaderNatsMsgID], native.FanoutMsgIDPrefix+id+":"+retried.Nonce; len(got) != 1 || got[0] != want {
				t.Errorf("a re-store's Nats-Msg-Id is %q, want %q", got, want)
			}
			foreign := base
			switch kind {
			case native.MarkerRegistration:
				foreign.RecoveryID = "restore-1"
			default:
				foreign.SourceStreamID, foreign.SourceSeq = "src-1", 40
			}
			if _, err := native.BuildFanoutMarkerHeader(foreign); err == nil {
				t.Errorf("a %s marker naming an input of another kind builds", kind)
			}
		})
	}
	if _, err := native.BuildFanoutMarkerHeader(native.FanoutMarker{Kind: native.MarkerGap, MailboxSubject: mailbox, MailboxStreamID: "mbx-2026a"}); err == nil {
		t.Error("a marker of kind gap, which names no gap kind, builds")
	}
}

// The partition of each committed session id under each committed count is the one the vectors
// name: SHA-256 over the partition tag and the id, framed as every native digest is, its first
// eight bytes big-endian, modulo the count. The role service finds the checkpoint of a notice's
// partition by this function, so the vectors are its contract too.
func TestTheFanoutPartitionMatchesItsVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "fanout_partition.json"))
	if err != nil {
		t.Fatalf("read the partition vectors: %v", err)
	}
	var vectors struct {
		Tag        string `json:"tag"`
		Partitions []struct {
			SessionID  string `json:"session_id"`
			Partitions uint32 `json:"partitions"`
			Partition  uint32 `json:"partition"`
		} `json:"partitions"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the partition vectors: %v", err)
	}
	if vectors.Tag != native.FanoutPartitionTag {
		t.Errorf("the vectors are of tag %q, want FanoutPartitionTag %q", vectors.Tag, native.FanoutPartitionTag)
	}
	counts := map[uint32]bool{}
	for _, row := range vectors.Partitions {
		counts[row.Partitions] = true
		if got := native.FanoutPartition(row.SessionID, row.Partitions); got != row.Partition {
			t.Errorf("FanoutPartition(%q, %d) = %d, want %d", row.SessionID, row.Partitions, got, row.Partition)
		}
	}
	if len(vectors.Partitions) < 12 || len(counts) < 3 {
		t.Fatalf("the vectors hold %d rows over %d counts, want at least 12 over 3", len(vectors.Partitions), len(counts))
	}
	refusal := func() (refusal any) {
		defer func() { refusal = recover() }()
		native.FanoutPartition("ses_a", 0)
		return nil
	}()
	if refusal == nil {
		t.Error("FanoutPartition with no partition answered, want a panic")
	}
}
