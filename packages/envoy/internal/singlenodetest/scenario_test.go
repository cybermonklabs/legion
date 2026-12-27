//go:build onemachine

package singlenodetest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	envoyImageVariable = "ONEMACHINE_ENVOY_IMAGE"
	projectVariable    = "ONEMACHINE_PROJECT"
	envoyRepository    = "ghcr.io/cybermonklabs/legion/envoy"
	ciRepository       = "ghcr.io/cybermonklabs/legion/ci"
	machineID          = "scenario-machine"
	setupUser          = "envoy-single-node"
	sessionsGroup      = "envoy-sessions"
	dispatchGroup      = "envoy-dispatch"
	sessionsUser       = "envoy-scenario-session"
	probeUser          = "envoy-scenario-probe"
	dispatchUser       = "envoy-scenario-dispatch"
	monitor            = "http://127.0.0.1:8222"
	signInPerson       = "ada@example.com"
	signInIssuer       = "https://accounts.example"
	signInClient       = "scenario-signin-client"
	issuerLifetime     = time.Minute
	accessTokenLife    = time.Minute
	commandBound       = 5 * time.Minute
	upBound            = 2460 * time.Second
	opBound            = 3 * time.Minute
	scanBound          = 6 * time.Minute
	readyBound         = 5 * time.Minute
)

var installParents = []string{"/srv", "/var/lib"}

func onlyRootWrites(dir string) error {
	for path := dir; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		owner := info.Sys().(*syscall.Stat_t).Uid
		mode := info.Mode()
		switch {
		case !mode.IsDir():
			return fmt.Errorf("%s is no directory (%s)", path, mode)
		case owner != 0 || mode.Perm()&0o022 != 0:
			return fmt.Errorf("%s is owned by uid %d, mode %o", path, owner, mode.Perm())
		case mode.Perm()&0o001 == 0:
			return fmt.Errorf("%s, mode %o, cannot be passed by other users", path, mode.Perm())
		}
		if path == "/" {
			return nil
		}
	}
}

func installRoot(t *testing.T, project string) string {
	t.Helper()
	var refused []string
	for _, parent := range installParents {
		err := onlyRootWrites(parent)
		if err == nil {
			return parent + "/" + project + "-setup"
		}
		refused = append(refused, err.Error())
	}
	t.Fatalf("no parent for the copy of the compose directory that only root can write: %s", strings.Join(refused, "; "))
	return ""
}

type scenario struct {
	project       string
	root          string
	composeDir    string
	binDir        string
	composeFile   string
	envFile       string
	override      string
	envoyImage    string
	stateDir      string
	socketDir     string
	dispatchDir   string
	settings      map[string]string
	config        composeConfig
	ids           map[string]string
	started       time.Time
	signInPath    string
	checkout      string
	dispatchID    string
	dispatchURL   string
	dispatchPG    string
	dispatchAuth  string
	dispatchEnd   time.Time
	dispatchOld   string
	dispatchIssue string

	authorityFile       string
	host                bool
	named               bool
	standalone          *scenario
	scope               string
	projects            []string
	dispatchData        string
	dispatchPass        string
	firstDispatchEnd    time.Time
	externalNetwork     bool
	fixtureNetwork      string
	updaterUnit         string
	updaterEnabled      bool
	adoptArguments      []string
	legacyFiles         []string
	legacyEnv           string
	concurrentProof     map[string]any
	captureProof        map[string]any
	resetProof          map[string]any
	firstProvision      string
	unrecordedProof     map[string]any
	seed                *seedManifest
	seedInput           string
	seedCaptures        map[string]seedCapture
	firstProvisionState json.RawMessage
}

type composeConfig struct {
	Services map[string]composeService `json:"services"`
	Volumes  map[string]struct {
		Name     string `json:"name"`
		External bool   `json:"external"`
	} `json:"volumes"`
	Networks map[string]struct {
		Name string `json:"name"`
	} `json:"networks"`
}

type composeService struct {
	Image       string                     `json:"image"`
	Command     []string                   `json:"command"`
	DependsOn   map[string]json.RawMessage `json:"depends_on"`
	Environment map[string]string          `json:"environment"`
}

type container struct {
	Image string `json:"Image"`
	ID    string `json:"Id"`
	State struct {
		Status    string `json:"Status"`
		Running   bool   `json:"Running"`
		StartedAt string `json:"StartedAt"`
	} `json:"State"`
	RestartCount int `json:"RestartCount"`
	Config       struct {
		Image      string            `json:"Image"`
		User       string            `json:"User"`
		Entrypoint []string          `json:"Entrypoint"`
		Labels     map[string]string `json:"Labels"`
		Env        []string          `json:"Env"`
	} `json:"Config"`
	HostConfig struct {
		NetworkMode   string `json:"NetworkMode"`
		RestartPolicy struct {
			Name string `json:"Name"`
		} `json:"RestartPolicy"`
		PortBindings map[string][]struct {
			HostIP   string `json:"HostIp"`
			HostPort string `json:"HostPort"`
		} `json:"PortBindings"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"`
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
}

func (c container) longRunning() bool {
	return c.HostConfig.RestartPolicy.Name == "always" || c.HostConfig.RestartPolicy.Name == "unless-stopped"
}

func (c container) projectAccess() map[string]string {
	settings := map[string]string{}
	for _, entry := range c.Config.Env {
		key, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "ENVOY_ROLE_PROJECT_ACCESS_") {
			settings[key] = value
		}
	}
	return settings
}

func command(stdin io.Reader, bound time.Duration, name string, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func must(t *testing.T, name string, args ...string) string {
	t.Helper()
	stdout, stderr, err := command(nil, commandBound, name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s%s", name, strings.Join(args, " "), err, stdout, stderr)
	}
	return stdout
}

func mustDocker(t *testing.T, args ...string) string {
	t.Helper()
	return must(t, "docker", args...)
}

func mustSudo(t *testing.T, args ...string) string {
	t.Helper()
	return must(t, "sudo", append([]string{"-n"}, args...)...)
}

func word(t *testing.T) string {
	t.Helper()
	random := make([]byte, 4)
	_, err := rand.Read(random)
	require.NoError(t, err)
	return hex.EncodeToString(random)
}

func parseSettings(text string) map[string]string {
	settings := map[string]string{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if name, value, found := strings.Cut(line, "="); found {
			settings[name] = strings.Trim(value, "'\"")
		}
	}
	return settings
}

func exitCode(err error) int {
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		return exited.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

func prepareScenario(t *testing.T) *scenario {
	t.Helper()
	source := os.Getenv(envoyImageVariable)
	if source == "" {
		t.Skipf("%s is not set: it names an Envoy image built from this checkout (docker build -f packages/envoy/docker/Dockerfile .), which scripts/e2e/one-machine-compose-role-send.sh builds and sets; run that script, on a disposable machine", envoyImageVariable)
	}
	if stdout, stderr, err := command(nil, commandBound, "sudo", "-n", "true"); err != nil {
		t.Fatalf("the proof runs the install script and its users through sudo, which asks for a password here: %v\n%s%s", err, stdout, stderr)
	}
	for _, name := range []string{setupUser, sessionsUser, probeUser, dispatchUser} {
		_, _, err := command(nil, commandBound, "getent", "passwd", name)
		require.Error(t, err, "this machine already has the user %s: the proof makes and removes the setup's users and groups, so it runs on a disposable machine with no installation", name)
	}
	for _, name := range []string{sessionsGroup, dispatchGroup} {
		_, _, err := command(nil, commandBound, "getent", "group", name)
		require.Error(t, err, "this machine already has the group %s: the proof runs on a disposable machine with no installation", name)
	}
	here, err := os.Getwd()
	require.NoError(t, err)
	checkout := filepath.Join(here, "..", "..", "deploy", "compose")
	bunPath, err := exec.LookPath("bun")
	require.NoError(t, err, "the session's client is the TypeScript one, which bun bundles and runs")
	bunPath, err = filepath.EvalSymlinks(bunPath)
	require.NoError(t, err)

	project := os.Getenv(projectVariable)
	if project == "" {
		project = "onemachine-" + word(t)
	}
	work := t.TempDir()
	s := &scenario{
		project:    project,
		root:       installRoot(t, project),
		stateDir:   "/var/lib/" + project,
		override:   "",
		envoyImage: envoyRepository + ":" + project,
		checkout:   filepath.Clean(filepath.Join(here, "..", "..", "..", "..")),
		started:    time.Now(),
	}
	s.composeDir, s.binDir = s.root+"/release/compose", s.root+"/bin"
	s.composeFile, s.envFile = s.composeDir+"/single-node.compose.yml", s.composeDir+"/.env"
	s.host = strings.HasPrefix(os.Getenv("ONEMACHINE_AUTHORITY_PATH"), "host")
	s.updaterEnabled = os.Getenv("ONEMACHINE_AUTHORITY_PATH") != "host-disabled"
	s.named = os.Getenv("ONEMACHINE_AUTHORITY_PATH") == "named"
	s.scope = "public"
	if s.named {
		s.scope, s.projects = "named", []string{proofProject}
		s.authorityFile = s.composeDir + "/single-node.named-only.compose.yml"
	}
	s.envoyImage = envoyRepository + ":" + s.imageTag(t)

	bundle := filepath.Join(work, "session.js")
	if stdout, stderr, err := command(nil, commandBound, bunPath, "build", filepath.Join(here, "session.ts"), "--outfile", bundle, "--target", "bun"); err != nil {
		t.Fatalf("bun build session.ts (after bun install in this checkout): %v\n%s%s", err, stdout, stderr)
	}
	env := filepath.Join(work, "env")
	selection := ""
	if s.named {
		selection = "ENVOY_PROJECT_ACCESS_MODE=named-only\n"
	}
	require.NoError(t, os.WriteFile(env, fmt.Appendf(nil, "ENVOY_IMAGE_TAG=%s\nENVOY_MACHINE_ID=%s\n%s", s.imageTag(t), machineID, selection), 0o600))

	t.Cleanup(func() {
		type removal struct {
			database, name string
			args           []string
		}
		removals := []removal{{args: []string{"sudo", "-n", "rm", "-rf", s.root, s.stateDir}}}
		for _, user := range []string{sessionsUser, probeUser, dispatchUser} {
			removals = append(removals, removal{"passwd", user, []string{"sudo", "-n", "userdel", "-r", user}})
		}
		removals = append(removals,
			removal{"passwd", setupUser, []string{"sudo", "-n", "userdel", setupUser}},
			removal{"group", setupUser, []string{"sudo", "-n", "groupdel", setupUser}},
			removal{"group", sessionsGroup, []string{"sudo", "-n", "groupdel", sessionsGroup}},
			removal{"group", dispatchGroup, []string{"sudo", "-n", "groupdel", dispatchGroup}},
			removal{args: []string{"docker", "image", "rm", s.envoyImage}},
			removal{"group", "envoy-project-authority", []string{"sudo", "-n", "groupdel", "envoy-project-authority"}},
			removal{"group", "envoy-issuer-public", []string{"sudo", "-n", "groupdel", "envoy-issuer-public"}})
		for _, r := range removals {
			if r.database != "" {
				if _, _, err := command(nil, commandBound, "getent", r.database, r.name); err != nil {
					continue
				}
			}
			if stdout, stderr, err := command(nil, commandBound, r.args[0], r.args[1:]...); err != nil {
				t.Logf("%s: %v\n%s%s", strings.Join(r.args, " "), err, stdout, stderr)
			}
		}
	})
	for _, user := range []string{sessionsUser, probeUser, dispatchUser} {
		mustSudo(t, "useradd", "--create-home", "--user-group", "--shell", "/usr/sbin/nologin", user)
	}
	mustSudo(t, "install", "-d", "-o", "root", "-g", "root", "-m", "0755", s.root, s.composeDir, s.binDir)
	manifest := filepath.Join(work, "checkout-files")
	files := must(t, "git", "-C", s.checkout, "ls-files", "-z")
	require.NoError(t, os.WriteFile(manifest, []byte(files), 0o600))
	archive := filepath.Join(work, "checkout.tar")
	must(t, "tar", "-C", s.checkout, "--null", "--verbatim-files-from", "-T", manifest, "-cf", archive)
	mustSudo(t, "tar", "--no-same-owner", "-xf", archive, "-C", s.root)
	must(t, "rm", archive)
	for _, name := range []string{"single-node.compose.yml", "single-node.named-only.compose.yml", "single-node.dispatch.compose.yml", "single-node.host-authority.compose.yml", "single-node.host-dispatch.compose.yml", "dispatch.compose.yml"} {
		mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", filepath.Join(checkout, name), s.composeDir+"/"+name)
	}
	for _, name := range []string{"single-node-install.sh", "single-node.sh"} {
		mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0755", filepath.Join(checkout, name), s.composeDir+"/"+name)
	}
	mustSudo(t, "cp", "-a", filepath.Join(checkout, "..", "scripts"), s.root+"/release/scripts")
	mustSudo(t, "chown", "-R", "root:root", s.root+"/release/scripts")
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", filepath.Join(checkout, "single-node-lifecycle.py"), s.composeDir+"/single-node-lifecycle.py")
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", env, s.envFile)
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0755", bunPath, s.binDir+"/bun")
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", bundle, s.binDir+"/session.js")
	mustSudo(t, "chown", dispatchUser+":"+dispatchUser, s.composeDir)
	mustSudo(t, "chown", dispatchUser+":"+dispatchUser, s.envFile)
	mustDocker(t, "tag", source, s.envoyImage)
	s.loadSeed(t)
	s.preparePublicInstallation(t)

	installed, stderr, err := s.install(s.stateDir)
	t.Logf("sudo single-node-install.sh:\n%s%s", installed, stderr)
	require.NoError(t, err, "the install script refused the installation")
	written := mustSudo(t, "cat", s.envFile)
	s.settings = parseSettings(written)
	require.Equal(t, s.stateDir, s.settings["ENVOY_STATE_DIR"], "the state directory the install script wrote into the env file")
	s.socketDir, s.dispatchDir = s.settings["ENVOY_SOCKET_DIR"], s.settings["DISPATCH_NATS_TOKEN_DIR"]
	require.NotEmpty(t, s.socketDir, "the env file names no ENVOY_SOCKET_DIR")
	require.NotEmpty(t, s.dispatchDir, "the env file names no DISPATCH_NATS_TOKEN_DIR")

	resolved, stderr, err := s.composeRun(commandBound, "config", "--format", "json")
	require.NoError(t, err, "docker compose config: %s", stderr)
	require.NoError(t, json.Unmarshal([]byte(resolved), &s.config))
	s.writeOverride(t)

	t.Cleanup(func() {
		if t.Failed() {
			logs, stderr, err := s.composeRun(upBound, "logs", "--no-color", "--timestamps", "--tail", "400")
			t.Logf("the setup's logs (error %v):\n%s%s", err, logs, stderr)
		}
		if stdout, stderr, err := s.composeRun(upBound, "down", "-v", "--remove-orphans", "--timeout", "30"); err != nil {
			t.Logf("docker compose down: %v\n%s%s", err, stdout, stderr)
		}
	})
	t.Cleanup(func() {
		for _, label := range []string{"com.docker.compose.project=" + s.project + "-dispatch", "legion-e2e-run=" + s.project} {
			ids, _, _ := command(nil, commandBound, "docker", "ps", "-aq", "--filter", "label="+label)
			for _, id := range strings.Fields(ids) {
				if t.Failed() {
					stdout, stderr, err := command(nil, commandBound, "docker", "logs", "--tail", "400", id)
					t.Logf("Dispatch fixture %s logs (%v):\n%s%s", id, err, stdout, stderr)
				}
				if stdout, stderr, err := command(nil, commandBound, "docker", "rm", "-f", "-v", id); err != nil {
					t.Logf("remove Dispatch fixture %s: %v\n%s%s", id, err, stdout, stderr)
				}
			}
		}
		volumes, _, _ := command(nil, commandBound, "docker", "volume", "ls", "-q", "--filter",
			"label=com.docker.compose.project="+s.project+"-dispatch")
		for _, volume := range strings.Fields(volumes) {
			if stdout, stderr, err := command(nil, commandBound, "docker", "volume", "rm", volume); err != nil {
				t.Logf("remove Dispatch volume %s: %v\n%s%s", volume, err, stdout, stderr)
			}
		}
	})
	return s
}

func bringUp(t *testing.T) *scenario {
	t.Helper()
	require.Empty(t, os.Getenv("ONEMACHINE_SEED_OUTPUT"), "seed output runs TestOneMachineComposeSeed alone")
	s := prepareScenario(t)
	s.startInstalled(t)
	s.ids = map[string]string{}
	for service, c := range s.containers(t) {
		s.ids[service] = c.ID
	}
	if !s.named {
		s.finishPublicInstallation(t)
	}
	s.evidence(t, "paid-waits.json", map[string]any{"first_install": s.firstInstallPayment()})

	home := "/home/" + sessionsUser
	signer := s.startSession(t)
	var signedIn struct {
		Path string `json:"path"`
	}
	signer.do(t, map[string]any{"op": "sign-in", "person": signInPerson}, &signedIn)
	signer.stop(t)
	require.True(t, strings.HasPrefix(signedIn.Path, home+"/"), "the sign-in record %s is outside the sessions' user's home", signedIn.Path)
	s.signInPath = signedIn.Path
	return s
}

func (s *scenario) install(stateDir string) (string, string, error) {
	return command(nil, commandBound, "sudo", "-n", s.composeDir+"/single-node-install.sh",
		"--sessions-user", sessionsUser, "--dispatch-user", dispatchUser, "--state-dir", stateDir, "--env-file", s.envFile)
}

func (s *scenario) sessionEnv(t *testing.T) []string {
	t.Helper()
	home := "/home/" + sessionsUser
	return []string{
		"HOME=" + home,
		"ONEMACHINE_SESSION_SCOPE=" + s.scope,
		"ONEMACHINE_SESSION_PROJECTS=" + strings.Join(s.projects, ","),
		"NATS_AUTH=broker",
		"AGENT_SECRETS_MACHINE_IDENTITY=issuer-socket",
		"AGENT_SECRETS_ISSUER_SOCKET=" + s.socketPath(),
		"AGENT_SECRETS_URL=" + s.brokerURL(t, ""),
		"AGENT_SECRETS_KEY_DIR=" + s.keyDir(),
		"AGENT_SECRETS_SIGNIN_ISSUER=" + signInIssuer,
		"AGENT_SECRETS_SIGNIN_CLIENT_ID=" + signInClient,
		"AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE=" + home + "/signin-client-secret",
	}
}

func (s *scenario) keyDir() string {
	return "/home/" + sessionsUser + "/.local/state/envoy-single-node"
}

func (s *scenario) writeOverride(t *testing.T) {
	t.Helper()
	hub := s.config.Services["nats"].Image
	_, pinned, _ := strings.Cut(hub, "@")
	_, wanted, _ := strings.Cut(testnats.HubImage, "@")
	require.NotEmpty(t, pinned, "the compose file's hub image %s names no digest", hub)
	require.Equal(t, wanted, pinned, "the compose file pins the hub at %s, and testnats.HubImage at %s", hub, testnats.HubImage)
	services := map[string]any{}
	for name, service := range s.config.Services {
		entry := map[string]any{"cpus": 1, "mem_limit": "1g"}
		switch {
		case name == "nats":
			entry["image"] = testnats.HubImage
		case service.Image == s.envoyImage:
			entry["pull_policy"] = "never"
		case strings.HasPrefix(service.Image, ciRepository+"@sha256:"):
		default:
			t.Fatalf("the compose file runs %s from %s, outside this repository's image package, which a hosted runner may not pull from", name, service.Image)
		}
		switch name {
		case "postgres":
			entry["cpus"], entry["mem_limit"] = 2, "2g"
		case "issuer":
			entry["command"] = append(slices.Clone(service.Command), "--lifetime="+issuerLifetime.String())
			if s.host && !slices.ContainsFunc(service.Command, func(argument string) bool { return strings.HasPrefix(argument, "--discovery-socket=") }) {
				entry["command"] = append(entry["command"].([]string), "--discovery-socket=/run/envoy/issuer-public/issuer.sock")
				entry["group_add"] = []string{s.settings["ENVOY_ISSUER_PUBLIC_GID"]}
				entry["volumes"] = []map[string]any{{"type": "bind", "source": s.settings["ENVOY_ISSUER_PUBLIC_SOCKET_DIR"], "target": "/run/envoy/issuer-public", "bind": map[string]bool{"create_host_path": false}}}
			}
		case "broker":
			environment := map[string]string{"BROKER_ACCESS_TOKEN_SECONDS": strconv.Itoa(int(accessTokenLife / time.Second))}
			if s.named {
				environment["BROKER_EXCHANGE_JOB_ACCOUNTS"] = "system:serviceaccount:envoy:sessions=" + proofProject
			}
			entry["environment"] = environment
		}
		services[name] = entry
	}
	override := map[string]any{"services": services}
	if s.externalNetwork {
		override["networks"] = map[string]any{"envoy": map[string]any{"external": true, "name": s.fixtureNetwork}}
	}
	written, err := json.Marshal(override)
	require.NoError(t, err)
	stage := filepath.Join(t.TempDir(), "override.json")
	require.NoError(t, os.WriteFile(stage, written, 0o600))
	s.override = s.composeDir + "/proof.override.json"
	mustSudo(t, "install", "-o", "root", "-g", "root", "-m", "0644", stage, s.override)
}

func (s *scenario) composeRun(bound time.Duration, args ...string) (string, string, error) {
	flags := []string{"compose", "-p", s.project, "-f", s.composeFile}
	if s.authorityFile != "" {
		flags = append(flags, "-f", s.authorityFile)
	}
	if s.override != "" {
		flags = append(flags, "-f", s.override)
	}
	return command(nil, bound, "sudo", append([]string{"-n", "docker"}, append(append(flags, "--env-file", s.envFile), args...)...)...)
}

func (s *scenario) containers(t *testing.T) map[string]container {
	t.Helper()
	ids := strings.Fields(mustDocker(t, "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+s.project))
	require.NotEmpty(t, ids, "the compose project %s has no container", s.project)
	var inspected []container
	require.NoError(t, json.Unmarshal([]byte(mustDocker(t, append([]string{"inspect"}, ids...)...)), &inspected))
	byService := map[string]container{}
	for _, c := range inspected {
		byService[c.Config.Labels["com.docker.compose.service"]] = c
	}
	return byService
}

func (s *scenario) exec(t *testing.T, service string, args ...string) string {
	t.Helper()
	return mustDocker(t, append([]string{"exec", s.ids[service]}, args...)...)
}

func (s *scenario) network() string {
	return s.config.Networks["envoy"].Name
}

func (s *scenario) serviceIP(t *testing.T, service string) string {
	t.Helper()
	return s.containers(t)[service].NetworkSettings.Networks[s.network()].IPAddress
}

func (s *scenario) address(t *testing.T, service string) string {
	t.Helper()
	address := s.serviceIP(t, service)
	require.NotEmpty(t, address, "%s has no address on the network %s", service, s.network())
	return address
}

func (s *scenario) published(t *testing.T, service, port string) string {
	t.Helper()
	bindings := s.containers(t)[service].HostConfig.PortBindings[port]
	require.Len(t, bindings, 1, "%s publishes %s %d times", service, port, len(bindings))
	return bindings[0].HostPort
}

func (s *scenario) brokerURL(t *testing.T, path string) string {
	t.Helper()
	return "http://127.0.0.1:" + s.published(t, "broker", "9030/tcp") + path
}

func (s *scenario) listenerURL(t *testing.T, path string) string {
	t.Helper()
	return "http://127.0.0.1:" + s.published(t, "listener", "9020/tcp") + path
}

func (s *scenario) socketPath() string {
	return s.socketDir + "/issuer.sock"
}

func (s *scenario) volumePath(t *testing.T, key string) string {
	t.Helper()
	name := s.config.Volumes[key].Name
	require.NotEmpty(t, name, "the compose file has no volume %s", key)
	return strings.TrimSpace(mustDocker(t, "volume", "inspect", "-f", "{{.Mountpoint}}", name))
}

func (s *scenario) monitorJSON(t *testing.T, path string, into any) {
	t.Helper()
	body := s.exec(t, "nats", "wget", "-qO-", monitor+path)
	require.NoError(t, json.Unmarshal([]byte(body), into), "the hub's monitor answered %s with %s", path, body)
}

func (s *scenario) superuserQuery(t *testing.T, database, query string) string {
	t.Helper()
	return strings.TrimSpace(s.exec(t, "postgres", "sh", "-c",
		`PGPASSWORD="$(cat /run/envoy/superuser/password)" exec psql -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -U postgres -d "$0" -tAc "$1"`,
		database, query))
}

func (s *scenario) psqlAs(volume, user, database, query string) (string, error) {
	stdout, stderr, err := command(nil, commandBound, "docker", "run", "--rm", "--label", "legion-e2e-run="+s.project,
		"--network", s.network(), "--user", s.settings["ENVOY_UID"]+":"+s.settings["ENVOY_GID"],
		"--cpus", "1", "--memory", "256m",
		"--mount", "type=volume,src="+s.config.Volumes[volume].Name+",dst=/run/envoy/database,readonly",
		"--entrypoint", "sh", s.config.Services["postgres"].Image, "-c",
		`PGPASSWORD="$(cut -d: -f5 /run/envoy/database/pgpass)" exec psql -X -v ON_ERROR_STOP=1 -h postgres -U "$0" -d "$1" -tAc "$2"`,
		user, database, query)
	return stdout + stderr, err
}

func (s *scenario) waitListenerReady(t *testing.T, bound time.Duration, what string) {
	t.Helper()
	ready := s.listenerURL(t, "/readyz")
	client := http.Client{Timeout: 10 * time.Second}
	if !testwait.Holds(bound, time.Second, func() bool {
		answer, err := client.Get(ready)
		if err != nil {
			return false
		}
		_ = answer.Body.Close()
		return answer.StatusCode == http.StatusOK
	}) {
		listed, _, _ := s.composeRun(commandBound, "ps", "-a")
		t.Fatalf("the listener's /readyz did not answer 200 within %s %s:\n%s", bound, what, listed)
	}
}

func (s *scenario) waitReady(t *testing.T, bound time.Duration, what string) {
	t.Helper()
	s.waitListenerReady(t, bound, what)
	s.roleReady(t, bound)
}

func waitPast(t *testing.T, end time.Time, what string) {
	t.Helper()
	t.Logf("waiting until %s, past %s", end.Format(time.RFC3339), what)
	if !testwait.Holds(time.Until(end)+time.Minute, time.Second, func() bool { return time.Now().After(end) }) {
		t.Fatalf("the clock did not pass %s", end)
	}
}

func startOrder(services map[string]composeService) []string {
	var order []string
	placed := map[string]bool{}
	var place func(name string)
	place = func(name string) {
		if placed[name] {
			return
		}
		placed[name] = true
		for _, dependency := range slices.Sorted(maps.Keys(services[name].DependsOn)) {
			place(dependency)
		}
		order = append(order, name)
	}
	for _, name := range slices.Sorted(maps.Keys(services)) {
		place(name)
	}
	return order
}

type process struct {
	user    string
	pid     int
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	replies chan string
	exited  chan struct{}
	output  syncBuffer
	mu      sync.Mutex
}

type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func (s *scenario) start(t *testing.T, user string, env []string) *process {
	t.Helper()
	args := []string{"-n", "-u", user, "--", "/usr/bin/setsid", "-w", "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "BUN_RUNTIME_TRANSPILER_CACHE_PATH=0", "DO_NOT_TRACK=1"}
	args = append(append(args, env...), s.binDir+"/bun", s.binDir+"/session.js")
	p := &process{user: user, cmd: exec.Command("sudo", args...), replies: make(chan string, 16), exited: make(chan struct{})}
	var err error
	p.stdin, err = p.cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := p.cmd.StdoutPipe()
	require.NoError(t, err)
	p.cmd.Stderr = &p.output
	require.NoError(t, p.cmd.Start())
	go func() {
		defer close(p.exited)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		for scanner.Scan() {
			if reply, found := strings.CutPrefix(scanner.Text(), "reply "); found {
				p.replies <- reply
			} else {
				_, _ = p.output.Write([]byte(scanner.Text() + "\n"))
			}
		}
		_ = p.cmd.Wait()
	}()
	t.Cleanup(func() { p.stop(t) })
	var started struct {
		PID int `json:"pid"`
	}
	p.do(t, map[string]any{"op": "pid"}, &started)
	require.Positive(t, started.PID, "%s's process named no pid", user)
	p.pid = started.PID
	return p
}

func (s *scenario) startAs(t *testing.T, user string, env ...string) *process {
	t.Helper()
	return s.start(t, user, append([]string{"HOME=/home/" + user}, env...))
}

func (s *scenario) startSession(t *testing.T) *process {
	t.Helper()
	return s.start(t, sessionsUser, s.sessionEnv(t))
}

func (p *process) do(t *testing.T, op map[string]any, reply any) {
	t.Helper()
	p.doWithin(t, opBound, op, reply)
}

func (p *process) doWithin(t *testing.T, bound time.Duration, op map[string]any, reply any) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	line, err := json.Marshal(op)
	require.NoError(t, err)
	if _, err := p.stdin.Write(append(line, '\n')); err != nil {
		t.Fatalf("send %s to %s's process: %v\n%s", op["op"], p.user, err, p.output.String())
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case answer := <-p.replies:
		var failed struct {
			Failed string `json:"failed"`
		}
		require.NoError(t, json.Unmarshal([]byte(answer), &failed), "%s's process answered %s", p.user, answer)
		if failed.Failed != "" {
			t.Fatalf("%s's process could not run %s: %s\n%s", p.user, op["op"], failed.Failed, p.output.String())
		}
		require.NoError(t, json.Unmarshal([]byte(answer), reply), "%s's process answered %s", p.user, answer)
	case <-p.exited:
		t.Fatalf("%s's process ended before it answered %s:\n%s", p.user, op["op"], p.output.String())
	case <-timer.C:
		t.Fatalf("%s's process did not answer %s within %s:\n%s", p.user, op["op"], bound, p.output.String())
	}
}

func (p *process) stop(t *testing.T) {
	t.Helper()
	_ = p.stdin.Close()
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case <-p.exited:
	case <-timer.C:
		if p.pid > 0 {
			if stdout, stderr, err := command(nil, commandBound, "sudo", "-n", "kill", "-KILL", "--", "-"+strconv.Itoa(p.pid)); err != nil {
				t.Logf("sudo kill -KILL -- -%d, %s's process group: %v\n%s%s", p.pid, p.user, err, stdout, stderr)
			}
		} else {
			_ = p.cmd.Process.Kill()
		}
		select {
		case <-p.exited:
		case <-time.After(15 * time.Second):
			t.Logf("%s's process (pid %d) did not end within 15s of its kill", p.user, p.pid)
		}
	}
	if t.Failed() {
		t.Logf("%s's process wrote:\n%s", p.user, p.output.String())
	}
}

func (s *scenario) evidence(t *testing.T, name string, value any) {
	t.Helper()
	dir := os.Getenv("ONEMACHINE_EVIDENCE_DIR")
	require.NotEmpty(t, dir, "ONEMACHINE_EVIDENCE_DIR names no evidence directory")
	data, err := json.MarshalIndent(value, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), append(data, '\n'), 0o600))
}

func freePort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	require.NoError(t, listener.Close())
	return port
}

func (s *scenario) dispatchCompose(bound time.Duration, args ...string) (string, string, error) {
	return command(nil, bound, "sudo", append([]string{
		"-n", "-u", dispatchUser, "--", "/usr/bin/env", "-i", "PATH=" + os.Getenv("PATH"),
		"HOME=/home/" + dispatchUser, "COMPOSE_PROJECT_NAME=" + s.project + "-dispatch",
		"ENVOY_IMAGE_TAG=" + strings.TrimPrefix(s.envoyImage, envoyRepository+":"),
		"COMPOSE_ENV_FILES=" + s.root + "/packages/envoy/deploy/compose/.env",
		"BUILDKIT_PROGRESS=plain",
	}, args...)...)
}

func (s *scenario) dispatchContainer(t *testing.T) container {
	t.Helper()
	require.NotEmpty(t, s.dispatchID, "token-file did not start Dispatch through up-dispatch.sh")
	var inspected []container
	require.NoError(t, json.Unmarshal([]byte(mustDocker(t, "inspect", s.dispatchID)), &inspected))
	require.Len(t, inspected, 1)
	return inspected[0]
}

func (s *scenario) dispatchQuery(t *testing.T, query string) string {
	t.Helper()
	require.NotEmpty(t, s.dispatchPG, "Dispatch's external Postgres fixture is not running")
	return strings.TrimSpace(mustDocker(t, "exec", s.dispatchPG,
		"psql", "-X", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "dispatch_scenario", "-tAc", query))
}

func (s *scenario) dispatchRequest(t *testing.T, path string, body any, into any) {
	t.Helper()
	data, err := json.Marshal(body)
	require.NoError(t, err)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.dispatchURL+path, bytes.NewReader(data))
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+s.dispatchAuth)
	request.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: time.Minute}
	answer, err := client.Do(request)
	require.NoError(t, err)
	defer answer.Body.Close()
	response, err := io.ReadAll(answer.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, answer.StatusCode, "Dispatch %s answered %d: %s", path, answer.StatusCode, response)
	require.NoError(t, json.Unmarshal(response, into))
}

func (s *scenario) startDispatch(t *testing.T) {
	t.Helper()
	require.Empty(t, s.dispatchID, "Dispatch must start only once")
	pgImage := os.Getenv("ONEMACHINE_POSTGRES_IMAGE")
	require.True(t, strings.HasPrefix(pgImage, ciRepository+"@sha256:"), "ONEMACHINE_POSTGRES_IMAGE must name testpg.Image's pinned repository image")
	require.NotEmpty(t, os.Getenv("ONEMACHINE_EVIDENCE_DIR"), "ONEMACHINE_EVIDENCE_DIR names no evidence directory")
	password := word(t) + word(t) + word(t) + word(t)
	s.dispatchAuth = word(t) + word(t) + word(t) + word(t)
	staged := filepath.Join(t.TempDir(), "postgres.env")
	require.NoError(t, os.WriteFile(staged, []byte("POSTGRES_PASSWORD="+password+"\nPOSTGRES_DB=dispatch_scenario\n"), 0o600))
	s.dispatchPG = strings.TrimSpace(mustDocker(t, "run", "-d",
		"--name", s.project+"-dispatch-postgres", "--label", "legion-e2e-run="+s.project,
		"--network", s.network(), "--cpus", "2", "--memory", "2g", "--shm-size", "1g",
		"--tmpfs", "/var/lib/postgresql:rw", "--env-file", staged, pgImage,
		"postgres", "-c", "shared_preload_libraries=pg_textsearch", "-c", "pg_textsearch.compress_segments=off"))
	require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
		_, _, err := command(nil, 10*time.Second, "docker", "exec", s.dispatchPG,
			"pg_isready", "-h", "127.0.0.1", "-U", "postgres", "-d", "dispatch_scenario")
		return err == nil
	}), "Dispatch's external Postgres fixture did not become ready")
	address := strings.TrimSpace(mustDocker(t, "inspect", "-f",
		"{{(index .NetworkSettings.Networks \""+s.network()+"\").IPAddress}}", s.dispatchPG))
	require.NotEmpty(t, address)
	s.dispatchURL = "http://127.0.0.1:" + freePort(t)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(s.dispatchURL, "http://"))
	require.NoError(t, err)
	written := mustSudo(t, "cat", s.envFile)
	written += fmt.Sprintf("\nDATABASE_URL=postgres://postgres:%s@%s:5432/dispatch_scenario?sslmode=disable\nDISPATCH_AGENT_TOKEN=%s\nDISPATCH_SERVER_URL=%s\nDISPATCH_PORT=%s\nNATS_URLS=nats://127.0.0.1:%s\nENVOY_URL=%s\n",
		password, address, s.dispatchAuth, s.dispatchURL, port, s.published(t, "nats", "4222/tcp"), s.listenerURL(t, ""))
	staged = filepath.Join(t.TempDir(), "dispatch.env")
	require.NoError(t, os.WriteFile(staged, []byte(written), 0o600))
	mustSudo(t, "install", "-o", "root", "-g", dispatchUser, "-m", "0640", staged,
		s.root+"/packages/envoy/deploy/compose/.env")
	socket := strings.TrimPrefix(os.Getenv("DOCKER_HOST"), "unix://")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	info, err := os.Stat(socket)
	require.NoError(t, err)
	gid := strconv.FormatUint(uint64(info.Sys().(*syscall.Stat_t).Gid), 10)
	mustSudo(t, "usermod", "-a", "-G", gid, dispatchUser)

	script := s.root + "/packages/envoy/deploy/scripts/up-dispatch.sh"
	stdout, stderr, err := s.dispatchCompose(commandBound,
		"ENVOY_ACCOUNT_TOKEN_DIR="+s.dispatchDir, script)
	require.Equal(t, 1, exitCode(err), "up-dispatch.sh took one directory for both credentials")
	require.Contains(t, stdout+stderr, "names the same directory as DISPATCH_NATS_TOKEN_DIR")
	require.Empty(t, strings.TrimSpace(mustDocker(t, "ps", "-aq", "--filter",
		"label=com.docker.compose.project="+s.project+"-dispatch")), "the refused preflight started a container")
	refusal := stdout + stderr
	built := strings.TrimSpace(mustDocker(t, "image", "inspect", "-f", "{{json .RootFS.Layers}}", s.envoyImage))
	stdout, stderr, err = s.dispatchCompose(upBound, script)
	logPath := filepath.Join(os.Getenv("ONEMACHINE_EVIDENCE_DIR"), "dispatch-up.log")
	require.NoError(t, os.WriteFile(logPath, []byte(stdout+stderr), 0o600))
	require.NoError(t, err, "up-dispatch.sh as %s refused the installed directories; see dispatch-up.log", dispatchUser)
	s.dispatchID = strings.TrimSpace(mustDocker(t, "ps", "-aq",
		"--filter", "label=com.docker.compose.project="+s.project+"-dispatch",
		"--filter", "label=com.docker.compose.service=dispatch"))
	require.NotEmpty(t, s.dispatchID, "up-dispatch.sh started no real Dispatch")
	image := s.dispatchContainer(t).Image
	require.Equal(t, built, strings.TrimSpace(mustDocker(t, "image", "inspect", "-f", "{{json .RootFS.Layers}}", image)),
		"up-dispatch.sh --build changed the checkout image's layers instead of reusing its build cache")
	client := http.Client{Timeout: 10 * time.Second}
	require.True(t, testwait.Holds(readyBound, time.Second, func() bool {
		answer, err := client.Get(s.dispatchURL + "/healthz")
		if err != nil {
			return false
		}
		_ = answer.Body.Close()
		return answer.StatusCode == http.StatusOK
	}), "real Dispatch did not become healthy after up-dispatch.sh")
	s.dispatchOld = strings.TrimSpace(mustDocker(t, "exec", s.dispatchID, "cat", "/run/envoy-listener/token"))
	s.dispatchEnd = tokenEnd(t, s.dispatchOld)
	s.evidence(t, "dispatch-start.json", map[string]any{
		"user": dispatchUser, "uid": s.uid(t, dispatchUser), "container": s.dispatchID,
		"image": image, "checkout_layers_reused": true, "first_listener_token_ends": s.dispatchEnd,
		"same_directory_exit": 1, "same_directory_refusal": strings.TrimSpace(refusal),
		"postgres_image": pgImage,
	})
	s.dispatchQuery(t, "INSERT INTO people (email, member_kind) VALUES ('setup-owner@example.com', 'full')")
	actor := map[string]string{"kind": "session", "id": "setup-proof"}
	var project struct {
		Key string `json:"key"`
	}
	s.dispatchRequest(t, "/api/v2/projects", map[string]any{
		"key": "SETUP", "name": "Setup proof", "default_assignee": "setup-owner@example.com", "actor": actor,
	}, &project)
	require.Equal(t, "SETUP", project.Key)
	var issue struct {
		Key string `json:"key"`
	}
	s.dispatchRequest(t, "/api/v2/issues", map[string]any{
		"project": project.Key, "title": "Dispatch listener credential renewal", "actor": actor,
	}, &issue)
	require.NotEmpty(t, issue.Key)
	s.dispatchIssue = issue.Key
}
