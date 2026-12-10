// Command bun-manifest-fields writes the fields of a workspace manifest (package.json) that a Bun
// target's commands read of a workspace other than their own, and no other, as one JSON file: what
// `bun install`, Bun's module resolution and its bundler read, and what the dashboard's build
// writes its third-party notices from. A Bun target holds this file of each workspace it installs
// from in place of that manifest, so a change to another field (`scripts`, a note) changes no
// input of a Bun target outside the workspace (bun_manifest_fields of bazel/bun/defs.bzl).
// bun_install in bazel/bun/repositories.bzl writes the root's install_fields.json from the same
// list of fields, which this command's test holds equal, and the test names what reads each field
// it drops.
//
//	bun-manifest-fields <package.json> <out.json> [<package_fields.json of a linked workspace>...]
//
// The fields keep the order of fields whatever the manifest's order, and each value keeps the
// manifest's own bytes, compacted and indented by two spaces, so one manifest gives the same file on
// every machine. The names the given field files hold must be exactly the workspace packages the
// manifest links with a `workspace:` version, or the command writes nothing and fails naming the
// difference: a rule's list of linked workspaces cannot drift from its manifest. Exit 0 on success,
// 1 on any failure, 2 on a command line it does not take.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
)

// fields are what `bun install` reads of a manifest, then what the module resolution and the
// bundler read beside them, then what the dashboard's build reads for its notices
// (scripts/third-party-notices.ts), in the order the output holds them. `catalog` and `catalogs`
// are the root's: they give each `catalog:` version of a workspace its range.
var fields = []string{
	"name",
	"version",
	"workspaces",
	"catalog",
	"catalogs",
	"dependencies",
	"devDependencies",
	"optionalDependencies",
	"peerDependencies",
	"peerDependenciesMeta",
	"bundleDependencies",
	"bundledDependencies",
	"overrides",
	"resolutions",
	"patchedDependencies",
	"trustedDependencies",
	"type",
	"main",
	"module",
	"browser",
	"types",
	"exports",
	"imports",
	"sideEffects",
	"bin",
	"license",
	"licenses",
	"repository",
	"homepage",
}

// linkFields are the fields whose `workspace:` versions link another workspace into this one's
// node_modules.
var linkFields = []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies"}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, "usage: bun-manifest-fields <package.json> <out.json> [<package_fields.json of a linked workspace>...]")
		return 2
	}
	manifestPath, outPath, linked := args[0], args[1], args[2:]
	out, err := fieldFile(manifestPath, linked)
	if err == nil {
		err = os.WriteFile(outPath, out, 0o644)
	}
	if err != nil {
		fmt.Fprintf(stderr, "bun-manifest-fields: %v\n", err)
		return 1
	}
	return 0
}

// fieldFile is the field file of the manifest at manifestPath, once the names the files at linked
// hold are the workspaces it links.
func fieldFile(manifestPath string, linked []string) ([]byte, error) {
	manifest, err := readObject(manifestPath)
	if err != nil {
		return nil, err
	}
	links, err := workspaceLinks(manifestPath, manifest)
	if err != nil {
		return nil, err
	}
	given := map[string]bool{}
	for _, path := range linked {
		name, err := packageName(path)
		if err != nil {
			return nil, err
		}
		given[name] = true
	}
	if err := sameNames(manifestPath, links, given); err != nil {
		return nil, err
	}
	return selectFields(manifest)
}

// readObject is the JSON object of the file at path, each value its raw bytes.
func readObject(path string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, fmt.Errorf("%s is no JSON object: %w", path, err)
	}
	if object == nil {
		return nil, fmt.Errorf("%s is no JSON object: it holds null", path)
	}
	return object, nil
}

// selectFields is the field file of a manifest: its fields of fields, in that order.
func selectFields(manifest map[string]json.RawMessage) ([]byte, error) {
	var compact bytes.Buffer
	compact.WriteByte('{')
	first := true
	for _, field := range fields {
		value, ok := manifest[field]
		if !ok {
			continue
		}
		if !first {
			compact.WriteByte(',')
		}
		first = false
		key, err := json.Marshal(field)
		if err != nil {
			return nil, err
		}
		compact.Write(key)
		compact.WriteByte(':')
		if err := json.Compact(&compact, value); err != nil {
			return nil, fmt.Errorf("field %s: %w", field, err)
		}
	}
	compact.WriteByte('}')
	var out bytes.Buffer
	if err := json.Indent(&out, compact.Bytes(), "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// workspaceLinks is each package the manifest lists with a `workspace:` version in a link field.
func workspaceLinks(manifestPath string, manifest map[string]json.RawMessage) (map[string]bool, error) {
	links := map[string]bool{}
	for _, field := range linkFields {
		raw, ok := manifest[field]
		if !ok {
			continue
		}
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, fmt.Errorf("%s: its %s is no JSON object: %w", manifestPath, field, err)
		}
		for name, value := range entries {
			var version string
			if json.Unmarshal(value, &version) == nil && strings.HasPrefix(version, "workspace:") {
				links[name] = true
			}
		}
	}
	return links, nil
}

// packageName is the name the manifest or field file at path holds.
func packageName(path string) (string, error) {
	object, err := readObject(path)
	if err != nil {
		return "", err
	}
	var name string
	if raw, ok := object["name"]; !ok || json.Unmarshal(raw, &name) != nil || name == "" {
		return "", fmt.Errorf("%s names no package", path)
	}
	return name, nil
}

// sameNames fails naming each workspace the manifest links that given lacks, and each in given it
// does not link.
func sameNames(manifestPath string, links, given map[string]bool) error {
	var missing, extra []string
	for name := range links {
		if !given[name] {
			missing = append(missing, name)
		}
	}
	for name := range given {
		if !links[name] {
			extra = append(extra, name)
		}
	}
	if len(missing) == 0 && len(extra) == 0 {
		return nil
	}
	slices.Sort(missing)
	slices.Sort(extra)
	message := fmt.Sprintf("%s links %s with workspace: versions, and its rule names %s",
		manifestPath, list(links), list(given))
	if len(missing) > 0 {
		message += "; the rule lacks " + strings.Join(missing, ", ")
	}
	if len(extra) > 0 {
		message += "; the manifest does not link " + strings.Join(extra, ", ")
	}
	return errors.New(message + ": the deps of its bun_manifest_fields must be the package_fields of exactly the workspaces it links")
}

func list(names map[string]bool) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(slices.Sorted(maps.Keys(names)), ", ")
}
