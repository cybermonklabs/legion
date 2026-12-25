package sqllint

import (
	"bytes"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	name := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func testExports(t *testing.T, fset *token.FileSet) types.Importer {
	t.Helper()
	if srcdir, manifest := os.Getenv("TEST_SRCDIR"), os.Getenv("SQLLINT_EXPORTS"); srcdir != "" && manifest != "" {
		imports, err := sqlsites.ExportImporter(srcdir, manifest, fset)
		if err != nil {
			t.Fatal(err)
		}
		return imports
	}
	imports, err := sqlsites.GoImporter(t.Context(), ".", fset, "context", "github.com/jackc/pgx/v5")
	if err != nil {
		t.Fatal(err)
	}
	return imports
}

func fixtureLoader(imports types.Importer) func(string) (*Census, error) {
	return func(root string) (*Census, error) {
		files := os.DirFS(filepath.Join(root, "packages/envoy/internal/dispatch/tables"))
		records, err := fs.Sub(files, "records")
		if err != nil {
			return nil, err
		}
		owners, err := fs.Sub(files, "owners")
		if err != nil {
			return nil, err
		}
		set, err := tables.LoadFS(os.DirFS(root), records, owners)
		if err != nil {
			return nil, err
		}
		return load(root, set, token.NewFileSet(), imports)
	}
}

func setupFixtureRepo(t *testing.T) (string, *base) {
	t.Helper()
	root := t.TempDir()
	writeFile(t, root, ".dispatch/architecture/dispatch-server.md", "---\ntitle: Dispatch\n---\n")
	writeFile(t, root, ".dispatch/architecture/dispatch-alpha.md", "---\ntitle: Alpha\nparent: dispatch-server\npaths:\n  - packages/envoy/internal/dispatch/alphastore\n---\n")
	writeFile(t, root, ".dispatch/architecture/dispatch-api.md", "---\ntitle: API\nparent: dispatch-server\npaths:\n  - packages/envoy/internal/dispatch/api\n---\n")
	writeFile(t, root, "packages/envoy/internal/dispatch/tables/owners/alpha.yaml", "owner: alpha\nfunctions: [write_entry]\n")
	writeFile(t, root, "packages/envoy/internal/dispatch/tables/owners/api.yaml", "owner: api\nfunctions: [api_write]\n")
	writeFile(t, root, "packages/envoy/internal/dispatch/tables/records/entries.yaml", "table: entries\nowner: alpha\nclass: entity\nlifecycle: lasting\nas_of: refused-under-cut\n")
	writeFile(t, root, "packages/envoy/internal/dispatch/tables/baseline/_rules.txt", "dynamic\nimport\nowner\nplace\n")
	writeFile(t, root, "packages/envoy/internal/dispatch/tables/baseline/_cutoff.txt", "pull-request=100\nmigration=200\n")
	const storeSrc = "package alphastore\n\nfunc StoreOK() { _ = \"insert into entries values (1)\" }\n"
	const apiSrc = "package api\n\nfunc Listed() { _ = \"select * from entries\" }\n"
	writeFile(t, root, "packages/envoy/internal/dispatch/alphastore/store.go", storeSrc)
	writeFile(t, root, "packages/envoy/internal/dispatch/api/handler.go", apiSrc)
	writeFile(t, root, "packages/envoy/internal/dispatch/tables/baseline/api.txt", "place func Listed sites=1 writes=\n")

	baseLists, err := readLists(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	b := &base{
		lists:  baseLists,
		owners: map[string]string{"entries": "alpha"},
		blobs: map[string]string{
			"packages/envoy/internal/dispatch/api/handler.go":      blobID([]byte(apiSrc), 40),
			"packages/envoy/internal/dispatch/alphastore/store.go": blobID([]byte(storeSrc), 40),
		},
	}
	return root, b
}

func judgeFixture(t *testing.T, root string, b *base, numbers []int, loader func(string) (*Census, error)) []string {
	t.Helper()
	census, err := loader(root)
	if err != nil {
		t.Fatal(err)
	}
	head, err := readLists(census.Repo)
	if err != nil {
		t.Fatal(err)
	}
	return judge{census: census, head: head, base: b, numbers: numbers}.refusals()
}

// runPrinted runs the command with flag that the refusals print, for pull request 42 and the file
// named changed.
func runPrinted(t *testing.T, root string, loader func(string) (*Census, error), refusals []string, flag, changed string) {
	t.Helper()
	list := filepath.Join(t.TempDir(), "files.txt")
	if err := os.WriteFile(list, []byte(changed+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, match := range regexp.MustCompile("`"+regexp.QuoteMeta(command)+"([^`]*)`").FindAllStringSubmatch(strings.Join(refusals, "\n"), -1) {
		args := strings.Fields(strings.NewReplacer("<file-list>", list, "<n>", "42").Replace(match[1]))
		if args[0] != flag {
			continue
		}
		var out bytes.Buffer
		if err := run(append(args, "-root", root), &out, &out, loader); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out.String())
		}
		return
	}
	t.Fatalf("no refusal prints a command with %s: %v", flag, refusals)
}

func TestRemediesEndRefusals(t *testing.T) {
	loader := fixtureLoader(testExports(t, token.NewFileSet()))

	t.Run("stale line lowered by -baseline", func(t *testing.T) {
		root, b := setupFixtureRepo(t)
		writeFile(t, root, "packages/envoy/internal/dispatch/api/handler.go", "package api\n\nfunc Listed() {}\n")
		refusals := judgeFixture(t, root, b, nil, loader)
		got := strings.Join(refusals, "\n")
		if len(refusals) != 1 || !strings.Contains(got, "Listed") || !strings.Contains(got, lowerCommand) {
			t.Fatalf("stale refusal = %q; want Listed and %q", got, lowerCommand)
		}
		runPrinted(t, root, loader, refusals, "-baseline", "")
		if refusals := judgeFixture(t, root, b, nil, loader); len(refusals) != 0 {
			t.Fatalf("after -baseline: %v", refusals)
		}
	})

	t.Run("new API SQL refused and admitted by -baseline-add-files for older PR", func(t *testing.T) {
		root, b := setupFixtureRepo(t)
		writeFile(t, root, "packages/envoy/internal/dispatch/api/handler.go",
			"package api\n\nfunc Listed() { _ = \"select * from entries\"; _ = \"select 1\" }\n\nfunc Added() { _ = \"select * from entries\" }\n")
		refusals := judgeFixture(t, root, b, []int{42}, loader)
		got := strings.Join(refusals, "\n")
		for _, want := range []string{
			"packages/envoy/internal/dispatch/api/handler.go",
			"place",
			"Listed",
			"Added",
			"packages/envoy/internal/dispatch/alphastore",
			"-baseline-add-files",
			"-pull-request",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("refusal missing %q:\n%s", want, got)
			}
		}
		runPrinted(t, root, loader, refusals, "-baseline-add-files", "packages/envoy/internal/dispatch/api/handler.go")
		if refusals := judgeFixture(t, root, b, []int{42}, loader); len(refusals) != 0 {
			t.Fatalf("with PR 42 after remedy: %v", refusals)
		}
		if refusals := judgeFixture(t, root, b, nil, loader); len(refusals) == 0 {
			t.Fatal("without run PR number: want refusal")
		}
		if refusals := judgeFixture(t, root, b, []int{43}, loader); len(refusals) == 0 {
			t.Fatal("with wrong run PR number: want refusal")
		}
	})

	t.Run("dynamic SQL in store refused with file, function, and rule", func(t *testing.T) {
		root, b := setupFixtureRepo(t)
		writeFile(t, root, "packages/envoy/internal/dispatch/alphastore/store.go",
			"package alphastore\n\nimport \"context\"\n\ntype runner interface{ Exec(context.Context, string, ...any) error }\n\nfunc StoreDynamic(ctx context.Context, r runner, s string) { _ = r.Exec(ctx, \"select \"+s) }\n")
		refusals := judgeFixture(t, root, b, nil, loader)
		got := strings.Join(refusals, "\n")
		for _, want := range []string{"alphastore/store.go", "dynamic", "StoreDynamic"} {
			if !strings.Contains(got, want) {
				t.Errorf("dynamic refusal missing %q:\n%s", want, got)
			}
		}
	})

	t.Run("pgx import outside store refused without function name and admitted by remedy", func(t *testing.T) {
		root, b := setupFixtureRepo(t)
		writeFile(t, root, "packages/envoy/internal/dispatch/api/pgx_extra.go",
			"package api\n\nimport _ \"github.com/jackc/pgx/v5\"\n")
		refusals := judgeFixture(t, root, b, []int{42}, loader)
		got := strings.Join(refusals, "\n")
		if !strings.Contains(got, "api/pgx_extra.go") || !strings.Contains(got, ": import:") || strings.Contains(got, "func ") {
			t.Fatalf("import refusal = %q; want file, import rule, and no function", got)
		}
		runPrinted(t, root, loader, refusals, "-baseline-add-files", "packages/envoy/internal/dispatch/api/pgx_extra.go")
		if refusals := judgeFixture(t, root, b, []int{42}, loader); len(refusals) != 0 {
			t.Fatalf("after import remedy: %v", refusals)
		}
	})

	t.Run("a listed function moves to another package and receiver", func(t *testing.T) {
		root, b := setupFixtureRepo(t)
		writeFile(t, root, "packages/envoy/internal/dispatch/api/handler.go", "package api\n")
		writeFile(t, root, "packages/envoy/internal/dispatch/api/moved/moved.go",
			"package moved\n\ntype T struct{}\n\nfunc (T) Listed() { _ = \"select * from entries\" }\n")
		refusals := judgeFixture(t, root, b, nil, loader)
		if len(refusals) != 2 {
			t.Fatalf("refusals = %v; want the missing line and the stale one", refusals)
		}
		runPrinted(t, root, loader, refusals, "-baseline-init", "")
		if refusals := judgeFixture(t, root, b, nil, loader); len(refusals) != 0 {
			t.Fatalf("after -baseline-init: %v", refusals)
		}
	})

	t.Run("a second function with a listed name needs a number", func(t *testing.T) {
		root, b := setupFixtureRepo(t)
		writeFile(t, root, "packages/envoy/internal/dispatch/api/moved/moved.go",
			"package moved\n\nfunc Listed() { _ = \"select * from entries\" }\n")
		runPrinted(t, root, loader, judgeFixture(t, root, b, nil, loader), "-baseline-init", "")
		refusals := judgeFixture(t, root, b, []int{42}, loader)
		if len(refusals) != 1 || !strings.Contains(refusals[0], "api/moved/moved.go") || !strings.Contains(refusals[0], "place func Listed sites=1 writes=") {
			t.Fatalf("refusals = %v; want the new line alone", refusals)
		}
	})

	t.Run("a change that gives a table to another owner lists the old owner's writes", func(t *testing.T) {
		root, b := setupFixtureRepo(t)
		writeFile(t, root, "packages/envoy/internal/dispatch/tables/records/entries.yaml",
			"table: entries\nowner: api\nclass: entity\nlifecycle: lasting\nas_of: refused-under-cut\n")
		refusals := judgeFixture(t, root, b, nil, loader)
		got := strings.Join(refusals, "\n")
		if len(refusals) != 1 || !strings.Contains(got, "alphastore/store.go") || !strings.Contains(got, `module "alpha"`) || !strings.Contains(got, `owner "api"`) {
			t.Fatalf("refusals = %v; want the write of alpha to a table of api", refusals)
		}
		runPrinted(t, root, loader, refusals, "-baseline-init", "")
		if refusals := judgeFixture(t, root, b, nil, loader); len(refusals) != 0 {
			t.Fatalf("after -baseline-init: %v", refusals)
		}
		b.owners["entries"] = "api"
		if refusals := judgeFixture(t, root, b, nil, loader); len(refusals) == 0 {
			t.Fatal("the same line passes where the base already has the new owner")
		}
	})

	t.Run("function baseline exactness and PR admission", func(t *testing.T) {
		root, b := setupFixtureRepo(t)
		writeFile(t, root, "packages/envoy/internal/dispatch/tables/records/entries.yaml",
			"table: entries\nowner: alpha\nclass: entity\nlifecycle: lasting\nas_of: refused-under-cut\nwritten_by: [api_write]\n")
		writeFile(t, root, "packages/envoy/internal/dispatch/store/migrations/0001_api_write.up.sql",
			"create function api_write() returns void language sql as $$ delete from entries $$;\n")
		if refusals := judgeFixture(t, root, b, nil, loader); len(refusals) == 0 {
			t.Fatal("unlisted foreign SQL function: want refusal")
		}
		writeFile(t, root, "packages/envoy/internal/dispatch/tables/baseline/_functions.txt",
			"owner function api_write writes=entries\n")
		if refusals := judgeFixture(t, root, b, nil, loader); len(refusals) == 0 {
			t.Fatal("new _functions.txt line without PR: want refusal")
		}
		writeFile(t, root, "packages/envoy/internal/dispatch/tables/baseline/_functions.txt",
			"owner function api_write writes=entries pr=42\n")
		if refusals := judgeFixture(t, root, b, []int{42}, loader); len(refusals) != 0 {
			t.Fatalf("new _functions.txt line with PR 42 and changed migration: %v", refusals)
		}
	})
}

func TestCommandFlagValidation(t *testing.T) {
	noop := func(string) (*Census, error) { return nil, nil }
	for _, args := range [][]string{
		nil,
		{"-baseline", "-check"},
		{"-baseline-add-files", "files.txt"},
		{"-pull-request", "42"},
		{"-baseline", "extra"},
	} {
		var out, errOut bytes.Buffer
		if err := run(args, &out, &errOut, noop); err == nil {
			t.Errorf("run(%v) succeeded; want usage error", args)
		}
	}
}

func TestReadBaseStatesAndPullRequests(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := os.WriteFile(state, []byte("none\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := readBase(state, "", true); err != nil || b != nil {
		t.Fatalf("state=none: %v, %v", b, err)
	}
	if err := os.WriteFile(state, []byte("unset\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := readBase(state, "", false); err != nil || b != nil {
		t.Fatalf("state=unset optional: %v, %v", b, err)
	}
	if _, err := readBase(state, "", true); err == nil {
		t.Fatal("state=unset required succeeded")
	}
	if err := os.WriteFile(state, []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := readBase(state, "", true); err != nil || b != nil {
		t.Fatalf("state=base with no list: %v, %v", b, err)
	}

	writeFile(t, filepath.Join(dir, "files"), "packages/envoy/internal/dispatch/tables/baseline/_rules.txt", "place\n")
	writeFile(t, filepath.Join(dir, "files"), "packages/envoy/internal/dispatch/tables/baseline/_cutoff.txt", "pull-request=100\nmigration=200\n")
	writeFile(t, filepath.Join(dir, "files"), "packages/envoy/internal/dispatch/tables/records/entries.yaml", "table: entries\nowner: alpha\n")
	srcDir := t.TempDir()
	srcState := filepath.Join(srcDir, "state")
	oid := blobID([]byte("package api\n"), 40)
	if err := os.WriteFile(srcState, []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "blobs"), []byte(oid+"\tpackages/envoy/a.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := readBase(state, srcState, true)
	if err != nil || b == nil || b.owners["entries"] != "alpha" || b.blobs["packages/envoy/a.go"] != oid {
		t.Fatalf("loaded base = %+v, %v", b, err)
	}
	line := filepath.Join(dir, "files", filepath.FromSlash(tables.BaselineDir), "api.txt")
	target := filepath.Join(t.TempDir(), "api.txt")
	if err := os.WriteFile(target, []byte("place func Probe sites=1 writes=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, line); err != nil {
		t.Fatal(err)
	}
	if b, err := readBase(state, srcState, true); err != nil || len(b.files["api.txt"]) != 1 {
		t.Fatalf("base list in Bazel-style symlink: %v, %v", b, err)
	}

	prFile := filepath.Join(dir, "pull_requests")
	if err := os.WriteFile(prFile, []byte("12\n34\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readNumbers(prFile)
	if err != nil || len(got) != 2 || got[0] != 12 || got[1] != 34 {
		t.Fatalf("readNumbers = %v, %v", got, err)
	}
	if err := os.WriteFile(prFile, []byte("bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readNumbers(prFile); err == nil {
		t.Fatal("accepted invalid pull request number")
	}
}
