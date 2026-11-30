package prepush

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/fetch"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// stubTools hands out tool directories it makes, and records what it was asked for.
type stubTools struct {
	t     *testing.T
	asked []string
	node  string
}

func (s *stubTools) bin(name, version string) fetch.Tool {
	dir := filepath.Join(s.t.TempDir(), name+"-"+version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho "+version+"\n"), 0o755); err != nil {
		s.t.Fatal(err)
	}
	return fetch.Tool{Name: name, Version: version, Bin: dir}
}

func (s *stubTools) Go(_ context.Context, v string) (fetch.Tool, error) {
	s.asked = append(s.asked, "go "+v)
	tool := s.bin("go", v)
	tool.Env = []string{"GOTOOLCHAIN=local"}
	return tool, nil
}

func (s *stubTools) Bun(_ context.Context, v string, ciTools []byte) (fetch.Tool, error) {
	s.asked = append(s.asked, "bun "+v)
	if !strings.Contains(string(ciTools), "bun-linux") {
		return fetch.Tool{}, errors.New("no bun row")
	}
	return s.bin("bun", v), nil
}

func (s *stubTools) Node(_ context.Context, v, sha string) (fetch.Tool, error) {
	s.asked = append(s.asked, "node "+v+" "+sha)
	return s.bin("node", v), nil
}

func call(workspace, home string, with map[string]string) run.ActionCall {
	return run.ActionCall{With: with, Workspace: workspace, Home: home}
}

func TestSetupActionsInstallExactTools(t *testing.T) {
	ws := tree(t, map[string]string{
		"packages/daemon/go.mod":                   "module x\n\ngo 1.27.3\n",
		".bun-version":                             "1.4.4\n",
		".github/ci-tools.yaml":                    "tools:\n  - name: bun-linux-x64\n",
		"packages/daemon/docker/worker.Dockerfile": "ARG NODE_VERSION=24.22.1\nARG NODE_SHA256=" + strings.Repeat("a", 64) + "\n",
	})
	home := t.TempDir()
	tools := &stubTools{t: t}
	acts := LocalActions(tools, ws, nil)
	ctx := context.Background()

	goEff, err := acts["actions/setup-go"](ctx, call(ws, home, map[string]string{"go-version-file": "packages/daemon/go.mod", "cache": "false"}))
	if err != nil || goEff.Incomplete != "" || goEff.Failed != "" {
		t.Fatalf("setup-go: %v %+v", err, goEff)
	}
	if goEff.Outputs["go-version"] != "1.27.3" || goEff.Env["GOTOOLCHAIN"] != "local" || goEff.Tools["go"] != "1.27.3" {
		t.Fatalf("setup-go effect %+v", goEff)
	}
	if len(goEff.Path) != 2 || !strings.HasSuffix(goEff.Path[0], "go-1.27.3") || goEff.Path[1] != filepath.Join(home, "go", "bin") {
		t.Fatalf("setup-go PATH %v, want the toolchain's bin and then GOPATH/bin", goEff.Path)
	}
	// A range is no exact release: the command refuses it rather than take a newer Go.
	eff, _ := acts["actions/setup-go"](ctx, call(ws, home, map[string]string{"go-version": "1.27.x"}))
	if eff.Incomplete == "" {
		t.Fatalf("setup-go of a range is %+v, want incomplete", eff)
	}

	bunEff, err := acts["oven-sh/setup-bun"](ctx, call(ws, home, map[string]string{"bun-version-file": ".bun-version", "no-cache": "true"}))
	if err != nil || bunEff.Incomplete != "" {
		t.Fatalf("setup-bun: %v %+v", err, bunEff)
	}
	bunBin := filepath.Join(home, ".bun", "bin")
	if !slices.Equal(bunEff.Path, []string{bunBin}) || bunEff.Outputs["bun-version"] != "1.4.4" || bunEff.Outputs["bun-path"] != filepath.Join(bunBin, "bun") {
		t.Fatalf("setup-bun effect %+v", bunEff)
	}
	for _, name := range []string{"bun", "bunx"} {
		target, err := os.Readlink(filepath.Join(bunBin, name))
		if err != nil || !strings.HasSuffix(target, filepath.Join("bun-1.4.4", "bun")) {
			t.Fatalf("%s in ~/.bun/bin links %q, %v; want the verified bun", name, target, err)
		}
	}

	nodeEff, err := acts["actions/setup-node"](ctx, call(ws, home, map[string]string{"node-version": "24"}))
	if err != nil || nodeEff.Incomplete != "" || nodeEff.Outputs["node-version"] != "v24.22.1" {
		t.Fatalf("setup-node of 24: %v %+v", err, nodeEff)
	}
	eff, _ = acts["actions/setup-node"](ctx, call(ws, home, map[string]string{"node-version": "22"}))
	if !strings.Contains(eff.Incomplete, "24.22.1") {
		t.Fatalf("setup-node of 22 is %+v, want incomplete naming the pinned 24.22.1", eff)
	}
	if !slices.Contains(tools.asked, "go 1.27.3") || !slices.Contains(tools.asked, "bun 1.4.4") || !slices.Contains(tools.asked, "node 24.22.1 "+strings.Repeat("a", 64)) {
		t.Fatalf("asked %v", tools.asked)
	}
}

func TestArtifactsReachALaterJobOfTheRun(t *testing.T) {
	ws, home, store := t.TempDir(), t.TempDir(), t.TempDir()
	acts := LocalActions(&stubTools{t: t}, ws, &Artifacts{Dir: store})
	ctx := context.Background()
	temp := t.TempDir()
	if err := os.WriteFile(filepath.Join(temp, "ci-filters.computed.yaml"), []byte("docs: ['docs/**']\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	up, err := acts["actions/upload-artifact"](ctx, call(ws, home, map[string]string{"name": "ci-filters", "path": filepath.Join(temp, "ci-filters.computed.yaml"), "retention-days": "7"}))
	if err != nil || up.Failed != "" || up.Incomplete != "" {
		t.Fatalf("upload: %v %+v", err, up)
	}
	dest := filepath.Join(t.TempDir(), "ci-filters")
	down, err := acts["actions/download-artifact"](ctx, call(ws, home, map[string]string{"name": "ci-filters", "path": dest}))
	if err != nil || down.Failed != "" {
		t.Fatalf("download: %v %+v", err, down)
	}
	got, err := os.ReadFile(filepath.Join(dest, "ci-filters.computed.yaml"))
	if err != nil || string(got) != "docs: ['docs/**']\n" {
		t.Fatalf("downloaded %q, %v", got, err)
	}
	missing, _ := acts["actions/download-artifact"](ctx, call(ws, home, map[string]string{"name": "nope", "path": dest}))
	if missing.Failed == "" {
		t.Fatalf("a download of an artifact no job uploaded is %+v, want failed", missing)
	}
	empty, _ := acts["actions/upload-artifact"](ctx, call(ws, home, map[string]string{"name": "x", "path": filepath.Join(temp, "none"), "if-no-files-found": "error"}))
	if empty.Failed == "" {
		t.Fatalf("an upload of no file with if-no-files-found: error is %+v, want failed", empty)
	}
}
