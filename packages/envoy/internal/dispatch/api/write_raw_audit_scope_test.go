//go:build !race

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"
)

type rawGraphFixture struct {
	imports rawAuditImporter
	modules *moduleImporter
	fset    *token.FileSet
}

func newRawGraphFixture() *rawGraphFixture {
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
	return &rawGraphFixture{imports: rawAuditImporter{}, fset: token.NewFileSet(), modules: &moduleImporter{info: info, checked: map[string]*types.Package{}, listed: map[string]listedPackage{}}}
}

func (fixture *rawGraphFixture) add(t *testing.T, path, text string, source bool) {
	t.Helper()
	file, err := parser.ParseFile(fixture.fset, path+"/fixture.go", text, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := (&types.Config{Importer: fixture.imports}).Check(path, fixture.fset, []*ast.File{file}, fixture.modules.info)
	if err != nil {
		t.Fatal(err)
	}
	fixture.imports[path] = pkg
	if source {
		fixture.modules.checked[path] = pkg
		fixture.modules.sources = append(fixture.modules.sources, moduleSource{path: path + "/fixture.go", importPath: path, file: file, positions: fixture.fset})
		fixture.modules.listed[path] = listedPackage{}
	}
}

func TestLinkedRawUsesStayGuardedThroughStore(t *testing.T) {
	fixture := newRawGraphFixture()
	check := func(path, text string, source bool) { fixture.add(t, path, text, source) }
	library := guardModule + "internal/auditfixture"
	check(guardPGX, `package pgx
	type Conn struct{}
	type Tx interface{ Conn() *Conn }
	type tx struct{}
	func (*Conn) Exec(ctx any,sql string) {}
	func (*Conn) Begin(ctx any) (Tx,error) { return tx{},nil }
	func (tx) Conn() *Conn { return nil }
	`, false)
	check(guardStore, `package store
	import "github.com/jackc/pgx/v5"
	type Runner interface{ Run(pgx.Tx) }
	func Run(worker Runner) { conn:=new(pgx.Conn);tx,_:=conn.Begin(nil);worker.Run(tx) }
	type Pool struct{}
	func (*Pool) Exec(ctx any,sql string) {}
	func Recorded() *Pool { return new(Pool) }
	`, true)
	check(library, `package auditfixture
	import "github.com/jackc/pgx/v5"
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	type Worker struct{}
	func (Worker) Run(tx pgx.Tx) { tx.Conn().Exec(nil,"delete from rows where id = 'linked-raw'") }
	func Recorded() { store.Recorded().Exec(nil,"delete from rows where id = 'linked-recorded'") }
	`, true)
	check(guardServer, `package main
	import "github.com/sjawhar/envoy/internal/dispatch/store"
	import "github.com/sjawhar/envoy/internal/auditfixture"
	func RawHandler() { store.Run(auditfixture.Worker{}) }
	func RecordedHandler() { auditfixture.Recorded() }
	`, true)
	fixture.modules.listed[guardServer] = listedPackage{Deps: []string{guardStore, library}}
	s := makeWriteGuardGraph(newLockGraph(".", fixture.modules, map[string]string{}))
	uses := s.rawUses(func(source moduleSource) bool { return s.linked[source.importPath] })
	root := s.named["main.RawHandler"]
	reached := s.writeRouteReach([]*lockFunction{root})
	var checked []*lockFunction
	var enforced []rawUse
	for fn := range reached {
		checked = append(checked, fn)
	}
	for _, use := range uses {
		if rawEntryApplies(use, s.rawUseReached(use, reached)) {
			enforced = append(enforced, use)
		}
	}
	entryReasons := map[rawUseKey]rawUseReason{}
	for _, use := range enforced {
		row := entryReasons[use.key]
		row.count++
		row.reason = "The fixture's startup transfer."
		row.background = "startup only"
		entryReasons[use.key] = row
	}
	for guard, findings := range map[string][]guardDiagnostic{
		"ordinary entry": s.oneWayIn(checked, reached, nil),
		"ordinary retry": s.attemptRework([]*lockFunction{root}, nil),
		"audited entry":  s.rawEntryAudit(enforced, reached, entryReasons),
		"audited retry":  s.rawRetryAudit(uses, reached, nil),
	} {
		if !slices.ContainsFunc(findings, func(d guardDiagnostic) bool {
			return d.fn.path == library && (strings.Contains(d.why, "linked-raw") || strings.Contains(d.why, "direct raw"))
		}) {
			t.Errorf("%s missed store-interface-linked raw send: %v", guard, findings)
		}
	}
	for _, use := range uses {
		if use.key.pkg == library && rawEntryApplies(use, false) {
			t.Error("off-handler linked library unexpectedly gained routine enforcement")
		}
	}
	recorded := s.named["main.RecordedHandler"]
	recordedReach := s.writeRouteReach([]*lockFunction{recorded})
	checked = nil
	for fn := range recordedReach {
		checked = append(checked, fn)
	}
	for guard, findings := range map[string][]guardDiagnostic{"entry": s.oneWayIn(checked, recordedReach, nil), "retry": s.attemptRework([]*lockFunction{recorded}, nil)} {
		if len(findings) != 0 {
			t.Errorf("%s refused recorded library counterpart: %v", guard, findings)
		}
	}
}

func TestRegistrySenderOperationsAreClassified(t *testing.T) {
	s := newWriteGuardGraph(t)
	for _, row := range []struct{ name, want string }{
		{"advisorystore.Take.Exec", "take"},
		{"advisorystore.Unlock.Try", "lock"},
		{"advisorystore.Batch.Send", "batch"},
		{"advisorystore.DrainDeliveryChanges", "write"},
		{"advisorystore.FillMeaningVectorsBatch", "write"},
	} {
		fn := s.named[row.name]
		if fn == nil {
			t.Fatal("missing operation " + row.name)
		}
		if got := registryOperation(fn.object); got != row.want {
			t.Errorf("%s classified %s, want %s", row.name, got, row.want)
		}
	}
	base := s.named["advisorystore.DrainDeliveryChanges"].object
	unknown := types.NewFunc(token.NoPos, base.Pkg(), "UnclassifiedSenderOperation", base.Signature())
	if got := registryOperation(unknown); got != "unknown" {
		t.Errorf("new sender operation classified %s", got)
	}
}
