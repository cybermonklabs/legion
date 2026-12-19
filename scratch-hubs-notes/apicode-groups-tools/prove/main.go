// prove compares apicode's codes.go and conditions.go at main@origin (jj file show) with the
// working copy:
//   - the multiset of top-level var `name = expression` pairs (expression as source text);
//   - the multiset of lines that are no comment line, no blank line and no `var (` or `)`, each
//     with its runs of spaces and tabs read as one space (gofmt realigns `=`);
//   - for codes.go, the map TestTheV2RoundTripsRefuseEachTextAsTheirV1RoutesDo builds from All()
//     (v1 status and name to v2 name, a later code overwriting an earlier one), read from the
//     constructor calls' source text.
//
// It prints each difference, and "no difference" for each check that has none, and exits 1 on
// any difference. A head directory, where given, is read in place of the working copy's apicode.
//
// Usage: prove <workspace> [head directory]
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"sort"
	"strings"
)

const dir = "packages/envoy/internal/dispatch/api/apicode/"

func main() {
	ws := os.Args[1]
	headDir := ws + "/" + dir
	if len(os.Args) > 2 {
		headDir = os.Args[2] + "/"
	}
	failed := false
	for _, name := range []string{"codes.go", "conditions.go"} {
		show := exec.Command("jj", "file", "show", "-r", "main@origin", dir+name)
		show.Dir = ws
		base, err := show.Output()
		check(err)
		head, err := os.ReadFile(headDir + name)
		check(err)
		bf, bsrc := parse(name+"@main", base)
		hf, hsrc := parse(name+"@head", head)

		bp, hp := pairs(bf, bsrc), pairs(hf, hsrc)
		fmt.Printf("%s: name = expression pairs: main %d, head %d\n", name, total(bp), total(hp))
		failed = report(name+" pairs", bp, hp) || failed

		bl, hl := codeLines(base), codeLines(head)
		fmt.Printf("%s: non-comment lines: main %d, head %d\n", name, total(bl), total(hl))
		failed = report(name+" lines", bl, hl) || failed

		if name == "codes.go" {
			bm, bdup := roundTripMap(bf, bsrc)
			hm, _ := roundTripMap(hf, hsrc)
			fmt.Printf("%s: round-trip map (v1 pair -> v2 name, last wins): main %d keys, head %d keys\n", name, len(bm), len(hm))
			diff := false
			for k, v := range bm {
				if hm[k] != v {
					fmt.Printf("  round-trip map %q: main %s, head %s\n", k, v, hm[k])
					diff = true
				}
			}
			for k, v := range hm {
				if _, ok := bm[k]; !ok {
					fmt.Printf("  round-trip map %q: main none, head %s\n", k, v)
					diff = true
				}
			}
			if !diff {
				fmt.Printf("%s round-trip map: no difference\n", name)
			}
			failed = diff || failed
			keys := make([]string, 0, len(bdup))
			for k := range bdup {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Printf("  v1 pair %q is two or more codes' (in All() order at main: %s); the map keeps the last\n", k, strings.Join(bdup[k], ", "))
			}
		}
	}
	if failed {
		os.Exit(1)
	}
}

func parse(name string, src []byte) (*ast.File, []byte) {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ParseComments)
	check(err)
	return f, src
}

func text(src []byte, n ast.Node) string {
	return string(src[n.Pos()-1 : n.End()-1])
}

// pairs is the multiset of the file's top-level var specs, one per name: name, type, = expression.
func pairs(f *ast.File, src []byte) map[string]int {
	m := map[string]int{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			for i, n := range v.Names {
				p := n.Name
				if v.Type != nil {
					p += " " + text(src, v.Type)
				}
				if i < len(v.Values) {
					p += " = " + text(src, v.Values[i])
				}
				m[p]++
			}
		}
	}
	return m
}

func codeLines(src []byte) map[string]int {
	m := map[string]int{}
	for _, l := range strings.Split(string(src), "\n") {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" || strings.HasPrefix(l, "//") || l == "var (" || l == ")" {
			continue
		}
		m[l]++
	}
	return m
}

// roundTripMap reads each code's constructor call in declaration order and builds what the
// round-trip test builds: for each code both versions answer, its "<v1 status> <v1 name>" to its
// v2 name, a later code overwriting an earlier one. dup names the v1 pairs two or more codes
// share, each with those codes in order.
func roundTripMap(f *ast.File, src []byte) (map[string]string, map[string][]string) {
	m := map[string]string{}
	order := map[string][]string{}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			for i, n := range v.Names {
				if i >= len(v.Values) {
					continue
				}
				call, ok := v.Values[i].(*ast.CallExpr)
				if !ok {
					continue
				}
				fn, ok := call.Fun.(*ast.Ident)
				if !ok {
					continue
				}
				a := func(j int) string { return text(src, call.Args[j]) }
				var key, v2 string
				switch fn.Name {
				case "both":
					key, v2 = a(1)+" "+a(0), a(0)
				case "renamed":
					key, v2 = a(1)+" "+a(0), a(2)
				case "statusFromCall":
					key, v2 = "0 "+a(0), a(0)
				default:
					continue
				}
				m[key] = v2
				order[key] = append(order[key], n.Name)
			}
		}
	}
	dup := map[string][]string{}
	for k, names := range order {
		if len(names) > 1 {
			dup[k] = names
		}
	}
	return m, dup
}

func total(m map[string]int) int {
	n := 0
	for _, c := range m {
		n += c
	}
	return n
}

func report(what string, base, head map[string]int) bool {
	var diffs []string
	for k, c := range base {
		if head[k] != c {
			diffs = append(diffs, fmt.Sprintf("  %q: main %d, head %d", k, c, head[k]))
		}
	}
	for k, c := range head {
		if _, ok := base[k]; !ok {
			diffs = append(diffs, fmt.Sprintf("  %q: main 0, head %d", k, c))
		}
	}
	sort.Strings(diffs)
	if len(diffs) == 0 {
		fmt.Printf("%s: no difference\n", what)
		return false
	}
	fmt.Printf("%s: %d differences\n%s\n", what, len(diffs), strings.Join(diffs, "\n"))
	return true
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "prove:", err)
		os.Exit(2)
	}
}
