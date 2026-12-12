// The rig's actual addressing against specs.go without the production-check producer or its
// append, with this checkout's config unchanged. Compiled as cmd/daemon-pane/main_test.go by
// daemon-pane.test.ts, apart from the head-only tests that name the absent producer.
package main

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestTheToolOmitsProductionCheckWithoutProducer(t *testing.T) {
	repository, err := ghrepo.Parse("the test's repository", "example/widgets")
	if err != nil {
		t.Fatal(err)
	}
	const defaultBranch = "trunk"
	gates := config.Gates{}
	for _, launch := range []struct {
		role claim.Role
		root bool
	}{
		{claim.RoleArchitect, true},
		{claim.RoleArchitect, false},
		{claim.RoleReviewer, false},
	} {
		c, err := rigClaim(launch.role, launch.root)
		if err != nil {
			t.Fatal(err)
		}
		want, err := daemon.AddressingFragment(rigProject, c, repository, defaultBranch, []string{repository.Owner()})
		if err != nil {
			t.Fatal(err)
		}
		if c.Role == claim.RoleArchitect {
			want += " " + daemon.ModelsFragment(nil)
		}
		if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
			want += " " + daemon.DesignGateFragment(gates.Steps())
		}
		_, got, err := rolePromptInputs(t.TempDir(), rigProject, c, repository, defaultBranch, gates)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("the addressing of the %s on %s is\n%q\nwant the selected daemon's addressing without a production-check instruction:\n%q", c.Role, c.Issue, got, want)
		}
	}
}
