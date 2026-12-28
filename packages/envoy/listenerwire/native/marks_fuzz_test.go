package native_test

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var markFill = regexp.MustCompile(`\{\{([^{}]+?)\*(\d+)\}\}`)

func expandMarkFills(text string) string {
	return markFill.ReplaceAllStringFunc(text, func(fill string) string {
		parts := markFill.FindStringSubmatch(fill)
		count, err := strconv.Atoi(parts[2])
		if err != nil {
			return fill
		}
		return strings.Repeat(parts[1], count)
	})
}

type markSeed struct {
	Encoded *string `json:"encoded"`
	Hex     *string `json:"hex"`
	Subject *string `json:"subject"`
	Splice  *struct {
		At    string `json:"at"`
		Bytes []byte `json:"bytes"`
	} `json:"splice"`
}

func markSeeds(f *testing.F, name string) []markSeed {
	f.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "envoy-native", "marks.json"))
	if err != nil {
		f.Fatalf("read the shared marks vectors: %v", err)
	}
	var v struct {
		Types map[string]struct {
			Valid   []markSeed `json:"valid"`
			Refused []markSeed `json:"refused"`
		} `json:"types"`
	}
	if err := json.Unmarshal([]byte(expandMarkFills(string(raw))), &v); err != nil {
		f.Fatalf("decode the shared marks vectors: %v", err)
	}
	seeds := append(v.Types[name].Valid, v.Types[name].Refused...)
	if len(seeds) == 0 {
		f.Fatalf("no %s vectors", name)
	}
	return seeds
}

func (s markSeed) body(f *testing.F) []byte {
	switch {
	case s.Hex != nil:
		b, err := hex.DecodeString(*s.Hex)
		if err != nil {
			f.Fatalf("hex %q: %v", *s.Hex, err)
		}
		return b
	case s.Splice != nil:
		return bytes.Replace([]byte(*s.Encoded), []byte(s.Splice.At), s.Splice.Bytes, 1)
	default:
		return []byte(*s.Encoded)
	}
}

func checkMarkCodec[T any](t *testing.T, raw []byte, maxBytes int, decode func([]byte) (T, error), encode func(T) ([]byte, error)) {
	value, err := decode(raw)
	if err != nil {
		return
	}
	encoded, err := encode(value)
	if err != nil {
		t.Fatalf("%q decodes to %+v, which does not encode: %v", raw, value, err)
	}
	if len(encoded) > maxBytes {
		t.Fatalf("%q encodes to %d bytes, past %d", raw, len(encoded), maxBytes)
	}
	again, err := decode(encoded)
	if err != nil || !reflect.DeepEqual(again, value) {
		t.Fatalf("%q encodes to %s, which decodes to %+v (%v), not %+v", raw, encoded, again, err, value)
	}
	if twice, err := encode(again); err != nil || !bytes.Equal(twice, encoded) {
		t.Fatalf("%q encodes to %s, then to %s (%v)", raw, encoded, twice, err)
	}
}

func fuzzMarkCodec[T any](f *testing.F, name string, maxBytes int, decode func([]byte) (T, error), encode func(T) ([]byte, error)) {
	for _, seed := range markSeeds(f, name) {
		f.Add(seed.body(f))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		checkMarkCodec(t, raw, maxBytes, decode, encode)
	})
}

func FuzzDecodeMarkSource(f *testing.F) {
	for _, seed := range markSeeds(f, "MarkSource") {
		f.Add(*seed.Subject, seed.body(f))
	}
	f.Fuzz(func(t *testing.T, subject string, body []byte) {
		m, err := native.DecodeMarkSource(subject, body)
		if err != nil {
			return
		}
		canonical, err := native.MarkSubject(m.Owner, m.Session)
		if err != nil || canonical != subject {
			t.Fatalf("%q decodes to owner %q and session %q, whose subject is %q (%v)", subject, m.Owner, m.Session, canonical, err)
		}
		checkMarkCodec(t, body, native.MarkSourceMaxBytes, func(raw []byte) (native.MarkSource, error) {
			return native.DecodeMarkSource(subject, raw)
		}, native.EncodeMarkSource)
	})
}

func FuzzDecodeMarkRecord(f *testing.F) {
	fuzzMarkCodec(f, "MarkRecord", native.MarkRecordMaxBytes, native.DecodeMarkRecord, native.EncodeMarkRecord)
}

func FuzzDecodeMarkCopy(f *testing.F) {
	fuzzMarkCodec(f, "MarkCopy", native.MarkCopyMaxBytes, native.DecodeMarkCopy, native.EncodeMarkCopy)
}

func FuzzDecodeMarkEnd(f *testing.F) {
	fuzzMarkCodec(f, "MarkEnd", native.MarkEndMaxBytes, native.DecodeMarkEnd, native.EncodeMarkEnd)
}

func FuzzDecodeEndAnswered(f *testing.F) {
	fuzzMarkCodec(f, "EndAnswered", native.EndAnsweredMaxBytes, native.DecodeEndAnswered, native.EncodeEndAnswered)
}

func FuzzDecodeLaneMessage(f *testing.F) {
	fuzzMarkCodec(f, "LaneMessage", native.LaneMessageMaxBytes, native.DecodeLaneMessage, native.EncodeLaneMessage)
}

func FuzzDecodeMarkHeld(f *testing.F) {
	fuzzMarkCodec(f, "MarkHeld", native.MarkHeldMaxBytes, native.DecodeMarkHeld, native.EncodeMarkHeld)
}

func FuzzDecodeHeld(f *testing.F) {
	fuzzMarkCodec(f, "Held", native.HeldMaxBytes, native.DecodeHeld, native.EncodeHeld)
}

func FuzzDecodeIdentityRecord(f *testing.F) {
	fuzzMarkCodec(f, "IdentityRecord", native.IdentityRecordMaxBytes, native.DecodeIdentityRecord, native.EncodeIdentityRecord)
}

func FuzzDecodeFanoutIdentityRecord(f *testing.F) {
	fuzzMarkCodec(f, "FanoutIdentityRecord", native.FanoutIdentityRecordMaxBytes, native.DecodeFanoutIdentityRecord, native.EncodeFanoutIdentityRecord)
}

func FuzzDecodeMarksReconciled(f *testing.F) {
	fuzzMarkCodec(f, "MarksReconciled", native.MarksReconciledMaxBytes, native.DecodeMarksReconciled, native.EncodeMarksReconciled)
}

func FuzzDecodeReconcileGen(f *testing.F) {
	fuzzMarkCodec(f, "ReconcileGen", native.ReconcileGenMaxBytes, native.DecodeReconcileGen, native.EncodeReconcileGen)
}

func FuzzDecodeFanoutFence(f *testing.F) {
	fuzzMarkCodec(f, "FanoutFence", native.FanoutFenceMaxBytes, native.DecodeFanoutFence, native.EncodeFanoutFence)
}

func FuzzDecodeWakeKeyValue(f *testing.F) {
	fuzzMarkCodec(f, "WakeKeyValue", native.WakeKeyValueMaxBytes, native.DecodeWakeKeyValue, native.EncodeWakeKeyValue)
}

func FuzzDecodeMarksRepairPartition(f *testing.F) {
	fuzzMarkCodec(f, "MarksRepairPartition", native.MarksRepairPartitionMaxBytes, native.DecodeMarksRepairPartition, native.EncodeMarksRepairPartition)
}

func FuzzDecodeMarksRepair(f *testing.F) {
	fuzzMarkCodec(f, "MarksRepair", native.MarksRepairMaxBytes, native.DecodeMarksRepair, native.EncodeMarksRepair)
}

func FuzzDecodeMoveBackRequest(f *testing.F) {
	fuzzMarkCodec(f, "MoveBackRequest", native.MoveBackRequestMaxBytes, native.DecodeMoveBackRequest, native.EncodeMoveBackRequest)
}

func FuzzDecodeMoveBackReply(f *testing.F) {
	fuzzMarkCodec(f, "MoveBackReply", native.MoveBackReplyMaxBytes, native.DecodeMoveBackReply, native.EncodeMoveBackReply)
}
