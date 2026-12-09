package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/bazelci/pins"
	"gopkg.in/yaml.v3"
)

func collect(args []string) (err error) {
	flags := flag.NewFlagSet("collect", flag.ContinueOnError)
	headRef := flags.String("head", "", "Committed source revision H")
	baseRef := flags.String("base", "", "Census comparison revision B")
	noBase := flags.Bool("no-base", false, "Record an absent census comparison")
	shellRef := flags.String("shellcheck-base", "", "ShellCheck comparison revision S")
	event := flags.String("event", "", "local, pull_request, merge_group, workflow_dispatch, schedule or workflow_call")
	out := flags.String("out", "", "Invocation-owned absolute output directory")
	helper := flags.String("mode-helper", "", "Declared dispatch-modules-mode.sh (defaults to the Bazel runfile)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" || !filepath.IsAbs(*out) || filepath.Clean(*out) != *out || *out == string(filepath.Separator) {
		return errors.New("--out must name an invocation-owned absolute directory")
	}
	// Invalidate only an output this producer owns, including on invalid recollection.
	if info, statErr := os.Lstat(*out); statErr == nil {
		marker, readErr := os.ReadFile(filepath.Join(*out, ".lint-inputs-owner"))
		markerInfo, markerErr := os.Lstat(filepath.Join(*out, ".lint-inputs-owner"))
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || readErr != nil || markerErr != nil || !markerInfo.Mode().IsRegular() || string(marker) != owner {
			return fmt.Errorf("refuse to replace unowned directory %s", *out)
		}
		if err := os.RemoveAll(*out); err != nil {
			return err
		}
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	if flags.NArg() != 0 || *headRef == "" || (*baseRef == "") == !*noBase {
		return errors.New("collect requires --head and exactly one of --base and --no-base")
	}
	switch *event {
	case "local":
		if *shellRef != "" {
			return errors.New("event local fixes ShellCheck S=B. Do not supply --shellcheck-base")
		}
	case "pull_request", "merge_group":
		if *noBase || *shellRef == "" {
			return fmt.Errorf("event %s requires --base B and --shellcheck-base S", *event)
		}
	case "workflow_dispatch", "schedule", "workflow_call":
	default:
		return fmt.Errorf("unsupported explicit event %q", *event)
	}
	scratch, err := os.MkdirTemp("", "lint-inputs-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	g, gitVersion, err := newGitReader(scratch)
	if err != nil {
		return err
	}
	head, err := resolveSource(g, *headRef, "head H")
	if err != nil {
		return err
	}
	base, shellBase := "", ""
	if !*noBase {
		base, err = resolveSource(g, *baseRef, "census B")
		if err != nil {
			return err
		}
	}
	if *event == "local" {
		shellBase = base
	} else if *shellRef != "" {
		shellBase, err = resolveSource(g, *shellRef, "ShellCheck S")
		if err != nil {
			return err
		}
	}
	if *event == "merge_group" && base != shellBase {
		return errors.New("merge_group requires B=S, the main ancestor under the whole group")
	}
	if _, err := g.run(nil, "update-ref", "--no-deref", "HEAD", head); err != nil {
		return err
	}
	if _, err := g.run(nil, "read-tree", head); err != nil {
		return err
	}
	headEntries, err := g.entries(head)
	if err != nil {
		return err
	}
	blobs, err := g.blobs()
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, blobs.close())
		if err != nil {
			_ = os.RemoveAll(*out)
		}
	}()
	if err := os.MkdirAll(filepath.Dir(*out), 0755); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(*out), ".lint-inputs-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	m := manifest{Schema: schema, Files: []inputFile{}}
	addJSON := func(path string, value any, purposes ...string) error {
		if err := writeJSON(filepath.Join(stage, path), value); err != nil {
			return err
		}
		m.Files = append(m.Files, inputFile{Path: path, Purposes: purposes})
		return nil
	}
	byPath := make(map[string]entry, len(headEntries))
	written := make(map[string]bool)
	for i := range headEntries {
		e := &headEntries[i]
		e.File = "sources/blobs/" + e.Blob
		if !written[e.Blob] {
			if err := blobs.write(e.Blob, filepath.Join(stage, e.File)); err != nil {
				return fmt.Errorf("H path %q: %w", e.Path, err)
			}
			m.Files = append(m.Files, inputFile{Path: e.File, Purposes: []string{"sources"}})
			written[e.Blob] = true
		}
		if e.Mode == "120000" {
			data, err := os.ReadFile(filepath.Join(stage, e.File))
			if err != nil {
				return err
			}
			if !utf8.Valid(data) || len(data) == 0 {
				return fmt.Errorf("%q: invalid symlink identity", e.Path)
			}
			link := string(data)
			e.Link = &link
		}
		byPath[e.Path] = *e
	}
	imported := map[string]bool{}
	importBlob := func(path, oid, purpose string) error {
		if imported[path] {
			return nil
		}
		destination := filepath.Join(stage, path)
		if written[oid] {
			if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
				return err
			}
			if err := os.Link(filepath.Join(stage, "sources/blobs", oid), destination); err != nil {
				return err
			}
		} else {
			if err := blobs.write(oid, destination); err != nil {
				return err
			}
		}
		imported[path] = true
		m.Files = append(m.Files, inputFile{Path: path, Purposes: []string{purpose}})
		return nil
	}
	readAt := func(commit, path string, optional bool) ([]byte, error) {
		entries := headEntries
		if commit != head {
			var err error
			entries, err = g.entries(commit)
			if err != nil {
				return nil, err
			}
		}
		for _, e := range entries {
			if e.Path == path {
				return blobs.read(e.Blob)
			}
		}
		if optional {
			return nil, nil
		}
		return nil, fmt.Errorf("required object %s:%s is absent", commit, path)
	}
	paths, err := g.run(nil, "ls-files", "-z")
	if err != nil {
		return err
	}
	names, err := nulRecords(paths, "ls-files -z")
	if err != nil || len(names) != len(headEntries) {
		return fmt.Errorf("incomplete tracked inventory: %v", err)
	}
	for _, name := range names {
		if _, exists := byPath[name]; !exists {
			return fmt.Errorf("ls-files returned uncommitted name %q", name)
		}
	}
	attrs, err := g.run(paths, "check-attr", "--cached", "-z", "--stdin", "quality-class")
	if err != nil {
		return err
	}
	values, err := attributeValues(names, attrs)
	if err != nil {
		return err
	}
	rootAttrs, err := readAt(head, ".gitattributes", false)
	if err != nil {
		return err
	}
	fallback := base
	if fallback == "" {
		fallback = head
	}
	baseAttrs, err := readAt(fallback, ".gitattributes", false)
	if err != nil {
		return err
	}
	census := censusInput{Schema: schema, Comparison: compared(base), Paths: string(paths), Attrs: string(attrs), Attributes: string(rootAttrs), BaseAttributes: string(baseAttrs), BaseRef: fallback, Identities: []entry{}}
	for _, e := range headEntries {
		if strings.HasSuffix(e.Path, "/.gitattributes") {
			census.Nested += e.Path + "\x00"
		}
		census.Identities = append(census.Identities, entry{Path: e.Path, Mode: e.Mode, Link: e.Link})
	}
	architecture, err := readAt(head, "ARCHITECTURE.md", true)
	if err != nil {
		return err
	}
	// The policy parses and validates this table. Do not duplicate its class parser.
	if architecture != nil {
		table := string(architecture)
		census.ClassTable = &table
	}
	if err := addJSON("census.json", census, "census"); err != nil {
		return err
	}
	shell, err := collectShell(g, blobs, head, shellBase, *event, headEntries, values, readAt)
	if err != nil {
		return err
	}
	for i := range shell.Selected {
		e := &shell.Selected[i]
		e.File = "shellcheck/blobs/" + e.Blob
		if err := importBlob(e.File, e.Blob, "shellcheck"); err != nil {
			return err
		}
		if e.Link != nil {
			target := *e
			seen := map[string]bool{}
			for target.Link != nil {
				if seen[target.Path] {
					return fmt.Errorf("cyclic committed symlink %q", e.Path)
				}
				seen[target.Path] = true
				e.LinkChain = append(e.LinkChain, entry{Path: target.Path, Mode: target.Mode, Blob: target.Blob, Link: target.Link})
				path := filepath.ToSlash(filepath.Clean(filepath.Join(filepath.Dir(target.Path), *target.Link)))
				if filepath.IsAbs(*target.Link) || strings.HasPrefix(path, "../") {
					return fmt.Errorf("shell symlink %q leaves the committed tree", e.Path)
				}
				var exists bool
				target, exists = byPath[path]
				if !exists {
					return fmt.Errorf("shell symlink %q has no committed target %q", e.Path, path)
				}
			}
			e.ContentFile = "shellcheck/blobs/" + target.Blob
			if err := importBlob(e.ContentFile, target.Blob, "shellcheck"); err != nil {
				return err
			}
		}
	}
	// Definitions have stable encoded paths and explicit absence in shellcheck.json.
	for i := range shell.Definitions {
		e := &shell.Definitions[i]
		if e.Blob == "" {
			continue
		}
		e.File = "shellcheck/definitions/" + digest([]byte(e.Path))
		if err := importBlob(e.File, e.Blob, "shellcheck"); err != nil {
			return err
		}
	}
	if err := addJSON("shellcheck.json", shell, "shellcheck"); err != nil {
		return err
	}
	boundary, err := collectBoundary(g, head, *event, *helper, byPath)
	if err != nil {
		return err
	}
	for i := range boundary.ParentFacts {
		e := &boundary.ParentFacts[i]
		e.File = "boundary/blobs/" + e.Blob
		if err := importBlob(e.File, e.Blob, "boundary"); err != nil {
			return err
		}
	}
	if err := addJSON("boundary.json", boundary, "boundary"); err != nil {
		return err
	}
	if err := addJSON("sources.json", map[string]any{"schema": schema, "head": head, "comparison": compared(base), "files": headEntries}, "sources"); err != nil {
		return err
	}
	gitDigest, err := fileDigest(g.program)
	if err != nil {
		return err
	}
	if err := addJSON("provenance.json", map[string]any{
		"schema": schema, "head": head, "event": *event, "comparison": compared(base),
		"shellcheck_comparison": compared(shellBase), "boundary_comparison": boundary.Comparison,
		"git": map[string]string{"version": gitVersion, "sha256": gitDigest},
	}, "provenance"); err != nil {
		return err
	}
	// Deduplicate paths when two selected files share one committed blob.
	slices.SortFunc(m.Files, func(a, b inputFile) int { return strings.Compare(a.Path, b.Path) })
	m.Files = slices.CompactFunc(m.Files, func(a, b inputFile) bool { return a.Path == b.Path })
	if err := writeJSON(filepath.Join(stage, "inputs.json"), m); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(stage, ".lint-inputs-owner"), []byte(owner), 0600); err != nil {
		return err
	}
	return os.Rename(stage, *out)
}

func attributeValues(names []string, raw []byte) (map[string]string, error) {
	fields, err := nulRecords(raw, "check-attr --cached -z --stdin quality-class")
	if err != nil {
		return nil, err
	}
	if len(fields) != len(names)*3 {
		return nil, errors.New("check-attr: incomplete NUL triples")
	}
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		if wanted[name] {
			return nil, fmt.Errorf("ls-files: duplicate path %q", name)
		}
		wanted[name] = true
	}
	values := make(map[string]string, len(names))
	for i := 0; i < len(fields); i += 3 {
		_, duplicate := values[fields[i]]
		if !wanted[fields[i]] || duplicate || fields[i+1] != "quality-class" {
			return nil, fmt.Errorf("check-attr: invalid or duplicate tuple for %q", fields[i])
		}
		values[fields[i]] = fields[i+2]
	}
	return values, nil
}

func shellDefinition(path string) bool {
	switch path {
	case ".gitattributes", ".github/scripts/check-shellcheck.sh", ".github/scripts/BUILD.bazel", "bazel/quality/defs.bzl", "bazel/quality/repositories.bzl", "bazel/tools/defs.bzl", "bazel/tools/repositories.bzl", ".github/workflows/ci.yaml", ".github/workflows/ci-job-lint.yaml", ".github/ci/configurations.json":
		return true
	}
	return strings.HasPrefix(path, "tools/bazelci/cmd/lint-inputs/")
}

func shellPins(data []byte) (map[string]map[string]string, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("invalid tool manifest: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("tool manifest must contain one YAML document")
	}
	selected := map[string]map[string]string{}
	for _, row := range pins.ParseRows(string(data)) {
		if !strings.HasPrefix(row.Name, "shellcheck") {
			continue
		}
		if _, duplicate := selected[row.Name]; duplicate || row.Fields["version"] == "" || row.Fields["digest"] == "" || (row.Fields["url"] == "" && row.Fields["primary"] == "") {
			return nil, fmt.Errorf("malformed or duplicate ShellCheck pin record %q", row.Name)
		}
		selected[row.Name] = row.Fields
	}
	if len(selected) == 0 {
		return nil, errors.New("manifest has no ShellCheck pin records")
	}
	return selected, nil
}

func collectShell(g *gitReader, blobs *blobReader, head, base, event string, entries []entry, values map[string]string, readAt func(string, string, bool) ([]byte, error)) (shellInput, error) {
	s := shellInput{Schema: schema, Head: head, Comparison: compared(base), Event: event, Scope: "changed", Membership: []string{}, Selected: []entry{}, SweepReason: []string{}, BaseAttributes: map[string]string{}, Definitions: []entry{}}
	manifest, err := readAt(head, ".github/ci-tools.yaml", false)
	if err != nil {
		return s, err
	}
	s.PinRecords, err = shellPins(manifest)
	if err != nil {
		return s, err
	}
	changed := map[string]bool{}
	if base != "" {
		baseEntries, err := g.entries(base)
		if err != nil {
			return s, err
		}
		for _, e := range baseEntries {
			if e.Path == ".gitattributes" || strings.HasSuffix(e.Path, "/.gitattributes") {
				data, err := blobs.read(e.Blob)
				if err != nil {
					return s, fmt.Errorf("ShellCheck S attributes %q: %w", e.Path, err)
				}
				s.BaseAttributes[e.Path] = string(data)
			}
		}
		data, err := g.run(nil, "diff", "--name-only", "--no-renames", "--diff-filter=d", "-z", base, head, "--")
		if err != nil {
			return s, err
		}
		names, err := nulRecords(data, "diff S..H")
		if err != nil {
			return s, err
		}
		for _, name := range names {
			changed[name] = true
			if shellDefinition(name) {
				s.SweepReason = append(s.SweepReason, name)
			}
		}
		// Deleted definitions also change the runner's effective configuration.
		deleted, err := g.run(nil, "diff", "--name-only", "--no-renames", "--diff-filter=D", "-z", base, head, "--")
		if err != nil {
			return s, err
		}
		names, err = nulRecords(deleted, "deleted definitions S..H")
		if err != nil {
			return s, err
		}
		for _, name := range names {
			if shellDefinition(name) {
				s.SweepReason = append(s.SweepReason, name)
			}
		}
		oldManifest, err := readAt(base, ".github/ci-tools.yaml", true)
		if err != nil {
			return s, err
		}
		s.BasePinRecords, err = shellPins(oldManifest)
		if err != nil || !reflect.DeepEqual(s.PinRecords, s.BasePinRecords) {
			s.SweepReason = append(s.SweepReason, "ShellCheck pin records")
		}
	}
	if event == "schedule" || event == "workflow_dispatch" {
		s.SweepReason = append(s.SweepReason, event)
	}
	if len(s.SweepReason) > 0 {
		s.Scope = "full"
	}
	// Explicit no-base on a changed-scope event is not a preparation error or a sweep.
	for _, e := range entries {
		if values[e.Path] == "shell" {
			s.Membership = append(s.Membership, e.Path)
			if s.Scope == "full" || changed[e.Path] {
				s.Selected = append(s.Selected, e)
			}
		}
		if shellDefinition(e.Path) {
			s.Definitions = append(s.Definitions, e)
		}
	}
	for _, path := range []string{".gitattributes", ".github/scripts/check-shellcheck.sh", ".github/scripts/BUILD.bazel", "bazel/quality/defs.bzl", "bazel/quality/repositories.bzl", "bazel/tools/defs.bzl", "bazel/tools/repositories.bzl", ".github/workflows/ci.yaml", ".github/workflows/ci-job-lint.yaml", ".github/ci/configurations.json"} {
		if !slices.ContainsFunc(s.Definitions, func(e entry) bool { return e.Path == path }) {
			s.Definitions = append(s.Definitions, entry{Path: path})
		}
	}
	return s, nil
}

func collectBoundary(g *gitReader, head, event, helper string, entries map[string]entry) (boundaryInput, error) {
	b := boundaryInput{Schema: schema, Comparison: compared(""), Event: event, Head: head, ChangedOutputs: []string{}, AddedManifests: []string{}, ParentFacts: []entry{}}
	if event == "pull_request" {
		// Required objects are checked before the helper can take its fetch path.
		parent, err := g.resolve(head+"^1", "boundary P")
		if err != nil {
			return b, err
		}
		parentEntries, err := g.entries(parent)
		if err != nil {
			return b, err
		}
		for _, e := range parentEntries {
			if e.Path == "packages/envoy/.golangci-boundaries.yml" || e.Path == "packages/envoy/internal/dispatch/tables/lint-packages.txt" || strings.HasPrefix(e.Path, "tools/moves/registry/") && strings.HasSuffix(e.Path, "/manifest.json") {
				if _, err := g.run(nil, "cat-file", "-e", e.Blob); err != nil {
					return b, fmt.Errorf("boundary P blob %s (%q): %w", e.Blob, e.Path, err)
				}
				b.ParentFacts = append(b.ParentFacts, e)
			}
		}
		b.Parent, b.Comparison = &parent, compared(parent)
		data, err := g.run(nil, "diff", "--name-only", "--no-renames", "-z", parent, head, "--", "packages/envoy/.golangci-boundaries.yml", "packages/envoy/internal/dispatch/tables/lint-packages.txt")
		if err != nil {
			return b, err
		}
		b.ChangedOutputs, err = nulRecords(data, "boundary output diff")
		if err != nil {
			return b, err
		}
		data, err = g.run(nil, "diff", "--name-only", "--no-renames", "--diff-filter=A", "-z", parent, head, "--", ":(glob)tools/moves/registry/*/manifest.json")
		if err != nil {
			return b, err
		}
		b.AddedManifests, err = nulRecords(data, "boundary move diff")
		if err != nil {
			return b, err
		}
		_, b.RegistryTest = entries["tools/moves/registry/registry_test.go"]
	}
	if helper == "" {
		helper = runfile("_main/.github/scripts/dispatch-modules-mode.sh")
	}
	helper, err := filepath.Abs(helper)
	if err != nil {
		return b, err
	}
	helperBytes, err := os.ReadFile(helper)
	if err != nil {
		return b, fmt.Errorf("declared boundary mode helper: %w", err)
	}
	b.HelperSHA256 = digest(helperBytes)
	cmd := exec.Command("bash", helper)
	cmd.Dir, cmd.Env = g.dir, append(slices.Clone(g.env), "GITHUB_EVENT_NAME="+event)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return b, fmt.Errorf("boundary mode helper: %w", err)
	}
	switch string(out) {
	case "check\n":
		b.Mode = "check"
	case "check --exact\n":
		b.Mode = "check_exact"
	default:
		return b, fmt.Errorf("boundary mode helper returned invalid enum %q", out)
	}
	return b, nil
}
