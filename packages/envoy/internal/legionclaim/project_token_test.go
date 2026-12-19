package legionclaim_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/legionclaim"
)

// A Dispatch project's Legion project token is the project lower-cased with every character but a
// letter or a digit dropped, as the daemon's claim.ProjectToken spells it, so a daemon's broker
// token, which names the Dispatch project, names the token its registry entries carry.
func TestProjectTokenSpellsTheProjectAsTheDaemonDoes(t *testing.T) {
	t.Parallel()
	for project, want := range map[string]string{
		"INFRA":          "infra",
		"ACME2":          "acme2",
		"sjawhar/legion": "sjawharlegion",
		"In-Fra_9":       "infra9",
		"--":             "",
	} {
		if got := legionclaim.ProjectToken(project); got != want {
			t.Errorf("ProjectToken(%q) = %q, want %q", project, got, want)
		}
	}
}
