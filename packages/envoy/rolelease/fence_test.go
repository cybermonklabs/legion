package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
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
		{"a-recoverys-commit-mark-lands-beside-its-unknown-mark", func(write turnWrite) error {
			m := leasetest.NewMailbox(rolelease.NotificationStream, recOtherStream, nil)
			var last uint64
			for _, kind := range []rolelease.TurnKind{rolelease.TurnUnknown, rolelease.TurnCommit} {
				p, err := write(classFenceSubject, rolelease.RoleTurn{Kind: kind, Generation: 5}, last)
				if err != nil {
					return err
				}
				stored, err := m.Publish(context.Background(), p)
				if err != nil || stored.Duplicate {
					return fmt.Errorf("the %s mark answers %+v, %v; want it stored", kind, stored, err)
				}
				last = stored.Sequence
			}
			return nil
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
		{"give-an-unknown-mark-the-commit-marks-id", "a-recoverys-commit-mark-lands-beside-its-unknown-mark", renamed(func(subject string, turn rolelease.RoleTurn) string {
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

func TestTheLastFenceOfAMoveIsFoundBelowARecoverys(t *testing.T) {
	type lastFence func(rolelease.FenceLog) *rolelease.StoredTurn
	move, later := rolelease.FenceTurn(rolelease.FenceMove, recActivation), rolelease.FenceTurn(rolelease.FenceRecovery, recOtherMove)
	rows := []recRow[lastFence]{{"a-later-recoverys-fence", func(last lastFence) error {
		got := last(fenceOf(move, move, later))
		return s3Check(
			s3Expect(got != nil && got.Sequence == 41 && got.ActivationID == recActivation, "the last fence of a move is %+v, want the one at 41", got),
			s3Expect(last(fenceOf(later)) == nil, "a recovery's fence alone is found as a move's"),
		)
	}}}
	recRunRows[lastFence](t, rolelease.FenceLog.LastMoveFence, rows, []recFault[lastFence]{
		{"take-the-last-fence-of-any-writer", "a-later-recoverys-fence", func(log rolelease.FenceLog) *rolelease.StoredTurn {
			for _, m := range slices.Backward(log.Messages) {
				if m.Kind == rolelease.TurnFence {
					return &m
				}
			}
			return nil
		}},
	})
}

type markRelease func(role string, log rolelease.FenceLog, writer string) (rolelease.FenceRelease, error)

func TestARoleWithoutALeaseOpensAfterItsLastHourTurn(t *testing.T) {
	const service = "role-service"
	unknown := rolelease.RoleTurn{Kind: rolelease.TurnUnknown, Generation: 5}
	fence := rolelease.FenceTurn(rolelease.FenceRecovery, recOtherMove)
	take := rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 2 * time.Second}
	turnEnds := rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-a", Releases: 42}
	stream := func(turns ...rolelease.RoleTurn) (*leasetest.Mailbox, rolelease.FenceLog, error) {
		m := leasetest.NewMailbox(rolelease.NotificationStream, recOtherStream, nil)
		for range 39 {
			if _, err := m.Publish(context.Background(), rolelease.NewPublish(rolelease.WriteRoleTurn, "notifications.envoy.other", "", nil, nil)); err != nil {
				return nil, rolelease.FenceLog{}, err
			}
		}
		log := fenceOf(turns...)
		for _, turn := range turns {
			body, err := rolelease.EncodeRoleTurn(turn)
			if err != nil {
				return nil, log, err
			}
			if _, err := m.Publish(context.Background(), rolelease.NewPublish(rolelease.WriteRoleTurn, classFenceSubject, "", nil, body)); err != nil {
				return nil, log, err
			}
		}
		return m, log, nil
	}
	opens := func(decide markRelease, names uint64, turns ...rolelease.RoleTurn) error {
		m, log, err := stream(turns...)
		if err != nil {
			return err
		}
		step, err := decide(recRole, log, service)
		if err != nil || step.Open || step.Write == nil {
			return fmt.Errorf("the release over %+v is %+v, %v; want its write", log.Messages, step, err)
		}
		turn, err := rolelease.DecodeRoleTurn(step.Write.Body)
		if err != nil || turn.Kind != rolelease.TurnRelease || turn.Writer != service || turn.Releases != names {
			return fmt.Errorf("the release is %+v, %v; want one of %s that names %d", turn, err, service, names)
		}
		stored, err := m.Publish(context.Background(), *step.Write)
		if err != nil {
			return fmt.Errorf("the release that names %d over the last message at %d: %w", names, log.Last().Sequence, err)
		}
		log.Messages = append(log.Messages, rolelease.StoredTurn{RoleTurn: turn, Sequence: stored.Sequence, StoredAt: recNow})
		again, err := decide(recRole, log, service)
		return s3Check(err, s3Expect(again.Open && again.Write == nil, "after its release the subject answers %+v, want it open", again))
	}
	rows := []recRow[markRelease]{
		{"the-mark-below-a-last-hour-turn", func(decide markRelease) error {
			return errors.Join(opens(decide, 40, unknown, fence, take, turnEnds), opens(decide, 40, unknown))
		}},
		{"a-recoverys-fence-with-no-mark", func(decide markRelease) error { return opens(decide, 40, fence) }},
		{"a-mark-that-aged-out", func(decide markRelease) error {
			for name, log := range map[string]rolelease.FenceLog{"an empty subject": fenceOf(), "a turn's release alone": fenceOf(turnEnds)} {
				if step, err := decide(recRole, log, service); err != nil || !step.Open || step.Write != nil {
					return fmt.Errorf("%s answers %+v, %v; want it open with no write", name, step, err)
				}
			}
			return nil
		}},
		{"a-refused-release-is-decided-again", func(decide markRelease) error {
			m, log, err := stream(unknown)
			if err != nil {
				return err
			}
			early, err := decide(recRole, log, service)
			if err != nil {
				return err
			}
			between, err := rolelease.EncodeRoleTurn(take)
			if err != nil {
				return err
			}
			if _, err := m.Publish(context.Background(), rolelease.NewPublish(rolelease.WriteRoleTurn, classFenceSubject, "", nil, between)); err != nil {
				return err
			}
			if _, err := m.Publish(context.Background(), *early.Write); !errors.Is(err, rolelease.ErrConditionFailed) {
				return fmt.Errorf("a release from before another turn answers %v, want a refusal", err)
			}
			return opens(decide, 40, unknown, take)
		}},
		{"a-commit-mark-or-an-unread-subject", func(decide markRelease) error {
			unread, elsewhere := fenceOf(unknown), fenceOf(unknown)
			unread.Read, elsewhere.Role = false, "INFRA.tester"
			marked, err := decide(recRole, fenceOf(unknown, rolelease.RoleTurn{Kind: rolelease.TurnCommit, Generation: 5}), service)
			_, unreadErr := decide(recRole, unread, service)
			_, otherErr := decide(recRole, elsewhere, service)
			return s3Check(
				s3Expect(errors.Is(err, rolelease.ErrRecordState) && !marked.Open && marked.Write == nil, "a release over a commit mark answers %+v, %v", marked, err),
				s3Expect(errors.Is(unreadErr, rolelease.ErrIncompleteEvidence), "a release over an unread subject answers %v", unreadErr),
				s3Expect(errors.Is(otherErr, rolelease.ErrInvalidRequest), "a release over another role's subject answers %v", otherErr),
			)
		}},
	}
	byTurnWrite := func(role string, log rolelease.FenceLog, writer string) (rolelease.FenceRelease, error) {
		step, err := rolelease.DecideMarkRelease(role, log, writer)
		if err != nil || step.Write == nil {
			return step, err
		}
		turn, err := rolelease.DecodeRoleTurn(step.Write.Body)
		if err != nil {
			return rolelease.FenceRelease{}, err
		}
		write, err := rolelease.RoleTurnWrite(log.Subject, turn, turn.Releases)
		return rolelease.FenceRelease{Write: &write}, err
	}
	recRunRows[markRelease](t, rolelease.DecideMarkRelease, rows, []recFault[markRelease]{
		{"condition-the-release-on-the-mark", "the-mark-below-a-last-hour-turn", byTurnWrite},
		{"name-the-last-message", "the-mark-below-a-last-hour-turn", func(role string, log rolelease.FenceLog, writer string) (rolelease.FenceRelease, error) {
			write, err := rolelease.RoleTurnWrite(log.Subject, rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: writer, Releases: log.Last().Sequence}, log.Last().Sequence)
			return rolelease.FenceRelease{Write: &write}, err
		}},
		{"wait-for-a-mark-that-aged-out", "a-mark-that-aged-out", func(role string, log rolelease.FenceLog, writer string) (rolelease.FenceRelease, error) {
			step, err := rolelease.DecideMarkRelease(role, log, writer)
			step.Open = false
			return step, err
		}},
		{"leave-the-fence-of-the-recovery", "a-recoverys-fence-with-no-mark", func(role string, log rolelease.FenceLog, writer string) (rolelease.FenceRelease, error) {
			log.Messages = slices.DeleteFunc(slices.Clone(log.Messages), func(m rolelease.StoredTurn) bool { return m.Kind == rolelease.TurnFence })
			return rolelease.DecideMarkRelease(role, log, writer)
		}},
		{"release-with-no-condition", "a-refused-release-is-decided-again", func(role string, log rolelease.FenceLog, writer string) (rolelease.FenceRelease, error) {
			step, err := rolelease.DecideMarkRelease(role, log, writer)
			if step.Write != nil {
				step.Write.ExpectLastSubjectSequence = nil
			}
			return step, err
		}},
		{"open-a-role-over-its-commit-mark", "a-commit-mark-or-an-unread-subject", func(role string, log rolelease.FenceLog, writer string) (rolelease.FenceRelease, error) {
			log.Messages = slices.DeleteFunc(slices.Clone(log.Messages), func(m rolelease.StoredTurn) bool { return m.Kind == rolelease.TurnCommit })
			return rolelease.DecideMarkRelease(role, log, writer)
		}},
	})
}
