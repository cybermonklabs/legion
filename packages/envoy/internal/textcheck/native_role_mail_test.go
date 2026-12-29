package textcheck

//ci:reads packages/envoy/nativeclient/BUILD.bazel TestAProgramTakesRoleMailOnlyWhereTheImportListSaysSo the test reads the list of the library's programs
//ci:reads packages/envoy/cmd/envoy-probe/probe/*.go !**/*_test.go TestAProgramTakesRoleMailOnlyWhereTheImportListSaysSo roleMailUses walks each program of that list

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var nativeClientProgram = regexp.MustCompile(`^"//packages/envoy/([^:"]+):__pkg__",(?:  # (.+))?$`)

func roleMailUses(directory string) (uses []string, err error) {
	_, err = goFiles([]string{directory}, true, func(_ string, file *ast.File, fileSet *token.FileSet) {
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
	return uses, err
}

func TestAProgramTakesRoleMailOnlyWhereTheImportListSaysSo(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../nativeclient/BUILD.bazel")
	if err != nil {
		t.Fatal(err)
	}
	_, list, _ := strings.Cut(string(raw), "    visibility = [\n")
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
		if entry[1] == "nativeclient" {
			continue
		}
		uses, err := roleMailUses(filepath.Join("../..", entry[1]))
		if err != nil {
			t.Error(err)
		}
		switch entry[2] {
		case "takes role mail":
		case "takes no role mail":
			if len(uses) > 0 {
				t.Errorf("%s says that it takes no role mail, and uses what brings it: %q. nativeclient/doc.go says when a program may take it", entry[1], uses)
			}
		default:
			t.Errorf("the entry of %s does not say whether it takes role mail: %q", entry[1], entry[2])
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
		writeFile(t, filepath.Join(root, "program.go"), "package program\nimport \"github.com/sjawhar/envoy/nativeclient\"\n"+body+"\n")
		writeFile(t, filepath.Join(root, "program_test.go"), "package program\nvar c = Config{Roles: roles}\n")
		if uses, err := roleMailUses(root); err != nil || !slices.Equal(uses, want) {
			t.Errorf("%s: uses %q and %v, want %q", body, uses, err, want)
		}
	}
}
