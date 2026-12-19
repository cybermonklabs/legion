package tools

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// The report's golangci-lint loads packages/envoy under -tags testhooks, the tag that module's
// tests and vet run under, and every other module under the default tags, its nested
// packages/envoy/infra among them. go list, which decides what golangci-lint reads, then leaves out
// Envoy's !testhooks twin and the testhooks files of the daemon and of infra, and nothing else; and
// golangci-lint is given --build-tags testhooks for packages/envoy alone.
func TestGolangciReadsEnvoyUnderTesthooksAndOtherModulesUnderTheDefaultTags(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		"packages/envoy/go.mod":                    "module example.com/envoy\n\ngo 1.22\n",
		"packages/envoy/p/p.go":                    "package p\n",
		"packages/envoy/p/hook_testhooks.go":       "//go:build testhooks\n\npackage p\n",
		"packages/envoy/p/hook_nohooks.go":         "//go:build !testhooks\n\npackage p\n",
		"packages/envoy/infra/go.mod":              "module example.com/envoyinfra\n\ngo 1.22\n",
		"packages/envoy/infra/r/r.go":              "package r\n",
		"packages/envoy/infra/r/hook_testhooks.go": "//go:build testhooks\n\npackage r\n",
		"packages/daemon/go.mod":                   "module example.com/daemon\n\ngo 1.22\n",
		"packages/daemon/q/q.go":                   "package q\n",
		"packages/daemon/q/hook_testhooks.go":      "//go:build testhooks\n\npackage q\n",
	})
	ctx := context.Background()
	env := run.Env{Repo: repo, Head: testgit.Git(t, repo, "rev-parse", "HEAD"), Classes: classesAs("go-module"), Temp: t.TempDir()}
	units := []string{"packages/daemon/...", "packages/envoy/...", "packages/envoy/infra/..."}
	calls, err := golangciCalls(ctx, env, run.Side{Name: "head", Root: repo}, units)
	if err != nil {
		t.Fatal(err)
	}
	changed := []string{
		"packages/daemon/q/hook_testhooks.go",
		"packages/envoy/infra/r/hook_testhooks.go",
		"packages/envoy/p/hook_nohooks.go",
		"packages/envoy/p/hook_testhooks.go",
	}
	loadable, unread, err := golangciInventory(ctx, repo, changed, calls)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"packages/daemon/q/hook_testhooks.go", "packages/envoy/infra/r/hook_testhooks.go", "packages/envoy/p/hook_nohooks.go"}
	if !slices.Equal(unread, want) {
		t.Errorf("unread = %q, want %q", unread, want)
	}
	if len(loadable) != 3 {
		t.Fatalf("loadable calls = %+v, want one for each module", loadable)
	}

	// A stand-in golangci-lint writes its working directory and then its arguments to one file, which
	// each call's check reads before the next call, and an empty report where the call asks for it.
	argvFile := filepath.Join(t.TempDir(), "argv")
	bin := filepath.Join(t.TempDir(), "golangci-lint")
	stub := "#!/bin/sh\n{ pwd -P; printf '%s\\n' \"$@\"; } > \"" + argvFile + "\"\n" +
		"while [ $# -gt 0 ]; do [ \"$1\" = --output.json.path ] && printf '{\"Issues\":[]}' > \"$2\"; shift; done\n"
	if err := testexec.WriteFile(bin, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, call := range loadable {
		if _, err := golangciRunCall(ctx, env, bin, filepath.Join(repo, ".golangci.yml"), repo, call); err != nil {
			t.Fatalf("%s: %v", call.Module, err)
		}
		raw, err := os.ReadFile(argvFile)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		dir, argv := lines[0], lines[1:]
		wantDir, err := filepath.EvalSymlinks(filepath.Join(repo, call.Module))
		if err != nil {
			t.Fatal(err)
		}
		if dir != wantDir {
			t.Errorf("%s: golangci-lint ran in %s, want %s", call.Module, dir, wantDir)
		}
		if argv[len(argv)-1] != "./..." {
			t.Errorf("%s: golangci-lint ran with %q, want the whole module ./... last", call.Module, argv)
		}
		at := slices.Index(argv, "--build-tags")
		switch call.Module {
		case "packages/envoy":
			if at < 0 || at+1 >= len(argv) || argv[at+1] != "testhooks" {
				t.Errorf("%s: golangci-lint ran with %q, want --build-tags testhooks", call.Module, argv)
			}
		default:
			if at >= 0 {
				t.Errorf("%s: golangci-lint ran with %q, want no --build-tags", call.Module, argv)
			}
		}
	}
}
