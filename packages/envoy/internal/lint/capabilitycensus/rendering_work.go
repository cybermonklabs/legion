package capabilitycensus

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const renderingWorkAdvice = "the installers' walks leave out a method that renders or unwraps a value where a call runs it by " +
	"dispatch, so such a method does no work another request can share: do the work in a function the write calls, and leave " +
	"the method to render what it is handed"

const renderingReadAdvice = "a call outside the module or through the error interface runs a method that renders or unwraps a value " +
	"with no edge the walks follow, so such a method reads no row: read the row in a function the write calls, and leave the method " +
	"to render what it is handed"

func renderingWorkFaults(pass *analysis.Pass) {
	if !report.InModule(pass.Pkg.Path()) || strings.HasSuffix(pass.Pkg.Name(), "test") {
		return
	}
	for _, file := range pass.Files {
		if isTestFile(pass, file) {
			continue
		}
		for _, declared := range file.Decls {
			decl, ok := declared.(*ast.FuncDecl)
			if !ok || decl.Body == nil || decl.Recv == nil {
				continue
			}
			fn, ok := pass.TypesInfo.Defs[decl.Name].(*types.Func)
			if !ok || !program.Rendering(fn) {
				continue
			}
			name := pass.Pkg.Name() + "." + astread.FuncName(decl)
			ast.Inspect(decl.Body, func(visited ast.Node) bool {
				if what := program.WorkOf(pass.TypesInfo, visited, true); what != "" {
					report.Reportf(pass, visited.Pos(), "%s: %s: a method that renders or unwraps a value %s: %s", checkRule, name, what,
						renderingWorkAdvice)
				}
				if what := program.RowRead(pass.TypesInfo, visited); what != "" {
					report.Reportf(pass, visited.Pos(), "%s: %s: a method that renders or unwraps a value %s: %s", checkRule, name, what,
						renderingReadAdvice)
				}
				return true
			})
		}
	}
}

type nodeWork struct {
	what string
	site report.Site
}

func (r *run) renderingWorkBeneath() []finding {
	var findings []finding
	for _, n := range r.c.all {
		if !n.rendering() || !r.c.inProduction(n) {
			continue
		}
		reached := r.c.reach([]*node{n}, everyView, func(each edgeTo) bool { return !each.callee.rendering() }, renderingWalk)
		for _, m := range slices.SortedFunc(maps.Keys(reached), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
			if m == n || m.declaring == n {
				continue
			}
			if r.c.readsItself(m) {
				findings = append(findings, r.c.findingAt(n, checkRule, "a method that renders or unwraps a value reaches "+m.function()+
					", which reads rows: "+renderingReadAdvice))
			}
			for _, each := range r.worksOf(m) {
				findings = append(findings, r.c.findingAt(n, checkRule, "a method that renders or unwraps a value reaches "+m.function()+
					", which "+each.what+" ("+each.site.Path+":"+strconv.Itoa(each.site.Line)+"): "+renderingWorkAdvice))
			}
		}
	}
	return findings
}

func (r *run) worksOf(n *node) []nodeWork {
	var works []nodeWork
	if !n.api {
		if n.fn != nil {
			for _, each := range n.fn.Function.Works {
				works = append(works, nodeWork{what: each.What, site: n.fn.Package.Site(each.At)})
			}
		}
		return works
	}
	if n.body == nil {
		return nil
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		if _, ok := visited.(*ast.FuncLit); ok {
			return false
		}
		if what := program.WorkOf(r.c.pass.TypesInfo, visited, false); what != "" {
			site, _ := report.SiteOf(r.c.pass, visited.Pos())
			works = append(works, nodeWork{what: what, site: site})
		}
		return true
	})
	return works
}
