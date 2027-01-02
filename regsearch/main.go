// Command regsearch lists every string literal in the given Go files that calls
// a pg_advisory or pg_try_advisory function, or a function named on its command line.
package main

import (
	"bufio"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strings"
)

func main() {
	names := strings.Split(os.Args[1], ",")
	for i, n := range names {
		names[i] = regexp.QuoteMeta(n)
	}
	call := regexp.MustCompile(`(?i)\b(pg_(try_)?advisory\w*|` + strings.Join(names, "|") + `)\s*\(`)
	word := regexp.MustCompile(`(?i)\b(pg_(try_)?advisory\w*|` + strings.Join(names, "|") + `)\b`)
	fset := token.NewFileSet()
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<20)
	for in.Scan() {
		path := in.Text()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			fmt.Fprintln(os.Stderr, "parse:", err)
			os.Exit(2)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			kind := ""
			switch {
			case call.MatchString(lit.Value):
				kind = "CALL"
			case word.MatchString(lit.Value):
				kind = "NAME"
			default:
				return true
			}
			m := word.FindString(lit.Value)
			fmt.Printf("%s\t%s\t%s\n", kind, fset.Position(lit.Pos()), m)
			return true
		})
	}
}
