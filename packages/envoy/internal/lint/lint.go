// Package lint holds the module's code-rule analyzers, each an analyzer of
// golang.org/x/tools/go/analysis in a package of its own under internal/lint, and Analyzers lists
// them. //bazel/go:nogo runs each in non-race builds of the module.
// //packages/envoy:code_rules_vet fails on findings under the Linux build tag sets.
// The command cmd/code-rules runs them with go vet. The sleep rule of the tests of every Go module,
// internal/lint/testsleep, is no analyzer: it reads files by their syntax alone, and each package's
// Bazel test go_sleep_test (internal/lint/testsleep/defs.bzl) runs it.
package lint

import (
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/appendonly"
	"github.com/sjawhar/envoy/internal/lint/callerreads"
	"github.com/sjawhar/envoy/internal/lint/decisionblock"
	"github.com/sjawhar/envoy/internal/lint/dispatchboundary"
	"github.com/sjawhar/envoy/internal/lint/expectsreply"
	"github.com/sjawhar/envoy/internal/lint/fixtureimports"
	"github.com/sjawhar/envoy/internal/lint/headcuts"
	"github.com/sjawhar/envoy/internal/lint/itemwriters"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
	"github.com/sjawhar/envoy/internal/lint/lockwaits"
	"github.com/sjawhar/envoy/internal/lint/ownerlocks"
	"github.com/sjawhar/envoy/internal/lint/revieworder"
	"github.com/sjawhar/envoy/internal/lint/searchlabel"
	"github.com/sjawhar/envoy/internal/lint/sessiontopics"
	"github.com/sjawhar/envoy/internal/lint/storereads"
)

// Analyzers returns every code-rule analyzer of the module, sorted by name.
// An analyzer that holds no rule and only gives other analyzers its facts or its result
// stays out of the list: the multichecker runs it because the analyzers that require it are here.
func Analyzers() []*analysis.Analyzer {
	return []*analysis.Analyzer{
		appendonly.Analyzer,
		callerreads.Analyzer,
		decisionblock.Analyzer,
		dispatchboundary.Analyzer,
		expectsreply.Analyzer,
		fixtureimports.Analyzer,
		headcuts.Analyzer,
		itemwriters.Analyzer,
		keyedwrite.Analyzer,
		lockwaits.Analyzer,
		ownerlocks.Analyzer,
		revieworder.Analyzer,
		searchlabel.Analyzer,
		sessiontopics.Analyzer,
		storereads.Analyzer,
	}
}

// FactAnalyzers is every analyzer that declares facts and that an analyzer of Analyzers is or
// requires, sorted by name. cmd/code-rules runs only these in go vet's facts-only run of a package
// that a vetted package imports: no other analyzer exports a fact, and go vet drops what that run
// reports. One left out would leave its facts unwritten for every package that imports the one it
// analyses, so the list is read off Analyzers and what each requires.
func FactAnalyzers() []*analysis.Analyzer { return declaringFacts(Analyzers()) }

func declaringFacts(analyzers []*analysis.Analyzer) []*analysis.Analyzer {
	var declaring []*analysis.Analyzer
	seen := make(map[*analysis.Analyzer]bool)
	var visit func(analyzer *analysis.Analyzer)
	visit = func(analyzer *analysis.Analyzer) {
		if seen[analyzer] {
			return
		}
		seen[analyzer] = true
		if len(analyzer.FactTypes) > 0 {
			declaring = append(declaring, analyzer)
		}
		for _, required := range analyzer.Requires {
			visit(required)
		}
	}
	for _, analyzer := range analyzers {
		visit(analyzer)
	}
	slices.SortFunc(declaring, func(a, b *analysis.Analyzer) int { return strings.Compare(a.Name, b.Name) })
	return declaring
}
