package carry_test

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

// auditResult is what the declaration audit found: how many declarations moved and how many
// stayed, and each declaration not found unchanged at its intended home, as
// "<file>:<declaration> -> <home>".
type auditResult struct {
	moved, untouched int
	mismatches       []string
}

// declarationAudit is the scripted-carry trial's audit.go as a test helper, its names read from
// the map rather than fixed to the anchor move. It parses every Go file of the map's source
// directory in before without comments, and compares each declaration's type and body with the
// declaration of the same name at its intended home in after: the paired destination for a test
// file the map moves; the map's first destination for a declaration the map names, or a method
// on a type it names, in a production file; its own file for any other. Comments, positions,
// package clauses and imports are ignored; fields, tags and bodies are not. It decides what moves
// from the map alone, independently of the transform it audits.
func declarationAudit(t *testing.T, dir, before, after string, m manifest.Manifest) auditResult {
	t.Helper()
	movedTests := map[string]string{}
	for i := 1; i < len(m.Sources); i++ {
		movedTests[m.Sources[i]] = m.Destinations[i]
	}
	homes := map[string]map[string]string{}
	home := func(p string) map[string]string {
		if decls, ok := homes[p]; ok {
			return decls
		}
		decls := map[string]string{}
		if slices.Contains(testrepo.Paths(t, dir, after), p) {
			decls = declarations(t, p, testrepo.Show(t, dir, after, p))
		}
		homes[p] = decls
		return decls
	}
	var result auditResult
	for _, p := range testrepo.Paths(t, dir, before) {
		if path.Dir(p) != m.Sources[0] || !strings.HasSuffix(p, ".go") {
			continue
		}
		decls := declarations(t, p, testrepo.Show(t, dir, before, p))
		for _, key := range slices.Sorted(maps.Keys(decls)) {
			target := p
			switch {
			case movedTests[p] != "":
				target = movedTests[p]
				result.moved++
			case !strings.HasSuffix(p, "_test.go") && movedByMap(key, m):
				target = m.Destinations[0]
				result.moved++
			default:
				result.untouched++
			}
			if home(target)[key] != decls[key] {
				result.mismatches = append(result.mismatches, p+":"+key+" -> "+target)
			}
		}
	}
	return result
}

// declarations keys every top-level declaration of a Go file as audit.go keys it (method:<recv>.<name>,
// func:<name>, or <tok>:<names>) and renders it without comments.
func declarations(t *testing.T, name, text string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, text, 0)
	if err != nil {
		t.Fatalf("%s does not parse: %v", name, err)
	}
	render := func(n any) string {
		var b bytes.Buffer
		if err := format.Node(&b, fset, n); err != nil {
			t.Fatalf("%s: render a declaration: %v", name, err)
		}
		return b.String()
	}
	decls := map[string]string{}
	for _, d := range f.Decls {
		var key string
		switch n := d.(type) {
		case *ast.FuncDecl:
			key = "func:" + n.Name.Name
			if n.Recv != nil {
				key = fmt.Sprintf("method:%s.%s", render(n.Recv.List[0].Type), n.Name.Name)
			}
		case *ast.GenDecl:
			if n.Tok == token.IMPORT {
				continue
			}
			var names []string
			for _, s := range n.Specs {
				switch v := s.(type) {
				case *ast.TypeSpec:
					names = append(names, v.Name.Name)
				case *ast.ValueSpec:
					for _, id := range v.Names {
						names = append(names, id.Name)
					}
				}
			}
			key = n.Tok.String() + ":" + strings.Join(names, ",")
		}
		decls[key] = render(d)
	}
	return decls
}

// movedByMap reports whether the map moves the declaration key names: a func it names, a type
// or const declaration all of whose names it names, or a method on a type it names.
func movedByMap(key string, m manifest.Manifest) bool {
	kind, names, _ := strings.Cut(key, ":")
	all := func(list []string) bool {
		for _, n := range strings.Split(names, ",") {
			if !slices.Contains(list, n) {
				return false
			}
		}
		return true
	}
	switch kind {
	case "method":
		recv, _, _ := strings.Cut(names, ".")
		recv, _, _ = strings.Cut(strings.TrimPrefix(recv, "*"), "[")
		return slices.Contains(m.Types, recv)
	case "func":
		return slices.Contains(m.Funcs, names)
	case "type":
		return all(m.Types)
	case "const":
		return all(m.Consts)
	}
	return false
}

// plant is tree with files written over it: a fault planted in a transformed tree, to show the
// audit sees it.
func plant(t *testing.T, r *gitx.Repo, tree string, files map[string]string) string {
	t.Helper()
	ctx := context.Background()
	var edits []gitx.Edit
	for p, content := range files {
		oid, err := r.HashBlob(ctx, []byte(content))
		if err != nil {
			t.Fatal(err)
		}
		edits = append(edits, gitx.Edit{Path: p, Mode: "100644", OID: oid})
	}
	planted, err := r.EditTree(ctx, tree, edits)
	if err != nil {
		t.Fatal(err)
	}
	return planted
}

// The declaration audit finds every declaration the move leaves unchanged in type and body at
// its own file, and every one it moves, a method the branch added included, unchanged in the
// destination, on T(B) and on T(H); a struct field dropped from T(H), or a declaration the map
// does not name moved into the destination, fails it.
func TestTransformedBaseCarryDeclarationAudit(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	h := newExtract(t, nil, nodeBranch())
	loaded, err := manifest.Enumerate(ctx, h.repo, h.base, h.upstream)
	if err != nil || len(loaded) != 1 {
		t.Fatalf("Enumerate = %v, %v; want the anchor map", loaded, err)
	}
	m := loaded[0].Manifest
	transformed := map[string]string{}
	for _, side := range []struct {
		name, rev        string
		moved, untouched int
	}{
		// Anchor, DecodeAnchor and AnchorInput, and TestDecodeAnchor in the moved test file; Unmoved stays.
		{"T(B)", h.base, 4, 1},
		// The same, and the method NodeOf the branch added in a file of its own.
		{"T(H)", h.head, 5, 1},
	} {
		tree, err := transform.Compose(ctx, h.repo, side.rev+"^{tree}", loaded)
		if err != nil {
			t.Fatal(err)
		}
		transformed[side.name] = tree
		got := declarationAudit(t, h.dir, side.rev, tree, m)
		if len(got.mismatches) > 0 || got.moved != side.moved || got.untouched != side.untouched {
			t.Fatalf("the audit of %s found %d moved and %d untouched (want %d and %d), mismatches %v", side.name, got.moved, got.untouched, side.moved, side.untouched, got.mismatches)
		}
	}

	headSide := transformed["T(H)"]
	anchors := testrepo.Show(t, h.dir, headSide, anchorsFile) + "\n"
	model := testrepo.Show(t, h.dir, headSide, modelDir+"/model.go") + "\n"
	namedUnmoved := "// Unmoved stays in model.\ntype Unmoved struct {\n\tID   string\n\tName string\n}\n"
	for _, fault := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"a dropped struct field", map[string]string{anchorsFile: strings.Replace(anchors, "\tNode       string `json:\"node\"`\n", "", 1)},
			modelDir + "/model.go:type:Anchor -> " + anchorsFile},
		{"a declaration the map does not name, moved", map[string]string{anchorsFile: anchors + "\n" + namedUnmoved, modelDir + "/model.go": strings.Replace(model, namedUnmoved, "", 1)},
			modelDir + "/model.go:type:Unmoved -> " + modelDir + "/model.go"},
	} {
		if fault.files[anchorsFile] == anchors || (fault.files[modelDir+"/model.go"] != "" && fault.files[modelDir+"/model.go"] == model) {
			t.Fatalf("%s: the plant changed nothing", fault.name)
		}
		got := declarationAudit(t, h.dir, h.head, plant(t, h.repo, headSide, fault.files), m)
		if !slices.Equal(got.mismatches, []string{fault.want}) {
			t.Fatalf("%s planted in T(H): the audit found %v, want [%s]", fault.name, got.mismatches, fault.want)
		}
	}
}
