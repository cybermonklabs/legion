//go:build natslive

package native_test

import (
	"math"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type senderBudgetVectors struct {
	Types map[string]struct {
		Valid []struct {
			Name    string `json:"name"`
			Value   string `json:"value"`
			Encoded string `json:"encoded"`
		} `json:"valid"`
		ReadOnly []refusedVector `json:"read_only"`
		Refused  []refusedVector `json:"refused"`
	} `json:"types"`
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

func TestSenderBudgetVectors(t *testing.T) {
	t.Parallel()
	var vectors senderBudgetVectors
	readVectors(t, "sender-budget", &vectors)
	for name, codec := range map[string]senderBudgetCodec{
		"CatchupBudgetRecord":  senderBudgetCodecOf(native.DecodeCatchupBudgetRecord, native.EncodeCatchupBudgetRecord),
		"CatchupChargeRequest": senderBudgetCodecOf(native.DecodeCatchupChargeRequest, native.EncodeCatchupChargeRequest),
		"CatchupChargeAnswer":  senderBudgetCodecOf(native.DecodeCatchupChargeAnswer, native.EncodeCatchupChargeAnswer),
	} {
		table := vectors.Types[name]
		atLeast(t, name+" valid rows", len(table.Valid), 1)
		atLeast(t, name+" refused rows", len(table.Refused), 1)
		for _, row := range table.Valid {
			t.Run(name+"/reads "+row.Name, func(t *testing.T) {
				want := row.Encoded
				if want == "" {
					want = row.Value
				}
				if got, err := codec.roundTrip([]byte(row.Value)); err != nil || string(got) != want {
					t.Errorf("%s is written back as %s (%v), want %s", row.Value, got, err, want)
				}
			})
		}
		for _, row := range table.ReadOnly {
			t.Run(name+"/reads alone "+row.Name, func(t *testing.T) {
				answer, err := native.DecodeCatchupChargeAnswer(row.body())
				if err != nil || answer.Refusal == nil || string(answer.Refusal.Reason) != row.Reason || answer.Refusal.RetryAfterMs == nil || *answer.Refusal.RetryAfterMs != 2000 {
					t.Fatalf("%s is read as %+v (%v), want the reason %s and a retry after 2000 ms", row.Value, answer.Refusal, err, row.Reason)
				}
				if raw, err := native.EncodeCatchupChargeAnswer(answer); err == nil || !strings.HasPrefix(err.Error(), "native: sender budget ") {
					t.Errorf("the undeclared reason %s is encoded as %s (%v), want it refused", row.Reason, raw, err)
				}
			})
		}
		for _, row := range table.Refused {
			t.Run(name+"/refuses "+row.Name, func(t *testing.T) {
				if row.Reason == "" {
					t.Fatal("the row states no reason")
				}
				if err := codec.decode(row.body()); err == nil || !strings.HasPrefix(err.Error(), "native: sender budget ") || !strings.Contains(err.Error(), row.Reason) {
					t.Errorf("the decoder answers %q with %v, want its own refusal: %s", row.body(), err, row.Reason)
				}
			})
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
