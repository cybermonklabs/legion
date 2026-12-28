package main

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/tools/testkeys/internal/golist"
)

// sourceReaders are the packages that read Go source as text for the package that imports them.
var sourceReaders = regexp.MustCompile(`^(go/(build|parser|scanner)|golang\.org/x/tools/go/(packages|analysis(/.*)?))$`)

// constraints gives the //go:build line of each Go file of ours in the binary, or why one cannot be read. An
// edit to one that still holds changes nothing that is compiled, and makes a test run again all the same:
// tools/tagged-tests picks the tests of a tag by these lines.
func constraints(root string, bin *golist.Binary) (lines []string, why string) {
	for _, p := range bin.Packages {
		if !p.Own {
			continue
		}
		for _, name := range p.GoFiles {
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.PackageClauseOnly|parser.ParseComments)
			if err != nil {
				return nil, fmt.Sprintf("the build constraint of a source of the binary cannot be read: %v", err)
			}
			rel, err := filepath.Rel(root, name)
			if err != nil {
				return nil, fmt.Sprintf("a source of the binary is not in the checkout: %v", err)
			}
			for _, group := range file.Comments {
				for _, c := range group.List {
					if c.Pos() < file.Package && constraint.IsGoBuild(c.Text) {
						lines = append(lines, "constraint "+filepath.ToSlash(rel)+" "+c.Text)
					}
				}
			}
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(lines))), ""
}

var verb = regexp.MustCompile(`%[-+# 0-9.*]*[a-zA-Z%]`)

// madeBy gives the compiled files whose name a format such as "%s.go" can make. A message that ends with the
// name of a file, such as "want %q in main.go", makes none.
func (v *bazelView) madeBy(format string) []string {
	pattern, at := "^", 0
	for _, m := range verb.FindAllStringIndex(format, -1) {
		pattern += regexp.QuoteMeta(format[at:m[0]])
		if strings.ContainsRune("bcdoOxX", rune(format[m[1]-1])) {
			pattern += "[-+0-9A-Fa-f]*"
		} else {
			pattern += ".*"
		}
		at = m[1]
	}
	name := regexp.MustCompile(pattern + regexp.QuoteMeta(format[at:]) + "$")
	return slices.DeleteFunc(slices.Clone(v.compiled), func(c string) bool { return !name.MatchString(path.Base(c)) })
}

// readAsText gives the compiled Go files among what the test gets that its own package can read as text. An
// edit there can change a result and no declaration that the test uses. It gives all of them where the test
// gets the go command, which it can run over its package, or where the package imports a reader of Go source
// or holds a pattern such as "*.go"; and otherwise those that a string in it names or can make. It does not
// see a file that the test reads with no word of it in its own package, as through a helper of another
// package that lists a directory (README.md).
func (v *bazelView) readAsText(bin *golist.Binary) []string {
	if v.goCommand {
		return slices.Clone(v.compiled)
	}
	var out []string
	for _, p := range bin.Tests {
		for _, name := range p.GoFiles {
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
			if err != nil {
				return slices.Clone(v.compiled)
			}
			all := slices.ContainsFunc(file.Imports, func(i *ast.ImportSpec) bool {
				of, _ := strconv.Unquote(i.Path.Value)
				return sourceReaders.MatchString(of)
			})
			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, _ := strconv.Unquote(lit.Value)
				if text = strings.TrimSuffix(text, "$"); !strings.HasSuffix(text, ".go") {
					return true
				}
				base := path.Base(text)
				all = all || base == ".go" || strings.HasPrefix(base, "_") || strings.ContainsAny(base, `*?[]\`)
				if strings.Contains(base, "%") {
					out = append(out, v.madeBy(base)...)
					return true
				}
				text = path.Clean(text)
				for strings.HasPrefix(text, "../") {
					text = text[3:]
				}
				for _, c := range v.compiled {
					if c == text || strings.HasSuffix(c, "/"+text) {
						out = append(out, c)
					}
				}
				return true
			})
			if all {
				return slices.Clone(v.compiled)
			}
		}
	}
	return out
}
