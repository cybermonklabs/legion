package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/oci/internal/process"
)

// minimumBuildkit is the oldest BuildKit this program builds with: rewrite-timestamp, which its
// --output asks for so that each file of a layer carries SOURCE_DATE_EPOCH rather than the time
// of the build, came in BuildKit v0.13.0.
var minimumBuildkit = [3]int{0, 13, 0}

var (
	// A BuildKit version: v<major>.<minor>.<patch>, a pre-release and build metadata.
	toolVersion = regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	// The image a docker-container builder runs, pinned by its digest.
	pinnedImage = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
	imageID     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// dockerPaths are where the program looks for the docker client, in order. The action runs with
// no environment of its own (use_default_shell_env = False), so it reads no PATH.
var dockerPaths = []string{"/usr/bin/docker", "/usr/local/bin/docker"}

// cleanupTimeout bounds the removal of the builder, which runs after the build's own context
// ended, so a build stopped at its deadline still removes its builder and the builder's state.
const cleanupTimeout = 2 * time.Minute

// docker runs the docker client in the one environment every command gets: PATH the client's
// directory, DOCKER_CONFIG and HOME a fresh directory of this run (the builder's record lives
// there), and BUILDX_METADATA_PROVENANCE=disabled. No DOCKER_HOST, so the client reaches
// unix:///var/run/docker.sock. None of these values is an input of the action's key.
type docker struct {
	path, dir, home string
	log             io.Writer
}

// findDocker is the first executable of dockerPaths, with a fresh home under TMPDIR, which close
// removes.
func findDocker(dir string, log io.Writer) (*docker, error) {
	for _, path := range dockerPaths {
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			home, err := os.MkdirTemp("", "build-oci-archive-")
			if err != nil {
				return nil, err
			}
			return &docker{path: path, dir: dir, home: home, log: log}, nil
		}
	}
	return nil, fmt.Errorf("no docker client: neither of %s is an executable file", strings.Join(dockerPaths, " and "))
}

func (d *docker) close() error { return os.RemoveAll(d.home) }

func (d *docker) env() []string {
	return []string{
		"PATH=" + filepath.Dir(d.path),
		"DOCKER_CONFIG=" + d.home,
		"HOME=" + d.home,
		"BUILDX_METADATA_PROVENANCE=disabled",
	}
}

// output runs docker with args and returns its standard output.
func (d *docker) output(ctx context.Context, args ...string) (string, error) {
	output, err := process.Output(ctx, d.dir, d.env(), d.path, args...)
	return string(output), err
}

// run runs docker with args, its output and its errors written to the log.
func (d *docker) run(ctx context.Context, args ...string) error {
	return process.Run(ctx, d.dir, d.env(), d.log, d.path, args...)
}

// builderImageID is the Id of the pinned BuildKit image in this Docker. The program pulls nothing:
// an image this Docker lacks fails, naming the pull that the job runs before Bazel.
func (d *docker) builderImageID(ctx context.Context, image string) (string, error) {
	output, err := d.output(ctx, "image", "inspect", "--format", "{{.Id}}", image)
	if err != nil {
		if ctx.Err() != nil {
			return "", err
		}
		return "", fmt.Errorf("the BuildKit image %s is not in this Docker (%v); run docker pull %s before Bazel", image, err, image)
	}
	id := strings.TrimSpace(output)
	if !imageID.MatchString(id) {
		return "", fmt.Errorf("docker image inspect of %s printed %q, which is no image Id", image, id)
	}
	return id, nil
}

// createBuilder makes the builder of this one build: a docker-container builder on the pinned
// BuildKit image, whose container has no network. It returns the builder's name and the function
// that removes it, which also removes its state volume; the caller defers it.
func (d *docker) createBuilder(ctx context.Context, image string) (string, func(), error) {
	suffix := make([]byte, 8)
	if _, err := rand.Read(suffix); err != nil {
		return "", nil, err
	}
	name := "legion-oci-" + hex.EncodeToString(suffix)
	remove := func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		if err := d.run(cleanup, "buildx", "rm", name); err != nil {
			fmt.Fprintf(d.log, "build-oci-archive: remove the builder %s: %v\n", name, err)
		}
	}
	err := d.run(ctx, "buildx", "create", "--name", name, "--driver", "docker-container",
		"--driver-opt", "image="+image, "--driver-opt", "network=none", "--bootstrap")
	if err != nil {
		remove()
		return "", nil, fmt.Errorf("docker buildx create: %w", err)
	}
	return name, remove, nil
}

// checkBuilder holds the builder to what createBuilder asked for: docker buildx inspect reports
// the docker-container driver on the pinned image and BuildKit v0.13.0 or later, and Docker reports
// that the builder's container runs that image, by the Id builderImageID read, with no network.
func (d *docker) checkBuilder(ctx context.Context, name, image, id string) error {
	output, err := d.output(ctx, "buildx", "inspect", name)
	if err != nil {
		return fmt.Errorf("inspect the builder %s: %w", name, err)
	}
	record, err := parseInspect(output)
	if err != nil {
		return fmt.Errorf("the builder %s: %w", name, err)
	}
	if record.image != image {
		return fmt.Errorf("the builder %s runs the BuildKit image %q, not %s", name, record.image, image)
	}
	container := "buildx_buildkit_" + name + "0"
	output, err = d.output(ctx, "inspect", "--format", "{{.HostConfig.NetworkMode}} {{.Image}}", container)
	if err != nil {
		return fmt.Errorf("inspect the builder's container %s: %w", container, err)
	}
	if got, want := strings.TrimSpace(output), "none "+id; got != want {
		return fmt.Errorf("the builder's container %s reports %q as its network mode and image; want %q, a container with no network on the pinned BuildKit image", container, got, want)
	}
	return nil
}

// builderRecord is what docker buildx inspect says of a builder.
type builderRecord struct {
	// image is the BuildKit image's digest reference, "" for the docker driver's BuildKit.
	image    string
	buildkit string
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
