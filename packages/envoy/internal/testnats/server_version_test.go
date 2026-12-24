<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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
// behaviour production does not run. Keep both modules' requirements, the linked server and the
// scratch image (Image, which ci.yaml's test legs also run as their NATS service) at the version
// that HubImage's upstream tag names in .github/ci-images.yaml.
func TestTheTestsRunTheClusteredHubsServerVersion(t *testing.T) {
	t.Parallel()
	upstream, hub := imageServerVersion(t, "HubImage", HubImage)
	for _, file := range []string{envoyGoModFile, infraGoModFile} {
		required, err := requiredVersion(file, natsServerModule)
		if err != nil {
			t.Errorf("read the version %s requires of %s: %v", repoPath(file), natsServerModule, err)
			continue
		}
		if required != "v"+hub {
			t.Errorf("%s requires %s %s, and the clustered hub runs nats-server %s (HubImage, whose %s row is %s): require v%s, then run go work sync at the repository root",
				repoPath(file), natsServerModule, required, hub, repoPath(ciImagesFile), upstream, hub)
		}
	}
	if natsserver.VERSION != hub {
		t.Errorf("this test binary links nats-server %s (%s/server.VERSION), and the clustered hub runs nats-server %s (HubImage, whose %s row is %s)",
			natsserver.VERSION, natsServerModule, hub, repoPath(ciImagesFile), upstream)
	}
	if scratchUpstream, scratch := imageServerVersion(t, "Image", Image); scratch != hub {
		t.Errorf("the scratch image runs nats-server %s (Image, whose %s row is %s), and the clustered hub runs nats-server %s (HubImage, whose row is %s)",
			scratch, repoPath(ciImagesFile), scratchUpstream, hub, upstream)
	}
}

// imageServerVersion reads the unique upstream row matching the digest of image, the constant
// name declares, and the nats-server version its tag names.
func imageServerVersion(t *testing.T, name, image string) (upstream, version string) {
	t.Helper()
	_, digest, ok := strings.Cut(image, "@")
	if !ok {
		t.Fatalf("%s %s names no digest", name, image)
	}
	data, err := os.ReadFile(ciImagesFile)
	if err != nil {
		t.Fatalf("read the CI images: %v", err)
	}
	var images struct {
		Images []struct {
			Upstream string `yaml:"upstream"`
		} `yaml:"images"`
	}
	if err := yaml.Unmarshal(data, &images); err != nil {
		t.Fatalf("parse %s: %v", repoPath(ciImagesFile), err)
	}
	var rows []string
	for _, row := range images.Images {
		if _, rowDigest, ok := strings.Cut(row.Upstream, "@"); ok && rowDigest == digest {
			rows = append(rows, row.Upstream)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("%s holds %d rows whose upstream digest is %s's %s, want exactly one: %q", repoPath(ciImagesFile), len(rows), name, digest, rows)
	}
	version, err = natsImageVersion(rows[0])
	if err != nil {
		t.Fatalf("the %s row of %s: %v", repoPath(ciImagesFile), name, err)
	}
	return rows[0], version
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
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
// the version that HubImage's upstream tag names in .github/ci-images.yaml.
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
			t.Errorf("%s requires %s %s, and the clustered hub runs nats-server %s (HubImage, whose %s row is %s): require v%s, then run go work sync at the repository root",
				repoPath(file), natsServerModule, required, hub, repoPath(ciImagesFile), upstream, hub)
		}
	}
	if natsserver.VERSION != hub {
		t.Errorf("this test binary links nats-server %s (%s/server.VERSION), and the clustered hub runs nats-server %s (HubImage, whose %s row is %s)",
			natsserver.VERSION, natsServerModule, hub, repoPath(ciImagesFile), upstream)
	}
}

// hubServerVersion reads the unique upstream row matching HubImage's digest.
func hubServerVersion(t *testing.T) (upstream, version string) {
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
			Upstream string `yaml:"upstream"`
		} `yaml:"images"`
	}
	if err := yaml.Unmarshal(data, &images); err != nil {
		t.Fatalf("parse %s: %v", repoPath(ciImagesFile), err)
	}
	var rows []string
	for _, image := range images.Images {
		if _, rowDigest, ok := strings.Cut(image.Upstream, "@"); ok && rowDigest == digest {
			rows = append(rows, image.Upstream)
		}
	}
	if len(rows) != 1 {
		t.Fatalf("%s holds %d rows whose upstream digest is HubImage's %s, want exactly one: %q", repoPath(ciImagesFile), len(rows), digest, rows)
	}
	version, err = natsImageVersion(rows[0])
	if err != nil {
		t.Fatalf("the %s row of HubImage: %v", repoPath(ciImagesFile), err)
	}
	return rows[0], version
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
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
