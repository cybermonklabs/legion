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

// Browser describes already-prepared browser inputs. It starts no server or build.
// Root and PostgreSQLBin let callers identify their actual prepared trees.
type Browser struct {
	Root          string
	Lane          string
	LegacyWebDist string
	PostgreSQLBin string
	Connections   string
}

// BrowserInputs returns the browser-specific images/settings JSON values consumed by Services.
// Nested identities use the same encoder as every other runtime input.
func BrowserInputs(host Host, prepared Browser) (map[string]any, map[string]any, error) {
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
	workflowBytes, err := os.ReadFile(path(".github/workflows/dispatch-browser.yaml"))
	if err != nil {
		return nil, nil, err
	}
	var workflow struct {
		Jobs struct {
			Shard struct {
				Container struct {
					Image   string
					Options string
				}
			}
		}
	}
	if err := yaml.Unmarshal(workflowBytes, &workflow); err != nil {
		return nil, nil, errors.New("cannot read browser workflow container inputs")
	}
	container := workflow.Jobs.Shard.Container
	if container.Image == "" {
		return nil, nil, errors.New("browser workflow has no shard container image")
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
