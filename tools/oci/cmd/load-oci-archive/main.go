// Command load-oci-archive loads the image of an OCI image layout tar, as build-oci-archive writes
// it, into the Docker daemon under a tag, and checks that the daemon now holds that very image
// there. Docker 28's classic image store cannot load such an archive (its docker load reads only a
// manifest.json, which BuildKit's type=oci output does not write), so skopeo copies the archive:
//
//	skopeo copy --insecure-policy oci-archive:<archive> docker-daemon:<repository:tag>
//
// which replaces any image that held the tag. Then docker image inspect must report the archive
// config's rootfs.diff_ids as the image's layers, and, on the classic store, the config's digest
// as its id; the containerd image store names an image by its manifest, so there only the layers
// are compared. It prints the loaded reference on stdout, and nothing else there.
//
// Exit codes: 0 loaded, 1 the archive is missing or no OCI image layout of one image, or the load
// or a check failed, 2 a usage error.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/tools/oci/internal/ocilayout"
	"github.com/sjawhar/legion/tools/oci/internal/process"
)

const usage = "usage: load-oci-archive <archive> <repository:tag>"

// reference is a repository and a tag, as the docker-daemon transport takes them.
var reference = regexp.MustCompile(`^[a-z0-9]+(?:[._-]+[a-z0-9]+)*(?:/[a-z0-9]+(?:[._-]+[a-z0-9]+)*)*:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	status := execute(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(status)
}

func execute(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) != 2 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	archive, tag := args[0], args[1]
	if !reference.MatchString(tag) {
		fmt.Fprintf(stderr, "load-oci-archive: %q is no <repository:tag>\n%s\n", tag, usage)
		return 2
	}
	// skopeo reads oci-archive:<path>[:<reference>], so a ':' in the path would start a reference.
	if strings.Contains(archive, ":") {
		fmt.Fprintf(stderr, "load-oci-archive: the archive path %s holds a ':', which skopeo reads as the start of an image reference\n%s\n", archive, usage)
		return 2
	}
	if err := load(ctx, archive, tag, stderr); err != nil {
		fmt.Fprintf(stderr, "load-oci-archive: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, tag)
	return 0
}

func load(ctx context.Context, archive, tag string, log io.Writer) error {
	image, err := ocilayout.Read(archive)
	if err != nil {
		return err
	}
	// skopeo's progress goes to the log, so stdout holds the reference alone.
	if err := process.Run(ctx, "", nil, log, "skopeo", "copy", "--insecure-policy", "oci-archive:"+archive, "docker-daemon:"+tag); err != nil {
		return fmt.Errorf("copy %s into the daemon as %s: %w", archive, tag, err)
	}
	output, err := process.Output(ctx, "", nil, "docker", "image", "inspect", tag)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", tag, err)
	}
	var inspected []struct {
		ID     string `json:"Id"`
		RootFS struct {
			Layers []string `json:"Layers"`
		} `json:"RootFS"`
	}
	if err := json.Unmarshal(output, &inspected); err != nil || len(inspected) != 1 {
		return fmt.Errorf("docker image inspect %s printed no list of one image", tag)
	}
	loaded := inspected[0]
	if !slices.Equal(loaded.RootFS.Layers, image.DiffIDs) {
		return fmt.Errorf("the daemon's %s has the layers %v, not the diff_ids %v of the archive's config %s", tag, loaded.RootFS.Layers, image.DiffIDs, image.Config.Digest)
	}
	info, err := process.Output(ctx, "", nil, "docker", "info", "--format", "{{json .}}")
	if err != nil {
		return fmt.Errorf("read the daemon's image store: %w", err)
	}
	containerd, err := containerdStore(info)
	if err != nil {
		return err
	}
	if !containerd && loaded.ID != image.Config.Digest {
		return fmt.Errorf("the daemon's %s is the image %s, not the archive's config %s", tag, loaded.ID, image.Config.Digest)
	}
	return nil
}

// containerdStore says whether docker info reports the containerd image store: a DriverStatus row
// driver-type of io.containerd.snapshotter.v1. The classic store reports no driver-type.
func containerdStore(info []byte) (bool, error) {
	var fields struct {
		DriverStatus [][]string `json:"DriverStatus"`
	}
	if err := json.Unmarshal(info, &fields); err != nil {
		return false, errors.New("docker info printed no JSON object whose DriverStatus is a list of string pairs")
	}
	for _, row := range fields.DriverStatus {
		if len(row) != 2 {
			return false, errors.New("docker info printed a DriverStatus row that is no pair")
		}
		if row[0] == "driver-type" {
			return row[1] == "io.containerd.snapshotter.v1", nil
		}
	}
	return false, nil
}
