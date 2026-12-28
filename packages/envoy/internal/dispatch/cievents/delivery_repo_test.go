package cievents

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

// A delivery whose body names no repository takes its owner and repository from its copy subject,
// notifications.github.<owner>.<repo>.ci.<event>.<action>, so a replay of it names the repository.
// Mutant: the subject read as five tokens (the fallback never fires; fails).
func TestADeliveryWhoseBodyNamesNoRepositoryTakesItFromItsSubject(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]string{
		contracts.GithubCICopySubject("octo-org", "octo-repo", contracts.GithubCheckRun, "completed"): "octo-org/octo-repo",
		"notifications.github.octo-org.octo-repo.ci.repair":                                           "octo-org/octo-repo",
		"notifications.dispatch.octo-org.octo-repo.ci.check_run.completed":                            "",
		"envoy.ci.copies.octo-org.octo-repo.check_run.completed":                                      "octo-org/octo-repo",
	} {
		msg := Message{Subject: subject, Envelope: contracts.Envelope{Payload: `{"action":"completed"}`}}
		if got := deliveryRepo(msg); got != want {
			t.Errorf("deliveryRepo(%q) = %q, want %q", subject, got, want)
		}
	}
}

func TestReplayDedicatedCopyKeepsStoredPosition(t *testing.T) {
	t.Parallel()
	raw := envelopeRaw(t, contracts.Envelope{
		Topic:         "envoy.ci.copies.octo-org.octo-repo.check_run.completed",
		SourceEventID: "parked-dedicated-copy",
		Payload:       `{"action":"completed"}`,
	}, 700, 91)
	envelope, err := ReplayEnvelope(raw.Subject, raw.Data, raw.StreamEpoch, raw.StreamSeq, raw.PublishedAt)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	if err != nil || replay.ReplayOf == nil || replay.ReplayOf.StreamEpoch != 700 || replay.ReplayOf.StreamSeq != 91 ||
		replay.Repo != "octo-org/octo-repo" || replay.Delivery != "parked-dedicated-copy" {
		t.Fatalf("replay is %+v, err=%v; want the original delivery and copy stream position 700/91", replay, err)
	}
}
