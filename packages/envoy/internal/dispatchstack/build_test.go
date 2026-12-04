package dispatchstack

import (
	"context"
	"go/build"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// `dispatch-stack build` writes the five binaries the browser harness's runs start, each from its
// own main package (dispatchd-test with the testhooks tag), and every binary the launcher starts
// is one of them. It refuses to build from a directory that is not packages/envoy.
func TestBuildListsEveryLauncherBinary(t *testing.T) {
	t.Parallel()
	want := []launcherBinary{
		{"dispatch-stack", "./cmd/dispatch-stack", ""},
		{"dispatchd-test", "./cmd/dispatch", "testhooks"},
		{"dev-oidc-issuer", "./cmd/dev-oidc-issuer", ""},
		{"cipherd", "./cmd/cipherd", ""},
		{"requestseed", "./internal/cipher/ciphertest/requestseed", ""},
	}
	if !slices.Equal(launcherBinaries, want) {
		t.Fatalf("the build writes %+v, not %+v", launcherBinaries, want)
	}
	for _, binary := range launcherBinaries {
		tagged := build.Default
		if binary.tags != "" {
			tagged.BuildTags = strings.Split(binary.tags, ",")
		}
		pkg, err := tagged.ImportDir(filepath.Join("../..", binary.target), 0)
		if err != nil {
			t.Errorf("%s's package %s: %v", binary.name, binary.target, err)
			continue
		}
		if pkg.Name != "main" {
			t.Errorf("%s is built from %s, package %s, which is no command", binary.name, binary.target, pkg.Name)
		}
		args := buildArgs(binary, "/out/"+binary.name)
		wantArgs := []string{"build", "-o", "/out/" + binary.name}
		if binary.tags != "" {
			wantArgs = append(wantArgs, "-tags", binary.tags)
		}
		if wantArgs = append(wantArgs, binary.target); !slices.Equal(args, wantArgs) {
			t.Errorf("%s is built with go %v, not go %v", binary.name, args, wantArgs)
		}
	}
	for _, started := range []string{binaryDispatchdTest, binaryDevOIDCIssuer, binaryCipherd, binaryRequestseed, binaryDispatchStack} {
		if !slices.ContainsFunc(launcherBinaries, func(b launcherBinary) bool { return b.name == started }) {
			t.Errorf("the launcher starts %s, which the build does not write", started)
		}
	}
	out := t.TempDir()
	if err := Build(context.Background(), t.TempDir(), out, io.Discard); err == nil || !strings.Contains(err.Error(), "is not packages/envoy") {
		t.Errorf("a build from a directory that is not packages/envoy was not refused as one: %v", err)
	}
}
