package native_test

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type senderBudgetVectors struct {
	Type  string `json:"type"`
	Valid []struct {
		Name    string `json:"name"`
		Value   string `json:"value"`
		Encoded string `json:"encoded"`
	} `json:"valid"`
	ReadOnly []struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
		Value  string `json:"value"`
	} `json:"read_only"`
	Refused []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"refused"`
}

type senderBudgetCodec struct {
	decode    func([]byte) error
	roundTrip func([]byte) ([]byte, error)
}

func senderBudgetCodecOf[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error)) senderBudgetCodec {
	return senderBudgetCodec{
		decode: func(raw []byte) error {
			_, err := decode(raw)
			return err
		},
		roundTrip: func(raw []byte) ([]byte, error) {
			value, err := decode(raw)
			if err != nil {
				return nil, err
			}
			return encode(value)
		},
	}
}

var senderBudgetCodecs = map[string]senderBudgetCodec{
	"CatchupBudgetRecord":  senderBudgetCodecOf(native.DecodeCatchupBudgetRecord, native.EncodeCatchupBudgetRecord),
	"CatchupChargeRequest": senderBudgetCodecOf(native.DecodeCatchupChargeRequest, native.EncodeCatchupChargeRequest),
	"CatchupChargeAnswer":  senderBudgetCodecOf(native.DecodeCatchupChargeAnswer, native.EncodeCatchupChargeAnswer),
}

func readSenderBudgetVectors(t *testing.T, into any, name ...string) {
	t.Helper()
	path := filepath.Join(name...)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
}

func TestSenderBudgetVectors(t *testing.T) {
	t.Parallel()
	var files []senderBudgetVectors
	readSenderBudgetVectors(t, &files, "..", "..", "..", "contracts", "fixtures", "envoy-native", "sender-budget.json")
	for name := range senderBudgetCodecs {
		var file senderBudgetVectors
		readSenderBudgetVectors(t, &file, "..", "testdata", "catchup", name+".json")
		files = append(files, file)
	}
	for _, file := range files {
		codec, ok := senderBudgetCodecs[file.Type]
		if !ok || len(file.Valid) == 0 || len(file.Refused) == 0 {
			t.Fatalf("the vectors of %q have %d valid and %d refused rows and a codec %t, want some of each and a codec", file.Type, len(file.Valid), len(file.Refused), ok)
		}
		for _, row := range file.Valid {
			t.Run(file.Type+"/reads "+row.Name, func(t *testing.T) {
				want := row.Encoded
				if want == "" {
					want = row.Value
				}
				if got, err := codec.roundTrip([]byte(row.Value)); err != nil || string(got) != want {
					t.Errorf("%s is written back as %s (%v), want %s", row.Value, got, err, want)
				}
			})
		}
		for _, row := range file.ReadOnly {
			t.Run(file.Type+"/reads alone "+row.Name, func(t *testing.T) {
				answer, err := native.DecodeCatchupChargeAnswer([]byte(row.Value))
				if err != nil || answer.Refusal == nil || string(answer.Refusal.Reason) != row.Reason || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != 2000 {
					t.Fatalf("%s is read as %+v (%v), want the reason %s and a retry after 2000 ms", row.Value, answer.Refusal, err, row.Reason)
				}
				if raw, err := native.EncodeCatchupChargeAnswer(answer); err == nil || !strings.HasPrefix(err.Error(), "native: sender budget ") {
					t.Errorf("the undeclared reason %s is encoded as %s (%v), want it refused", row.Reason, raw, err)
				}
			})
		}
		for _, row := range file.Refused {
			t.Run(file.Type+"/refuses "+row.Name, func(t *testing.T) {
				if err := codec.decode([]byte(row.Value)); err == nil || !strings.HasPrefix(err.Error(), "native: sender budget ") {
					t.Errorf("the decoder answers %s with %v, want its own refusal", row.Value, err)
				}
			})
		}
	}
}

func TestEachSenderBudgetDecoderRefusesABodyThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"CatchupBudgetRecord":  "{\"v\":1,\"b\":5,\"t\":7}\xff",
		"CatchupChargeRequest": "{\"request_id\":\"0123456789abcdef0123456789abcdef\",\"source\":\"agent\",\"later\":\"\xff\"}",
		"CatchupChargeAnswer":  "{\"request_id\":\"0123456789abcdef0123456789abcdef\",\"result\":{\"counted\":true},\"later\":\"\xff\"}",
	} {
		if err := senderBudgetCodecs[name].decode([]byte(body)); err == nil || !strings.Contains(err.Error(), "not UTF-8") {
			t.Errorf("the decoder of %s answers %q with %v, want it refused as not UTF-8", name, body, err)
		}
	}
}

func TestEachSenderBudgetEncoderRefusesWhatItsDecoderRefuses(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	zero, one := uint64(0), uint64(1)
	record := func(balance, refilled uint64) func() ([]byte, error) {
		return func() ([]byte, error) {
			return native.EncodeCatchupBudgetRecord(native.CatchupBudgetRecord{Balance: balance, RefilledMicros: refilled})
		}
	}
	request := func(id, source string) func() ([]byte, error) {
		return func() ([]byte, error) {
			return native.EncodeCatchupChargeRequest(native.CatchupChargeRequest{RequestID: id, Source: source})
		}
	}
	answer := func(answer native.CatchupChargeAnswer) func() ([]byte, error) {
		return func() ([]byte, error) { return native.EncodeCatchupChargeAnswer(answer) }
	}
	for name, encode := range map[string]func() ([]byte, error){
		"a balance past the largest number":     record(1<<53, 7),
		"a refill time past the largest number": record(5, math.MaxUint64),
		"a request with no id":                  request("", "agent"),
		"a source in upper case":                request(id, "Agent"),
		"a source that is not UTF-8":            request(id, "a\xff"),
		"an answer with no id":                  answer(native.CatchupChargeAnswer{Result: &native.CatchupChargeResult{Counted: true}}),
		"an answer of neither":                  answer(native.CatchupChargeAnswer{RequestID: id}),
		"an answer of both": answer(native.CatchupChargeAnswer{
			RequestID: id, Result: &native.CatchupChargeResult{Counted: true}, Refusal: &native.CatchupRefusal{Code: native.CatchupRefusalBadRequest},
		}),
		"unavailable with no retry interval": answer(native.CatchupChargeAnswer{RequestID: id, Refusal: &native.CatchupRefusal{Code: native.CatchupRefusalUnavailable}}),
		"unavailable with a retry interval of 0": answer(native.CatchupChargeAnswer{
			RequestID: id, Refusal: &native.CatchupRefusal{Code: native.CatchupRefusalUnavailable, RetryAfterMs: &zero},
		}),
		"bad_request with a retry interval": answer(native.CatchupChargeAnswer{
			RequestID: id, Refusal: &native.CatchupRefusal{Code: native.CatchupRefusalBadRequest, RetryAfterMs: &one},
		}),
	} {
		if raw, err := encode(); err == nil {
			t.Errorf("%s is encoded as %s, want it refused", name, raw)
		}
	}
}
