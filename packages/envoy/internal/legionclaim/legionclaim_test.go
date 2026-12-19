package legionclaim_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/legionclaim"
)

// A role of an issue is one of Legion's six or a name of the role grammar that a deployment or the
// issue's plan defines, up to MaxRoleBytes, and never the controller's name.
func TestIsRoleTakesTheGrammarButTheController(t *testing.T) {
	t.Parallel()
	for _, role := range append(slices.Clone(legionclaim.Roles), "checker", "code-checker", strings.Repeat("r", legionclaim.MaxRoleBytes)) {
		if !legionclaim.IsRole(role) {
			t.Fatalf("IsRole(%q) = false, want a role of an issue", role)
		}
	}
	for _, role := range []string{"controller", "Checker", "1checker", "", strings.Repeat("r", legionclaim.MaxRoleBytes+1), "tester.*"} {
		if legionclaim.IsRole(role) {
			t.Fatalf("IsRole(%q) = true, want no role of an issue", role)
		}
	}
}

// Roles are ordered Legion's six in the order of Roles, then every role a deployment defines by
// name: a defined role comes after the merger, the last of the six, though its name sorts before.
func TestCompareRolesListsTheSixThenEveryOtherRoleByName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		first, second string
	}{
		{"architect", "planner"},
		{"planner", "implementer"},
		{"implementer", "tester"},
		{"tester", "reviewer"},
		{"reviewer", "merger"},
		{"merger", "checker"},
		{"checker", "code-checker"},
	} {
		if got := legionclaim.CompareRoles(tc.first, tc.second); got >= 0 {
			t.Errorf("CompareRoles(%q, %q) = %d, want %q first", tc.first, tc.second, got, tc.first)
		}
		if got := legionclaim.CompareRoles(tc.second, tc.first); got <= 0 {
			t.Errorf("CompareRoles(%q, %q) = %d, want %q first", tc.second, tc.first, got, tc.first)
		}
	}
	for _, role := range []string{"architect", "checker"} {
		if got := legionclaim.CompareRoles(role, role); got != 0 {
			t.Errorf("CompareRoles(%q, %q) = %d, want 0", role, role, got)
		}
	}
}

// A claim token of an issue is split as the daemon's claim.Token.Cut splits it: its project, the
// issue it names and its agent's name, which may hold a "-", is up to MaxRoleBytes long and is the
// role of the agent's first step, whatever role the agent's step is on now. The controller's
// token, a token whose agent's name is controller or outside the role grammar, and a token of
// another shape are no claim of an issue.
func TestCutClaimTokenSplitsATokenAsTheDaemonDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ token, project, issue, agent string }{
		{"legion-infra-infra-448-tester", "infra", "INFRA-448", "tester"},
		{"legion-sjawharlegion-legion-7-architect", "sjawharlegion", "LEGION-7", "architect"},
		{"legion-acme-acme7-3-implementer", "acme", "ACME7-3", "implementer"},
		{"legion-acme2-acme-12-code-checker", "acme2", "ACME-12", "code-checker"},
		{"legion-acme-acme-12-" + strings.Repeat("r", legionclaim.MaxRoleBytes), "acme", "ACME-12", strings.Repeat("r", legionclaim.MaxRoleBytes)},
	} {
		project, issue, agent, ok := legionclaim.CutClaimToken(tc.token)
		if !ok || project != tc.project || issue != tc.issue || agent != tc.agent {
			t.Fatalf("CutClaimToken(%q) = %q, %q, %q, %v; want %q, %q, %q", tc.token, project, issue, agent, ok, tc.project, tc.issue, tc.agent)
		}
	}
	for _, token := range []string{
		"legion-infra-controller", "legion-infra-infra-448-controller", "legion-infra-infra-448-Checker",
		"legion-infra-infra-448", "legion-infra-448-tester", "legion-infra-infra-448-tester.*",
		"legion-infra-infra-448-" + strings.Repeat("r", legionclaim.MaxRoleBytes+1), "",
	} {
		if project, issue, agent, ok := legionclaim.CutClaimToken(token); ok {
			t.Fatalf("CutClaimToken(%q) = %q, %q, %q; want no claim of an issue", token, project, issue, agent)
		}
	}
}

// A project controller's role token is legion-<project>-controller for a Legion project token, as
// the daemon's claim.ControllerToken builds it, and is no claim of an issue: CutControllerToken
// reads that project token out of it. A claim of an issue, a controller's name past an issue
// number, a project outside the token grammar, a token with no project and a token of another
// shape are no controller's token.
func TestCutControllerTokenTakesTheDaemonsControllerTokenAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ token, project string }{
		{"legion-infra-controller", "infra"},
		{"legion-sjawharlegion-controller", "sjawharlegion"},
		{"legion-acme2-controller", "acme2"},
	} {
		if project, ok := legionclaim.CutControllerToken(tc.token); !ok || project != tc.project {
			t.Fatalf("CutControllerToken(%q) = %q, %v; want %q", tc.token, project, ok, tc.project)
		}
		if _, _, _, ok := legionclaim.CutClaimToken(tc.token); ok {
			t.Fatalf("CutClaimToken(%q) takes it, want a controller's token to be no claim of an issue", tc.token)
		}
	}
	for _, token := range []string{
		"legion-infra-infra-448-tester", "legion-infra-infra-448-controller", "legion-INFRA-controller",
		"legion-in-fra-controller", "legion--controller", "legion-controller", "legion-controller-x",
		"legion-infra-controller.*", "infra-controller", "",
	} {
		if project, ok := legionclaim.CutControllerToken(token); ok || project != "" {
			t.Fatalf("CutControllerToken(%q) = %q, %v; want no project controller's token", token, project, ok)
		}
	}
}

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

// A role token is legion-<project>-<issue lower-cased>-<role>, the token the daemon names a role
// by, and CutClaimToken reads it back to the project, the issue key and the role it was built from.
func TestRoleTokenIsTheDaemonsToken(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ project, issue, role, want string }{
		{"infra", "INFRA-448", "tester", "legion-infra-infra-448-tester"},
		{"sjawharlegion", "LEGION-7", "architect", "legion-sjawharlegion-legion-7-architect"},
	} {
		token := legionclaim.RoleToken(c.project, c.issue, c.role)
		if token != c.want {
			t.Fatalf("RoleToken(%q, %q, %q) = %q, want %q", c.project, c.issue, c.role, token, c.want)
		}
		if project, issue, role, ok := legionclaim.CutClaimToken(token); !ok || project != c.project || issue != c.issue || role != c.role {
			t.Fatalf("CutClaimToken(%q) = %q, %q, %q, %t; want %q, %q, %q", token, project, issue, role, ok, c.project, c.issue, c.role)
		}
	}
}
