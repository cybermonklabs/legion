package runtimeinputs

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

// BrowserLanes are the lanes a Dispatch browser shard runs.
var BrowserLanes = [...]string{"full", "pull-request", "references"}

// PostgreSQLServerBinaries is the directory of the CI image's PostgreSQL server, which every
// stack of a browser leg starts.
const PostgreSQLServerBinaries = "/usr/lib/postgresql/18/bin"

// browserBinaries are the programs the binaries job builds for a browser leg, in
// browserBinaryDir: the server, the sign-in issuer, the broker, the request seeder and NATS.
var browserBinaries = [...]string{"dispatch", "dev-oidc-issuer", "broker", "requestseed", "natsd"}

const browserBinaryDir = "packages/envoy/out/dispatch-e2e-broker"

// browserTools are the programs a browser leg runs from PATH beside the runner's tools, which
// LEGION_RUNNER_TOOLS already holds.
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
	// Root is the checkout, whose prepared binaries, dashboard and contracts are read.
	Root string
	// Path is the list of directories searched for each tool, as PATH.
	Path string
	// Image is the shard job's container image, and ContainerOptions its container options.
	Image, ContainerOptions string
	// Connections is the connection limit each stack's PostgreSQL allows.
	Connections int
	// LegacyDashboard is the historical dashboard's web directory, beside its COMMIT file. Only
	// the full lane reads it.
	LegacyDashboard string
	// PostgreSQLBin is the PostgreSQL server's directory, PostgreSQLServerBinaries in CI.
	PostgreSQLBin string
}

// BrowserService returns the images and the settings of the service "dispatch-browser", the
// bytes a browser shard's targets run that no target declares: the binaries job's programs and
// their modes, the dashboard, the contracts, the generated API types and OpenAPI document, the
// historical dashboard on the full lane, the leg's tools, the container and its PostgreSQL
// server. They are Services' extraImages and extraSettings, so their identities enter
// LEGION_SERVICE_IMAGES and LEGION_SERVICE_SETTINGS. A missing or empty input is an error.
func BrowserService(b Browser) (images, settings map[string]any, err error) {
	known := false
	for _, lane := range BrowserLanes {
		known = known || b.Lane == lane
	}
	if !known {
		return nil, nil, fmt.Errorf("unknown browser lane %q: want full, pull-request or references", b.Lane)
	}
	r := &runner{
		host:      Host{Path: b.Path},
		digests:   map[fileKey]fileDigest{},
		libraries: map[string]map[string]string{},
		hash:      sha256.New(),
		buf:       make([]byte, 64<<10),
	}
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
	digestOf := func(path string) (string, error) {
		digest, err := r.digest(path, nil)
		return digest.sum, err
	}

	modes := map[string]any{}
	for _, name := range browserBinaries {
		path := at(browserBinaryDir + "/" + name)
		if !isRegular(path) || !isExecutable(path) {
			return nil, nil, fmt.Errorf("browser executable is missing or not executable: %s/%s", browserBinaryDir, name)
		}
		mode, err := permissionBits(path)
		if err != nil {
			return nil, nil, err
		}
		modes[name] = mode
	}
	// In the order Python's encoder read them, so the first missing input is the one named.
	artifacts := map[string]any{"binary_modes": modes}
	for _, tree := range [...][2]string{
		{"binaries", browserBinaryDir},
		{"dashboard", "packages/dispatch/web/dist"},
		{"contracts", "packages/contracts/dist"},
	} {
		if artifacts[tree[0]], err = requiredTree(at(tree[1]), tree[1]); err != nil {
			return nil, nil, err
		}
	}
	for _, file := range [...][2]string{
		{"generated_api", "packages/contracts/src/dispatch-api.generated.ts"},
		{"openapi", "packages/contracts/schemas/dispatch-openapi.json"},
	} {
		if artifacts[file[0]], err = digestOf(at(file[1])); err != nil {
			return nil, nil, err
		}
	}
	if b.Lane == "full" {
		if b.LegacyDashboard == "" {
			return nil, nil, fmt.Errorf("the full lane needs the historical dashboard's directory")
		}
		legacy := filepath.Clean(b.LegacyDashboard)
		if artifacts["legacy_dashboard"], err = requiredTree(legacy, legacy); err != nil {
			return nil, nil, err
		}
		if artifacts["legacy_commit"], err = digestOf(filepath.Join(filepath.Dir(legacy), "COMMIT")); err != nil {
			return nil, nil, err
		}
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
	images = map[string]any{"dispatch-browser": b.Image}
	settings = map[string]any{"dispatch-browser": map[string]any{
		"artifacts":         artifactsID,
		"tools":             tools,
		"container_options": b.ContainerOptions,
		"postgresql": map[string]any{
			"connections":     b.Connections,
			"server_binaries": serverID,
		},
	}}
	return images, settings, nil
}

// permissionBits returns a file's permission bits with its set-user-ID, set-group-ID and sticky
// bits, as Python's stat.S_IMODE gives them.
func permissionBits(path string) (int, error) {
	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	return int(stat.Mode & 0o7777), nil
}
