package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// These captured modules are injected independently of the production owners.
var serverImage = recipe{Name: "fixture-server-image", Platforms: []string{"linux/amd64"}}

const heldWebsocket = "v1.5.4-0.20240701034025-d67f41855da4"

func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// fixtureSources answers the server image's go list and Bazel's show_repo from testdata, the
// go list after edit.
func fixtureSources(t *testing.T, edit func(string) string) sources {
	t.Helper()
	return sources{
		goList: func(r recipe, platform string) (string, error) {
			if r.Name != serverImage.Name || platform != "linux/amd64" {
				t.Fatalf("no fixture holds go list of %s for %s", r.Name, platform)
			}
			return edit(fixture(t, "golist-server-image-linux.txt")), nil
		},
		showRepo: func(repos []string) (string, error) {
			if !slices.Contains(repos, "@@gazelle++go_deps+com_github_gorilla_websocket") {
				t.Errorf("show_repo is not asked for gorilla/websocket's repository: %q", repos)
			}
			return fixture(t, "show-repo.txt"), nil
		},
	}
}

func run(t *testing.T, src sources) (string, int) {
	t.Helper()
	var out, errs bytes.Buffer
	code := runWith(nil, &out, &errs, []recipe{serverImage}, src)
	t.Logf("stderr:\n%s", errs.String())
	return out.String(), code
}

func TestTheServerImageLinksTheVersionsBazelResolves(t *testing.T) {
	out, code := run(t, fixtureSources(t, func(s string) string { return s }))
	if out != "" || code != 0 {
		t.Fatalf("bazel-goversions printed %q and exited %d, want nothing and 0", out, code)
	}
}

// A go.mod behind the workspace (scratch/go-versions' shape): the recipe links an older
// golang.org/x/sync than Bazel builds with, and the run names it.
func TestAModuleTheRecipeLinksAtAnotherVersionIsPrinted(t *testing.T) {
	bazel := parseShowRepoFixture(t)["golang.org/x/sync"]
	if bazel.Version == "" {
		t.Fatal("control: the show_repo fixture holds no golang.org/x/sync")
	}
	older := "v0.0.0-20190423024810-112230192c58"
	out, code := run(t, fixtureSources(t, func(s string) string {
		return strings.ReplaceAll(s, "golang.org/x/sync "+bazel.Version, "golang.org/x/sync "+older)
	}))
	want := serverImage.Name + "\tgolang.org/x/sync\tgolang.org/x/sync@" + older + "\tgolang.org/x/sync@" + bazel.Version + "\n"
	if out != want || code != 1 {
		t.Fatalf("bazel-goversions printed %q and exited %d, want %q and 1", out, code, want)
	}
}

// A replacement is compared by its own path and version: the recipe that dropped the websocket
// hold would link the version the requirements select, and the run names it.
func TestAReplacementIsComparedByItsVersion(t *testing.T) {
	selected := "v1.5.4-0.20250319132907-e064f32e3674"
	out, code := run(t, fixtureSources(t, func(s string) string {
		return strings.ReplaceAll(s, " => github.com/gorilla/websocket "+heldWebsocket, " => github.com/gorilla/websocket "+selected)
	}))
	want := serverImage.Name + "\tgithub.com/gorilla/websocket\tgithub.com/gorilla/websocket@" + selected + "\tgithub.com/gorilla/websocket@" + heldWebsocket + "\n"
	if out != want || code != 1 {
		t.Fatalf("bazel-goversions printed %q and exited %d, want %q and 1", out, code, want)
	}
}

// `bazel mod show_repo @com_github_gorilla_websocket` shows the held replacement
// (.github/ci-notes/ci.md, "The gorilla/websocket hold").
func TestBazelResolvesTheHeldWebsocket(t *testing.T) {
	got := parseShowRepoFixture(t)["github.com/gorilla/websocket"]
	if want := (version{Path: "github.com/gorilla/websocket", Version: heldWebsocket}); got != want {
		t.Fatalf("show_repo resolves gorilla/websocket to %s, want %s", got, want)
	}
}

func TestGoListLinesAreReadByEffectiveVersion(t *testing.T) {
	mods, err := parseList("github.com/sjawhar/envoy \n" +
		"github.com/sjawhar/envoy  => ../envoy \n" +
		"github.com/a/b v1.2.0\n" +
		"github.com/a/b v1.2.0\n" +
		"github.com/c/d v1.0.0 => github.com/e/f v1.1.0\n\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]version{
		"github.com/a/b": {"github.com/a/b", "v1.2.0"},
		"github.com/c/d": {"github.com/e/f", "v1.1.0"},
	}
	if len(mods) != len(want) {
		t.Fatalf("parseList read %v, want %v", mods, want)
	}
	for path, v := range want {
		if mods[path] != v {
			t.Errorf("parseList read %s as %s, want %s", path, mods[path], v)
		}
	}
}

func TestCanonicalRepoNamesFollowGazelle(t *testing.T) {
	for path, want := range map[string]string{
		"github.com/gorilla/websocket": "@@gazelle++go_deps+com_github_gorilla_websocket",
		"gopkg.in/yaml.v3":             "@@gazelle++go_deps+in_gopkg_yaml_v3",
		"github.com/BurntSushi/toml":   "@@gazelle++go_deps+com_github_burntsushi_toml",
		"cloud.google.com/go/storage":  "@@gazelle++go_deps+com_google_cloud_go_storage",
		"github.com/aws/aws-sdk-go-v2": "@@gazelle++go_deps+com_github_aws_aws_sdk_go_v2",
	} {
		if got := canonicalRepo(path); got != want {
			t.Errorf("canonicalRepo(%s) = %s, want %s", path, got, want)
		}
	}
}

func parseShowRepoFixture(t *testing.T) map[string]version {
	t.Helper()
	resolved, err := parseShowRepo(fixture(t, "show-repo.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
