package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const copiesManifest = "packages/proof-editor/copies/manifest.json"

func protectedSources(cwd string) (map[string]bool, error) {
	protected := make(map[string]bool)
	raw, err := os.ReadFile(filepath.Join(cwd, copiesManifest))
	if err == nil {
		var manifest struct {
			Copies []struct{ Copy string }
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return nil, fmt.Errorf("read %s: %w", copiesManifest, err)
		}
		for _, entry := range manifest.Copies {
			protected[path.Join("packages/proof-editor", entry.Copy)] = true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	patches, err := command(cwd, nil, "git", "ls-files", "-z", "--", ":(glob)**/testdata/**/*.patch", "packages/dispatch/e2e/planted-faults")
	if err != nil {
		return nil, err
	}
	for patch := range bytes.SplitSeq(bytes.TrimSuffix(patches, []byte{0}), []byte{0}) {
		if len(patch) == 0 || !bytes.HasSuffix(patch, []byte(".patch")) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(cwd, string(patch)))
		if err != nil {
			return nil, err
		}
		for line := range bytes.SplitSeq(data, []byte{'\n'}) {
			if target, ok := bytes.CutPrefix(line, []byte("+++ b/")); ok {
				name, _, _ := bytes.Cut(target, []byte{'\t'})
				protected[path.Clean(string(bytes.TrimSpace(name)))] = true
			}
		}
	}
	return protected, nil
}

func goFixture(path string) bool {
	if strings.HasSuffix(path, "_fixture.go") {
		return true
	}
	const api = "packages/daemon/internal/api/"
	name, ok := strings.CutPrefix(path, api)
	return ok && (name == "version.go" || strings.HasPrefix(name, "contract_") && !strings.HasSuffix(name, "_test.go"))
}

func packageDocPriority(name string, f *ast.File, comment string) int {
	if comment == "" {
		return 0
	}
	isTest := strings.HasSuffix(name, "_test.go")
	file := filepath.Base(name)
	if file == "doc.go" {
		return 4
	}
	if !isTest && f.Name.Name == "main" {
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" {
				return 3
			}
		}
		if strings.HasPrefix(comment, "Command ") {
			return 2
		}
	}
	if rest, ok := strings.CutPrefix(comment, "Package "); ok {
		for word := range strings.FieldsSeq(rest) {
			if strings.TrimSuffix(word, ".") == f.Name.Name {
				return 2
			}
			break
		}
	}
	if stem, _ := strings.CutSuffix(file, ".go"); !isTest && f.Name.Name != "main" && stem == f.Name.Name {
		return 1
	}
	return 0
}

func packageDocSelector(cwd string, root *os.Root) func(name, pkg string) (bool, error) {
	type packageDoc struct {
		path     string
		priority int
	}
	directories := make(map[string]map[string]packageDoc)
	return func(name, pkg string) (bool, error) {
		dir := filepath.Dir(name)
		docs, ok := directories[dir]
		if !ok {
			list, err := command(cwd, nil, "git", "--literal-pathspecs", "ls-files", "-z", "--deduplicate", "--", dir)
			if err != nil {
				return false, err
			}
			testOnly := true
			for file := range bytes.SplitSeq(list, []byte{0}) {
				sibling := string(file)
				if filepath.Dir(sibling) == dir && strings.HasSuffix(sibling, ".go") && !strings.HasSuffix(sibling, "_test.go") {
					testOnly = false
					break
				}
			}
			docs = make(map[string]packageDoc)
			fset := token.NewFileSet()
			for file := range bytes.SplitSeq(list, []byte{0}) {
				sibling := string(file)
				if filepath.Dir(sibling) != dir || !strings.HasSuffix(sibling, ".go") || (!testOnly && strings.HasSuffix(sibling, "_test.go")) {
					continue
				}
				src, err := root.ReadFile(sibling)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return false, err
				}
				f, err := parser.ParseFile(fset, sibling, src, parser.PackageClauseOnly|parser.ParseComments)
				if err != nil {
					return false, err
				}
				comment := f.Doc.Text()
				if f.Name.Name == "main" && comment != "" && !strings.HasSuffix(sibling, "_test.go") && filepath.Base(sibling) != "doc.go" {
					f, err = parser.ParseFile(fset, sibling, src, parser.SkipObjectResolution|parser.ParseComments)
					if err != nil {
						return false, err
					}
				}
				if priority := packageDocPriority(sibling, f, comment); priority > docs[f.Name.Name].priority {
					docs[f.Name.Name] = packageDoc{path: sibling, priority: priority}
				}
			}
			directories[dir] = docs
		}
		return docs[pkg].path == name, nil
	}
}

func generatedBrokerDocs(path string) bool {
	return begins(path, "packages/envoy/internal/cipher/", "packages/envoy/cmd/cipher/", "packages/envoy/cmd/cipherd/")
}

func readGoGroup(path string, group *ast.CommentGroup) bool {
	text := group.Text()
	if strings.HasPrefix(text, "BROKER_") {
		return true
	}
	if !strings.HasSuffix(path, "_test.go") && begins(path,
		"packages/envoy/cmd/listener/", "packages/envoy/internal/session/", "packages/envoy/internal/store/", "packages/envoy/internal/bus/") {
		previous := ""
		for word := range strings.FieldsSeq(text) {
			if strings.EqualFold(previous, "next") && begins(strings.ToLower(word), "heartbeat", "registration") {
				return true
			}
			previous = word
		}
	}
	return false
}

func readGateCitation(path, text string) bool {
	if !strings.HasPrefix(path, "packages/envoy/internal/dispatch/api/") || !strings.HasPrefix(text, "//") {
		return false
	}
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool {
		return !(r == '_' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9')
	}) {
		for _, prefix := range []string{"refuse", "within"} {
			if rest, ok := strings.CutPrefix(word, prefix); ok && rest != "" && 'A' <= rest[0] && rest[0] <= 'Z' {
				return true
			}
		}
	}
	return false
}

func shellHelpHeader(path string) bool {
	switch path {
	case "scripts/daemon-contract.sh", "scripts/daemon-contract-entry.sh", "scripts/daemon-contract-order.sh",
		"scripts/daemon-contract-convert.sh", "scripts/e2e/admission-pass-load.sh", "scripts/e2e/envoy-session-delivery.sh",
		"scripts/e2e/relay-too-large-sessions.sh", "scripts/e2e/with-managed-settings.sh", "packages/pi-legion/scripts/skill-scenarios/rig.sh",
		"packages/envoy/loadtest/polls-limits.sh", "packages/envoy/loadtest/restart-step.sh", "packages/envoy/loadtest/run-series.sh",
		"packages/envoy/loadtest/run-step.sh", "packages/envoy/loadtest/stack.sh", "packages/envoy/loadtest/cluster/cluster.sh",
		"packages/envoy/loadtest/vm/vm.sh", "packages/envoy/loadtest/cluster/render-nats.sh":
		return true
	}
	return false
}
