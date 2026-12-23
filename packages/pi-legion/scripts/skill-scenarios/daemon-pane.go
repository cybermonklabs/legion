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

const usage = "usage: daemon-pane phase <role> | pane < request.json | prompt <role> <root|child> <repository> <default branch> [--plan-guidance <file>] | prompt step <prompt_file> <repository> <default branch> [checker|critic]"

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
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon-pane %s: %v\n", args[0], err)
		os.Exit(1)
	}
}

var handoffWords = map[phase.Phase]string{
	phase.Planning: "plan", phase.Implementing: "implement", phase.Testing: "test", phase.Reviewing: "review",
}

var rolePhases = map[claim.Role]phase.Phase{
	claim.RolePlanner: phase.Planning, claim.RoleImplementer: phase.Implementing, claim.RoleTester: phase.Testing,
	claim.RoleReviewer: phase.Reviewing, claim.RoleMerger: phase.Merging, claim.RoleArchitect: phase.Admitted,
}

func ownsPlan(c supervise.Claim) bool {
	return c.Role == claim.RoleArchitect
}

func planGuidanceCopy(project string, guidance []byte) string {
	return "# Plan guidance of this deployment (" + project + ")\n\nLegion requires none of this guidance, and refuses a plan for its own rules alone.\n\n" + string(guidance)
}

const planGuidanceMaxBytes = 64 << 10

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

func daemonHasKey(name string) bool {
	return slices.ContainsFunc(config.ConfigReference(), func(key config.ConfigKey) bool { return key.Name == name })
}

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

const (
	rigProject = "rig"
	rigRoot    = "RIG-1"
	rigChild   = "RIG-2"
)

type rigRole struct{ name, typ, model string }

var rigRoles = []rigRole{{name: "checker", typ: "testing"}, {name: "critic", typ: "review"}}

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

var legionStepRoles = []rigRole{
	{name: "planner", typ: "planning"}, {name: "implementer", typ: "implementation"}, {name: "tester", typ: "testing"},
	{name: "reviewer", typ: "review"}, {name: "acceptance", typ: "review"},
}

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

const rigProductionCheck = claim.RoleTester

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

func productionCheckLine(check claim.Role) string {
	word := string(check)
	if word == "" {
		word = "off"
	}
	return "Production check: " + word + "."
}

func stepPromptPaths(composer *prompts.Composer, promptFile string) []string {
	return []string{composer.Part("pod.md"), promptFile, composer.Part("core/common.md")}
}

type paneRequest struct {
	Project       string   `json:"project"`
	Issue         string   `json:"issue"`
	Role          string   `json:"role"`
	StateDir      string   `json:"stateDir"`
	Workspace     string   `json:"workspace"`
	DaemonURL     string   `json:"daemonUrl"`
	EnvoyURL      string   `json:"envoyUrl"`
	NATSURLs      []string `json:"natsUrls"`
	BootTokenFile string   `json:"bootTokenFile"`
	GHToken       string   `json:"ghToken"`
	Environ       []string `json:"environ"`
	GHPath        string   `json:"ghPath"`
	SystemPrompt  bool     `json:"systemPrompt"`
	Repository    string   `json:"repository"`
	DefaultBranch string   `json:"defaultBranch"`
}

type paneResponse struct {
	Env                  map[string]string `json:"env"`
	SystemPromptArgument string            `json:"systemPromptArgument,omitempty"`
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
	env := tmux.PaneEnvironment(req.Environ, req.StateDir)
	ghRoot, gh := "", ""
	if req.GHToken != "" {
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
		if err := os.Chmod(file, 0o600); err != nil {
			return err
		}
	}
	return nil
}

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

func rolePrompt(stateDir, project string, c supervise.Claim, repository ghrepo.Repository, defaultBranch string, gates config.Gates) (string, error) {
	paths, addressing, err := rolePromptInputs(stateDir, project, c, repository, defaultBranch, gates)
	if err != nil {
		return "", err
	}
	return joinedPrompt(paths, addressing)
}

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
