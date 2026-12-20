package runtimeinputs

import (
	"fmt"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

// BrowserLanes are the lanes a Dispatch browser shard runs.
var BrowserLanes = [...]string{"full", "pull-request"}

// PostgreSQLServerBinaries is the directory of the CI image's PostgreSQL server, which every
// stack of a browser leg starts.
const PostgreSQLServerBinaries = "/usr/lib/postgresql/18/bin"

// browserTools are the programs a browser leg must find on PATH; a missing one is an error.
// LEGION_RUNNER_TOOLS hashes every one of them as well.
var browserTools = [...]string{
	"node", "openssl", "weed", "wget", "timeout", "setsid", "env",
	"tee", "mkfifo", "awk", "tail", "cat", "tr", "cut", "basename",
	"date", "ls", "ps", "sleep",
}

// Browser is what a Dispatch browser shard's targets run that the shard job supplies outside the
// repository.
type Browser struct {
	// Lane is the shard's lane, one of BrowserLanes.
	Lane string
	// Path is the list of directories searched for each tool, as PATH.
	Path string
	// Image is the shard job's container image, and ContainerOptions its container options.
	Image, ContainerOptions string
	// PostgreSQLBin is the PostgreSQL server's directory, PostgreSQLServerBinaries in CI.
	PostgreSQLBin string
}

// BrowserService returns the images and the settings of the service "dispatch-browser", the
// bytes a browser shard's targets run that no target declares: the leg's tools, the container and
// its PostgreSQL server. What Bazel builds is no part of it: the web app, the stacks' Go programs,
// the historical web app, the contracts bundle and the generated API documents
// (//packages/dispatch:web_dist, //packages/envoy:dispatch_e2e_binaries,
// //packages/dispatch:legacy_web_dist, //packages/contracts:dispatch_dist and :api_generated),
// which the targets declare. The images and settings it returns are Services' extraImages and
// extraSettings, so they enter LEGION_SERVICE_IMAGES and LEGION_SERVICE_SETTINGS. A missing or
// empty input is an error.
func BrowserService(b Browser) (images, settings map[string]any, err error) {
	known := false
	for _, lane := range BrowserLanes {
		known = known || b.Lane == lane
	}
	if !known {
		return nil, nil, fmt.Errorf("unknown browser lane %q: want full or pull-request", b.Lane)
	}
	r := newRunner(Host{Path: b.Path})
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
		"tools":             tools,
		"container_options": b.ContainerOptions,
		"postgresql": map[string]any{
			"server_binaries": serverID,
		},
	}}
	return images, settings, nil
}
