// Package lint holds the module's code-rule analyzers, each an analyzer of
// golang.org/x/tools/go/analysis in a package of its own under internal/lint, and Analyzers lists
// them. The command cmd/code-rules runs them over the module in the Bazel test
// //packages/envoy:code_rules_vet, once for each linux build tag set, so a change that breaks a
// rule fails there with the file, the line and the analyzer's name. The sleep rule of the tests of
// every Go module, internal/lint/testsleep, is no analyzer: it reads files by their syntax alone,
// and the Bazel test //.github/scripts:check_test_sleeps runs it over the modules of go.work.
package lint

import (
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/advisorylocks"
	"github.com/sjawhar/envoy/internal/lint/appendonly"
	"github.com/sjawhar/envoy/internal/lint/approvalreaders"
	"github.com/sjawhar/envoy/internal/lint/askedofexpr"
	"github.com/sjawhar/envoy/internal/lint/boardreadpath"
	"github.com/sjawhar/envoy/internal/lint/changekindarms"
	"github.com/sjawhar/envoy/internal/lint/changekinds"
	"github.com/sjawhar/envoy/internal/lint/changelocktakers"
	"github.com/sjawhar/envoy/internal/lint/copylockorder"
	"github.com/sjawhar/envoy/internal/lint/copyrule"
	"github.com/sjawhar/envoy/internal/lint/decisionblock"
	"github.com/sjawhar/envoy/internal/lint/decisionsdoc"
	"github.com/sjawhar/envoy/internal/lint/deletedwriters"
	"github.com/sjawhar/envoy/internal/lint/errorbody"
	"github.com/sjawhar/envoy/internal/lint/evalsimports"
	"github.com/sjawhar/envoy/internal/lint/eventinsert"
	"github.com/sjawhar/envoy/internal/lint/eventtypes"
	"github.com/sjawhar/envoy/internal/lint/expectsreply"
	"github.com/sjawhar/envoy/internal/lint/fixtureimports"
	"github.com/sjawhar/envoy/internal/lint/formgate"
	"github.com/sjawhar/envoy/internal/lint/gatenames"
	"github.com/sjawhar/envoy/internal/lint/goingauthorrule"
	"github.com/sjawhar/envoy/internal/lint/headcuts"
	"github.com/sjawhar/envoy/internal/lint/headsreads"
	"github.com/sjawhar/envoy/internal/lint/historytypes"
	"github.com/sjawhar/envoy/internal/lint/indexwriters"
	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
	"github.com/sjawhar/envoy/internal/lint/issueroute"
	"github.com/sjawhar/envoy/internal/lint/itemwriters"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
	"github.com/sjawhar/envoy/internal/lint/livecommits"
	"github.com/sjawhar/envoy/internal/lint/lockorderdoc"
	"github.com/sjawhar/envoy/internal/lint/lockwaits"
	"github.com/sjawhar/envoy/internal/lint/newestreview"
	"github.com/sjawhar/envoy/internal/lint/ownerlocks"
	"github.com/sjawhar/envoy/internal/lint/projectionwrites"
	"github.com/sjawhar/envoy/internal/lint/punctdoc"
	"github.com/sjawhar/envoy/internal/lint/querykeys"
	"github.com/sjawhar/envoy/internal/lint/regexguard"
	"github.com/sjawhar/envoy/internal/lint/revieworder"
	"github.com/sjawhar/envoy/internal/lint/reviewwrite"
	"github.com/sjawhar/envoy/internal/lint/revisionfence"
	"github.com/sjawhar/envoy/internal/lint/routefacts"
	"github.com/sjawhar/envoy/internal/lint/routefiles"
	"github.com/sjawhar/envoy/internal/lint/schemawake"
	"github.com/sjawhar/envoy/internal/lint/searchcallers"
	"github.com/sjawhar/envoy/internal/lint/searchlabel"
	"github.com/sjawhar/envoy/internal/lint/senderlocks"
	"github.com/sjawhar/envoy/internal/lint/specgraphimports"
	"github.com/sjawhar/envoy/internal/lint/storereads"
	"github.com/sjawhar/envoy/internal/lint/storewriters"
	"github.com/sjawhar/envoy/internal/lint/threadwrites"
	"github.com/sjawhar/envoy/internal/lint/v2rawquery"
)

// Analyzers is every code-rule analyzer of the module, sorted by name. An analyzer that holds no
// rule and only gives other analyzers its facts or its result stays out of the list: the
// multichecker runs it because the analyzers that require it are here.
var Analyzers = []*analysis.Analyzer{
	advisorylocks.Analyzer,
	appendonly.Analyzer,
	approvalreaders.Analyzer,
	askedofexpr.Analyzer,
	boardreadpath.Analyzer,
	changekindarms.Analyzer,
	changekinds.Analyzer,
	changelocktakers.Analyzer,
	copylockorder.Analyzer,
	copyrule.Analyzer,
	decisionblock.Analyzer,
	decisionsdoc.Analyzer,
	deletedwriters.Analyzer,
	errorbody.Analyzer,
	evalsimports.Analyzer,
	eventinsert.Analyzer,
	eventtypes.Analyzer,
	expectsreply.Analyzer,
	fixtureimports.Analyzer,
	formgate.Analyzer,
	gatenames.Analyzer,
	goingauthorrule.Analyzer,
	headcuts.Analyzer,
	headsreads.Analyzer,
	historytypes.Analyzer,
	indexwriters.Analyzer,
	issuecolumns.Analyzer,
	issueroute.Analyzer,
	itemwriters.Analyzer,
	keyedwrite.Analyzer,
	livecommits.Analyzer,
	lockorderdoc.Analyzer,
	lockwaits.Analyzer,
	newestreview.Analyzer,
	ownerlocks.Analyzer,
	projectionwrites.Analyzer,
	punctdoc.Analyzer,
	querykeys.Analyzer,
	regexguard.Analyzer,
	revieworder.Analyzer,
	reviewwrite.Analyzer,
	revisionfence.Analyzer,
	routefacts.Analyzer,
	routefiles.Analyzer,
	schemawake.Analyzer,
	searchcallers.Analyzer,
	searchlabel.Analyzer,
	senderlocks.Analyzer,
	specgraphimports.Analyzer,
	storereads.Analyzer,
	storewriters.Analyzer,
	threadwrites.Analyzer,
	v2rawquery.Analyzer,
}

// FactAnalyzers is every analyzer that declares facts and that an analyzer of Analyzers is or
// requires, sorted by name. cmd/code-rules runs only these in go vet's facts-only run of a package
// that a vetted package imports: no other analyzer exports a fact, and go vet drops what that run
// reports. One left out would leave its facts unwritten for every package that imports the one it
// analyses, so the list is read off Analyzers and what each requires.
var FactAnalyzers = declaringFacts(Analyzers)

// declaringFacts is each analyzer of analyzers, or one any of them requires at any depth, that
// declares a fact type, each once, sorted by name.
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
