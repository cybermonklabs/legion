package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/oci/internal/ocilayout"
)

// build is the build subcommand (the package doc says what it holds the inputs to). Its working
// directory is the execroot, from which each path of the config resolves.
func build(ctx context.Context, o buildOptions, log io.Writer) error {
	// An output of an earlier run never stands beside this run's failure.
	for _, path := range []string{o.out, o.metadata} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	c, err := parseConfig(o.config)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.DeadlineSeconds)*time.Second)
	defer cancel()
	err = buildWithin(ctx, c, o, log)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("the build passed its deadline of %d seconds (deadline_seconds), and was stopped: %w", c.DeadlineSeconds, err)
	}
	return err
}

func buildWithin(ctx context.Context, c config, o buildOptions, log io.Writer) error {
	execroot, err := os.Getwd()
	if err != nil {
		return err
	}
	// The build writes beside --out, so that the archive moves into place by a rename.
	work, err := os.MkdirTemp(filepath.Dir(o.out), ".build-oci-archive-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	contextDir := filepath.Join(work, "context")
	if err := unpackContext(resolve(execroot, c.ContextTar), contextDir); err != nil {
		return err
	}
	dockerfile, buildContexts, err := resolveContexts(c, execroot, contextDir)
	if err != nil {
		return err
	}
	buildArgs := maps.Clone(c.BuildArgs)
	if buildArgs == nil {
		buildArgs = map[string]string{}
	}
	for name, path := range c.BuildArgFiles {
		if buildArgs[name], err = buildArgFileValue(name, resolve(execroot, path)); err != nil {
			return err
		}
	}

	d, err := findDocker(work, log)
	if err != nil {
		return err
	}
	defer d.close()
	id, err := d.builderImageID(ctx, c.BuilderImage)
	if err != nil {
		return err
	}
	builder, remove, err := d.createBuilder(ctx, c.BuilderImage)
	if err != nil {
		return err
	}
	defer remove()
	if err := d.checkBuilder(ctx, builder, c.BuilderImage, id); err != nil {
		return err
	}

	archive := filepath.Join(work, "archive.tar")
	args := []string{
		"buildx", "build", "--builder", builder, "--network=none", "--file", dockerfile,
		"--platform", c.Platform, "--provenance=false", "--sbom=false",
		"--build-arg", "SOURCE_DATE_EPOCH=" + c.SourceDateEpoch,
	}
	for _, name := range slices.Sorted(maps.Keys(buildArgs)) {
		args = append(args, "--build-arg", name+"="+buildArgs[name])
	}
	for _, value := range buildContexts {
		args = append(args, "--build-context", value)
	}
	args = append(args, "--output", "type=oci,dest="+archive+",rewrite-timestamp=true", contextDir)
	if err := d.run(ctx, args...); err != nil {
		return fmt.Errorf("docker buildx build: %w", err)
	}

	image, err := ocilayout.Read(archive)
	if err != nil {
		return fmt.Errorf("the built archive: %w", err)
	}
	if !samePlatform(image, c.Platform) {
		return fmt.Errorf("the built image is for %s, and the config asks for %s", image.Platform(), c.Platform)
	}
	metadata, err := json.MarshalIndent(map[string]string{
		"archive_sha256":  image.ArchiveSHA256,
		"buildkit_image":  c.BuilderImage,
		"config_digest":   image.Config.Digest,
		"manifest_digest": image.Manifest.Digest,
		"platform":        c.Platform,
	}, "", "  ")
	if err != nil {
		return err
	}
	written := filepath.Join(work, "metadata.json")
	if err := os.WriteFile(written, append(metadata, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(archive, o.out); err != nil {
		return err
	}
	if err := os.Rename(written, o.metadata); err != nil {
		return errors.Join(err, os.Remove(o.out))
	}
	return nil
}

// samePlatform says whether the image's config names the platform asked for: its os and its
// architecture, and its variant where the platform names one (BuildKit writes arm64's v8 unasked).
func samePlatform(image ocilayout.Image, platform string) bool {
	parts := strings.Split(platform, "/")
	if len(parts) < 2 || image.OS != parts[0] || image.Architecture != parts[1] {
		return false
	}
	return len(parts) == 2 || image.Variant == parts[2]
}
