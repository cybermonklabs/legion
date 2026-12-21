package testnats

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"gopkg.in/yaml.v3"
)

// These paths work from the package directory under go test and in Bazel's runfiles.
const (
	ciImagesFile   = "../../../../.github/ci-images.yaml"
	envoyGoModFile = "../../go.mod"
	infraGoModFile = "../../infra/go.mod"
)

const natsServerModule = "github.com/nats-io/nats-server/v2"

// Production's clustered hub runs HubImage. A test linking another nats-server version tests
// behaviour production does not run. Keep both modules' requirements and the linked server at
// the version HubImage's row in .github/ci-images.yaml records.
func TestTheTestsRunTheClusteredHubsServerVersion(t *testing.T) {
	t.Parallel()
	hub := hubServer(t)
	for _, file := range []string{envoyGoModFile, infraGoModFile} {
		required, err := requiredVersion(file, natsServerModule)
		if err != nil {
			t.Errorf("read the version %s requires of %s: %v", repoPath(file), natsServerModule, err)
			continue
		}
		if required != "v"+hub.Version {
			t.Errorf("%s requires %s %s, and the clustered hub runs nats-server %s (HubImage, whose %s row is %s): require v%s, then run go work sync at the repository root",
				repoPath(file), natsServerModule, required, hub.Version, repoPath(ciImagesFile), hub.Row, hub.Version)
		}
	}
	if natsserver.VERSION != hub.Version {
		t.Errorf("this test binary links nats-server %s (%s/server.VERSION), and the clustered hub runs nats-server %s (HubImage, whose %s row is %s)",
			natsserver.VERSION, natsServerModule, hub.Version, repoPath(ciImagesFile), hub.Row)
	}
}

// hubRow is what HubImage's row of .github/ci-images.yaml says the image's server announces.
type hubRow struct {
	// Row names the row in a message, by its upstream or by the Dockerfile it is built from.
	Row string
	// Version is the version the server announces: the row's `version` for a row this repository
	// builds, which names no upstream release, and for a copied row the release its tag names.
	Version string
	// GitCommit is a built row's `git_commit`, the short commit its build stamps into the server.
	// A copied row records none: its server announces upstream's own.
	GitCommit string
}

// A built row's version is a whole nats-server version, and its git_commit the seven hex
// characters `git rev-parse --short=7` gives, as the nats-hub image's build stamps them.
var (
	rowVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	rowCommit  = regexp.MustCompile(`^[0-9a-f]{7}$`)
)

// hubServer reads the unique row whose digest is HubImage's.
func hubServer(t *testing.T) hubRow {
	t.Helper()
	_, digest, ok := strings.Cut(HubImage, "@")
	if !ok {
		t.Fatalf("HubImage %s names no digest", HubImage)
	}
	data, err := os.ReadFile(ciImagesFile)
	if err != nil {
		t.Fatalf("read the CI images: %v", err)
	}
	var images struct {
		Images []struct {
			Upstream  string `yaml:"upstream"`
			Built     string `yaml:"built"`
			Digest    string `yaml:"digest"`
			Version   string `yaml:"version"`
			GitCommit string `yaml:"git_commit"`
		} `yaml:"images"`
	}
	if err := yaml.Unmarshal(data, &images); err != nil {
		t.Fatalf("parse %s: %v", repoPath(ciImagesFile), err)
	}
	var rows []int
	for i, image := range images.Images {
		if image.Digest == digest {
			rows = append(rows, i)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("%s holds %d rows whose digest is HubImage's %s, want exactly one", repoPath(ciImagesFile), len(rows), digest)
	}
	row := images.Images[rows[0]]
	switch {
	case row.Built != "" && row.Upstream == "":
		name := "built: " + row.Built
		if !rowVersion.MatchString(row.Version) {
			t.Fatalf("HubImage's %s row (%s) records version %q, want the nats-server version its image's server announces, as 2.15.4", repoPath(ciImagesFile), name, row.Version)
		}
		if !rowCommit.MatchString(row.GitCommit) {
			t.Fatalf("HubImage's %s row (%s) records git_commit %q, want the 7 hex characters its image's server announces", repoPath(ciImagesFile), name, row.GitCommit)
		}
		return hubRow{Row: name, Version: row.Version, GitCommit: row.GitCommit}
	case row.Upstream != "" && row.Built == "":
		version, err := natsImageVersion(row.Upstream)
		if err != nil {
			t.Fatalf("the %s row of HubImage: %v", repoPath(ciImagesFile), err)
		}
		return hubRow{Row: "upstream: " + row.Upstream, Version: version}
	default:
		t.Fatalf("HubImage's %s row carries upstream %q and built %q, want exactly one of them", repoPath(ciImagesFile), row.Upstream, row.Built)
		return hubRow{}
	}
}

// An official nats image tag names the server version before its optional variant suffix.
var imageVersion = regexp.MustCompile(`^([0-9]+\.[0-9]+\.[0-9]+)(-[a-z0-9.]+)?$`)

// natsImageVersion extracts 2.15.3 from nats:2.15.3-alpine@sha256:... .
func natsImageVersion(upstream string) (string, error) {
	reference, _, _ := strings.Cut(upstream, "@")
	name := reference[strings.LastIndex(reference, "/")+1:]
	repository, tag, ok := strings.Cut(name, ":")
	if repository != "nats" {
		return "", fmt.Errorf("upstream %s is not the nats image", upstream)
	}
	if !ok {
		return "", fmt.Errorf("upstream %s names no tag, so it names no nats-server version", upstream)
	}
	match := imageVersion.FindStringSubmatch(tag)
	if match == nil {
		return "", fmt.Errorf("the tag %q of upstream %s names no full nats-server version", tag, upstream)
	}
	return match[1], nil
}

// requiredVersion reads both require forms Go writes, excluding comments and other directives.
// Refuse missing, malformed or duplicate requirements rather than guessing a version.
func requiredVersion(file, module string) (string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	var versions []string
	inRequire := false
	for line := range strings.Lines(string(data)) {
		directive, _, _ := strings.Cut(line, "//")
		fields := strings.Fields(directive)
		switch {
		case inRequire && len(fields) == 1 && fields[0] == ")":
			inRequire = false
			continue
		case !inRequire && len(fields) == 2 && fields[0] == "require" && fields[1] == "(":
			inRequire = true
			continue
		case !inRequire && len(fields) > 0 && fields[0] == "require":
			fields = fields[1:]
		case !inRequire:
			continue
		}
		if len(fields) == 0 || fields[0] != module {
			continue
		}
		if len(fields) != 2 {
			return "", fmt.Errorf("the require line %q is not %s and a version", strings.TrimSpace(line), module)
		}
		versions = append(versions, fields[1])
	}
	if len(versions) != 1 {
		return "", fmt.Errorf("%d require lines of %s, want exactly one: %q", len(versions), module, versions)
	}
	return versions[0], nil
}

// repoPath names a package-relative file from the repository root in diagnostics.
func repoPath(file string) string {
	return path.Join("packages/envoy/internal/testnats", file)
}
