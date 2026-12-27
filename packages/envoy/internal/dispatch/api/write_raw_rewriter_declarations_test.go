//go:build !race

package api

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"
	"testing"
)

func (s *writeGuardGraph) linkedQueryRewriters() []guardDiagnostic {
	var out []guardDiagnostic
	for _, source := range s.sources {
		if !s.linked[source.importPath] || s.testPackages[source.importPath] || exemptStore(source.importPath) || source.importPath == guardFixtures {
			continue
		}
		ast.Inspect(source.file, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			object, ok := s.info.Defs[spec.Name].(*types.TypeName)
			if !ok {
				return true
			}
			typ := object.Type()
			method := types.NewMethodSet(typ).Lookup(nil, "RewriteQuery")
			if method == nil {
				if _, pointer := types.Unalias(typ).(*types.Pointer); !pointer {
					method = types.NewMethodSet(types.NewPointer(typ)).Lookup(nil, "RewriteQuery")
				}
			}
			if method != nil {
				use := rawUse{key: rawUseKey{pkg: source.importPath}, at: spec.Name}
				out = append(out, guardDiagnostic{s.rawUseOwner(use), spec.Name, "query rewriter declared outside the recorded store boundary: " + object.Name()})
			}
			return true
		})
	}
	return out
}

func TestLinkedQueryRewritersStayInsideTheStore(t *testing.T) {
	t.Parallel()
	s := newWriteGuardGraph(t)
	s.report(t, s.linkedQueryRewriters())
}

func TestLinkedQueryRewritersCannotHideBehindArguments(t *testing.T) {
	fixture := newRawGraphFixture()
	fixture.add(t, "external/rewriters", `package rewriters;type External struct{};func(*External)RewriteQuery(){}`, false)
	fixture.add(t, guardStore, `package store;type Recorded struct{};func(Recorded)RewriteQuery(){}`, true)
	fixture.add(t, guardRegistry, `package advisorystore;type Recorded struct{};func(Recorded)RewriteQuery(){}`, true)
	library := guardModule + "internal/queryfixture"
	fixture.add(t, library, `package queryfixture
	import "external/rewriters"
	type Hidden struct{}
	func(Hidden)RewriteQuery(){}
	type Promoted struct{*rewriters.External}
	type Pointer struct{}
	func(*Pointer)RewriteQuery(){}
	type Harmless struct{}
	type HarmlessField struct{RewriteQuery func()}
	func run(args ...any){}
	func ThroughAny(){var value any=Hidden{};run(value)}
	func ThroughSlice(){args:=[]any{Promoted{}};run(args...)}`, true)
	fixture.add(t, guardServer, `package main`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, guardRegistry, library}}
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	findings := s.linkedQueryRewriters()
	if len(findings) != 3 {
		t.Errorf("rewriter type findings=%d, want exactly Hidden, Promoted and Pointer: %v", len(findings), findings)
	}
	for _, name := range []string{"Hidden", "Promoted", "Pointer"} {
		if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool { return d.fn.path == library && strings.HasSuffix(d.why, ": "+name) }) {
			t.Errorf("missed rewriter %s: %v", name, findings)
		}
	}
	for _, finding := range findings {
		if finding.fn.path != library || strings.HasSuffix(finding.why, ": Harmless") {
			t.Errorf("refused safe type: %v", finding)
		}
	}
}
