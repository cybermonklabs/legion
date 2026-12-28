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

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/appendonly"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/approvalreaders"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/askedofexpr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/boardreadpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/callerreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/changekindarms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/changekinds"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/changelocktakers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/cirecordwriters"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/copylockorder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/copyrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/decisionblock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/decisionsdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/deletedwriters"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/dispatchboundary"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/errorbody"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/eventinsert"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/eventtypes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/expectsreply"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/fixtureimports"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/flusherror"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/formgate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/goingauthorrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/headcuts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/headsreads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/indexwriters"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/issuecolumns"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/issueroute"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/itemwriters"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/keyedwrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/livecommits"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/lockwaits"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/ownerlocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/projectionwrites"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/querykeys"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/regexguard"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/revieworder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/reviewwrite"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/revisionfence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/routefiles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/schemawake"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/searchcallers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/searchitemswriters"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/searchlabel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/sessiontopics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/specgraphimports"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/storereads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/storewriters"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/threadwrites"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/v2rawquery"
)

// Analyzers returns every code-rule analyzer of the module, sorted by name.
// An analyzer that holds no rule and only gives other analyzers its facts or its result
// stays out of the list: the multichecker runs it because the analyzers that require it are here.
func Analyzers() []*analysis.Analyzer {
	return []*analysis.Analyzer{
		appendonly.Analyzer,
		approvalreaders.Analyzer,
		askedofexpr.Analyzer,
		boardreadpath.Analyzer,
		callerreads.Analyzer,
		changekindarms.Analyzer,
		changekinds.Analyzer,
		changelocktakers.Analyzer,
		cirecordwriters.Analyzer,
		copylockorder.Analyzer,
		copyrule.Analyzer,
		decisionblock.Analyzer,
		decisionsdoc.Analyzer,
		deletedwriters.Analyzer,
		dispatchboundary.Analyzer,
		errorbody.Analyzer,
		eventinsert.Analyzer,
		eventtypes.Analyzer,
		expectsreply.Analyzer,
		fixtureimports.Analyzer,
		flusherror.Analyzer,
		formgate.Analyzer,
		goingauthorrule.Analyzer,
		headcuts.Analyzer,
		headsreads.Analyzer,
		indexwriters.Analyzer,
		issuecolumns.Analyzer,
		issueroute.Analyzer,
		itemwriters.Analyzer,
		keyedwrite.Analyzer,
		livecommits.Analyzer,
		lockwaits.Analyzer,
		ownerlocks.Analyzer,
		projectionwrites.Analyzer,
		querykeys.Analyzer,
		regexguard.Analyzer,
		revieworder.Analyzer,
		reviewwrite.Analyzer,
		revisionfence.Analyzer,
		routefiles.Analyzer,
		schemawake.Analyzer,
		searchcallers.Analyzer,
		searchitemswriters.Analyzer,
		searchlabel.Analyzer,
		sessiontopics.Analyzer,
		specgraphimports.Analyzer,
		storereads.Analyzer,
		storewriters.Analyzer,
		threadwrites.Analyzer,
		v2rawquery.Analyzer,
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
