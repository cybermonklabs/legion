package tools

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// The report's golangci-lint loads packages/envoy under -tags testhooks, the tag that module's
// tests and vet run under, and every other module under the default tags. go list, which decides
// what golangci-lint reads, then leaves out Envoy's !testhooks twin and the daemon's testhooks
// file, and nothing else: the report names those two as unread.
func TestTheReportReadsEnvoyUnderTesthooksAndOtherModulesUnderTheDefaultTags(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		"packages/envoy/go.mod":               "module example.com/envoy\n\ngo 1.22\n",
		"packages/envoy/p/p.go":               "package p\n",
		"packages/envoy/p/hook_testhooks.go":  "//go:build testhooks\n\npackage p\n",
		"packages/envoy/p/hook_nohooks.go":    "//go:build !testhooks\n\npackage p\n",
		"packages/daemon/go.mod":              "module example.com/daemon\n\ngo 1.22\n",
		"packages/daemon/q/q.go":              "package q\n",
		"packages/daemon/q/hook_testhooks.go": "//go:build testhooks\n\npackage q\n",
	})
	ctx := context.Background()
	env := run.Env{Repo: repo, Head: testgit.Git(t, repo, "rev-parse", "HEAD"), Classes: classesAs("go-module")}
	calls, err := golangciCalls(ctx, env, run.Side{Name: "head", Root: repo}, []string{"packages/daemon/...", "packages/envoy/..."})
	if err != nil {
		t.Fatal(err)
	}
	changed := []string{
		"packages/daemon/q/hook_testhooks.go",
		"packages/envoy/p/hook_nohooks.go",
		"packages/envoy/p/hook_testhooks.go",
	}
	loadable, unread, err := golangciInventory(ctx, repo, changed, calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/daemon/q/hook_testhooks.go", "packages/envoy/p/hook_nohooks.go"}; !slices.Equal(unread, want) {
		t.Errorf("unread = %q, want %q", unread, want)
	}
	if len(loadable) != 2 {
		t.Fatalf("loadable calls = %+v, want one for each module", loadable)
	}
	for _, call := range loadable {
		if !slices.Equal(call.Patterns, []string{"./..."}) {
			t.Errorf("%s: patterns %q, want the whole module", call.Module, call.Patterns)
		}
	}
}
