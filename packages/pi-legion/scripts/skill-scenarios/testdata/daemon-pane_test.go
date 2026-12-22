// The tests of daemon-pane.go's own copies of the daemon, compiled with the program as
// cmd/daemon-pane's main_test.go inside this checkout's daemon module (goInDaemonModule in
// daemon-pane.ts, run by rows of daemon-pane.test.ts). They hold the deployment role and production
// check sentences, step prompt parts, plan guidance and prompt composition to the daemon's own
// functions. An older checkout lacks those functions, so no row compiles the tests in another
// checkout: they hold each copy to the daemon of the checkout they belong to.
package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// TestTheRigsRestatementsAreTheDaemons holds the sentence that tells an architect the roles of
// its deployment, for a role that names a model and one that names none, the sentence of its
// production check, for the rig's check and for none, and the parts of a step of a role of the
// deployment, to the daemon's own. The rig's check is the key table's default, and this checkout's
// daemon has the key, so the rig tells every architect the sentence.
func TestTheRigsRestatementsAreTheDaemons(t *testing.T) {
	roles := []rigRole{{name: "checker", typ: "testing", model: "checker-model"}, {name: "critic", typ: "review"}}
	defined := []config.Role{
		{Name: "checker", Type: plan.TypeTesting, Model: "checker-model"},
		{Name: "critic", Type: plan.TypeReview},
	}
	if got, want := deploymentRolesLine(roles), daemon.DeploymentRolesFragment(defined); got != want {
		t.Errorf("deploymentRolesLine = %q, want the daemon's %q", got, want)
	}

	for _, check := range []claim.Role{rigProductionCheck, ""} {
		if got, want := productionCheckLine(check), daemon.ProductionCheckFragment(check); got != want {
			t.Errorf("productionCheckLine(%q) = %q, want the daemon's %q", check, got, want)
		}
	}
	if !checksProduction() {
		t.Error("checksProduction() = false, want true: this checkout's daemon has the project key production_check")
	}
	defaults := []string{}
	for _, key := range config.ConfigReference() {
		for _, nested := range key.Nested {
			if nested.Path == "projects.<KEY>" && nested.Name == "production_check" {
				defaults = append(defaults, nested.Default)
			}
		}
	}
	if want := "`" + string(rigProductionCheck) + "`"; !slices.Equal(defaults, []string{want}) {
		t.Errorf("the key table's defaults of production_check = %q, want the rig's %q alone", defaults, want)
	}

	stateDir := t.TempDir()
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	promptFile := filepath.Join(t.TempDir(), "checker.md")
	if got, want := stepPromptPaths(composer, promptFile), composer.ComposeStep(promptFile).RolePromptPaths; !slices.Equal(got, want) {
		t.Errorf("stepPromptPaths = %q, want the daemon's %q", got, want)
	}
}

// The program's rule of an owner's launch answers daemon.OwnsPlan for the rig's claim of each role,
// on the root issue of its tree and on a child under it, its read of a guidance file answers what
// config.Config.ReadPlanGuidance answers for a configuration that names the file in a path's shape,
// whose refusals name the path as the program's do, and its copy of a plan guidance is the file
// config.WritePlanGuidance writes, so a change of any of them in the daemon fails here until the
// program takes it.
func TestTheToolRestatesTheDaemonsPlanGuidance(t *testing.T) {
	compared := 0
	for _, role := range claim.Roles {
		for _, root := range []bool{true, false} {
			c, err := rigClaim(role, root)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := ownsPlan(c), daemon.OwnsPlan(c); got != want {
				t.Errorf("ownsPlan of the %s on %s (tree %s) answers %t, daemon.OwnsPlan %t", role, c.Issue, rigRoot, got, want)
			}
			compared++
		}
	}
	if compared == 0 || compared != 2*len(claim.Roles) {
		t.Errorf("compared %d claims, want two for each of the %d roles of claim.Roles, and more than none", compared, len(claim.Roles))
	}

	const guidance = "Plant 7f3a.\n"
	stateDir := t.TempDir()
	if err := config.WritePlanGuidance([]byte(guidance), stateDir, rigProject); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(config.PlanGuidanceCopy(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	if got := planGuidanceCopy(rigProject, []byte(guidance)); got != string(written) {
		t.Errorf("planGuidanceCopy(%q, %q) = %q, want the file config.WritePlanGuidance writes, %q", rigProject, guidance, got, written)
	}

	dir := t.TempDir()
	// Each file the daemon's read takes or refuses: a guidance, a blank one, an absent one, the
	// largest the bound takes and one byte over it, a directory and a FIFO.
	files := map[string]string{
		"guidance": guidance, "blank": "\n  \n", "absent": "",
		"largest": strings.Repeat("g", config.PlanGuidanceMaxBytes), "over": strings.Repeat("g", config.PlanGuidanceMaxBytes+1),
	}
	paths := map[string]string{"a directory": dir, "a FIFO": dir + "/fifo.md"}
	if err := syscall.Mkfifo(paths["a FIFO"], 0o600); err != nil {
		t.Fatal(err)
	}
	for name, contents := range files {
		paths[name] = dir + "/" + name + ".md"
		if name != "absent" {
			if err := os.WriteFile(paths[name], []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, file := range paths {
		got, gotErr := readPlanGuidance(file)
		want, wantErr := config.Config{PlanGuidancePath: file}.ReadPlanGuidance()
		if string(got) != string(want) || (gotErr == nil) != (wantErr == nil) || (gotErr != nil && gotErr.Error() != wantErr.Error()) {
			t.Errorf("readPlanGuidance of %s = %q, %v; config.Config.ReadPlanGuidance = %q, %v", name, got, gotErr, want, wantErr)
		}
	}
}

// Each architect's addressing carries the daemon's models fragment for a deployment that lists
// none, exactly once and immediately after the daemon's sentence of the rig's deployment roles
// (daemon.DeploymentRolesFragment), which follows daemon.AddressingFragment. The root architect's
// design-gate fragment follows it, as workerSpawnSpec orders them. Later addressing fragments
// are independent of the models fragment. A reviewer's addressing carries no models fragment.
func TestTheToolGivesModelsToArchitectsAlone(t *testing.T) {
	repository, err := ghrepo.Parse("the test's repository", "example/widgets")
	if err != nil {
		t.Fatal(err)
	}
	const defaultBranch = "trunk"
	models := daemon.ModelsFragment(nil)
	gate := daemon.DesignGateFragment(config.Gates{}.Steps())
	defined := make([]config.Role, 0, len(rigRoles))
	for _, role := range rigRoles {
		defined = append(defined, config.Role{Name: claim.Role(role.name), Type: plan.Type(role.typ), Model: role.model})
	}
	roles := daemon.DeploymentRolesFragment(defined)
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
		_, addressing, err := rolePromptInputs(t.TempDir(), rigProject, c, repository, defaultBranch, config.Gates{})
		if err != nil {
			t.Fatal(err)
		}
		if launch.role != claim.RoleArchitect {
			if strings.Contains(addressing, models) {
				t.Errorf("the addressing of the %s on %s carries the daemon's models fragment:\n%q", launch.role, c.Issue, addressing)
			}
			continue
		}
		fragment, err := daemon.AddressingFragment(rigProject, c, repository, defaultBranch, []string{repository.Owner()})
		if err != nil {
			t.Fatal(err)
		}
		if count := strings.Count(addressing, models); count != 1 {
			t.Errorf("the addressing of the %s on %s carries the daemon's models fragment %d times, want once:\n%q", launch.role, c.Issue, count, addressing)
		}
		prefix := fragment + " " + roles + " " + models
		if !strings.HasPrefix(addressing, prefix) {
			t.Errorf("the addressing of the %s on %s is\n%q\nwant the daemon's models fragment immediately after its addressing and the roles of its deployment:\n%q", launch.role, c.Issue, addressing, prefix)
		}
		if launch.root && strings.Index(addressing, gate) < len(prefix) {
			t.Errorf("the root architect's addressing lacks the daemon's design-gate fragment after its models fragment:\n%q", addressing)
		}
	}
}

// The prompt the program prints for a launch, with a plan guidance and without one, is the prompt
// runtime.ComposePrompt composes from the same parts: the program's join of the role's parts, the
// addressing and the guidance copy is the daemon's, part for part and blank line for blank line.
func TestTheToolJoinsAPromptAsTheDaemonDoes(t *testing.T) {
	guidance := []byte("Plant 7f3a.\n")
	guidanceDir := t.TempDir()
	if err := config.WritePlanGuidance(guidance, guidanceDir, rigProject); err != nil {
		t.Fatal(err)
	}
	copied := config.PlanGuidanceCopy(guidanceDir)
	// Any repository and default branch serve, since both sides of the comparison are given the
	// same ones; the rig's own are rig-world.json's, which daemon-pane.ts passes.
	repository, err := ghrepo.Parse("the test's repository", "example/widgets")
	if err != nil {
		t.Fatal(err)
	}
	const defaultBranch = "trunk"
	compared := 0
	for _, role := range claim.Roles {
		for _, root := range []bool{true, false} {
			c, err := rigClaim(role, root)
			if err != nil {
				t.Fatal(err)
			}
			stateDir := t.TempDir()
			paths, addressing, err := rolePromptInputs(stateDir, rigProject, c, repository, defaultBranch, config.Gates{})
			if err != nil {
				t.Fatal(err)
			}
			// The daemon gives the guidance to an owner's launch alone (workerSpawnSpec), so the
			// parts it composes for every other role name no guidance file.
			parts := runtime.PromptParts{RolePromptPaths: paths, Addressing: addressing}
			if daemon.OwnsPlan(c) {
				parts.PlanGuidancePath = copied
			}
			want, err := runtime.ComposePrompt(parts)
			if err != nil {
				t.Fatal(err)
			}
			got, err := guidedPrompt(stateDir, c, repository, defaultBranch, guidance)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("the prompt of the %s on %s with a plan guidance is\n%q\nand runtime.ComposePrompt's is\n%q", role, c.Issue, got, want)
			}
			compared++
		}
	}
	if compared == 0 || compared != 2*len(claim.Roles) {
		t.Errorf("compared %d prompts, want two for each of the %d roles of claim.Roles, and more than none", compared, len(claim.Roles))
	}
	t.Run("role-replay", testRoleReplayPromptBytes)
}

func testRoleReplayPromptBytes(t *testing.T) {
	approve, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	comment, err := prompts.NewForReview(t.TempDir(), prompts.ReviewComment)
	if err != nil {
		t.Fatal(err)
	}
	check := func(args []string, parts prompts.Parts, err error) {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			if err != nil {
				t.Fatal(err)
			}
			if len(parts.RolePromptPaths) != 1 {
				t.Fatalf("want one composed prompt file, got %v", parts.RolePromptPaths)
			}
			path := parts.RolePromptPaths[0]
			file, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			want := bytes.TrimRight(file, "\n")
			if len(want) == 0 {
				t.Fatalf("empty composed prompt: %s", path)
			}
			var got bytes.Buffer
			if err := writeComposedPrompt(&got, args); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Fatalf("output differs from %s after the runtime's final-newline trim: got %d bytes, want %d", path, got.Len(), len(want))
			}
		})
	}
	for _, launch := range []struct {
		role  claim.Role
		place string
	}{
		{claim.RoleArchitect, "root"},
		{claim.RoleArchitect, "child"},
		{claim.RolePlanner, "child"},
		{claim.RoleImplementer, "child"},
		{claim.RoleTester, "child"},
		{claim.RoleReviewer, "child"},
		{claim.RoleMerger, "child"},
	} {
		parts, err := approve.Compose(launch.role, launch.place == "root")
		check([]string{string(launch.role), launch.place}, parts, err)
	}
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleMerger} {
		parts, err := approve.Compose(role, false)
		check([]string{string(role), "child", "approve"}, parts, err)
		parts, err = comment.Compose(role, false)
		check([]string{string(role), "child", "comment"}, parts, err)
	}
	for _, launch := range []string{"headless", "interactive"} {
		paths, err := approve.ControllerPromptPaths(launch == "headless")
		check([]string{"controller", launch}, prompts.Parts{RolePromptPaths: paths}, err)
		check([]string{"controller", launch, "overlay"}, prompts.Parts{RolePromptPaths: paths}, err)
		paths, err = approve.ControllerReplacedPromptPaths(launch == "headless")
		check([]string{"controller", launch, "replace"}, prompts.Parts{RolePromptPaths: paths}, err)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		parts, err := approve.ComposeSubOwner(role)
		check([]string{"sub-owner", string(role)}, parts, err)
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		parts, err := approve.ComposeReplaced(role)
		check([]string{"replaced", string(role)}, parts, err)
	}
	t.Run("repository replacement file", func(t *testing.T) {
		const body = "This repository is acme/widgets."
		file := filepath.Join(t.TempDir(), "architect.md")
		if err := os.WriteFile(file, []byte("---\nmode: replace\n---\n"+body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		kept, err := approve.ComposeReplaced(claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		want, err := runtime.ComposePrompt(runtime.PromptParts{
			RolePromptPaths: kept.RolePromptPaths, RepositoryRole: body,
		})
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		if err := writeComposedPrompt(&got, []string{"replaced", "architect", file}); err != nil {
			t.Fatal(err)
		}
		if got.String() != want {
			t.Fatal("the replay did not retain the architect operations and place the repository text after them")
		}
	})
	for _, args := range [][]string{
		{"controller", "child"},
		{"controller", "headless", "unknown"},
		{"reviewer", "child", "unknown"},
		{"sub-owner", "merger"},
		{"replaced", "controller"},
	} {
		t.Run("refuses/"+strings.Join(args, "/"), func(t *testing.T) {
			var got bytes.Buffer
			if err := writeComposedPrompt(&got, args); err == nil || got.Len() != 0 {
				t.Fatalf("want refusal and no prompt, got %v and %d stdout bytes", err, got.Len())
			}
		})
	}
}
