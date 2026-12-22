package cievents

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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
	} {
		msg := Message{Subject: subject, Envelope: contracts.Envelope{Payload: `{"action":"completed"}`}}
		if got := deliveryRepo(msg); got != want {
			t.Errorf("deliveryRepo(%q) = %q, want %q", subject, got, want)
		}
	}
}
