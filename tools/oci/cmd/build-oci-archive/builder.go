package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/oci/internal/process"
)

// minimumBuildkit is the oldest BuildKit this program builds with: rewrite-timestamp, which its
// --output asks for so that each file of a layer carries SOURCE_DATE_EPOCH rather than the time
// of the build, came in BuildKit v0.13.0.
var minimumBuildkit = [3]int{0, 13, 0}

var (
	// A BuildKit or buildx version: v<major>.<minor>.<patch>, a pre-release and build metadata.
	toolVersion = regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	// A Docker server version, as distributions write it too (20.10.25+dfsg1).
	serverVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+([-+~][0-9A-Za-z.+~-]+)?$`)
	// The image a docker-container builder runs, pinned by its digest.
	pinnedImage = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
	builderName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

// builderConfig is builder.json, which the repository rule @image_runtime_inputs writes from the
// environment of the Bazel command: the buildx builder this program builds with (name), the
// docker client's absolute path, the DOCKER_CONFIG directory that holds the builder's state, and
// DOCKER_HOST, "" where the command had none.
type builderConfig struct {
	name, docker, dockerConfig, dockerHost string
}

// builderConfigKeys are builder.json's keys; the rule writes docker_host only where DOCKER_HOST
// was set, and each other key always.
var builderConfigKeys = []string{"builder", "docker", "docker_config", "docker_host"}

// readBuilderConfig reads builder.json at path and holds each value to its form. An empty docker
// or docker_config is what the rule writes when the command's environment had no docker on PATH,
// or neither DOCKER_CONFIG nor HOME, so that a query or an analysis still works; a build refuses it.
func readBuilderConfig(path string) (builderConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return builderConfig{}, err
	}
	values, err := stringObject(data)
	if err != nil {
		return builderConfig{}, fmt.Errorf("builder.json %s %w", path, err)
	}
	for key := range values {
		if !slices.Contains(builderConfigKeys, key) {
			return builderConfig{}, fmt.Errorf("builder.json %s holds the key %q, which is none of %s", path, key, strings.Join(builderConfigKeys, ", "))
		}
	}
	for _, key := range builderConfigKeys[:3] {
		if _, ok := values[key]; !ok {
			return builderConfig{}, fmt.Errorf("builder.json %s has no %s", path, key)
		}
	}
	host, hasHost := values["docker_host"]
	b := builderConfig{name: values["builder"], docker: values["docker"], dockerConfig: values["docker_config"], dockerHost: host}
	switch {
	case !builderName.MatchString(b.name):
		return builderConfig{}, fmt.Errorf("builder.json %s names no buildx builder: %q", path, b.name)
	case b.docker == "":
		return builderConfig{}, fmt.Errorf("builder.json %s names no docker client: the Bazel command that wrote it found no docker on its PATH", path)
	case !filepath.IsAbs(b.docker) || filepath.Clean(b.docker) != b.docker:
		return builderConfig{}, fmt.Errorf("builder.json %s names the docker client %q, which is no clean absolute path", path, b.docker)
	case b.dockerConfig == "":
		return builderConfig{}, fmt.Errorf("builder.json %s names no docker_config: the Bazel command that wrote it had neither DOCKER_CONFIG nor HOME", path)
	case !filepath.IsAbs(b.dockerConfig):
		return builderConfig{}, fmt.Errorf("builder.json %s names the docker_config %q, which is no absolute path", path, b.dockerConfig)
	case hasHost && host == "":
		return builderConfig{}, fmt.Errorf("builder.json %s holds an empty docker_host", path)
	}
	return b, nil
}

// env is the whole environment of each program this one runs, then extra: PATH holds only the
// docker client's directory, so that runtimeids resolves that same client, and DOCKER_CONFIG and
// DOCKER_HOST reach the builder's state and daemon. Nothing of this process's environment, which
// an action without the default shell environment leaves empty, reaches them.
func (b builderConfig) env(extra ...string) []string {
	env := []string{"PATH=" + filepath.Dir(b.docker), "DOCKER_CONFIG=" + b.dockerConfig}
	if b.dockerHost != "" {
		env = append(env, "DOCKER_HOST="+b.dockerHost)
	}
	return append(env, extra...)
}

// builderRecord is what docker buildx inspect says of a builder.
type builderRecord struct {
	// image is the BuildKit image's digest reference, "" for the docker driver's BuildKit.
	image    string
	buildkit string
}

// inspectBuilder reads the builder's driver, BuildKit version and image from docker buildx inspect,
// and refuses a BuildKit older than minimumBuildkit or one whose version it does not report.
func inspectBuilder(ctx context.Context, dir string, b builderConfig) (builderRecord, error) {
	output, err := process.Output(ctx, dir, b.env(), b.docker, "buildx", "inspect", b.name)
	if err != nil {
		return builderRecord{}, fmt.Errorf("inspect the builder %s: %w", b.name, err)
	}
	record, err := parseInspect(string(output))
	if err != nil {
		return builderRecord{}, fmt.Errorf("the builder %s: %w", b.name, err)
	}
	return record, nil
}

func parseInspect(output string) (builderRecord, error) {
	var driver, version, image string
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "Driver":
			if driver != "" && driver != value {
				return builderRecord{}, errors.New("docker buildx inspect reports two drivers")
			}
			driver = value
		case "BuildKit version":
			if version != "" && version != value {
				return builderRecord{}, errors.New("docker buildx inspect reports two BuildKit versions")
			}
			version = value
		case "Driver Options":
			for _, option := range strings.Fields(value) {
				candidate, ok := strings.CutPrefix(option, "image=")
				if !ok {
					continue
				}
				if strings.HasPrefix(candidate, `"`) {
					unquoted, err := strconv.Unquote(candidate)
					if err != nil {
						return builderRecord{}, errors.New("docker buildx inspect reports an image option it does not quote whole")
					}
					candidate = unquoted
				}
				if image != "" && image != candidate {
					return builderRecord{}, errors.New("docker buildx inspect reports two BuildKit images")
				}
				image = candidate
			}
		}
	}
	if version == "" {
		return builderRecord{}, errors.New("docker buildx inspect reports no BuildKit version")
	}
	recent, err := atLeast(version, minimumBuildkit)
	if err != nil {
		return builderRecord{}, err
	}
	if !recent {
		return builderRecord{}, fmt.Errorf("BuildKit %s is older than v%d.%d.%d", version, minimumBuildkit[0], minimumBuildkit[1], minimumBuildkit[2])
	}
	record := builderRecord{buildkit: version}
	switch driver {
	case "docker-container":
		if !pinnedImage.MatchString(image) {
			return builderRecord{}, errors.New("the docker-container driver runs no BuildKit image pinned by @sha256")
		}
		record.image = image
	case "docker":
	default:
		return builderRecord{}, fmt.Errorf("the driver %q is neither docker-container nor docker", driver)
	}
	return record, nil
}

// atLeast says whether version is minimum or later; a pre-release of a version comes before it.
func atLeast(version string, minimum [3]int) (bool, error) {
	match := toolVersion.FindStringSubmatch(version)
	if match == nil {
		return false, fmt.Errorf("BuildKit version %q is no v<major>.<minor>.<patch>", version)
	}
	var got [3]int
	for i := range got {
		number, err := strconv.Atoi(match[i+1])
		if err != nil {
			return false, fmt.Errorf("BuildKit version %q: %w", version, err)
		}
		got[i] = number
	}
	if order := slices.Compare(got[:], minimum[:]); order != 0 {
		return order > 0, nil
	}
	return match[4] == "", nil
}

// buildxVersion is the version docker buildx version prints: github.com/docker/buildx <version> <commit>.
func buildxVersion(ctx context.Context, dir string, b builderConfig) (string, error) {
	output, err := process.Output(ctx, dir, b.env(), b.docker, "buildx", "version")
	if err != nil {
		return "", fmt.Errorf("read the buildx version: %w", err)
	}
	fields := strings.Fields(string(output))
	if len(fields) != 3 || fields[0] != "github.com/docker/buildx" || !toolVersion.MatchString(fields[1]) {
		return "", errors.New("docker buildx version printed no github.com/docker/buildx <version> <commit>")
	}
	return fields[1], nil
}

// dockerServerVersion is the Docker daemon's version.
func dockerServerVersion(ctx context.Context, dir string, b builderConfig) (string, error) {
	output, err := process.Output(ctx, dir, b.env(), b.docker, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return "", fmt.Errorf("read the Docker server version: %w", err)
	}
	version := strings.TrimSpace(string(output))
	if !serverVersion.MatchString(version) {
		return "", errors.New("docker version printed no server version")
	}
	return version, nil
}
