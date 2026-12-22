package testnats

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// These paths work from the package directory under go test and in Bazel's runfiles.
const (
	envoyGoModFile = "../../go.mod"
	infraGoModFile = "../../infra/go.mod"
)

const natsServerModule = "github.com/nats-io/nats-server/v2"

const hubImageUpstream = "docker.io/library/nats:2.15.4-alpine@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523"

// Production's clustered hub runs HubImage. A test linking another nats-server version tests
// behaviour production does not run. Keep both modules' requirements and the linked server at
// the version in the upstream tag, and hold that tag to HubImage's digest.
func TestTheTestsRunTheClusteredHubsServerVersion(t *testing.T) {
	t.Parallel()
	upstream, hub := hubServerVersion(t)
	for _, file := range []string{envoyGoModFile, infraGoModFile} {
		required, err := requiredVersion(file, natsServerModule)
		if err != nil {
			t.Errorf("read the version %s requires of %s: %v", repoPath(file), natsServerModule, err)
			continue
		}
		if required != "v"+hub {
			t.Errorf("%s requires %s %s, and the clustered hub runs nats-server %s (%s): require v%s, then run go work sync at the repository root",
				repoPath(file), natsServerModule, required, hub, upstream, hub)
		}
	}
	if natsserver.VERSION != hub {
		t.Errorf("this test binary links nats-server %s (%s/server.VERSION), and the clustered hub runs nats-server %s (%s)",
			natsserver.VERSION, natsServerModule, hub, upstream)
	}
}

// hubServerVersion checks that the mirrored hub image still has the upstream pin's digest.
func hubServerVersion(t *testing.T) (upstream, version string) {
	t.Helper()
	_, digest, ok := strings.Cut(HubImage, "@")
	_, upstreamDigest, _ := strings.Cut(hubImageUpstream, "@")
	if !ok || digest != upstreamDigest {
		t.Fatalf("HubImage %s does not match the upstream image %s", HubImage, hubImageUpstream)
	}
	version, err := natsImageVersion(hubImageUpstream)
	if err != nil {
		t.Fatal(err)
	}
	return hubImageUpstream, version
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
