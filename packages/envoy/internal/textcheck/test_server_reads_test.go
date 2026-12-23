package textcheck

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// testdbImport is the package that reads the test server's variables (testdb.Server): the variable
// that names the Postgres server, and the one that names another variable in its place.
const testdbImport = "github.com/sjawhar/envoy/internal/testpg/testdb"

// testdbTree is testdb's own tree, whose files are the reader itself.
const testdbTree = "internal/testpg/testdb/"

// serverVariables are the test server's variables, by their testdb constants.
var serverVariables = map[string]string{
	"DatabaseURLEnv":     testdb.DatabaseURLEnv,
	"DatabaseURLFromEnv": testdb.DatabaseURLFromEnv,
}

// serverReads walks every Go file under root, test files included, testdata and node_modules
// passed over, and returns each place outside testdb's tree that reads a test server variable for
// itself, as "<path>:<line> <what>": a variable's name written as a literal, where testdb's
// constant would do; a constant passed to an environment reader (environmentReaders); or a
// constant in a list of strings, the form of a test that reads each variable of a list in a loop.
// The list rule does not read the loop: a list that only clears the variables for a child is
// found too, so such a clear names each variable on its own (outbox's
// TestTheClaimRowSkipsWithoutADatabase compares each name). A
// read takes DISPATCH_TEST_DATABASE_URL as the server, so a test of a binary whose server
// DISPATCH_TEST_DATABASE_URL_FROM names (api_pg_stat_test, which sets no other) skips or fails
// where testdb.Server answers the server. A file that names neither variable is not parsed.
func serverReads(root string) (reads []string, read int, err error) {
	fileSet := token.NewFileSet()
	err = filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if at != root && (entry.Name() == "testdata" || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(at, ".go") || strings.Contains(filepath.ToSlash(at), testdbTree) {
			return nil
		}
		source, err := os.ReadFile(at)
		if err != nil {
			return err
		}
		if !namesAServerVariable(source) {
			return nil
		}
		file, err := parser.ParseFile(fileSet, at, source, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		read++
		reads = append(reads, fileServerReads(file, fileSet)...)
		return nil
	})
	return reads, read, err
}

// fileServerReads is serverReads' finding in one parsed file.
func fileServerReads(file *ast.File, fileSet *token.FileSet) (reads []string) {
	at := func(node ast.Node, what string) {
		position := fileSet.Position(node.Pos())
		reads = append(reads, filepath.ToSlash(position.Filename)+":"+strconv.Itoa(position.Line)+" "+what)
	}
	testdbNames := importNames(file, testdbImport)
	readers := map[string][]string{}
	for importPath, names := range environmentReaders {
		for name := range importNames(file, importPath) {
			readers[name] = names
		}
	}
	// constant is the testdb constant node names, or "".
	constant := func(node ast.Expr) string {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return ""
		}
		if pkg, ok := selector.X.(*ast.Ident); ok && testdbNames[pkg.Name] && serverVariables[selector.Sel.Name] != "" {
			return selector.Sel.Name
		}
		return ""
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.BasicLit:
			if node.Kind != token.STRING {
				return true
			}
			if value, err := strconv.Unquote(node.Value); err == nil {
				for name, variable := range serverVariables {
					if value == variable {
						at(node, "the literal "+node.Value+" (testdb."+name+")")
					}
				}
			}
		case *ast.CallExpr:
			selector, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := selector.X.(*ast.Ident)
			if !ok || !slices.Contains(readers[pkg.Name], selector.Sel.Name) {
				return true
			}
			for _, argument := range node.Args {
				if name := constant(argument); name != "" {
					at(argument, pkg.Name+"."+selector.Sel.Name+"(testdb."+name+")")
				}
			}
		case *ast.CompositeLit:
			list, ok := node.Type.(*ast.ArrayType)
			if !ok {
				return true
			}
			if element, ok := list.Elt.(*ast.Ident); !ok || element.Name != "string" {
				return true
			}
			for _, element := range node.Elts {
				if name := constant(element); name != "" {
					at(element, "testdb."+name+" in a list of strings")
				}
			}
		}
		return true
	})
	return reads
}

// Every test reads the Postgres server it runs on through testdb.Server, which takes the variable
// DISPATCH_TEST_DATABASE_URL_FROM names where that one is set: no Go file of the module reads
// DISPATCH_TEST_DATABASE_URL for itself, which skips or fails a test of api_pg_stat_test's binary.
func TestEveryTestServerReadGoesThroughTestdb(t *testing.T) {
	t.Parallel()
	reads, read, err := serverReads(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// The module's files that name the variables, testdb's own left out, are each a reader's
	// caller: a walk that parsed none of them saw nothing.
	if read == 0 {
		t.Fatal("the walk parsed no Go file that names a test server variable: it saw nothing")
	}
	if len(reads) > 0 {
		t.Errorf("Go files read a test server variable for themselves, so a run that sets only %s skips or fails them; read the server with testdb.SkipWithoutServer (or testdb.Server) and name its variable with testdb.DatabaseURLEnv where none is set:\n%s",
			testdb.DatabaseURLFromEnv, strings.Join(reads, "\n"))
	}
}

// namesAServerVariable is whether source holds a test server variable's name, or its testdb
// constant's: the files serverReads parses.
func namesAServerVariable(source []byte) bool {
	for constant, variable := range serverVariables {
		if bytes.Contains(source, []byte(constant)) || bytes.Contains(source, []byte(variable)) {
			return true
		}
	}
	return false
}
