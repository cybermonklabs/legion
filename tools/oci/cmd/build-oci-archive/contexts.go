package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	// A line of a Dockerfile's leading parser-directive block: `# <name>=<value>`.
	directiveLine = regexp.MustCompile(`^#\s*([a-zA-Z][a-zA-Z0-9]*)\s*=\s*(.+?)\s*$`)
	digestForm    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// resolveContexts holds the unpacked context in contextDir, the Dockerfile and the named contexts
// to the config c, each relative path of which resolves from execroot, and returns the Dockerfile's
// absolute path and buildx's --build-context values, sorted:
//   - <contextDir>/<dockerfile> is a regular file with the bytes of the declared Dockerfile, so the
//     context tar and the Dockerfile input cannot disagree about the recipe;
//   - the Dockerfile's leading directive block names no syntax: a `# syntax=` makes BuildKit fetch
//     another frontend, which a builder with no network cannot, and which no digest in the key pins;
//   - each named context is a directory; a base's is an OCI image layout whose index.json holds
//     exactly one manifest descriptor, whose digest the value names, as
//     <FROM reference>=oci-layout://<directory>@<digest>. A directory's value is <name>=<directory>.
func resolveContexts(c config, execroot, contextDir string) (string, []string, error) {
	contextDir, err := filepath.Abs(contextDir)
	if err != nil {
		return "", nil, err
	}
	dockerfile := filepath.Join(contextDir, filepath.FromSlash(c.Dockerfile))
	if info, err := os.Lstat(dockerfile); err != nil || !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("the context holds no regular file %s, the Dockerfile the config names", c.Dockerfile)
	}
	inContext, err := fileSHA256(dockerfile)
	if err != nil {
		return "", nil, err
	}
	declared, err := fileSHA256(resolve(execroot, c.DockerfileInput))
	if err != nil {
		return "", nil, fmt.Errorf("the declared Dockerfile %s: %w", c.DockerfileInput, err)
	}
	if inContext != declared {
		return "", nil, fmt.Errorf("the context's %s is not the declared Dockerfile %s: their SHA-256 differ", c.Dockerfile, c.DockerfileInput)
	}
	if err := refuseSyntaxDirective(dockerfile, c.Dockerfile); err != nil {
		return "", nil, err
	}
	var values []string
	for _, named := range c.Contexts {
		dir, err := filepath.Abs(resolve(execroot, named.Path))
		if err != nil {
			return "", nil, err
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return "", nil, fmt.Errorf("the context %s has no directory %s", named.Name, named.Path)
		}
		if named.Kind == kindDir {
			values = append(values, named.Name+"="+dir)
			continue
		}
		// buildx reads oci-layout://<path>[:<tag>][@<digest>], so the path can hold neither.
		if strings.ContainsAny(dir, ":@") {
			return "", nil, fmt.Errorf("the base %s lies in %s, whose path holds a ':' or an '@', which buildx reads in an oci-layout:// context", named.Name, dir)
		}
		digest, err := layoutDigest(dir)
		if err != nil {
			return "", nil, fmt.Errorf("the base %s: %w", named.Name, err)
		}
		values = append(values, named.Name+"=oci-layout://"+dir+"@"+digest)
	}
	slices.Sort(values)
	return dockerfile, values, nil
}

// layoutDigest is the digest of the one manifest descriptor of the OCI image layout in dir.
func layoutDigest(dir string) (string, error) {
	if info, err := os.Stat(filepath.Join(dir, "oci-layout")); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s holds no oci-layout, so it is no OCI image layout", dir)
	}
	data, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		return "", fmt.Errorf("%s holds no index.json, so it is no OCI image layout", dir)
	}
	var index struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return "", fmt.Errorf("%s/index.json is no image index: %w", dir, err)
	}
	if len(index.Manifests) != 1 {
		return "", fmt.Errorf("%s/index.json names %d manifests, and a base's layout names exactly one", dir, len(index.Manifests))
	}
	digest := index.Manifests[0].Digest
	if !digestForm.MatchString(digest) {
		return "", fmt.Errorf("%s/index.json names the manifest %q, which is no sha256 digest", dir, digest)
	}
	return digest, nil
}

// refuseSyntaxDirective fails when the leading parser-directive block of the Dockerfile at path
// names syntax. BuildKit reads directives until the first line that is no directive it knows
// (syntax, escape, check): any other comment, an empty line or an instruction ends the block.
func refuseSyntaxDirective(path, name string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first {
			line = strings.TrimPrefix(line, "\ufeff")
			first = false
		}
		match := directiveLine.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			break
		}
		switch strings.ToLower(match[1]) {
		case "syntax":
			return fmt.Errorf("the Dockerfile %s names the frontend %q in a syntax directive, which a builder with no network cannot fetch; remove the directive, so BuildKit builds with the frontend its pinned image holds", name, match[2])
		case "escape", "check":
		default:
			return scanner.Err()
		}
	}
	return scanner.Err()
}

// buildArgFileValue is the text of a build_arg_files file without one trailing newline. A value
// with an inner newline or a NUL is no build argument buildx passes whole.
func buildArgFileValue(name, path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("the build argument file of %s: %w", name, err)
	}
	value := bytes.TrimSuffix(data, []byte("\n"))
	if bytes.ContainsAny(value, "\n\x00") {
		return "", fmt.Errorf("the build argument file of %s, %s, holds a newline before its end or a NUL", name, path)
	}
	return string(value), nil
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
