package dispatchstack

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// fakeEntry is one fake of fakes.json (its "about" member says what each member is).
type fakeEntry struct {
	Product          string            `json:"product"`
	Fake             string            `json:"fake"`
	ContractTestFile string            `json:"contractTestFile"`
	Test             string            `json:"test"`
	Dir              string            `json:"dir"`
	Env              map[string]string `json:"env"`
	Command          string            `json:"command"`
}

// repositoryRoot is the repository's root, from this package's directory.
const repositoryRoot = "../../../.."

// The fakes the launcher starts and fakes.json name the same products, in one order, and each
// entry names the package of the fake the launcher builds, a contract test file that exists and
// declares the named test, and the go test command that runs that test from packages/envoy.
func TestEachFakeTheLauncherStartsHasItsContractTest(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("fakes.json")
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var listed struct {
		About string      `json:"about"`
		Fakes []fakeEntry `json:"fakes"`
	}
	if err := decoder.Decode(&listed); err != nil {
		t.Fatalf("fakes.json: %v", err)
	}
	var registry, named []string
	for _, product := range fakeProducts {
		registry = append(registry, product.product)
	}
	for _, entry := range listed.Fakes {
		named = append(named, entry.Product)
	}
	if want := []string{"envoy", "github", "broker", "embedder"}; !reflect.DeepEqual(registry, want) || !reflect.DeepEqual(named, want) {
		t.Fatalf("the launcher starts the fakes of %v and fakes.json names %v, not each of %v", registry, named, want)
	}
	for index, entry := range listed.Fakes {
		t.Run(entry.Product, func(t *testing.T) {
			fake := fakeProducts[index].build(fakeInput{})
			defer fake.Close()
			module := "github.com/sjawhar/envoy/"
			built := reflect.TypeOf(fake).Elem().PkgPath()
			if got := "packages/envoy/" + strings.TrimPrefix(built, module); !strings.HasPrefix(built, module) || got != entry.Fake {
				t.Errorf("the launcher builds a fake of %s, and fakes.json names %s", built, entry.Fake)
			}
			if _, err := os.Stat(filepath.Join(repositoryRoot, entry.Fake)); err != nil {
				t.Errorf("the fake's package: %v", err)
			}
			if !strings.HasSuffix(entry.ContractTestFile, "_test.go") {
				t.Errorf("the contract test file %s is no test file", entry.ContractTestFile)
			}
			source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(repositoryRoot, entry.ContractTestFile), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("the contract test file: %v", err)
			}
			if !declaresTest(source, entry.Test) {
				t.Errorf("%s declares no func %s(t *testing.T)", entry.ContractTestFile, entry.Test)
			}
			if entry.Dir != "packages/envoy" {
				t.Errorf("the command runs from %s, not packages/envoy", entry.Dir)
			}
			pkg := "./" + strings.TrimPrefix(filepath.Dir(entry.ContractTestFile), "packages/envoy/") + "/"
			if want := "go test -count=1 -run '^" + entry.Test + "$' " + pkg; entry.Command != want {
				t.Errorf("the command is %q, not %q", entry.Command, want)
			}
		})
	}
}

// declaresTest is whether file declares the top-level test function name, taking a *testing.T.
func declaresTest(file *ast.File, name string) bool {
	for _, decl := range file.Decls {
		function, ok := decl.(*ast.FuncDecl)
		if !ok || function.Recv != nil || function.Name.Name != name || len(function.Type.Params.List) != 1 {
			continue
		}
		pointer, ok := function.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			continue
		}
		if selector, ok := pointer.X.(*ast.SelectorExpr); ok && selector.Sel.Name == "T" {
			if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "testing" {
				return true
			}
		}
	}
	return false
}
