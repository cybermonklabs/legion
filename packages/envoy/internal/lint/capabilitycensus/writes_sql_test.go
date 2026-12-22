package capabilitycensus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The infra module's pins of the Postgres the Dispatch server's database runs: the Cloud SQL
// version GCP's component makes by default, and the Aurora engine AWS's makes. Each is read from
// this package's directory, as go.mod is (linttest.FromTest), from a file of the infra module,
// which this module cannot import.
const (
	gcpDatabasePin  = "infra/gcp/dispatch.go"
	gcpDatabaseName = "defaultDispatchDatabaseVersion"
	awsDatabasePin  = "infra/aws/aurora.go"
	awsDatabaseName = "auroraEngineVersion"
)

// Each built-in a statement of the capability route may call (readOnlyBuiltins) was read against
// the documentation of every major version of Postgres the Dispatch server's database runs, so a
// new major is read again before its entries pass: postgresMajors is the majors of the infra
// module's pins, and a list of other majors fails.
func TestEachBuiltinIsReadForThePostgresDispatchRuns(t *testing.T) {
	t.Parallel()
	gcp := stringConstant(t, gcpDatabasePin, gcpDatabaseName)
	aws := stringConstant(t, awsDatabasePin, awsDatabaseName)
	major, ok := strings.CutPrefix(gcp, "POSTGRES_")
	if !ok {
		t.Fatalf("%s declares %s = %q, which names no Cloud SQL version of Postgres", gcpDatabasePin, gcpDatabaseName, gcp)
	}
	pinned := []string{major, strings.Split(aws, ".")[0]}
	if fault := majorsFault(pinned, postgresMajors); fault != "" {
		t.Error(fault)
	}
	if majorsFault(pinned, []string{"16", "17"}) == "" {
		t.Errorf("a list of other majors than %q passes", pinned)
	}
}

// majorsFault is why listed, the majors readOnlyBuiltins was read against, is not each major of
// pinned; "" where it is.
func majorsFault(pinned, listed []string) string {
	pinned = slices.Compact(slices.Sorted(slices.Values(pinned)))
	if slices.Equal(pinned, listed) {
		return ""
	}
	return "readOnlyBuiltins was read against Postgres " + strings.Join(listed, " and ") + ", and the Dispatch server's database runs " + strings.Join(pinned, " and ") +
		": read each entry against the documentation of each major it runs, and set postgresMajors to them"
}

// stringConstant is the value of the string constant name the Go file at path, from the module's
// root, declares.
func stringConstant(t *testing.T, path, name string) string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), linttest.FromTest(path), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for index, ident := range value.Names {
				if ident.Name != name || index >= len(value.Values) {
					continue
				}
				if literal, ok := value.Values[index].(*ast.BasicLit); ok && literal.Kind == token.STRING {
					if text, err := strconv.Unquote(literal.Value); err == nil {
						return text
					}
				}
				t.Fatalf("%s declares %s other than as a string literal", path, name)
			}
		}
	}
	t.Fatalf("%s declares no constant %s", path, name)
	return ""
}
