package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/oci/internal/ocilayout"
	"github.com/sjawhar/legion/tools/oci/internal/process"
)

// build runs every check, the build and the checks of its result, and then writes the archive
// and the metadata (the package doc says which).
func build(ctx context.Context, o options, log io.Writer) error {
	// An output of an earlier run never stands beside this run's failure.
	for _, path := range []string{o.out, o.metadata} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	// The checkout is where the declared marker links to, as bazel/sh/checkout.sh finds it.
	marker, err := filepath.EvalSymlinks(o.checkoutMarker)
	if err != nil {
		return fmt.Errorf("find the checkout: %w", err)
	}
	checkout := filepath.Dir(marker)
	if info, err := os.Stat(filepath.Join(checkout, o.dockerfile)); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("the checkout %s holds no file %s", checkout, o.dockerfile)
	}
	if info, err := os.Stat(filepath.Join(checkout, o.context)); err != nil || !info.IsDir() {
		return fmt.Errorf("the checkout %s holds no directory %s", checkout, o.context)
	}
	id, err := readIdentity(o.identity)
	if err != nil {
		return err
	}
	b, err := readBuilderConfig(o.builderConfig)
	if err != nil {
		return err
	}
	inputs, err := inputsSHA256(o.inputs)
	if err != nil {
		return err
	}
	var baseLayout string
	var base ocilayout.Image
	if o.baseArchive != "" {
		baseLayout, err = os.MkdirTemp("", "build-oci-archive-base-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(baseLayout)
		if baseLayout, err = filepath.Abs(baseLayout); err != nil {
			return err
		}
		// buildx reads oci-layout://<path>[:<tag>][@<digest>], so the path can hold neither.
		if strings.ContainsAny(baseLayout, ":@") {
			return fmt.Errorf("the temporary directory %s holds a ':' or an '@', which buildx reads in an oci-layout:// context", baseLayout)
		}
		if base, err = readBase(o, id, baseLayout); err != nil {
			return err
		}
	}
	if err := requireMeasured(ctx, checkout, o.runtimeids, b, id); err != nil {
		return err
	}
	builder, err := inspectBuilder(ctx, checkout, b)
	if err != nil {
		return err
	}
	buildx, err := buildxVersion(ctx, checkout, b)
	if err != nil {
		return err
	}
	server, err := dockerServerVersion(ctx, checkout, b)
	if err != nil {
		return err
	}

	// The build writes beside --out, so that the archive moves into place by a rename.
	work, err := os.MkdirTemp(filepath.Dir(o.out), ".build-oci-archive-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	archive := filepath.Join(work, "archive.tar")
	args := []string{
		"buildx", "build", "--builder", b.name, "--file", o.dockerfile, "--provenance=false", "--sbom=false",
		"--build-arg", "SOURCE_DATE_EPOCH=" + id["SOURCE_DATE_EPOCH"], "--build-arg", "DISPATCH_BUILD=" + id["DISPATCH_BUILD"],
	}
	for _, arg := range o.buildArgs {
		args = append(args, "--build-arg", arg)
	}
	if o.baseArchive != "" {
		args = append(args, "--build-arg", "BASE="+o.baseName,
			"--build-context", o.baseName+"=oci-layout://"+baseLayout+"@"+base.Manifest.Digest)
	}
	args = append(args, "--output", "type=oci,dest="+archive+",rewrite-timestamp=true", o.context)
	if err := process.Run(ctx, checkout, b.env("BUILDX_METADATA_PROVENANCE=disabled"), log, b.docker, args...); err != nil {
		return fmt.Errorf("docker buildx build: %w", err)
	}
	image, err := ocilayout.Read(archive)
	if err != nil {
		return fmt.Errorf("the built archive: %w", err)
	}
	if o.baseArchive != "" {
		n := len(base.DiffIDs)
		if len(image.DiffIDs) < n || !slices.Equal(image.DiffIDs[:n], base.DiffIDs) {
			return fmt.Errorf("the built image's layers do not begin with the layers of the base %s, so the build did not take its base from the local layout: the built diff_ids are %v, the base's %v", o.baseName, image.DiffIDs, base.DiffIDs)
		}
	}

	metadata, err := json.MarshalIndent(map[string]string{
		"builder_image":         builder.image,
		"buildkit_version":      builder.buildkit,
		"buildx_version":        buildx,
		"docker_server_version": server,
		"SOURCE_DATE_EPOCH":     id["SOURCE_DATE_EPOCH"],
		"DISPATCH_BUILD":        id["DISPATCH_BUILD"],
		"inputs_sha256":         inputs,
		"archive_sha256":        image.ArchiveSHA256,
		"manifest_digest":       image.Manifest.Digest,
		"config_digest":         image.Config.Digest,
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

// readBase holds the base's metadata to this build and extracts the base archive into layout,
// verifying it, and returns its image.
func readBase(o options, id identity, layout string) (ocilayout.Image, error) {
	data, err := os.ReadFile(o.baseMetadata)
	if err != nil {
		return ocilayout.Image{}, fmt.Errorf("the base metadata: %w", err)
	}
	metadata, err := stringObject(data)
	if err != nil {
		return ocilayout.Image{}, fmt.Errorf("the base metadata %s %w", o.baseMetadata, err)
	}
	for _, key := range []string{"SOURCE_DATE_EPOCH", "DISPATCH_BUILD"} {
		if metadata[key] != id[key] {
			return ocilayout.Image{}, fmt.Errorf("the base metadata %s names another %s than identity.json", o.baseMetadata, key)
		}
	}
	image, err := ocilayout.Extract(o.baseArchive, layout)
	if err != nil {
		return ocilayout.Image{}, fmt.Errorf("the base archive: %w", err)
	}
	if metadata["archive_sha256"] != image.ArchiveSHA256 {
		return ocilayout.Image{}, fmt.Errorf("the base metadata %s names another archive_sha256 than the SHA-256 of the base archive %s", o.baseMetadata, o.baseArchive)
	}
	return image, nil
}

// inputsSHA256 hashes sorted "<name> <file-sha256>\n" lines for the JSON array in list.
// Actual paths resolve from the initial action working directory, which this process never changes.
// Actual paths do not enter the hash, so source, generated, external and executable inputs can move.
func inputsSHA256(list string) (string, error) {
	data, err := os.ReadFile(list)
	if err != nil {
		return "", fmt.Errorf("read the inputs: %w", err)
	}
	var inputs []json.RawMessage
	if err := json.Unmarshal(data, &inputs); err != nil {
		return "", fmt.Errorf("the inputs %s are no JSON array of name and path objects: %w", list, err)
	}
	if len(inputs) == 0 {
		return "", fmt.Errorf("the inputs %s name no file", list)
	}
	seen := make(map[string]bool, len(inputs))
	lines := make([]string, 0, len(inputs))
	for i, input := range inputs {
		fields, err := stringObject(input)
		if err != nil {
			return "", fmt.Errorf("entry %d of the inputs %s %w", i+1, list, err)
		}
		name, path := fields["name"], fields["path"]
		if len(fields) != 2 {
			return "", fmt.Errorf("entry %d of the inputs %s must hold only name and path", i+1, list)
		}
		if name == "." || !filepath.IsLocal(name) || filepath.Clean(name) != name || strings.ContainsAny(name, "\n\t\x00") {
			return "", fmt.Errorf("entry %d of the inputs %s, %q, is no clean relative logical name without newline, tab or NUL", i+1, list, name)
		}
		if seen[name] {
			return "", fmt.Errorf("the inputs %s name %s twice", list, name)
		}
		seen[name] = true
		if path == "" {
			return "", fmt.Errorf("the input %s has an empty path", name)
		}
		// Refuse non-regular files before opening: opening a named pipe could otherwise block.
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("the input %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("the input %s is no regular file", name)
		}
		sum, err := fileSHA256(path)
		if err != nil {
			return "", fmt.Errorf("the input %s: %w", name, err)
		}
		lines = append(lines, name+" "+sum+"\n")
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "")))
	return hex.EncodeToString(sum[:]), nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("is no regular file")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
