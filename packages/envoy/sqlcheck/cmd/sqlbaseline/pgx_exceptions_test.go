package main

//ci:reads .dispatch/architecture/** TestThePGXExceptionGroupsMatchModuleClaims reads the notes to resolve ownership.
//ci:reads packages/envoy/.golangci-boundaries.yml TestThePGXExceptionGroupsMatchModuleClaims reads the pgx rule's files.

import (
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestThePGXExceptionGroupsMatchModuleClaims(t *testing.T) {
	repo := os.DirFS("../../../../..")
	data, err := fs.ReadFile(repo, boundariesPath)
	if err != nil {
		t.Fatal(err)
	}
	groups, err := pgxExceptions(data)
	if err != nil {
		t.Fatal(err)
	}
	if groups == nil {
		t.Fatal("dispatch-pgx-in-stores is missing")
	}
	if err := groups.checkShared(repo); err != nil {
		t.Error(err)
	}
	modules, err := tables.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	for glob := range groups[pgxPlatform] {
		prefix, hasSuffix := strings.CutSuffix(glob, "/*.go")
		dir, anchored := anchoredPGXPath(prefix)
		if !hasSuffix || !anchored {
			t.Errorf("platform exemption %q must name one directory relative to ${config-path}", glob)
			continue
		}
		info, err := fs.Stat(repo, dir)
		if err != nil || !info.IsDir() {
			t.Errorf("platform exemption %q does not name a directory: %v", glob, err)
			continue
		}
		if module, err := modules.ModuleOf(dir); err != nil || module != "platform" {
			t.Errorf("platform exemption %q belongs to %q, want platform: %v", glob, module, err)
		}
		entries, err := fs.ReadDir(repo, dir)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !isNonTestGo(entry.Name()) {
				continue
			}
			imports, err := importsPGX(repo, dir+"/"+entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			found = found || imports
		}
		if !found {
			t.Errorf("platform exemption %q covers no non-test Go file importing pgx", glob)
		}
	}
}

func TestSharedPGXExceptionsDoNotHideOwnedFiles(t *testing.T) {
	const claimed = "'!${config-path}/claimed/old.go'"
	const unclaimed = "'!${config-path}/shared/new.go'"
	config := func(baseline, shared string) []byte {
		return []byte(`linters:
  settings:
    depguard:
      rules:
        dispatch-pgx-in-stores:
          files:
            - $all
            # baseline
` + baseline + `            # shared
` + shared)
	}
	line := func(glob string) string { return "            - " + glob + "\n" }
	base := config(line(claimed), "")
	for _, tc := range []struct {
		name, baseline, shared, want string
	}{
		{name: "remove a baseline exception"},
		{name: "new shared file is not held to the base", baseline: line(claimed), shared: line(unclaimed)},
		{name: "move a claimed baseline exception to shared", shared: line(claimed), want: "claimed by module api"},
		{name: "exempt a shared directory", shared: line("'!${config-path}/shared/*.go'"), want: "must name one Go file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fstest.MapFS{
				boundariesPath: {Data: config(tc.baseline, tc.shared)},
				".dispatch/architecture/dispatch-server.md": {Data: []byte("---\ntitle: Dispatch\n---\nThe server.\n")},
				".dispatch/architecture/dispatch-api.md":    {Data: []byte("---\nparent: dispatch-server\npaths: [packages/envoy/claimed]\n---\nThe API.\n")},
				"packages/envoy/claimed/old.go":             {Data: []byte("package claimed\n\nimport _ \"github.com/jackc/pgx/v5\"\n")},
				"packages/envoy/shared/new.go":              {Data: []byte("package shared\n\nimport _ \"github.com/jackc/pgx/v5\"\n")},
			}
			err := checkPGXExceptions(repo, "base", base, fileAdmission{}, func() (map[string]string, error) {
				t.Fatal("read renames without a rise in the checked sections")
				return nil, nil
			})
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("checkPGXExceptions: got %v, want %q", err, tc.want)
			}
		})
	}
}

// TestAPGXGlobNamesExactlyAFileWhoseNameHoldsGlobCharacters: the baseline must be able to hold a
// file whose name holds a character depguard's glob reads as syntax, as the API's route files
// named for a {key} do, so pgxGlob escapes each such character and anchoredPGXPath reads the
// escaped glob back as that one file; an unescaped glob character, a dangling escape and a `$`
// name no exact file.
func TestAPGXGlobNamesExactlyAFileWhoseNameHoldsGlobCharacters(t *testing.T) {
	for _, tc := range []struct {
		name, glob string
	}{
		{"packages/envoy/api/own.go", "!${config-path}/api/own.go"},
		{"packages/envoy/api/route_api_v2_projects_{key}_delivery-rank+post.go", `!${config-path}/api/route_api_v2_projects_\{key\}_delivery-rank+post.go`},
		{"packages/envoy/api/odd[1]*?.go", `!${config-path}/api/odd\[1\]\*\?.go`},
	} {
		glob, ok := pgxGlob(tc.name)
		if !ok || glob != tc.glob {
			t.Errorf("pgxGlob(%q) = %q, %t; want %q, true", tc.name, glob, ok, tc.glob)
		}
		if name, exact := anchoredPGXPath(tc.glob); !exact || name != tc.name {
			t.Errorf("anchoredPGXPath(%q) = %q, %t; want %q, true", tc.glob, name, exact, tc.name)
		}
	}
	if glob, ok := pgxGlob("packages/envoy/api/$cost.go"); ok {
		t.Errorf("pgxGlob of a name holding $ = %q, want none: golangci-lint substitutes ${...}", glob)
	}
	for _, glob := range []string{
		"!${config-path}/api/route_{key}.go",
		"!${config-path}/api/*.go",
		`!${config-path}/api/own.go\`,
		`!${config-path}/api/o\wn.go`,
	} {
		if name, exact := anchoredPGXPath(glob); exact {
			t.Errorf("anchoredPGXPath(%q) = %q, true; want no exact file", glob, name)
		}
	}
}

func TestPGXExceptionsNameTheRetainedGlobOfARename(t *testing.T) {
	const (
		oldGlob = "!${config-path}/api/old.go"
		newGlob = "!${config-path}/api/new.go"
		config  = `linters:
  settings:
    depguard:
      rules:
        dispatch-pgx-in-stores:
          files:
            - '$all'
            # baseline
            - '` + oldGlob + "'\n"
	)
	repo := fstest.MapFS{
		boundariesPath:              {Data: []byte(config + "            - '" + newGlob + "'\n")},
		"packages/envoy/api/new.go": {Data: []byte("package api\n\nimport _ \"github.com/jackc/pgx/v5\"\n")},
	}
	err := checkPGXExceptions(repo, "base", []byte(config), fileAdmission{out: io.Discard}, func() (map[string]string, error) {
		return map[string]string{"packages/envoy/api/new.go": "packages/envoy/api/old.go"}, nil
	})
	if err == nil || !strings.Contains(err.Error(), `Remove the old glob "`+oldGlob+`" in the same change`) ||
		strings.Contains(err.Error(), "50% similarity") {
		t.Fatalf("checkPGXExceptions: got %v, want the old glob removal and no similarity note", err)
	}
}

func TestPGXExceptionsCheckTheFirstConfig(t *testing.T) {
	const config = `linters:
  settings:
    depguard:
      rules:
        dispatch-pgx-in-stores:
          files:
            - '$all'
            - '!${config-path}/api'
            - '!${config-path}/api/*.go'
            - '!${config-path}/api/common.go'
            - '!${config-path}/api/directory.go'
            # platform
            - '!${config-path}/api/platform.go'
            # baseline
            - '!${config-path}/api/baseline.go'
            # shared
            - '!${config-path}/api/shared.go'
`
	repo := fstest.MapFS{
		boundariesPath:                    {Data: []byte(config)},
		"packages/envoy/api/directory.go": {Mode: fs.ModeDir},
		"packages/envoy/api/platform.go":  {Data: []byte("package api\n")},
		"packages/envoy/api/shared.go":    {Data: []byte("package api\n")},
	}
	err := checkPGXExceptions(repo, "base", nil, fileAdmission{out: io.Discard}, func() (map[string]string, error) {
		t.Fatal("read renames without a base config")
		return nil, nil
	})
	if err == nil {
		t.Fatal("checkPGXExceptions accepted the first config with stale globs")
	}
	for _, want := range []string{
		`" in common: file does not exist`,
		`!${config-path}/api/directory.go" in common: names a directory, not a Go file`,
		`" in platform: file imports no pgx`,
		`" in baseline: file does not exist`,
		`" in shared: file imports no pgx`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("checkPGXExceptions: got %v, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), `"`+pgxPathPrefix+`api"`) || strings.Contains(err.Error(), `"`+pgxPathPrefix+`api/*.go"`) {
		t.Fatalf("checkPGXExceptions refused a directory or wildcard glob: %v", err)
	}
}
