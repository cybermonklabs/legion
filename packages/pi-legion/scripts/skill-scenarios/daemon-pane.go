// Daemon-pane is the skill-scenario rig's one reading of the Legion daemon: what the daemon gives a
// phase worker's or a tree's root architect's pane, computed by the daemon's own functions, for
// worker-pane.ts and daemon-standin.ts to run Oh My Pi and the stand-in daemon under, and the
// prompt a launch of any role starts with, for a reader of that prompt. It belongs to no module:
// daemon-pane.ts runs it with `go run -overlay` as a main inside a checkout's packages/daemon, the
// one place the daemon's internal packages can be imported from.
//
//	phase <role>             prints the phase the role's worker runs in, the first phase
//	                         workflow.RoleFor gives to the role, then on a second line the word of
//	                         the handoff record that phase ends with (handoffWords), empty for a
//	                         phase that ends with none
//	pane                     reads a paneRequest (JSON) on stdin, writes the claim's gh bundle
//	                         under its LEGION_GH_OWNERS_DIR, and prints its paneResponse (JSON);
//	                         a tree's root architect is told the design gate steps of a deployment
//	                         that gates no step (systemPromptArgument)
//	prompt <role> <root|child> <repository> <default branch>
//	                         prints the system prompt a launch of the role starts with
//	                         (rolePrompt), byte for byte as the daemon writes its prompt file, for
//	                         the rig's claim on the root issue of its tree or on a child under it,
//	                         whose repository (`owner/name`) and its default branch are the rig's
//	                         world (rig-world.json); a root architect's prompt ends with the design
//	                         gate steps of a deployment that sets no `gates.design`, as such a
//	                         launch's does
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const usage = "usage: daemon-pane phase <role> | pane < request.json | prompt <role> <root|child> <repository> <default branch>"

func main() {
	args := os.Args[1:]
	var err error
	switch {
	case len(args) == 2 && args[0] == "phase":
		err = printPhase(claim.Role(args[1]))
	case len(args) == 1 && args[0] == "pane":
		err = pane()
	case len(args) == 5 && args[0] == "prompt" && (args[2] == "root" || args[2] == "child"):
		err = printPrompt(claim.Role(args[1]), args[2] == "root", args[3], args[4])
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "daemon-pane %s: %v\n", args[0], err)
		os.Exit(1)
	}
}

// handoffWords is the word of the handoff each handoff phase ends with: this program's one
// restatement of the daemon, and its own copy rather than the daemon's phase table because one
// program runs against each label's checkout of the daemon module, and that table has had more
// than one name (phase.HandoffFile, then phase.Handoff). Every other answer here is the daemon's
// own function (daemon-pane.ts).
var handoffWords = map[phase.Phase]string{
	phase.Planning: "plan", phase.Implementing: "implement", phase.Testing: "test", phase.Reviewing: "review",
}

func printPhase(role claim.Role) error {
	for _, p := range phase.All {
		if workflow.RoleFor(p) == role {
			fmt.Println(p)
			fmt.Println(handoffWords[p])
			return nil
		}
	}
	return fmt.Errorf("%q works no phase", role)
}

// rigProject, rigRoot and rigChild are the claim `prompt` composes for: the rig's project, the
// root issue of its tree, and a child issue under that root.
const (
	rigProject = "rig"
	rigRoot    = "RIG-1"
	rigChild   = "RIG-2"
)

// printPrompt prints the system prompt a launch of role starts with (rolePrompt), for the rig's
// claim on the root issue of its tree (root) or on a child issue under it, in repo (`owner/name`)
// whose default branch is defaultBranch, and nothing else: no newline is added, so the output is
// the text of the claim's prompt file. A root architect's prompt ends with the design gate steps
// of a deployment that leaves `gates.design` unset.
func printPrompt(role claim.Role, root bool, repo, defaultBranch string) error {
	issue := rigChild
	if root {
		issue = rigRoot
	}
	token, err := claim.NewToken(rigProject, issue, role)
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
	prompt, err := rolePrompt(stateDir, rigProject, supervise.Claim{
		Token: token, Project: rigProject, Tree: rigRoot, Issue: issue, Role: role, Generation: 1,
	}, repository, defaultBranch, config.Gates{})
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, prompt)
	return err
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

// rolePrompt is the system prompt a launch of c starts with, composed as the daemon composes it
// (specs.SpawnSpec): the role prompts snapshotted under stateDir, the role's parts concatenated
// with the newlines that end them dropped, a blank line, then its addressing for repository and
// its default branch, which for the architect of a tree's root ends with the design gate steps
// gates gives (config.Gates.Steps), as workerSpawnSpec appends them. It is the prompt of a
// deployment with no instructions file and no experiment, whose roles run on Oh My Pi, a backend
// whose launch is told no prompt part of its own. The join is this program's own copy of the
// daemon's (runtime.ComposePrompt), since the rig runs it against each label's checkout of the
// daemon module, an older one among them, which lacks it.
func rolePrompt(stateDir, project string, c supervise.Claim, repository ghrepo.Repository, defaultBranch string, gates config.Gates) (string, error) {
	composer, err := prompts.New(stateDir)
	if err != nil {
		return "", err
	}
	parts, err := composer.Compose(c.Role, claim.IsTreeRoot(c.Issue, c.Tree))
	if err != nil {
		return "", err
	}
	addressing, err := daemon.AddressingFragment(project, c, repository, defaultBranch, []string{repository.Owner()})
	if err != nil {
		return "", err
	}
	if claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) {
		addressing += " " + daemon.DesignGateFragment(gates.Steps())
	}
	var body strings.Builder
	for _, path := range parts.RolePromptPaths {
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
