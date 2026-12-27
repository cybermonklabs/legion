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

type turnWrite func(subject string, turn rolelease.RoleTurn, expect uint64) (rolelease.Publish, error)

func TestARecoverysMarkIsNamedByItsGenerationAndItsRole(t *testing.T) {
	marks := map[rolelease.TurnKind]rolelease.WriteKind{rolelease.TurnCommit: rolelease.WriteCommitMark, rolelease.TurnUnknown: rolelease.WriteUnknownMark}
	rows := []recRow[turnWrite]{
		{"no-two-marks-share-an-id", func(write turnWrite) error {
			seen := map[string]string{}
			for kind, want := range marks {
				for _, generation := range []uint64{5, 6} {
					for _, role := range []string{recRole, "INFRA.author"} {
						p, err := write("notifications.envoy.kept.fence."+role, rolelease.RoleTurn{Kind: kind, Generation: generation}, 7)
						if err != nil || p.Kind != want || p.ExpectLastSubjectSequence == nil || *p.ExpectLastSubjectSequence != 7 {
							return fmt.Errorf("the %s mark of %s in generation %d is described as %+v, %v", kind, role, generation, p, err)
						}
						name := fmt.Sprintf("%s of %s in %d", kind, role, generation)
						if other, taken := seen[p.MsgID]; taken {
							return fmt.Errorf("the marks %s and %s share the id %s, so the stream drops the second as a repeat", other, name, p.MsgID)
						}
						seen[p.MsgID] = name
					}
				}
			}
			return nil
		}},
		{"an-activations-mark-keeps-its-id", func(write turnWrite) error {
			p, err := write("notifications.envoy.kept.fence."+recRole, rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: recActivation}, 7)
			return s3Check(err, s3Expect(p.MsgID == rolelease.CommitMarkID(recActivation), "the activation's mark has the id %s", p.MsgID))
		}},
	}
	renamed := func(id func(subject string, turn rolelease.RoleTurn) string) turnWrite {
		return func(subject string, turn rolelease.RoleTurn, expect uint64) (rolelease.Publish, error) {
			p, err := rolelease.RoleTurnWrite(subject, turn, expect)
			p.MsgID = id(subject, turn)
			return p, err
		}
	}
	recRunRows[turnWrite](t, rolelease.RoleTurnWrite, rows, []recFault[turnWrite]{
		{"name-the-mark-by-the-generation-alone", "no-two-marks-share-an-id", renamed(func(_ string, turn rolelease.RoleTurn) string { return rolelease.RecoveryMarkID(turn.Generation, "") })},
		{"name-the-mark-by-the-role-alone", "no-two-marks-share-an-id", renamed(func(subject string, _ rolelease.RoleTurn) string { return subject })},
		{"name-an-unknown-mark-as-a-commit-mark", "no-two-marks-share-an-id", renamed(func(subject string, turn rolelease.RoleTurn) string {
			return rolelease.RecoveryMarkID(turn.Generation, subject)
		})},
		{"name-every-commit-mark-as-a-recoverys", "an-activations-mark-keeps-its-id", renamed(func(subject string, turn rolelease.RoleTurn) string {
			return rolelease.RecoveryMarkID(turn.Generation, subject)
		})},
	})

	log := rolelease.FenceLog{Read: true, Role: recRole, Subject: "notifications.envoy.kept.fence." + recRole, StreamID: recStream, Messages: []rolelease.StoredTurn{
		{RoleTurn: rolelease.RoleTurn{Kind: rolelease.TurnCommit, Generation: 5}, Sequence: 9, StoredAt: recNow},
	}}
	if found := log.Find(rolelease.TurnCommit, ""); found != nil {
		t.Errorf("a recovery's mark %+v is found as the mark of an activation with no id", found)
	}
}
