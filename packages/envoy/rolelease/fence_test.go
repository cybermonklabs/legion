package rolelease_test

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func TestRoleTurnDurationHoldsWhatItsMillisecondsState(t *testing.T) {
	type turnDecoder func([]byte) (rolelease.RoleTurn, error)
	const longest = math.MaxInt64 / uint64(time.Millisecond)
	turnOf := func(ms uint64) []byte {
		return fmt.Appendf(nil, `{"kind":"turn","writer":"listener-a","duration_ms":%d}`, ms)
	}
	refuses := func(decode turnDecoder, ms uint64) error {
		turn, err := decode(turnOf(ms))
		if refusal := recDecodeError(err, rolelease.KindRoleTurn); refusal != nil {
			return fmt.Errorf("a turn of %d ms decodes with the duration %s: %w", ms, turn.Duration, refusal)
		}
		return nil
	}
	rows := []recRow[turnDecoder]{
		{"longest", func(decode turnDecoder) error {
			turn, err := decode(turnOf(longest))
			if err != nil || turn.Duration <= 0 || uint64(turn.Duration.Milliseconds()) != longest {
				return fmt.Errorf("a turn of %d ms decodes with the duration %s: %v", longest, turn.Duration, err)
			}
			again, err := rolelease.EncodeRoleTurn(turn)
			return s3Check(err, s3Expect(string(again) == string(turnOf(longest)), "the longest turn encodes back as %s", again))
		}},
		{"past-the-longest", func(decode turnDecoder) error {
			return s3Check(refuses(decode, longest+1), refuses(decode, 2*longest+3), refuses(decode, rolelease.MaxCounter))
		}},
	}
	faults := []recFault[turnDecoder]{
		{"multiply-past-the-longest-duration", "past-the-longest", func(data []byte) (rolelease.RoleTurn, error) {
			turn, err := rolelease.DecodeRoleTurn(data)
			var ms uint64
			if _, scanned := fmt.Sscanf(string(data), `{"kind":"turn","writer":"listener-a","duration_ms":%d}`, &ms); err != nil && scanned == nil {
				return rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: time.Duration(ms) * time.Millisecond}, nil
			}
			return turn, err
		}},
		{"cap-a-turn-below-the-longest", "longest", func(data []byte) (rolelease.RoleTurn, error) {
			turn, err := rolelease.DecodeRoleTurn(data)
			turn.Duration = min(turn.Duration, 24*time.Hour)
			return turn, err
		}},
	}
	recRunRows[turnDecoder](t, rolelease.DecodeRoleTurn, rows, faults)
}
