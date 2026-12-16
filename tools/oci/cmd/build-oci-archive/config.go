package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// Kinds of a named context: a base image, which a FROM names, as an OCI image layout; and a
// directory of files a COPY --from or a RUN --mount reads.
const (
	kindOCILayout = "oci-layout"
	kindDir       = "dir"
)

var (
	// A key of oci_archive's bases: the full FROM reference it stands for (bazel/oci/defs.bzl).
	fromReference = regexp.MustCompile(`^ghcr\.io/cybermonklabs/legion/ci@sha256:[0-9a-f]{64}$`)
	// A key of oci_archive's contexts.
	contextName  = regexp.MustCompile(`^(debs|fetch|gomod|npm|bun|pip|src)-[a-z0-9]+(-[a-z0-9]+)*$`)
	buildArgName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	platformForm = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9_]+(/[a-z0-9]+)?$`)
	epochForm    = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
)

// reservedBuildArgs are the build arguments the config may not give: the program gives
// SOURCE_DATE_EPOCH from source_date_epoch, and BUILDKIT_SYNTAX would make BuildKit fetch another
// frontend.
var reservedBuildArgs = map[string]string{
	"SOURCE_DATE_EPOCH": "source_date_epoch gives it",
	"BUILDKIT_SYNTAX":   "it names a frontend BuildKit would fetch",
}

// namedContext is one entry of the config's contexts: a base (kind oci-layout), named by its FROM
// reference, or a directory (kind dir), named by its context name. path is the assembled directory.
type namedContext struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// config is <name>.buildx.json, which oci_archive writes. Every path is an exec path, relative to
// the execroot, which the action's working directory is.
type config struct {
	ContextTar      string            `json:"context_tar"`
	Dockerfile      string            `json:"dockerfile"`
	DockerfileInput string            `json:"dockerfile_input"`
	Contexts        []namedContext    `json:"contexts"`
	BuildArgs       map[string]string `json:"build_args"`
	BuildArgFiles   map[string]string `json:"build_arg_files"`
	Platform        string            `json:"platform"`
	SourceDateEpoch string            `json:"source_date_epoch"`
	BuilderImage    string            `json:"builder_image"`
	DeadlineSeconds int               `json:"deadline_seconds"`
}

// parseConfig reads the config at path and holds each field to its form.
func parseConfig(path string) (config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return config{}, fmt.Errorf("read the config: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var c config
	if err := decoder.Decode(&c); err != nil {
		return config{}, fmt.Errorf("the config %s: %w", path, err)
	}
	if decoder.More() {
		return config{}, fmt.Errorf("the config %s holds more than one JSON value", path)
	}
	if err := c.check(); err != nil {
		return config{}, fmt.Errorf("the config %s: %w", path, err)
	}
	return c, nil
}

func (c config) check() error {
	for _, field := range []struct{ name, value string }{
		{"context_tar", c.ContextTar}, {"dockerfile_input", c.DockerfileInput},
	} {
		if field.value == "" {
			return fmt.Errorf("%s is empty", field.name)
		}
	}
	if c.Dockerfile == "" || !filepath.IsLocal(c.Dockerfile) || filepath.Clean(c.Dockerfile) != c.Dockerfile {
		return fmt.Errorf("dockerfile %q is no clean path inside the context", c.Dockerfile)
	}
	seen := map[string]bool{}
	for _, named := range c.Contexts {
		switch named.Kind {
		case kindOCILayout:
			if !fromReference.MatchString(named.Name) {
				return fmt.Errorf("the base %q is no FROM reference ghcr.io/cybermonklabs/legion/ci@sha256:<64 hex>", named.Name)
			}
		case kindDir:
			if !contextName.MatchString(named.Name) {
				return fmt.Errorf("the context %q is no context name (debs, fetch, gomod, npm, bun, pip or src, then '-' and lower-case words)", named.Name)
			}
		default:
			return fmt.Errorf("the context %q is of kind %q, neither %s nor %s", named.Name, named.Kind, kindOCILayout, kindDir)
		}
		if named.Path == "" {
			return fmt.Errorf("the context %s has no path", named.Name)
		}
		if seen[named.Name] {
			return fmt.Errorf("the context %s is named twice", named.Name)
		}
		seen[named.Name] = true
	}
	for name := range c.BuildArgs {
		if err := checkBuildArgName(name); err != nil {
			return err
		}
	}
	for name, path := range c.BuildArgFiles {
		if err := checkBuildArgName(name); err != nil {
			return err
		}
		if _, ok := c.BuildArgs[name]; ok {
			return fmt.Errorf("the build argument %s is given by build_args and by build_arg_files", name)
		}
		if path == "" {
			return fmt.Errorf("the build argument file of %s has no path", name)
		}
	}
	switch {
	case !platformForm.MatchString(c.Platform):
		return fmt.Errorf("platform %q is no <os>/<architecture>[/<variant>]", c.Platform)
	case !epochForm.MatchString(c.SourceDateEpoch):
		return fmt.Errorf("source_date_epoch %q is no whole number of seconds", c.SourceDateEpoch)
	case !pinnedImage.MatchString(c.BuilderImage):
		return fmt.Errorf("builder_image %q is no image reference pinned by @sha256", c.BuilderImage)
	case c.DeadlineSeconds <= 0:
		return fmt.Errorf("deadline_seconds %d is not above 0", c.DeadlineSeconds)
	}
	return nil
}

func checkBuildArgName(name string) error {
	if !buildArgName.MatchString(name) {
		return fmt.Errorf("the build argument %q is no NAME", name)
	}
	if why, ok := reservedBuildArgs[name]; ok {
		return fmt.Errorf("the build argument %s is not the config's to give: %s", name, why)
	}
	return nil
}

// resolve is path from base, unless it is absolute.
func resolve(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}
