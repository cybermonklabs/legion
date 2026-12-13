package runtimeinputs

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
	"gopkg.in/yaml.v3"
)

// Browser names prepared inputs; it starts no server or build. An empty Profile
// keeps the original shard projection. Other profiles resolve explicit paths from Root.
type Browser struct {
	Root             string
	Lane             string
	LegacyWebDist    string
	PostgreSQLBin    string
	Connections      string
	Profile          string
	DispatchBin      string
	IssuerBin        string
	NATSD            string
	BrowserPaths     []string
	NativePaths      []string
	DiscoverRuntime  bool
	PreviousWebDist  string
	RetentionWebDist string
	PostgreSQLImage  string
	// PostgreSQLSettings comes from the native producer, not a second flag table.
	// Each phase holds the complete ordered server_settings and a nonempty run
	// object with effective provider settings and symbolic per-stack path roles.
	// Multiprocess requires two-builds, multiprocess and oidc; others use default.
	PostgreSQLSettings map[string]any
}

// BrowserInputs returns the browser-specific images/settings JSON values consumed by Services.
// Nested identities use the same encoder as every other runtime input.
func BrowserInputs(host Host, prepared Browser) (map[string]any, map[string]any, error) {
	if prepared.Profile != "" && prepared.Profile != "shard" {
		return preparedBrowserInputs(host, prepared)
	}
	if prepared.Lane != "full" && prepared.Lane != "pull-request" && prepared.Lane != "references" {
		return nil, nil, errors.New("browser lane must be full, pull-request or references")
	}
	r := newRunner(host)
	path := func(name string) string { return filepath.Join(prepared.Root, name) }
	requiredTree := func(path string) (map[string]string, error) {
		value, err := r.tree(path)
		if err != nil {
			return nil, err
		}
		files, _ := value.(map[string]string)
		if len(files) == 0 {
			return nil, fmt.Errorf("browser runtime input is missing or empty: %s", path)
		}
		return files, nil
	}
	binaries := path("packages/envoy/out/dispatch-e2e-broker")
	modes := map[string]any{}
	for _, name := range []string{"dispatch", "dev-oidc-issuer", "broker", "requestseed", "natsd"} {
		file := filepath.Join(binaries, name)
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() || !isExecutable(file) {
			return nil, nil, fmt.Errorf("browser executable is missing or not executable: %s", file)
		}
		mode := int(info.Mode().Perm())
		if info.Mode()&os.ModeSetuid != 0 {
			mode |= 0o4000
		}
		if info.Mode()&os.ModeSetgid != 0 {
			mode |= 0o2000
		}
		if info.Mode()&os.ModeSticky != 0 {
			mode |= 0o1000
		}
		modes[name] = mode
	}
	artifacts := map[string]any{"binary_modes": modes}
	for _, tree := range []struct{ name, path string }{
		{"binaries", binaries}, {"dashboard", path("packages/dispatch/web/dist")}, {"contracts", path("packages/contracts/dist")},
	} {
		value, err := requiredTree(tree.path)
		if err != nil {
			return nil, nil, err
		}
		artifacts[tree.name] = value
	}
	for _, file := range []struct{ name, path string }{
		{"generated_api", path("packages/contracts/src/dispatch-api.generated.ts")},
		{"openapi", path("packages/contracts/schemas/dispatch-openapi.json")},
	} {
		digest, err := r.digest(file.path, nil)
		if err != nil {
			return nil, nil, err
		}
		artifacts[file.name] = digest.sum
	}
	if prepared.Lane == "full" {
		if prepared.LegacyWebDist == "" {
			return nil, nil, errors.New("DISPATCH_E2E_LEGACY_WEB_DIST is required for the full browser lane")
		}
		legacy, err := requiredTree(prepared.LegacyWebDist)
		if err != nil {
			return nil, nil, err
		}
		commit, err := r.digest(filepath.Join(filepath.Dir(prepared.LegacyWebDist), "COMMIT"), nil)
		if err != nil {
			return nil, nil, err
		}
		artifacts["legacy_dashboard"], artifacts["legacy_commit"] = legacy, commit.sum
	}
	tools := map[string]any{}
	for _, name := range []string{"node", "openssl", "weed", "wget", "timeout", "setsid", "env", "tee", "mkfifo", "awk", "tail", "cat", "tr", "cut", "basename", "date", "ls", "ps", "sleep"} {
		found := lookPath(name, host.Path)
		if found == "" {
			return nil, nil, fmt.Errorf("browser runtime tool is missing: %s", name)
		}
		value, err := r.executableInputs(found)
		if err != nil {
			return nil, nil, err
		}
		tools[name] = value
	}
	container, err := browserContainer(prepared.Root, "shard")
	if err != nil {
		return nil, nil, err
	}
	connections, ok := new(big.Int).SetString(strings.TrimSpace(prepared.Connections), 10)
	if !ok {
		return nil, nil, errors.New("CONNECTIONS must be an integer")
	}
	server, err := requiredTree(prepared.PostgreSQLBin)
	if err != nil {
		return nil, nil, err
	}
	artifactID, err := inputidentity.Identity(artifacts)
	if err != nil {
		return nil, nil, err
	}
	serverID, err := inputidentity.Identity(server)
	if err != nil {
		return nil, nil, err
	}
	return map[string]any{"dispatch-browser": container.Image}, map[string]any{"dispatch-browser": map[string]any{
		"artifacts": artifactID, "tools": tools, "container_options": container.Options,
		"postgresql": map[string]any{"connections": json.Number(connections.String()), "server_binaries": serverID},
	}}, nil
}

type browserContainerInput struct {
	Image   string
	Options string
}

func browserContainer(root, job string) (browserContainerInput, error) {
	var container browserContainerInput
	data, err := os.ReadFile(filepath.Join(root, ".github/workflows/dispatch-browser.yaml"))
	if err != nil {
		return container, err
	}
	var workflow struct{ Jobs map[string]yaml.Node }
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		return container, errors.New("cannot read browser workflow container inputs")
	}
	var selected struct{ Container browserContainerInput }
	node, ok := workflow.Jobs[job]
	if !ok || node.Decode(&selected) != nil {
		return container, fmt.Errorf("cannot read browser workflow %s container inputs", job)
	}
	if selected.Container.Image == "" {
		return container, fmt.Errorf("browser workflow has no %s container image", job)
	}
	return selected.Container, nil
}

func preparedBrowserInputs(host Host, prepared Browser) (map[string]any, map[string]any, error) {
	alone := false
	switch prepared.Profile {
	case "chromium-alone", "chromium-bus", "firefox-alone", "webkit-alone":
		alone = true
	case "multiprocess", "embedder", "ask-card":
	default:
		return nil, nil, fmt.Errorf("unknown prepared browser profile: %s", prepared.Profile)
	}
	text := strings.TrimSuffix(prepared.Connections, "\n")
	connections, ok := new(big.Int).SetString(text, 10)
	if !ok || connections.Sign() <= 0 || connections.String() != text || !connections.IsInt64() || connections.Int64() > 9007199254740991 {
		return nil, nil, errors.New("browser connections must be a positive safe whole number")
	}
	phases := []string{"default"}
	if prepared.Profile == "multiprocess" {
		phases = []string{"two-builds", "multiprocess", "oidc"}
	}
	if len(prepared.PostgreSQLSettings) != len(phases) {
		return nil, nil, errors.New("browser requires actual PostgreSQL settings for every native phase")
	}
	for _, name := range phases {
		phase, _ := prepared.PostgreSQLSettings[name].(map[string]any)
		run, _ := phase["run"].(map[string]any)
		if len(run) == 0 || !browserSettingsList(phase["server_settings"]) {
			return nil, nil, fmt.Errorf("browser PostgreSQL phase %s requires server_settings and run settings from the native producer", name)
		}
	}
	if !prepared.DiscoverRuntime && (len(prepared.BrowserPaths) == 0 || len(prepared.NativePaths) == 0) {
		return nil, nil, errors.New("browser requires selected browser and native payload paths")
	}
	r := newRunner(host)
	closure := newBrowserClosure(r, browserRuntimeEntries, browserRuntimeBytes)
	selected := map[string]any{}
	add := func(name, path, kind string) error {
		if path == "" {
			return fmt.Errorf("browser requires prepared %s", name)
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(prepared.Root, path)
		}
		path, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if kind == "directory" && !info.IsDir() || (kind == "file" || kind == "executable") && !info.Mode().IsRegular() {
			return fmt.Errorf("browser %s requires a prepared %s: %s", name, kind, path)
		}
		if kind == "executable" && !isExecutable(path) {
			return fmt.Errorf("browser executable is not executable: %s", path)
		}
		before, already := len(closure.files), closure.added[path]
		if err := closure.add(path, false); err != nil {
			return err
		}
		if info.IsDir() && !already && len(closure.files) == before {
			found := false
			prefix := path + string(filepath.Separator)
			for file := range closure.files {
				if strings.HasPrefix(file, prefix) {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("browser runtime input is empty: %s", path)
			}
		}
		selected[name] = path
		return nil
	}
	for _, input := range []struct{ name, path, kind string }{
		{"dispatch", prepared.DispatchBin, "executable"},
		{"dashboard", "packages/dispatch/web/dist", "directory"},
		{"contracts", "packages/contracts/dist", "directory"},
		{"generated_api", "packages/contracts/src/dispatch-api.generated.ts", "file"},
		{"openapi", "packages/contracts/schemas/dispatch-openapi.json", "file"},
	} {
		if err := add(input.name, input.path, input.kind); err != nil {
			return nil, nil, err
		}
	}
	for _, payload := range []struct {
		name  string
		paths []string
	}{{"browser", prepared.BrowserPaths}, {"native", prepared.NativePaths}} {
		for i, path := range payload.paths {
			if err := add(fmt.Sprintf("%s/%d", payload.name, i), path, "payload"); err != nil {
				return nil, nil, err
			}
		}
	}
	if prepared.Profile == "chromium-bus" {
		if err := add("natsd", prepared.NATSD, "executable"); err != nil {
			return nil, nil, err
		}
	}
	if prepared.Profile == "multiprocess" {
		if err := add("issuer", prepared.IssuerBin, "executable"); err != nil {
			return nil, nil, err
		}
		for _, build := range []struct{ name, path string }{
			{"previous", prepared.PreviousWebDist}, {"retention", prepared.RetentionWebDist},
		} {
			if build.name == "retention" && build.path == "" {
				selected["retention"] = nil
				continue
			}
			if err := add(build.name, build.path, "directory"); err != nil {
				return nil, nil, err
			}
			if err := add(build.name+"_commit", filepath.Join(filepath.Dir(build.path), "COMMIT"), "file"); err != nil {
				return nil, nil, err
			}
		}
	}
	images, settings := map[string]any{}, map[string]any{}
	postgres := map[string]any{"connections": json.Number(connections.String())}
	projection := map[string]any{"profile": prepared.Profile, "postgresql": postgres}
	if prepared.DiscoverRuntime {
		value, err := r.browserRuntimeFor(prepared.Root, prepared.Profile)
		if err != nil {
			return nil, nil, err
		}
		identity, err := inputidentity.Identity(value)
		if err != nil {
			return nil, nil, err
		}
		projection["browser_runtime"] = identity
		captureBrowserSelection(prepared.Profile, value, identity)
	}
	if alone {
		container, err := browserContainer(prepared.Root, "alone")
		if err != nil {
			return nil, nil, err
		}
		if !strictReference.MatchString(container.Image) {
			return nil, nil, errors.New("browser alone container must have a pinned sha256 image")
		}
		if err := add("postgresql", prepared.PostgreSQLBin, "directory"); err != nil {
			return nil, nil, err
		}
		for _, name := range []string{"postgres", "initdb", "pg_ctl"} {
			if err := add("postgresql/"+name, filepath.Join(prepared.PostgreSQLBin, name), "executable"); err != nil {
				return nil, nil, err
			}
		}
		if prepared.DiscoverRuntime {
			config := filepath.Join(prepared.PostgreSQLBin, "pg_config")
			if err := closure.inspection(config); err != nil {
				return nil, nil, err
			}
			for _, option := range []string{"--pkglibdir", "--sharedir"} {
				output, _, err := commandWithinLimit(commandTimeout, browserDiscoveryBytes, prepared.Root, nil, config, option)
				if err != nil {
					return nil, nil, inspectionError(err)
				}
				path := strings.TrimSuffix(string(output), "\n")
				if !filepath.IsAbs(path) {
					return nil, nil, fmt.Errorf("PostgreSQL %s returned no absolute payload directory", option)
				}
				if err := add("postgresql/"+option, path, "directory"); err != nil {
					return nil, nil, err
				}
			}
		}
		images["dispatch-browser"] = container.Image
		projection["container_options"] = container.Options
		postgres["provider"], postgres["phases"] = "binaries", prepared.PostgreSQLSettings
	} else {
		serviceImages, serviceSettings, err := Services(nil, nil, nil,
			map[string]any{"dispatch-browser-postgresql": prepared.PostgreSQLSettings},
			map[string]any{"dispatch-browser-postgresql": prepared.PostgreSQLImage}, inspectBrowserImage)
		if err != nil {
			return nil, nil, err
		}
		engine, err := r.dockerDaemon(lookPath("docker", host.Path))
		if err != nil {
			return nil, nil, err
		}
		if engine == nil {
			return nil, nil, errors.New("browser image provider requires an available Docker engine")
		}
		version := engine.(map[string]any)["version"].(map[string]any)
		engineSettings := engine.(map[string]any)["settings"].(map[string]any)
		versionNumber, _ := version["Version"].(string)
		serverVersion, _ := engineSettings["ServerVersion"].(string)
		if versionNumber == "" || serverVersion == "" {
			return nil, nil, errors.New("browser image provider requires Docker engine version and settings metadata")
		}
		images = serviceImages["images"].(map[string]any)
		settings = serviceSettings["settings"].(map[string]any)
		projection["docker_daemon"], postgres["provider"] = engine, "image"
	}
	artifacts, err := inputidentity.Identity(map[string]any{"selected": selected, "payloads": closure.value()})
	if err != nil {
		return nil, nil, err
	}
	projection["artifacts"] = artifacts
	settings["dispatch-browser"] = projection
	return images, settings, nil
}

func captureBrowserSelection(profile string, value any, identity string) {
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("LEGION_HOST_INPUTS_CAPTURE") != "1" {
		return
	}
	output := os.Getenv("LEGION_HOST_INPUTS_BROWSER_SELECTION")
	if !filepath.IsAbs(output) {
		return
	}
	head, runID, attempt := os.Getenv("GITHUB_SHA"), os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT")
	if len(head) != 40 || strings.Trim(head, "0123456789abcdef") != "" {
		return
	}
	for _, number := range []string{runID, attempt} {
		if number == "" || number[0] == '0' || strings.Trim(number, "0123456789") != "" {
			return
		}
	}
	runtime, _ := value.(map[string]any)
	browsers, _ := runtime["browsers"].([]any)
	if len(browsers) == 0 {
		return
	}
	for _, browser := range browsers {
		payload, _ := browser.(map[string]any)
		project, _ := payload["project"].(string)
		engine, _ := payload["engine"].(string)
		executable, _ := payload["executable"].(string)
		directory, _ := payload["directory"].(string)
		if project == "" || strings.ContainsAny(project, "\x00\r\n") ||
			(engine != "chromium" && engine != "firefox" && engine != "webkit") ||
			!filepath.IsAbs(executable) || !filepath.IsAbs(directory) || filepath.Clean(directory) == "/" ||
			strings.ContainsAny(executable, "\x00\r\n") || strings.ContainsAny(directory, "\x00\r\n") {
			return
		}
		relative, err := filepath.Rel(directory, executable)
		if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, "../") {
			return
		}
	}
	data, err := inputidentity.Canonical(map[string]any{
		"schema": "scratch-browser-selection-1", "profile": profile,
		"head": head, "run_id": runID, "run_attempt": attempt,
		"runtime_identity": identity, "browsers": runtime["browsers"],
	})
	if err != nil || len(data) > browserDiscoveryBytes {
		return
	}
	file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return
	}
	// Capture availability must not change the native command's protocol or inputs.
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(output)
	}
}

func browserSettingsList(value any) bool {
	switch list := value.(type) {
	case []string:
		if len(list) == 0 {
			return false
		}
		for _, item := range list {
			if item == "" {
				return false
			}
		}
		return true
	case []any:
		if len(list) == 0 {
			return false
		}
		for _, item := range list {
			if text, ok := item.(string); !ok || text == "" {
				return false
			}
		}
		return true
	}
	return false
}

func inspectBrowserImage(reference string) (map[string]any, error) {
	image, err := DockerImageInspect(reference)
	if err != nil {
		return nil, err
	}
	config, _ := image["Config"].(map[string]any)
	architecture, _ := image["Architecture"].(string)
	system, _ := image["Os"].(string)
	if config == nil || architecture == "" || system == "" {
		return nil, errors.New("browser PostgreSQL image requires inspected defaults and platform metadata")
	}
	return image, nil
}
