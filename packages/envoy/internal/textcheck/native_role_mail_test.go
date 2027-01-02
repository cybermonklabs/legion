package textcheck

import (
	"errors"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	nativeClientProgram = regexp.MustCompile(`^"//packages/envoy/([^:"]+):__pkg__",`)
	roleMailPrograms    []string
)

func roleMailUses(directory string) (uses []string, err error) {
	importsLibrary := false
	read, err := goFiles([]string{directory}, true, func(_ string, file *ast.File, fileSet *token.FileSet) {
		importsLibrary = importsLibrary || len(importNames(file, "github.com/sjawhar/envoy/nativeclient")) > 0
		ast.Inspect(file, func(node ast.Node) bool {
			var name *ast.Ident
			switch node := node.(type) {
			case *ast.SelectorExpr:
				name = node.Sel
			case *ast.KeyValueExpr:
				name, _ = node.Key.(*ast.Ident)
			}
			if name != nil && (name.Name == "Roles" || name.Name == "Claim") {
				uses = append(uses, filepath.Base(fileSet.Position(name.Pos()).Filename)+" "+name.Name)
			}
			return true
		})
	})
	switch {
	case err == nil && read == 0:
		err = errors.New("this test finds no Go file there: under Bazel, its go_files belong in the data of textcheck_test")
	case !importsLibrary:
		uses = nil
	}
	return uses, err
}

func TestOnlyAListedProgramTakesRoleMail(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../nativeclient/BUILD.bazel")
	if err != nil {
		t.Fatal(err)
	}
	_, library, _ := strings.Cut(string(raw), "    name = \"nativeclient\",\n")
	library, _, _ = strings.Cut(library, "\n)")
	_, list, _ := strings.Cut(library, "    visibility = [\n")
	list, _, closed := strings.Cut(list, "\n    ]")
	if !closed {
		t.Fatal("nativeclient/BUILD.bazel holds no list of the programs that may import the library")
	}
	for line := range strings.Lines(list) {
		line = strings.TrimSpace(line)
		entry := nativeClientProgram.FindStringSubmatch(line)
		if entry == nil {
			t.Errorf("%s is not the entry of one package of packages/envoy", line)
			continue
		}
		if entry[1] == "nativeclient" || slices.Contains(roleMailPrograms, entry[1]) {
			continue
		}
		if uses, err := roleMailUses(filepath.Join("../..", entry[1])); err != nil || len(uses) > 0 {
			t.Errorf("%s is not in roleMailPrograms: it uses what brings role mail, %q, or cannot be read: %v. nativeclient/doc.go says when a program may take it", entry[1], uses, err)
		}
	}
}

func TestEachWayToRoleMailIsSeen(t *testing.T) {
	t.Parallel()
	for body, want := range map[string][]string{
		"var c = nativeclient.Config{Roles: roles}":               {"program.go Roles"},
		"func f(c *nativeclient.Config) { c.Roles = roles }":      {"program.go Roles"},
		"func f(s *nativeclient.Session) { s.Claim(role, true) }": {"program.go Claim"},
		"func f(s *nativeclient.Session) { g(s.Claim) }":          {"program.go Claim"},
		"var c = nativeclient.Config{Session: id}":                nil,
	} {
		root := t.TempDir()
		for name, source := range map[string]string{
			"program.go":      "package program\nimport \"github.com/sjawhar/envoy/nativeclient\"\n" + body + "\n",
			"program_test.go": "package program\nvar c = Config{Roles: roles}\n",
		} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(source), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if uses, err := roleMailUses(root); err != nil || !slices.Equal(uses, want) {
			t.Errorf("%s: uses %q and %v, want %q", body, uses, err, want)
		}
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "service.go"), []byte("package service\nfunc f(e endpoint) { e.Claim(role) }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if uses, err := roleMailUses(root); err != nil || uses != nil {
		t.Errorf("a package whose program does not import the library: uses %q and %v, want none", uses, err)
	}
	if uses, err := roleMailUses(t.TempDir()); err == nil {
		t.Errorf("a directory with no Go file: uses %q and no error, want it refused", uses)
	}
}
