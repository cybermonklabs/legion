package main

import (
	"context"
	"errors"
	"fmt"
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
)

// builderRecord is what docker buildx inspect says of a builder.
type builderRecord struct {
	// image is the BuildKit image's digest reference, "" for the docker driver's BuildKit.
	image    string
	buildkit string
}

// inspectBuilder reads the builder's driver, BuildKit version and image from docker buildx inspect,
// and refuses a BuildKit older than minimumBuildkit or one whose version it does not report.
func inspectBuilder(ctx context.Context, dir, builder string) (builderRecord, error) {
	output, err := process.Output(ctx, dir, nil, "docker", "buildx", "inspect", builder)
	if err != nil {
		return builderRecord{}, fmt.Errorf("inspect the builder %s: %w", builder, err)
	}
	record, err := parseInspect(string(output))
	if err != nil {
		return builderRecord{}, fmt.Errorf("the builder %s: %w", builder, err)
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
func buildxVersion(ctx context.Context, dir string) (string, error) {
	output, err := process.Output(ctx, dir, nil, "docker", "buildx", "version")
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
func dockerServerVersion(ctx context.Context, dir string) (string, error) {
	output, err := process.Output(ctx, dir, nil, "docker", "version", "--format", "{{.Server.Version}}")
	if err != nil {
		return "", fmt.Errorf("read the Docker server version: %w", err)
	}
	version := strings.TrimSpace(string(output))
	if !serverVersion.MatchString(version) {
		return "", errors.New("docker version printed no server version")
	}
	return version, nil
}
