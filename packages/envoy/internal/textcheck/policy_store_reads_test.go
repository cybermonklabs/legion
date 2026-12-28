package textcheck

//ci:reads packages/envoy/cmd/cipher/**/*.go !**/*_test.go !**/testdata/** TestOnlyTheConversionReadsThePolicyStoreStatement policyStoreReads walks the client command
//ci:reads packages/envoy/cmd/cipherd/**/*.go !**/*_test.go !**/testdata/** TestOnlyTheConversionReadsThePolicyStoreStatement policyStoreReads walks the broker command
//ci:reads packages/envoy/internal/cipher/**/*.go !**/*_test.go !**/testdata/** TestOnlyTheConversionReadsThePolicyStoreStatement policyStoreReads walks the broker packages

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// policyStoreReaders is how a Go file reads the profiles file's policy_store statement: by the two methods
// of policy.Profiles, called or taken as a method value; inside that package by the fields they answer
// from; and by the field of the decoded file those are filled from.
var policyStoreReaders = []string{"ConvertsPolicy", "ConvertedApps", "converts", "convertedApps", "PolicyStore"}

// policyStoreReads is each read of the statement in the shipped Go files under roots, as the file, the
// function it is in and the reader's name, sorted, and once for each time it is read. A read outside every
// function is in "package-level". A root may be one file.
func policyStoreReads(roots ...string) ([]string, error) {
	var reads []string
	_, err := goFiles(roots, false, func(at string, file *ast.File, _ *token.FileSet) {
		for _, decl := range file.Decls {
			within := "package-level"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				within = funcName(fn)
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				if selector, ok := node.(*ast.SelectorExpr); ok && slices.Contains(policyStoreReaders, selector.Sel.Name) {
					reads = append(reads, filepath.ToSlash(at)+" "+within+" "+selector.Sel.Name)
				}
				return true
			})
		}
	})
	slices.Sort(reads)
	return reads, err
}

// funcName is the name a read is listed under: a method's receiver type, without its pointer or its type
// parameters, a dot and the method's name, and a function's name alone.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	if name, ok := receiver.(*ast.Ident); ok {
		return name.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// plantedCopy writes the Go file at path into a directory of its own, with each statement of plants put
// first in the body of the function it is keyed by (funcName), and answers the new file's path. A plant
// whose function the file does not hold once fails t, since a plant that went nowhere shows nothing.
func plantedCopy(t *testing.T, path string, plants map[string]string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fileSet := token.NewFileSet()
	file, err := parser.ParseFile(fileSet, path, text, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	type insert struct {
		offset    int
		statement string
	}
	var inserts []insert
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			if statement, planted := plants[funcName(fn)]; planted {
				inserts = append(inserts, insert{fileSet.Position(fn.Body.Lbrace).Offset + 1, statement})
			}
		}
	}
	if len(inserts) != len(plants) {
		t.Fatalf("%s holds %d of the functions %v once each; the plants need every one", path, len(inserts), plants)
	}
	// From the end of the file, so each offset still names the place it was read at.
	slices.SortFunc(inserts, func(a, b insert) int { return b.offset - a.offset })
	for _, at := range inserts {
		text = slices.Concat(text[:at.offset], []byte("\n\t"+at.statement+"\n"), text[at.offset:])
	}
	copied := filepath.Join(t.TempDir(), filepath.Base(path))
	if err := os.WriteFile(copied, text, 0o600); err != nil {
		t.Fatal(err)
	}
	return copied
}

// TestOnlyTheConversionReadsThePolicyStoreStatement: the statement says what a profiles file asks for, and
// never whether the store has converted, which is the store's own to answer. A reader that took the one for
// the other would bring the rules from before the conversion back once a later file leaves the statement
// out. So the shipped code reads it in three places: the load's decision to convert (Current.cedarFor), the
// check of the Apps that conversion moves (Source.population), and the command that prints the descriptor a
// candidate will have (runPolicyDescriptor); and policy.Profiles reads it from the decoded file and answers
// it. Each read is listed by its file and its function, once for each time it is made, so a new reader
// fails here also where it is a second read in a function on the list, or a read in another function of a
// file on the list. It is added to the list only if it is one of those three.
//
// The controls are a file of one more reader, and copies of current.go and profiles.go, each with one more
// read in a function on the list and one in another of the file's functions, by a method value, a call and
// the field behind the method: the same walk reports each of them.
func TestOnlyTheConversionReadsThePolicyStoreStatement(t *testing.T) {
	t.Parallel()
	reads, err := policyStoreReads("../../cmd/cipher", "../../cmd/cipherd", "../cipher")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{
		"../../cmd/cipherd/policyconfig.go runPolicyDescriptor ConvertsPolicy",
		"../cipher/cedarsource/population.go Source.population ConvertedApps",
		"../cipher/policy/current.go Current.cedarFor ConvertsPolicy",
		"../cipher/policy/profiles.go Profiles.ConvertedApps convertedApps",
		"../cipher/policy/profiles.go Profiles.ConvertsPolicy converts",
		"../cipher/policy/profiles.go Profiles.fileRead PolicyStore",
		"../cipher/policy/profiles.go Profiles.fileRead PolicyStore",
		"../cipher/policy/profiles.go Profiles.fileRead convertedApps",
		"../cipher/policy/profiles.go Profiles.fileRead converts",
		"../cipher/policy/profilesfile.go decodeProfiles PolicyStore",
	}; !slices.Equal(reads, want) {
		t.Errorf("the shipped code reads the policy_store statement at %q; want %q alone", reads, want)
	}

	planted := t.TempDir()
	source := "package planted\n\nfunc unconverted(p interface{ ConvertsPolicy() bool }) bool { return !p.ConvertsPolicy() }\n"
	if err := os.WriteFile(filepath.Join(planted, "planted.go"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	caught, err := policyStoreReads(planted)
	if want := []string{filepath.ToSlash(filepath.Join(planted, "planted.go")) + " unconverted ConvertsPolicy"}; err != nil || !slices.Equal(caught, want) {
		t.Errorf("the walk over one planted reader reports %q, %v; want %q", caught, err, want)
	}

	// Each plant reads by a name its file already reads by, so a walk keyed by the file alone reports none
	// of them, and one that counts a function's reads once misses the plant in the listed function.
	for _, c := range []struct {
		shipped string
		plants  map[string]string
		added   []string // the read each plant adds, by its function and its name
	}{
		{"../cipher/policy/current.go", map[string]string{
			"Current.cedarFor":           "again := c.loader.Profiles.ConvertsPolicy; _ = again",
			"Current.recordedConversion": "_ = c.loader.Profiles.ConvertsPolicy()",
		}, []string{"Current.cedarFor ConvertsPolicy", "Current.recordedConversion ConvertsPolicy"}},
		{"../cipher/policy/profiles.go", map[string]string{
			"Profiles.ConvertsPolicy": "_ = p.converts",
			"Profiles.Generation":     "_ = p.converts",
		}, []string{"Profiles.ConvertsPolicy converts", "Profiles.Generation converts"}},
	} {
		copied := plantedCopy(t, c.shipped, c.plants)
		before, err := policyStoreReads(c.shipped)
		if err != nil {
			t.Fatal(err)
		}
		after, err := policyStoreReads(copied)
		if err != nil {
			t.Fatal(err)
		}
		for i, read := range after {
			if rest, in := strings.CutPrefix(read, filepath.ToSlash(copied)+" "); in {
				after[i] = c.shipped + " " + rest
			}
		}
		want := slices.Clone(before)
		for _, read := range c.added {
			want = append(want, c.shipped+" "+read)
		}
		slices.Sort(want)
		if len(before) == 0 || !slices.Equal(after, want) {
			t.Errorf("the walk over %s with two planted reads reports %q, and %q without them; want %q", c.shipped, after, before, want)
		}
	}
}
