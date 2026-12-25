package keys

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

type listers struct {
	Package string   `json:"package"`
	Names   []string `json:"names"`
	User    string   `json:"user"`
}

var typeListLink = regexp.MustCompile(`(?m)^//go:linkname (\w+) \S*(?:typelinks|typesByString|moduledata|activeModules)`)

func (r *run) typeLister(ctx context.Context) string {
	parts := []string{"type-listers/v1", r.e.Analyser}
	for _, st := range r.states {
		if !st.pkg.Own && !st.pkg.Std {
			parts = append(parts, st.pkg.ID, st.pkg.Module)
		}
	}
	key := store.Key(parts...)
	var l listers
	if b, ok := r.get(ctx, key); !ok || json.Unmarshal(b, &l) != nil {
		l = r.findListers()
		if b, err := json.Marshal(l); err == nil {
			r.put(ctx, key, b)
		}
	}
	if l.Package == "" {
		return ""
	}
	user := l.User
	named := anyName(l.Names)
	for _, st := range r.states {
		for _, f := range st.files {
			if user == "" && named.Match(f.Src) {
				user = st.pkg.Path
			}
		}
	}
	if user == "" {
		return ""
	}
	return user + " can list the binary's types through " + l.Package
}

func anyName(names []string) *regexp.Regexp {
	return regexp.MustCompile(`\b(?:` + strings.Join(names, "|") + `)\b`)
}

func (r *run) findListers() listers {
	var l listers
	sources := map[*pkgState][][]byte{}
	for _, st := range r.states {
		if st.pkg.Own || st.pkg.Std {
			continue
		}
		var links []string
		for _, name := range st.pkg.GoFiles {
			src, err := os.ReadFile(name)
			if err != nil {
				return listers{Package: st.pkg.Path, User: st.pkg.Path}
			}
			sources[st] = append(sources[st], src)
			for _, m := range typeListLink.FindAllSubmatch(src, -1) {
				links = append(links, string(m[1]))
			}
		}
		if len(links) == 0 {
			continue
		}
		names, runs := leadingTo(sources[st], links)
		l.Package, l.Names = st.pkg.Path, append(l.Names, names...)
		if runs {
			l.User = st.pkg.Path
		}
	}
	if l.Package == "" {
		return l
	}
	named := anyName(l.Names)
	for _, st := range r.states {
		if l.User == "" && st.pkg.Path != l.Package && slices.ContainsFunc(sources[st], named.Match) {
			l.User = st.pkg.Path
		}
	}
	return l
}

func leadingTo(sources [][]byte, links []string) (names []string, runs bool) {
	leads := map[string]bool{}
	for _, name := range links {
		leads[name] = true
	}
	var decls []ast.Decl
	for _, src := range sources {
		f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
		if err != nil {
			return links, true
		}
		decls = append(decls, f.Decls...)
	}
	mentions := func(n ast.Node) bool {
		found := false
		ast.Inspect(n, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			found = found || ok && leads[id.Name]
			return !found
		})
		return found
	}
	for size := 0; size != len(leads); {
		size = len(leads)
		for _, d := range decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Body != nil && mentions(d.Body) {
					leads[d.Name.Name] = true
					runs = runs || d.Name.Name == "init"
				}
			case *ast.GenDecl:
				runs = runs || d.Tok == token.VAR && mentions(d)
			}
		}
	}
	for name := range leads {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, runs
}
