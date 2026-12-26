package tables

import (
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func moduleFixture() fstest.MapFS {
	return fstest.MapFS{
		ArchitectureDir + "/dispatch-server.md": {Data: []byte("---\ntitle: Dispatch\n---\nDispatch.\n")},
	}
}

func putNote(repo fstest.MapFS, name, parent string, claims ...string) {
	body := "---\nparent: " + parent + "\npaths:\n"
	for _, name := range claims {
		body += "  - '" + name + "'\n"
	}
	repo[ArchitectureDir+"/"+name+".md"] = &fstest.MapFile{Data: []byte(body + "---\nA note.\n")}
}

func TestTheMostSpecificClaimWins(t *testing.T) {
	const literal = "code/route_api_v2_issues_{key}_claim+put.go"
	const brackets = `code/route_[key]?*.go`
	repo := moduleFixture()
	putNote(repo, "dispatch-alpha", "dispatch-server", "code")
	putNote(repo, "alpha-child", "dispatch-alpha")
	putNote(repo, "alpha-grandchild", "alpha-child", "distant")
	putNote(repo, "dispatch-beta", "dispatch-server", "code/deep", "code/glob*.go", literal, brackets, "code/cistore/read.go")
	for _, name := range []string{literal, brackets, "distant/pkg/main.go", "code/deep/main.go", "code/cistore/read.go", "code/cistore/write.go", "code/route_kx.go", "code/globbed.go"} {
		repo[name] = &fstest.MapFile{}
	}
	set, err := ReadModules(repo)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, module string }{
		{"distant/pkg", "alpha"},
		{"code/deep", "beta"},
		{"code/globbed.go", "beta"},
		{literal, "beta"},
		{brackets, "beta"},
		{"code/route_kx.go", "alpha"},
		{"code/cistore/read.go", "beta"},
		{"code/cistore/write.go", "alpha"},
		{"code/any.go", "alpha"},
		{"code-other/any.go", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := set.ModuleOf(tc.name)
			if err != nil || got != tc.module {
				t.Errorf("ModuleOf(%q) = %q, %v, want %q", tc.name, got, err, tc.module)
			}
		})
	}

	t.Run("overlapping file globs", func(t *testing.T) {
		putNote(repo, "dispatch-gamma", "dispatch-server", "code/*bed.go")
		set, err := ReadModules(repo)
		if err != nil {
			t.Fatal(err)
		}
		_, err = set.ModuleOf("code/globbed.go")
		if err == nil || !strings.Contains(err.Error(), "dispatch-beta.md") || !strings.Contains(err.Error(), "dispatch-gamma.md") {
			t.Errorf("ModuleOf: got %v, want both conflicting notes", err)
		}
	})

	t.Run("same claim in two notes", func(t *testing.T) {
		putNote(repo, "dispatch-gamma", "dispatch-server", "code/deep")
		_, err := ReadModules(repo)
		if err == nil || !strings.Contains(err.Error(), "dispatch-beta.md") || !strings.Contains(err.Error(), "dispatch-gamma.md") {
			t.Errorf("ReadModules: got %v, want both conflicting notes", err)
		}
	})

	claimRulesOfTheOrder(t)
}

func TestEachLintMarkerHoldsItsPattern(t *testing.T) {
	for pattern, marker := range map[string]string{
		"./cmd/dispatch/...":                        "cmd--dispatch",
		"./cmd/dispatch-grant/...":                  "cmd--dispatch-grant",
		"./internal/dispatch/store/peoplestore/...": "internal--dispatch--store--peoplestore",
	} {
		if got, err := LintMarker(pattern); err != nil || got != marker {
			t.Errorf("LintMarker(%q) = %q, %v, want %q", pattern, got, err, marker)
		}
	}
	for _, pattern := range []string{"./...", "./cmd/dispatch", "cmd/dispatch/...", ""} {
		if got, err := LintMarker(pattern); err == nil {
			t.Errorf("LintMarker(%q) = %q, want an error: it is not of the form ./<directory>/...", pattern, got)
		}
	}

	dir := PackageDir + "/" + LintPackagesDir
	marker := func(pattern string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(pattern + "\n")} }
	t.Run("the patterns that the markers hold, sorted by pattern", func(t *testing.T) {
		got, err := ReadLintPackages(fstest.MapFS{
			dir + "/cmd--dispatch":       marker("./cmd/dispatch/..."),
			dir + "/cmd--dispatch-grant": marker("./cmd/dispatch-grant/..."),
			dir + "/aa-misnamed":         marker("./going/..."),
		})
		if want := []string{"./cmd/dispatch-grant/...", "./cmd/dispatch/...", "./going/..."}; err != nil || !slices.Equal(got, want) {
			t.Errorf("ReadLintPackages = %v, %v, want %v", got, err, want)
		}
	})
	t.Run("an absent directory", func(t *testing.T) {
		if got, err := ReadLintPackages(fstest.MapFS{}); err != nil || len(got) > 0 {
			t.Errorf("ReadLintPackages = %v, %v, want no pattern and no error", got, err)
		}
	})
	for name, repo := range map[string]fstest.MapFS{
		"a marker with two patterns": {dir + "/going": {Data: []byte("./going/...\n./steprecord/...\n")}},
		"an empty marker":            {dir + "/going": {}},
		"a directory of markers":     {dir + "/going/steprecord": marker("./steprecord/...")},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := ReadLintPackages(repo); err == nil || !strings.Contains(err.Error(), dir+"/going") {
				t.Errorf("ReadLintPackages = %v, %v, want an error that names %s/going", got, err, dir)
			}
		})
	}
}

func TestEachModuleHoldsTheStoresOfTheFilesItClaims(t *testing.T) {
	repo := moduleFixture()
	putNote(repo, "dispatch-alpha", "dispatch-server", "code")
	putNote(repo, "dispatch-beta", "dispatch-server", "code/deep", "code/cistore/read.go")
	for _, name := range []string{"code/deep/main.go", "code/graphstore/io.go", "code/cistore/read.go", "code/cistore/write.go"} {
		repo[name] = &fstest.MapFile{}
	}
	empty := fstest.MapFS{".": {Mode: os.ModeDir}}
	set, err := LoadFS(repo, empty, empty)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"code/cistore", "code/graphstore"}; !slices.Equal(set.StorePackages("alpha"), want) {
		t.Errorf("alpha store packages: got %v, want %v", set.StorePackages("alpha"), want)
	}
	if want := []string{"code/cistore"}; !slices.Equal(set.StorePackages("beta"), want) {
		t.Errorf("beta store packages: got %v, want %v", set.StorePackages("beta"), want)
	}
}
