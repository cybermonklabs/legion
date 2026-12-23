package runtimeinputs

import (
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

// PostgreSQLServerBinaries is the directory of the CI image's PostgreSQL server, which every
// stack of a browser leg starts.
const PostgreSQLServerBinaries = "/usr/lib/postgresql/18/bin"

var browserTools = [...]string{
	"node", "openssl", "weed", "wget", "timeout", "setsid", "env",
	"tee", "mkfifo", "awk", "tail", "cat", "tr", "cut", "basename",
	"date", "ls", "ps", "sleep",
}

// Browser is what a Dispatch browser shard's targets run that the shard job supplies outside the
// repository.
type Browser struct {
	Root                    string
	Path                    string
	Image, ContainerOptions string
	PostgreSQLBin           string
}

// BrowserService hashes the prepared checkout's contracts bundle, v1 API declarations
// and v1 OpenAPI document, along with the leg's tools, container and PostgreSQL server.
// Bazel declares the web app, the stacks' Go programs and the checked-in
// packages/dispatch/legacy-web-dist.tgz separately.
// The returned images and settings enter LEGION_SERVICE_IMAGES and LEGION_SERVICE_SETTINGS.
func BrowserService(b Browser) (images, settings map[string]any, err error) {
	r := newRunner(Host{Path: b.Path})
	at := func(name string) string { return filepath.Join(b.Root, name) }
	requiredTree := func(path, name string) (any, error) {
		files, err := r.tree(path)
		if err != nil {
			return nil, err
		}
		if files == nil || len(files.(map[string]string)) == 0 {
			return nil, fmt.Errorf("browser runtime input is missing or empty: %s", name)
		}
		return files, nil
	}

	artifacts := map[string]any{}
	if artifacts["contracts"], err = requiredTree(at("packages/contracts/dist"), "packages/contracts/dist"); err != nil {
		return nil, nil, err
	}
	for _, file := range [...][2]string{
		{"generated_api", "packages/contracts/src/dispatch-api.generated.ts"},
		{"openapi", "packages/contracts/generated/dispatch-api-v1/openapi.json"},
	} {
		digest, err := r.digest(at(file[1]), nil)
		if err != nil {
			return nil, nil, err
		}
		artifacts[file[0]] = digest.sum
	}
	artifactsID, err := inputidentity.Identity(artifacts)
	if err != nil {
		return nil, nil, err
	}

	tools := make(map[string]any, len(browserTools))
	for _, name := range browserTools {
		found := lookPath(name, b.Path)
		if found == "" {
			return nil, nil, fmt.Errorf("browser runtime tool is missing: %s", name)
		}
		if tools[name], err = r.executableInputs(found); err != nil {
			return nil, nil, err
		}
	}
	server, err := requiredTree(b.PostgreSQLBin, b.PostgreSQLBin)
	if err != nil {
		return nil, nil, err
	}
	serverID, err := inputidentity.Identity(server)
	if err != nil {
		return nil, nil, err
	}
	images = map[string]any{"dispatch-browser": canonicalReference(b.Image)}
	settings = map[string]any{"dispatch-browser": map[string]any{
		"artifacts":         artifactsID,
		"tools":             tools,
		"container_options": b.ContainerOptions,
		"postgresql": map[string]any{
			"server_binaries": serverID,
		},
	}}
	return images, settings, nil
}
