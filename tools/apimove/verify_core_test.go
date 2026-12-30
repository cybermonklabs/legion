package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckCoreOutputReadsUnmovedImporters(t *testing.T) {
	t.Setenv("GOWORK", "off")
	const module = "example.com/fixture"
	const core = "internal/dispatch/api/core"
	const corePath = module + "/" + core
	const kit = "internal/dispatch/api/issues/issuekit"
	moduleDir := t.TempDir()
	root := filepath.Join(moduleDir, core)
	server := "package core\n\ntype Server struct{}\n"
	direct := "func (*Server) Direct() {}\n"
	transitive := "func (*Server) Transitive() {}\n"
	testOnly := "func (*Server) TestOnly() {}\n"
	before := map[string]string{
		"go.mod":                       "module " + module + "\n\ngo 1.23\n",
		core + "/server.go":            server + direct + transitive + testOnly,
		"internal/dispatch/api/api.go": "package api\nimport \"" + corePath + "\"\nfunc New() *core.Server { return new(core.Server) }\n",
		"app/app.go":                   "package app\nimport (\n\"" + corePath + "\"\n\"strconv\"\n)\nfunc Use(s *core.Server) string { s.Direct(); return strconv.Itoa(1) }\n",
		"cmd/caller/main.go":           "package main\nimport \"" + module + "/internal/dispatch/api\"\nfunc main() { api.New().Transitive() }\n",
		"testonly/run.go":              "package testonly\n",
		"testonly/run_test.go":         "package testonly_test\nimport \"" + corePath + "\"\nvar _ = (*core.Server).TestOnly\n",
		"unrelated/broken.go":          "package unrelated\nvar _ = missing\n",
		"nested/go.mod":                "module " + module + "/nested\n\ngo 1.23\n",
		"nested/checker.go":            "package nested\nimport \"" + corePath + "\"\nfunc Broken(s *core.Server) { s.Missing() }\n",
	}
	for name, content := range before {
		path := filepath.Join(moduleDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stagedServer := "package core\nimport \"" + module + "/" + kit + "\"\ntype Server struct{ Tag issuekit.Tag }\n"
	for _, tc := range []struct {
		name, source, caller, removed string
	}{
		{name: "valid overlay", source: stagedServer + direct + transitive + testOnly},
		{name: "direct importer", source: server + transitive + testOnly, caller: "app/app.go", removed: "Direct"},
		{name: "transitive importer", source: server + direct + testOnly, caller: "cmd/caller/main.go", removed: "Transitive"},
		{name: "external test importer", source: server + direct + transitive, caller: "testonly/run_test.go", removed: "TestOnly"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := newLoader(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			output := fileChanges{
				filepath.Join(root, "server.go"):                            []byte(tc.source),
				filepath.Join(moduleDir, kit, "kit.go"):                     []byte("package issuekit\ntype Tag string\n"),
				filepath.Join(moduleDir, "nested", "broken.go"):             []byte("package nested\nvar _ = missing\n"),
				filepath.Join(moduleDir, "vendor", "example.net", "bad.go"): []byte("package vendored\nvar _ = missing\n"),
			}
			err = l.checkOutput(root, output)
			if tc.removed == "" {
				if err != nil {
					t.Fatalf("type-check the valid overlay: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), filepath.FromSlash(tc.caller)) ||
				!strings.Contains(err.Error(), "has no field or method "+tc.removed) {
				t.Fatalf("want missing method %s in %s, got %v", tc.removed, tc.caller, err)
			}
		})
	}
}
