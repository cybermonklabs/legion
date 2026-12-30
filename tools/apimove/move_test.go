package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const moveFixturePath = "example.com/fixture/api"

func loadMoveFixture(t *testing.T, path, source string) (*pkg, *token.FileSet) {
	t.Helper()
	l := loader{fset: token.NewFileSet()}
	f, err := l.parse("fixture.go", []byte(source))
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	p, errs := l.check(path, []*file{f}, nil)
	if len(errs) != 0 {
		t.Fatalf("type-check %s: %v", path, errors.Join(errs...))
	}
	p.collect()
	return p, l.fset
}

func moveFixtureDecl(t *testing.T, p *pkg, name string) *decl {
	t.Helper()
	for _, d := range p.decls {
		if d.name() == name {
			return d
		}
	}
	t.Fatalf("fixture has no declaration %s", name)
	return nil
}

func TestPlanMovesReportsUpwardUse(t *testing.T) {
	const placements = "file\tname\tpackage\nfixture.go\treadCount\t!core\nfixture.go\tretainedCount\tapi\n"
	const source = `package api

func retainedCount() int { return 7 }

func readCount() int {
%s
	return retainedCount()
}
`
	for _, tc := range []struct {
		name       string
		localDecl  string
		wantUpward bool
	}{
		{name: "package function", wantUpward: true},
		{name: "shadowed function", localDecl: "retainedCount := func() int { return 7 }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := loadMoveFixture(t, moveFixturePath, fmt.Sprintf(source, tc.localDecl))
			caller := moveFixtureDecl(t, p, "readCount")
			callee := moveFixtureDecl(t, p, "retainedCount")
			plan, _, err := planMovesWithDiagnostics(p, strings.NewReader(placements), nil)
			if plan[caller] != "core" || plan[callee] != "api" {
				t.Fatalf("destinations for readCount and retainedCount = %q and %q, want core and api (error %v)", plan[caller], plan[callee], err)
			}
			if !tc.wantUpward {
				if err != nil {
					t.Fatalf("plan with a local callee: %v", err)
				}
				return
			}
			var diagnostics *movePlanDiagnostics
			if !errors.As(err, &diagnostics) || len(diagnostics.Blockers) != 1 {
				t.Fatalf("plan error = %v, want one upward dependency", err)
			}
			blocker := diagnostics.Blockers[0]
			if !strings.Contains(blocker, "upward dependency") ||
				!strings.Contains(blocker, "readCount (core) uses fixture.go:retainedCount (api)") {
				t.Fatalf("blocker = %q, want an upward edge from readCount in core to retainedCount in api", blocker)
			}
		})
	}
}

func TestAuditMovePreservesInterfaceDispatch(t *testing.T) {
	const source = `package api

type worker struct{}

func (worker) %[1]s() int { return 7 }

type action interface { %[1]s() int }

func dispatch() int {
	if handler, ok := any(worker{}).(action); ok {
		return handler.%[1]s()
	}
	return 0
}
`
	for _, tc := range []struct {
		name     string
		method   string
		wantLoss bool
	}{
		{name: "private method", method: "apply", wantLoss: true},
		{name: "exported method", method: "Apply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, fset := loadMoveFixture(t, moveFixturePath, fmt.Sprintf(source, tc.method))
			dest := make(map[*decl]string, len(p.decls))
			for _, d := range p.decls {
				dest[d] = "api"
			}
			dest[moveFixtureDecl(t, p, "worker")] = "core"
			dest[moveFixtureDecl(t, p, "worker."+tc.method)] = "core"

			findings, err := auditMove(p, fset, dest)
			if !tc.wantLoss {
				if err != nil {
					t.Fatalf("audit with an exported method: %v (findings: %v)", err, findings)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "type assertion") || !strings.Contains(err.Error(), "changes match from true to false") {
				t.Fatalf("audit error = %v, want loss of the worker-to-action type assertion (findings: %v)", err, findings)
			}
		})
	}
}

func TestRenderFilePreservesIotaValues(t *testing.T) {
	const source = `package api

const (
	_ = 1 << iota
	readBit
	writeBit
)

var apiOnly = 7
`
	p, fset := loadMoveFixture(t, moveFixturePath, source)
	group := p.declOf(p.types.Scope().Lookup("readBit"))
	if group == nil {
		t.Fatal("fixture has no declaration for readBit")
	}
	out, err := renderFile(fset, group.file, "core", []renderedDecl{{source: group}})
	if err != nil {
		t.Fatalf("render iota group: %v", err)
	}
	moved, _ := loadMoveFixture(t, moveFixturePath+"/core", string(out))
	if got := moved.types.Name(); got != "core" {
		t.Errorf("rendered package = %q, want core", got)
	}
	if moved.types.Scope().Lookup("apiOnly") != nil {
		t.Error("rendered package contains the unselected apiOnly declaration")
	}
	for _, name := range []string{"readBit", "writeBit"} {
		before := p.types.Scope().Lookup(name).(*types.Const)
		after, ok := moved.types.Scope().Lookup(name).(*types.Const)
		if !ok {
			t.Errorf("rendered package has no constant %s", name)
			continue
		}
		if !constant.Compare(before.Val(), token.EQL, after.Val()) {
			t.Errorf("rendered %s = %s, want %s", name, after.Val(), before.Val())
		}
	}
}

func TestRenderFileInsertsBeforeReplacementAtSameOffset(t *testing.T) {
	const source = `package api

type value struct{ first, n, renamed int }

var sample = value{n: 1}
`
	p, fset := loadMoveFixture(t, moveFixturePath, source)
	sample := moveFixtureDecl(t, p, "sample")
	key := strings.Index(source, "n: 1")
	out, err := renderFile(fset, sample.file, "core", []renderedDecl{
		{source: moveFixtureDecl(t, p, "value")},
		{source: sample, edits: []textEdit{
			{start: key, end: key + 1, text: "renamed"},
			{start: key, end: key, text: "first: 2, "},
		}},
	})
	if err != nil {
		t.Fatalf("render insertion at replacement start: %v", err)
	}
	moved, _ := loadMoveFixture(t, moveFixturePath+"/core", string(out))
	var entries []string
	for node := range ast.Preorder(moved.files[0].ast) {
		if entry, ok := node.(*ast.KeyValueExpr); ok {
			name, ok := entry.Key.(*ast.Ident)
			if !ok {
				t.Fatalf("rendered struct key has type %T, want identifier", entry.Key)
			}
			entries = append(entries, fmt.Sprintf("%s:%v", name.Name, moved.info.Types[entry.Value].Value))
		}
	}
	if want := []string{"first:2", "renamed:1"}; !slices.Equal(entries, want) {
		t.Errorf("rendered entries = %v, want %v", entries, want)
	}
}

func TestRewriteKeepsPromotedFieldWhenExportingMethod(t *testing.T) {
	const path = "example.com/fixture/internal/dispatch/api"
	const source = `package api

type details struct{ Title string }
type Panel struct{ details }

func (Panel) title() int { return 7 }

func present(p Panel) (string, int) {
	return p.Title, p.title()
}
`
	p, fset := loadMoveFixture(t, path, source)
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "details"):     "core",
		moveFixtureDecl(t, p, "Panel"):       "core",
		moveFixtureDecl(t, p, "Panel.title"): "core",
		moveFixtureDecl(t, p, "present"):     "api",
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	root := censusFixtureRoot(t)
	writeCensusFixture(t, root, censusFixtureFile, "")
	output, err := rw.prepare(root)
	if err != nil {
		t.Fatalf("prepare rewritten packages: %v", err)
	}
	l := loader{fset: fset, ctx: build.Default, path: path}
	if err := l.checkOutput(root, output); err != nil {
		t.Fatalf("type-check rewritten field access and method call: %v", err)
	}

	core, _ := loadMoveFixture(t, path+"/core", string(output[filepath.Join(root, "core", "fixture.go")]))
	panel := core.types.Scope().Lookup("Panel")
	if panel == nil {
		t.Fatal("rewritten core package has no Panel")
	}
	field, index, _ := types.LookupFieldOrMethod(panel.Type(), false, nil, "Title")
	if _, ok := field.(*types.Var); !ok || len(index) < 2 {
		t.Errorf("Panel.Title resolves to %v via %v, want the promoted field", field, index)
	}
	methods := types.NewMethodSet(panel.Type())
	if methods.Len() != 1 || !methods.At(0).Obj().Exported() {
		t.Errorf("rewritten Panel method set = %s, want one exported method", methods)
	}
}
