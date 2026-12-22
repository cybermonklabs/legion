// Daemon-pane is the skill-scenario rig's one reading of the Legion daemon: what the daemon gives a
// phase worker's or a tree's root architect's pane, computed by the daemon's own functions, for
// worker-pane.ts and daemon-standin.ts to run Oh My Pi and the stand-in daemon under, and the
// prompt a launch of any role starts with, for a reader of that prompt. It belongs to no module:
// daemon-pane.ts runs it with `go run -overlay` as a main inside a checkout's packages/daemon, the
// one place the daemon's internal packages can be imported from.
//
//	phase <role>             prints the phase rolePhases gives the role, then on a second line
//	                         the handoff word (handoffWords), empty for merger and architect
//	pane                     reads a paneRequest (JSON) on stdin, writes the claim's gh bundle
//	                         under its LEGION_GH_OWNERS_DIR, and prints its paneResponse (JSON);
//	                         a tree's root architect is told the design gate steps of a deployment
//	                         that gates no step (systemPromptArgument)
//	prompt <role> <root|child> <repository> <default branch> [--plan-guidance <file>]
//	                         prints the system prompt a launch of the role starts with
//	                         (rolePrompt), byte for byte as the daemon writes its prompt file, for
//	                         the rig's claim on the root issue of its tree or on a child under it,
//	                         whose repository (`owner/name`) and its default branch are the rig's
//	                         world (rig-world.json); an owner's addressing (ownsPlan) goes on with
//	                         the roles of the rig's deployment (rigRoles, deploymentRolesLine) where
//	                         the checkout's daemon has the key `roles`, then with the models
//	                         sentence of a deployment that lists none (modelsFragmentCopy) where it
//	                         has the key `models`, a root architect's then with the design gate
//	                         steps of a deployment that sets no `gates.design`, and every
//	                         architect's ends with the production check of one that sets no
//	                         `production_check` (productionCheckLine) where the daemon has that
//	                         key, as such a launch's does; with --plan-guidance, an owner's prompt
//	                         (ownsPlan) then ends with the daemon's copy of that file
//	                         (planGuidanceCopy), and a checkout whose daemon has no key
//	                         plan_guidance refuses the flag
//	prompt step <prompt_file> <repository> <default branch> [<role>]
//	                         prints the system prompt a launch of a step of a role of the rig's
//	                         deployment starts with (stepPrompt), the checker's or the role named.
//	                         That role's prompt_file is the file given. The prompt is for the
//	                         rig's claim on a child issue in the repository and default branch
//	                         given, the rig's world, byte for byte as the daemon writes its prompt
//	                         file. Where the checkout's daemon has no key `roles`, it exits 1 and
//	                         prints no prompt
//	prompt <role> <root|child> [approve|comment]
//	prompt controller <headless|interactive> [overlay|replace]
//	prompt sub-owner <role>
//	prompt replaced <role> [repository_role_file]
//	                         print only Legion's composed role text, without launch addressing
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const usage = "usage: daemon-pane phase <role> | pane < request.json | prompt <role> <root|child> <repository> <default branch> [--plan-guidance <file>] | prompt step <prompt_file> <repository> <default branch> [checker|critic]" +
	" | prompt <role> <root|child> [approve|comment] | prompt controller <headless|interactive> [overlay|replace] | prompt sub-owner <role> | prompt replaced <role> [repository_role_file]"

func main() {
	args := os.Args[1:]
	var err error
	switch {
	case len(args) == 2 && args[0] == "phase":
		err = printPhase(claim.Role(args[1]))
	case len(args) == 1 && args[0] == "pane":
		err = pane()
	case (len(args) == 5 || len(args) == 6) && args[0] == "prompt" && args[1] == "step":
		role := rigRoles[0].name
		if len(args) == 6 {
			role = args[5]
		}
		err = printStepPrompt(args[2], claim.Role(role), args[3], args[4])
	case len(args) == 5 && args[0] == "prompt" && (args[2] == "root" || args[2] == "child"):
		err = printPrompt(claim.Role(args[1]), args[2] == "root", args[3], args[4], "")
	case len(args) == 7 && args[0] == "prompt" && (args[2] == "root" || args[2] == "child") && args[5] == "--plan-guidance" && args[6] != "":
		err = printPrompt(claim.Role(args[1]), args[2] == "root", args[3], args[4], args[6])
	case (len(args) == 3 || len(args) == 4) && args[0] == "prompt":
		err = writeComposedPrompt(os.Stdout, args[1:])
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon-pane %s: %v\n", args[0], err)
		os.Exit(1)
	}
}

// handoffWords is the word of the handoff each handoff phase ends with: one of this program's
// restatements of the daemon (daemon-pane.ts names each), and its own copy rather than the
// daemon's phase table because one program runs against each label's checkout of the daemon
// module, and that table has had more than one name (phase.HandoffFile, then phase.Handoff).
var handoffWords = map[phase.Phase]string{
	phase.Planning: "plan", phase.Implementing: "implement", phase.Testing: "test", phase.Reviewing: "review",
}

// rolePhases gives each supported role one phase: this program's second restatement of the daemon,
// for the reason handoffWords is one. A merger works merging and an architect begins at admitted.
// Neither phase writes a handoff record, so handoffWords gives each an empty word.
var rolePhases = map[claim.Role]phase.Phase{
	claim.RolePlanner: phase.Planning, claim.RoleImplementer: phase.Implementing, claim.RoleTester: phase.Testing,
	claim.RoleReviewer: phase.Reviewing, claim.RoleMerger: phase.Merging, claim.RoleArchitect: phase.Admitted,
}

// ownsPlan is whether c's launch is an owner's, the launch whose prompt carries the roles of the
// deployment (deploymentRolesLine), the models a role of its plan can name (modelsFragmentCopy)
// and the deployment's plan guidance: this program's own copy of daemon.OwnsPlan, which a checkout
// before the plan guidance lacks. daemon-pane_test.go holds it to the daemon's at this checkout.
func ownsPlan(c supervise.Claim) bool {
	return c.Role == claim.RoleArchitect
}

// planGuidanceCopy is the text of the daemon's copy of a deployment's plan guidance, the file an
// owner's prompt reads: this program's own copy of what config.WritePlanGuidance writes, which a
// checkout before the plan guidance lacks. daemon-pane_test.go holds it to the daemon's at this
// checkout.
func planGuidanceCopy(project string, guidance []byte) string {
	return "# Plan guidance of this deployment (" + project + ")\n\nLegion requires none of this guidance, and refuses a plan for its own rules alone.\n\n" + string(guidance)
}

// planGuidanceMaxBytes is this program's copy of config.PlanGuidanceMaxBytes, which a checkout
// before the bound lacks.
const planGuidanceMaxBytes = 64 << 10

// readPlanGuidance reads a deployment's plan guidance file as the daemon's boot reads it, refusing
// a file that cannot be read, that is not a regular file, that holds more than
// planGuidanceMaxBytes or that holds only blank lines, so the program prints no prompt that no
// launch of the daemon is given: this program's own copy of the method
// config.Config.ReadPlanGuidance, which a checkout before the plan guidance lacks, for a
// configuration that writes `plan_guidance` in a path's shape. Every refusal here names the path,
// which the daemon's refusals do only for such a path: where the file writes `plan_guidance` in no
// path's shape, they name the key alone. daemon-pane_test.go holds it to the daemon's at this
// checkout, for a configuration that names the file in a path's shape.
func readPlanGuidance(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("plan guidance file %s could not be read: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("plan guidance file %s could not be read: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("plan_guidance names %s, which is not a regular file", path)
	}
	contents, err := io.ReadAll(io.LimitReader(f, planGuidanceMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("plan guidance file %s could not be read: %w", path, err)
	}
	if len(contents) > planGuidanceMaxBytes {
		return nil, fmt.Errorf("plan_guidance names %s, which holds more than %d bytes, the most an owner's prompt takes of it", path, planGuidanceMaxBytes)
	}
	if strings.TrimSpace(string(contents)) == "" {
		return nil, fmt.Errorf("plan guidance file %s is empty", path)
	}
	return contents, nil
}

// daemonHasKey is whether this checkout's daemon has the top-level key name: an entry of its key
// table (config.ConfigReference) named so. A nested key of that name, such as a hook's `roles`,
// stands under an entry's Nested and does not count. The program asks it for `roles`, the key a
// deployment defines roles of its own with, for `models`, without which no owner's launch of that
// daemon carries the models sentence (modelsFragmentCopy), and for `plan_guidance`, without which
// no launch of that daemon carries a plan guidance.
func daemonHasKey(name string) bool {
	return slices.ContainsFunc(config.ConfigReference(), func(key config.ConfigKey) bool { return key.Name == name })
}

// modelsFragmentCopy is this program's copy of daemon.ModelsFragment for the deployment that
// lists no model, as the rig lists none. Older checkouts lack that function; daemon-pane_test.go
// holds each architect's addressing that carries the sentence, and a reviewer's that does not,
// to the daemon's at this checkout.
func modelsFragmentCopy() string {
	return "This deployment lists no model, so a role of your plan names none and starts on the default model."
}

func printPhase(role claim.Role) error {
	p, ok := rolePhases[role]
	if !ok {
		return fmt.Errorf("%q works no phase", role)
	}
	fmt.Println(p)
	fmt.Println(handoffWords[p])
	return nil
}

// rigProject, rigRoot and rigChild are the claim `prompt` composes for: the rig's project, the
// root issue of its tree, and a child issue under that root.
const (
	rigProject = "rig"
	rigRoot    = "RIG-1"
	rigChild   = "RIG-2"
)

// rigRole is a role of the rig's deployment, as a deployment's settings define one
// (`roles.<name>`): its name, the type of its steps, and its model, "" where the settings name
// none. It is this program's own type rather than the daemon's config.Role, which an older
// checkout of the daemon module lacks.
type rigRole struct{ name, typ, model string }

// rigRoles is the rig's deployment: a checker, whose steps are of the type testing and who works
// as the implement App (`github_app: implement`), then a critic, of the type review, who works as
// the review App, the App of a role whose settings name none. Neither names a model. No prompt
// names a role's App: every claim of the rig is told the one owner of the rig's project.
var rigRoles = []rigRole{{name: "checker", typ: "testing"}, {name: "critic", typ: "review"}}

// rigClaim is the claim `prompt` composes for: the rig's claim on the root issue of its tree
// (root) or on a child issue under that root.
func rigClaim(role claim.Role, root bool) (supervise.Claim, error) {
	issue := rigChild
	if root {
		issue = rigRoot
	}
	token, err := claim.NewToken(rigProject, issue, role)
	if err != nil {
		return supervise.Claim{}, err
	}
	return supervise.Claim{Token: token, Project: rigProject, Tree: rigRoot, Issue: issue, Role: role, Generation: 1}, nil
}

// guidedPrompt is the system prompt a launch of c starts with (rolePrompt, for repository and its
// default branch, in a deployment that leaves `gates.design` unset), with the deployment's plan
// guidance where guidance is not nil and c's launch is an owner's (ownsPlan): a blank line and the
// daemon's copy of the file, its trailing newlines dropped, as runtime.ComposePrompt joins a part
// after the addressing. Any other role's prompt is the prompt without it, byte for byte.
func guidedPrompt(stateDir string, c supervise.Claim, repository ghrepo.Repository, defaultBranch string, guidance []byte) (string, error) {
	prompt, err := rolePrompt(stateDir, rigProject, c, repository, defaultBranch, config.Gates{})
	if err != nil {
		return "", err
	}
	if guidance != nil && ownsPlan(c) {
		prompt += "\n\n" + strings.TrimRight(planGuidanceCopy(rigProject, guidance), "\n")
	}
	return prompt, nil
}

// printPrompt prints the system prompt a launch of role starts with (guidedPrompt), for the rig's
// claim on the root issue of its tree (root) or on a child issue under it, in repo (`owner/name`)
// whose default branch is defaultBranch, and nothing else: no newline is added, so the output is
// the text of the claim's prompt file. Its addressing goes on as promptAddressing says, and a
// guidanceFile that is not "" is the deployment's plan guidance, which an owner's prompt then ends
// with. It is refused, before the file is read, by a checkout whose daemon has no key
// plan_guidance, since no launch of that daemon carries one.
func printPrompt(role claim.Role, root bool, repo, defaultBranch, guidanceFile string) error {
	var guidance []byte
	if guidanceFile != "" {
		if !daemonHasKey("plan_guidance") {
			return errors.New("this checkout's daemon has no key plan_guidance, so no launch of it carries a plan guidance")
		}
		var err error
		if guidance, err = readPlanGuidance(guidanceFile); err != nil {
			return err
		}
	}
	c, err := rigClaim(role, root)
	if err != nil {
		return err
	}
	repository, err := ghrepo.Parse("the rig's repository", repo)
	if err != nil {
		return err
	}
	if defaultBranch == "" {
		return errors.New("no default branch: the rig's world (rig-world.json) gives one")
	}
	stateDir, err := os.MkdirTemp("", "daemon-pane-prompt-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stateDir)
	prompt, err := guidedPrompt(stateDir, c, repository, defaultBranch, guidance)
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, prompt)
	return err
}

func writeComposedPrompt(out io.Writer, args []string) error {
	kind, variant := args[0], args[1]
	review := prompts.ReviewApprove
	mode := prompts.Overlay
	var repositoryText string
	switch kind {
	case string(claim.RoleController):
		if variant != "headless" && variant != "interactive" {
			return fmt.Errorf("controller launch %q: use headless or interactive", variant)
		}
		if len(args) == 3 {
			switch args[2] {
			case "overlay":
			case "replace":
				mode = prompts.Replace
			default:
				return fmt.Errorf("controller prompt mode %q: use overlay or replace", args[2])
			}
		}
	case "replaced":
		if len(args) == 3 {
			raw, err := os.ReadFile(args[2])
			if err != nil {
				return err
			}
			role, err := prompts.ParseRepositoryRole(string(raw))
			if err != nil {
				return err
			}
			if role.Mode != prompts.Replace {
				return errors.New("a replaced prompt needs a repository role file with mode: replace")
			}
			repositoryText = role.Text
		}
	case string(claim.RoleSubOwner):
		if len(args) != 2 {
			return fmt.Errorf("%s takes one role", kind)
		}
	default:
		if variant != "root" && variant != "child" {
			return fmt.Errorf("issue position %q: use root or child", variant)
		}
		if len(args) == 3 {
			review = prompts.Review(args[2])
		}
	}

	stateDir, err := os.MkdirTemp("", "daemon-pane-prompt-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stateDir)
	composer, err := prompts.NewForReview(stateDir, review)
	if err != nil {
		return err
	}

	var parts prompts.Parts
	switch kind {
	case string(claim.RoleController):
		parts.RolePromptPaths, err = daemon.ControllerPromptPaths(composer, variant == "headless", mode)
	case "replaced":
		parts, err = composer.ComposeReplaced(claim.Role(variant))
	case string(claim.RoleSubOwner):
		parts, err = composer.ComposeSubOwner(claim.Role(variant))
	default:
		parts, err = composer.Compose(claim.Role(kind), variant == "root")
	}
	if err != nil {
		return err
	}
	prompt, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: parts.RolePromptPaths, RepositoryRole: repositoryText})
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, prompt)
	return err
}

// printStepPrompt prints the system prompt a launch of a step of role, a role of the rig's
// deployment, starts with (stepPrompt), whose prompt_file is promptFile, for the rig's claim on a
// child issue in repo (`owner/name`) whose default branch is defaultBranch, and nothing else, as
// printPrompt prints a role's. A checkout whose daemon has no key `roles` starts no role of a
// deployment, so the mode refuses there and prints no prompt.
func printStepPrompt(promptFile string, role claim.Role, repo, defaultBranch string) error {
	if !daemonHasKey("roles") {
		return errors.New("this checkout's daemon has no key roles, so no launch of it starts a role of a deployment")
	}
	names := make([]string, len(rigRoles))
	for i, defined := range rigRoles {
		names[i] = defined.name
	}
	if !slices.Contains(names, string(role)) {
		return fmt.Errorf("%q is no role of the rig's deployment (%s)", role, strings.Join(names, ", "))
	}
	file, err := filepath.Abs(promptFile)
	if err != nil {
		return err
	}
	c, err := rigClaim(role, false)
	if err != nil {
		return err
	}
	repository, err := ghrepo.Parse("the rig's repository", repo)
	if err != nil {
		return err
	}
	if defaultBranch == "" {
		return errors.New("no default branch: the rig's world (rig-world.json) gives one")
	}
	stateDir, err := os.MkdirTemp("", "daemon-pane-prompt-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stateDir)
	prompt, err := stepPrompt(stateDir, rigProject, c, file, repository, defaultBranch)
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, prompt)
	return err
}

// legionStepRoles are Legion's own five roles of a step, each with the type of its step, in the
// order the daemon's sentence of the deployment's roles lists them (deploymentRolesLine).
var legionStepRoles = []rigRole{
	{name: "planner", typ: "planning"}, {name: "implementer", typ: "implementation"}, {name: "tester", typ: "testing"},
	{name: "reviewer", typ: "review"}, {name: "acceptance", typ: "review"},
}

// deploymentRolesLine is the sentence every architect is told after its addressing, the roles a
// step of its plan may name: Legion's five (legionStepRoles), then each of roles in its order,
// `<name> (<type>)`, with ` with the model <model>` where the role names one. It restates the
// daemon's daemon.DeploymentRolesFragment, since one program runs against each label's checkout of
// the daemon module, and an older one lacks that function and config.Role. It is that function's
// sentence at the commit this file is part of, which daemon-pane_test.go holds it equal to. A
// checkout whose daemon tells another is composed with that checkout's own copy of this program.
func deploymentRolesLine(roles []rigRole) string {
	entries := make([]string, 0, len(legionStepRoles)+len(roles))
	for _, role := range slices.Concat(legionStepRoles, roles) {
		entry := fmt.Sprintf("%s (%s)", role.name, role.typ)
		if role.model != "" {
			entry += " with the model " + role.model
		}
		entries = append(entries, entry)
	}
	return "The roles of this deployment, each with the type of its step: " + strings.Join(entries, ", ") + "."
}

// rigProductionCheck is the production check of the rig's deployment, which sets no
// `production_check`: the tester, the role config's readProject gives a project that names no
// such key. daemon-pane_test.go holds it to the key table's default.
const rigProductionCheck = claim.RoleTester

// checksProduction says whether this checkout's daemon has the project key `production_check`: a
// nested key of its key table's entry `projects` (config.ConfigReference), where daemonHasKey reads
// `roles`. Where it has the key, every architect is told the production check last in its
// addressing (productionCheckLine). The key table holds no sign of that sentence itself, so a
// checkout whose daemon has the key but tells no such sentence yet is composed here with the
// sentence all the same.
func checksProduction() bool {
	for _, key := range config.ConfigReference() {
		if key.Name != "projects" {
			continue
		}
		for _, nested := range key.Nested {
			if nested.Path == "projects.<KEY>" && nested.Name == "production_check" {
				return true
			}
		}
	}
	return false
}

// productionCheckLine is the sentence every architect is told last in its addressing, after the
// roles of its deployment and, for the architect of a tree's root, after the design gate steps:
// the project's `production_check` (check), the role that works the production check a merge
// opens, or `off` for the empty role. It restates the daemon's daemon.ProductionCheckFragment,
// since one program runs against each label's checkout of the daemon module, and an older one
// lacks that function. It is that function's sentence at the commit this file is part of, which
// daemon-pane_test.go holds it equal to.
func productionCheckLine(check claim.Role) string {
	word := string(check)
	if word == "" {
		word = "off"
	}
	return "Production check: " + word + "."
}

// stepPromptPaths is the prompt of a step of a role of the deployment, as the paths of its parts:
// the pod part every role in an issue is told (pod.md), then promptFile, the role's own prompt
// (`roles.<name>.prompt_file`), then the common part every role ends with (common.md), the
// two parts as composer snapshots them. It restates prompts.Composer.ComposeStep, since one
// program runs against each label's checkout of the daemon module, and an older one lacks that
// method. It is that method's paths at the commit this file is part of, which daemon-pane_test.go
// holds it equal to. A checkout whose daemon composes a step otherwise is composed with that
// checkout's own copy of this program.
func stepPromptPaths(composer *prompts.Composer, promptFile string) []string {
	return []string{composer.Part("pod.md"), promptFile, composer.Part("common.md")}
}

// paneRequest is the claim a pane is launched for, and the rig's stand-ins for what the daemon
// knows at boot. The pane's tree is its issue.
type paneRequest struct {
	Project string `json:"project"`
	Issue   string `json:"issue"`
	Role    string `json:"role"`
	// StateDir stands for the daemon's state_dir, Workspace for the issue's workspace.
	StateDir  string   `json:"stateDir"`
	Workspace string   `json:"workspace"`
	DaemonURL string   `json:"daemonUrl"`
	EnvoyURL  string   `json:"envoyUrl"`
	NATSURLs  []string `json:"natsUrls"`
	// BootTokenFile is the rig's boot token file, the one its stand-in daemon checks.
	BootTokenFile string `json:"bootTokenFile"`
	// GHToken is the GitHub token the rig stands in for the claim's App token: it is rendered
	// into the claim's gh bundle (runtime.GHConfigDir), the one directory of the repository's
	// owner, which the pane's GH_CONFIG_DIR names, as the daemon's tmux runtime writes it at spawn;
	// the pane's LEGION_GH_PATH is realGH's: GHPath when the rig names one, else the first gh on
	// the daemon's PATH past its launcher directory, refused when that is a script, as the daemon
	// resolves it at boot. "" is a daemon with no GitHub credential: no files, and no gh
	// variable on the pane.
	GHToken string `json:"ghToken"`
	// Environ is the environment the daemon itself was started under, each entry NAME=value, as
	// the caller's own `os.Environ()` spells it. The pane inherits it less the names Legion owns
	// (tmux.PaneEnvironment), its PATH included, which is where the pane's PATH comes from.
	Environ []string `json:"environ"`
	// GHPath is the real gh the rig names for the pane, as an operator names one with
	// LEGION_GH_PATH: its recording stand-in. "" is the daemon's own resolution, the first gh on
	// the daemon's PATH past its launcher directory, refused when that is a script.
	GHPath string `json:"ghPath"`
	// SystemPrompt asks for the pane's system prompt, composed from the role prompts the daemon
	// module embeds and written to the claim's prompt file under StateDir, as a pane's launch
	// writes it (runtime.WriteSystemPrompt).
	SystemPrompt bool `json:"systemPrompt"`
	// Repository and DefaultBranch are the issue's repository (`owner/name`) and its default
	// branch, rig-world.json's, the one source the stand-in's GitHub world reads too: the pane's
	// addressing names them, and the gh bundle's one directory is the repository's owner. That
	// branch is not `main`, since the skills tell a worker never to assume one.
	Repository    string `json:"repository"`
	DefaultBranch string `json:"defaultBranch"`
}

type paneResponse struct {
	// Env is the pane's whole environment: what it inherits from the daemon (Environ less the
	// names Legion owns, tmux.PaneEnvironment) and every variable the runtime tells it, PATH
	// included.
	Env map[string]string `json:"env"`
	// SystemPromptArgument is the pane's one --append-system-prompt argument, as shell text: the
	// flag and the path of the file the prompt was written to; "" without SystemPrompt.
	SystemPromptArgument string `json:"systemPromptArgument,omitempty"`
}

func pane() error {
	var req paneRequest
	decoder := json.NewDecoder(os.Stdin)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	role := claim.Role(req.Role)
	token, err := claim.NewToken(req.Project, req.Issue, role)
	if err != nil {
		return err
	}
	repository, err := ghrepo.Parse("the rig's repository", req.Repository)
	if err != nil {
		return err
	}
	if req.DefaultBranch == "" {
		return errors.New("the request names no defaultBranch: the rig's world (rig-world.json) gives one")
	}
	owner := repository.Owner()
	// What the pane inherits from the daemon: the daemon's own environment less the names Legion
	// owns, which is the daemon's own answer (tmux.PaneEnvironment), run against each label's
	// checkout of the daemon module. The daemon's PATH is in it, since a pane's PATH is the
	// daemon's.
	env := tmux.PaneEnvironment(req.Environ, req.StateDir)
	ghRoot, gh := "", ""
	if req.GHToken != "" {
		// The rig's project serves one repository of one owner, so its bundle holds that owner's
		// directory alone, where a daemon serving more holds a `<owner>/<repo>` directory beside
		// it per sibling repository. The root is the daemon's own layout (runtime.GHConfigDir),
		// and the files are the daemon's own renderings (writeGHBundle).
		ghRoot = runtime.GHConfigDir(req.StateDir, token)
		if err := writeGHBundle(ghRoot, owner, req.GHToken); err != nil {
			return fmt.Errorf("write the claim's gh files: %w", err)
		}
		if gh, err = realGH(req.GHPath, env["PATH"], req.StateDir); err != nil {
			return err
		}
	}
	spec := runtime.SpawnSpec{Claim: token, Project: req.Project, Tree: req.Issue, Issue: req.Issue, Role: role, Generation: 1}
	variables, err := tmux.PaneVariables(spec, tmux.PaneInputs{
		StateDir: req.StateDir, Workspace: req.Workspace, DaemonURL: req.DaemonURL, EnvoyURL: req.EnvoyURL,
		NATSURLs: req.NATSURLs, GHOwnersDir: ghRoot, GHDefault: owner, GH: gh,
	}, []runtime.SecretFile{{Variable: "LEGION_BOOT_TOKEN", Path: req.BootTokenFile}})
	if err != nil {
		return err
	}
	// The launcher directory leads the pane's PATH, as it leads the daemon's own, which the
	// daemon's boot refuses to start without (tmux.CheckLauncherFirst): on such a PATH this is
	// the identity. It is this program's own copy of that rule, since the rig runs it against
	// each label's checkout of the daemon module, an older one among them, whose runtime put the
	// directory there itself.
	env["PATH"] = workerbin.Path(env["PATH"], req.StateDir)
	res := paneResponse{Env: env}
	for _, variable := range variables {
		name, value, _ := strings.Cut(variable, "=")
		res.Env[name] = value
	}
	if req.SystemPrompt {
		if res.SystemPromptArgument, err = systemPromptArgument(req, token, repository); err != nil {
			return err
		}
	}
	return json.NewEncoder(os.Stdout).Encode(res)
}

// writeGHBundle writes the claim's gh bundle under root for the repository's one owner, as the
// daemon writes one directory of a bundle (ghconfig.Write): the root and the owner's directory
// 0700, and the owner's two gh files, the daemon's own renderings, 0600, which is the claim's
// alone to read. It is this program's own copy, since the daemon's writers take a pane user's
// modes in this checkout and took none in an older label's, and one program runs against both.
func writeGHBundle(root, owner, token string) error {
	dir := ghconfig.Dir(root, owner)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, made := range []string{root, dir} {
		if err := os.Chmod(made, 0o700); err != nil {
			return err
		}
	}
	for name, content := range map[string]string{ghconfig.ConfigFile: ghconfig.Config, ghconfig.HostsFile: ghconfig.Hosts(token)} {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			return err
		}
		// A file an earlier run of the rig left keeps its own mode through a write, so the mode
		// is set after it.
		if err := os.Chmod(file, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// realGH is the real gh the pane is told as LEGION_GH_PATH: named, the gh the rig names (its
// stand-in, as an operator's LEGION_GH_PATH is taken as given), else the daemon's resolution at
// boot, the first executable gh on path past the launcher directory under stateDir, refused when
// it is a script (daemon.RefuseScriptGH's rule). The launcher directory is passed over because
// what it holds is the daemon's own `legion gh` wrapper, which would run `legion gh` again
// (daemon's resolveTool), and that directory leads the daemon's PATH. It is this program's own
// copy, since the rig runs it against each label's checkout of the daemon module, an older one
// among them.
func realGH(named, path, stateDir string) (string, error) {
	if named != "" {
		if info, err := os.Stat(named); err != nil || !filepath.IsAbs(named) || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return "", fmt.Errorf("the rig's gh %q is not an absolute executable path", named)
		}
		return named, nil
	}
	launcher := workerbin.LauncherDir(stateDir)
	for _, dir := range filepath.SplitList(path) {
		if filepath.Clean(dir) == launcher {
			continue
		}
		gh := filepath.Join(dir, "gh")
		if info, err := os.Stat(gh); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			head, err := firstBytes(gh, 2)
			if err != nil {
				return "", fmt.Errorf("read %s, the first gh on the daemon's PATH past its launcher directory: %w", gh, err)
			}
			if string(head) == "#!" {
				return "", fmt.Errorf("the first gh on the daemon's PATH past its launcher directory, %s, is a script, not the real gh, which the daemon refuses to boot on", gh)
			}
			return gh, nil
		}
	}
	return "", fmt.Errorf("no gh on the daemon's PATH %q past its launcher directory: the daemon resolves the real gh every pane's `legion gh` runs at boot", path)
}

// firstBytes is up to n bytes from the start of path.
func firstBytes(path string, n int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	head := make([]byte, n)
	read, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return head[:read], nil
}

// rolePromptInputs is what a launch of c composes its prompt from: the paths of the role's prompt
// files, snapshotted under stateDir, and its addressing (promptAddressing). They are the prompt of
// a deployment with no instructions file and no experiment, whose roles run on Oh My Pi, a
// backend whose launch is told no prompt part of its own.
func rolePromptInputs(stateDir, project string, c supervise.Claim, repository ghrepo.Repository, defaultBranch string, gates config.Gates) (paths []string, addressing string, err error) {
	composer, err := prompts.New(stateDir)
	if err != nil {
		return nil, "", err
	}
	parts, err := composer.Compose(c.Role, claim.IsTreeRoot(c.Issue, c.Tree))
	if err != nil {
		return nil, "", err
	}
	addressing, err = promptAddressing(project, c, repository, defaultBranch, gates)
	if err != nil {
		return nil, "", err
	}
	return parts.RolePromptPaths, addressing, nil
}

// rolePrompt is the system prompt a launch of c starts with: the paths and the addressing that
// rolePromptInputs gives, joined by joinedPrompt.
func rolePrompt(stateDir, project string, c supervise.Claim, repository ghrepo.Repository, defaultBranch string, gates config.Gates) (string, error) {
	paths, addressing, err := rolePromptInputs(stateDir, project, c, repository, defaultBranch, gates)
	if err != nil {
		return "", err
	}
	return joinedPrompt(paths, addressing)
}

// stepPrompt is the system prompt a launch of a step of c's role, a role of the deployment whose
// prompt_file is promptFile, starts with, composed as the daemon composes it: the role prompts
// snapshotted under stateDir, then the step's parts (stepPromptPaths) and its addressing for
// repository and its default branch joined as joinedPrompt joins them, for the same deployment as
// printPrompt's, which leaves `gates.design` unset.
func stepPrompt(stateDir, project string, c supervise.Claim, promptFile string, repository ghrepo.Repository, defaultBranch string) (string, error) {
	composer, err := prompts.New(stateDir)
	if err != nil {
		return "", err
	}
	addressing, err := promptAddressing(project, c, repository, defaultBranch, config.Gates{})
	if err != nil {
		return "", err
	}
	return joinedPrompt(stepPromptPaths(composer, promptFile), addressing)
}

// promptAddressing is c's addressing for repository and its default branch. An owner's addressing
// (ownsPlan) goes on with the roles of the rig's deployment (deploymentRolesLine) where the
// checkout's daemon has the key `roles`, then with the models a role of its plan can name, those
// of a deployment that lists none (modelsFragmentCopy), where the daemon has the key `models`;
// that of the architect of a tree's root then with the design gate steps gates gives
// (config.Gates.Steps), and every architect's ends with the production check of the rig's
// deployment (productionCheckLine, rigProductionCheck) where the daemon has the key
// `production_check`, as workerSpawnSpec appends them.
func promptAddressing(project string, c supervise.Claim, repository ghrepo.Repository, defaultBranch string, gates config.Gates) (string, error) {
	addressing, err := daemon.AddressingFragment(project, c, repository, defaultBranch, []string{repository.Owner()})
	if err != nil {
		return "", err
	}
	if ownsPlan(c) && daemonHasKey("roles") {
		addressing += " " + deploymentRolesLine(rigRoles)
	}
	if ownsPlan(c) && daemonHasKey("models") {
		addressing += " " + modelsFragmentCopy()
	}
	if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		addressing += " " + daemon.DesignGateFragment(gates.Steps())
	}
	if c.Role == claim.RoleArchitect && checksProduction() {
		addressing += " " + productionCheckLine(rigProductionCheck)
	}
	return addressing, nil
}

// joinedPrompt is the text of the files at paths concatenated, with the newlines that end them
// dropped, a blank line, then addressing. The join is this program's own copy of the daemon's
// (runtime.ComposePrompt), since the rig runs it against each label's checkout of the daemon
// module, an older one among them, which lacks it.
func joinedPrompt(paths []string, addressing string) (string, error) {
	var body strings.Builder
	for _, path := range paths {
		text, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("prompt file: %w", err)
		}
		body.Write(text)
	}
	return strings.TrimRight(body.String(), "\n") + "\n\n" + addressing, nil
}

// systemPromptArgument writes the pane's system prompt (rolePrompt; the pane's tree is its issue)
// to the claim's prompt file, as a pane's launch does, and answers the argument that names that
// file. A tree's root architect is told the design gate steps of a deployment that gates no step
// (`gates.design: off`, "Design gate steps: none."), since the rig's stand-in daemon serves its
// acceptance and move back and no design gate. The write is this program's own copy of the
// daemon's (runtime.WriteSystemPrompt), since the rig runs it against each label's checkout of the
// daemon module, an older one among them, which lacks it.
func systemPromptArgument(req paneRequest, token claim.Token, repository ghrepo.Repository) (string, error) {
	prompt, err := rolePrompt(req.StateDir, req.Project, supervise.Claim{
		Token: token, Project: req.Project, Tree: req.Issue, Issue: req.Issue, Role: claim.Role(req.Role), Generation: 1,
	}, repository, req.DefaultBranch, config.Gates{Design: []record.DesignStep{}})
	if err != nil {
		return "", err
	}
	promptFile := filepath.Join(req.StateDir, "secrets", string(token)+"-system-prompt.md")
	if err := os.MkdirAll(filepath.Dir(promptFile), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(promptFile, []byte(prompt), 0o600); err != nil {
		return "", err
	}
	return "--append-system-prompt " + shellprefix.Word(promptFile), nil
}
