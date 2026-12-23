package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

const copiesManifest = "packages/proof-editor/copies/manifest.json"

func protectedSources(cwd string) (map[string]bool, error) {
	protected := make(map[string]bool)
	root, err := os.OpenRoot(cwd)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := protectLockedExtensions(root.FS(), protected); err != nil {
		return nil, err
	}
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

func protectLockedExtensions(repo fs.FS, protected map[string]bool) error {
	data, err := fs.ReadFile(repo, "MODULE.bazel.lock")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var lock struct {
		ModuleExtensions map[string]json.RawMessage `json:"moduleExtensions"`
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return fmt.Errorf("read MODULE.bazel.lock: %w", err)
	}
	queue := make([]string, 0, len(lock.ModuleExtensions))
	for key := range lock.ModuleExtensions {
		label, _, _ := strings.Cut(key, "%")
		if name, ok := localBazelLabel("", label); ok {
			queue = append(queue, name)
		}
	}
	for len(queue) != 0 {
		name := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if protected[name] {
			continue
		}
		protected[name] = true
		source, err := fs.ReadFile(repo, name)
		if err != nil {
			return fmt.Errorf("read locked Bazel extension input %s: %w", name, err)
		}
		tree, err := build.ParseBzl(name, source)
		if err != nil {
			return fmt.Errorf("parse locked Bazel extension input %s: %w", name, err)
		}
		for _, statement := range tree.Stmt {
			if load, ok := statement.(*build.LoadStmt); ok {
				if dep, ok := localBazelLabel(path.Dir(name), load.Module.Value); ok {
					queue = append(queue, dep)
				}
			}
		}
	}
	return nil
}

func localBazelLabel(parent, label string) (string, bool) {
	label = strings.TrimPrefix(strings.TrimPrefix(label, "@"), "@")
	if pkg, ok := strings.CutPrefix(label, "//"); ok {
		dir, file, hasName := strings.Cut(pkg, ":")
		if !hasName {
			return "", false
		}
		name := path.Join(dir, file)
		return name, fs.ValidPath(name) && strings.HasSuffix(name, ".bzl")
	}
	if file, ok := strings.CutPrefix(label, ":"); ok && parent != "" {
		name := path.Join(parent, file)
		return name, fs.ValidPath(name) && strings.HasSuffix(name, ".bzl")
	}
	return "", false
}

func goFixture(path string) bool {
	if strings.HasSuffix(path, "_fixture.go") {
		return true
	}
	const api = "packages/daemon/internal/api/"
	name, ok := strings.CutPrefix(path, api)
	return ok && (name == "version.go" || strings.HasPrefix(name, "contract_") && !strings.HasSuffix(name, "_test.go"))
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
