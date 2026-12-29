package legionclaim_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
)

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
