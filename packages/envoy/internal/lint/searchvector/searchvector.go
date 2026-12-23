// Package searchvector holds the rule that nothing in the module's Go code reads the search column
// of search_items, the vector a row holds, but the readers and writers Allowed names.
//
// A document's row and an item's row over store.SearchItemsRowLexemeBound hold an empty search:
// their lexemes are matched from their search chunks. So a statement that tests a row of
// search_items it reads by key tests the vector its row is read by, store.SearchItemVector, which
// is the vector the release before holds in the row, never the column. Only the arms that read the
// column through a GIN, the tests of whether a row's vector is in the row, the writers and builds
// that compare the row they write, and the restore that finds the rows written empty read it.
//
// The rule reads each statement of every non-test file of the module as package sqltext folds it,
// for a read of the column: the column named by the table's name, and <alias>.search where the
// statement names search_items as <alias>. In package api, whose statements name a row of
// search_items s, it also reads the column of s in a statement that binds s to no other relation
// as such a read: a fragment a statement over search_items is built from (api's
// searchBM25Filters). A read through search_items_vector, the function store.SearchItemVector
// writes, is no read. A read is refused unless Allowed names its file and the function or
// package-level value that holds it. Each entry of Allowed still reads.
package searchvector

import (
	"cmp"
	"go/ast"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each read, in a non-test file, of the search column of search_items outside
// Allowed, and each entry of Allowed that reads none.
var Analyzer = newAnalyzer(Allowed)

// newAnalyzer is the rule over allowed, the places that read the column: the module's own
// (Allowed), or a test's.
func newAnalyzer(allowed map[string]string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "searchvector",
		Doc:      "reports, in a non-test file, a statement that reads the search column of search_items (by the table's name, by an alias of the table, and in package api by an alias s bound to no other relation) outside searchvector.Allowed, and an entry of searchvector.Allowed that reads none",
		Requires: []*analysis.Analyzer{sqltext.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, allowed) },
	}
}

// Allowed names each place in the module's Go code that reads the search column of search_items
// itself, by its file within packages/envoy, ": " and the function that holds the statement as
// package sqltext names it ("Recv.Name" for a method) or, outside any function, the package-level
// value; each with the reason. A statement held by a package-level value is read again in each
// function that names the value, so each of those is an entry too.
var Allowed = map[string]string{
	"internal/dispatch/api/search_item_arms.go: searchItemRowArm":                      "the row arm reads the row's own vector through a GIN of search_items, and tests whether it is empty",
	"internal/dispatch/api/search_item_arms.go: searchItemChunkedRow":                  "the test of whether a row's vector is read from its chunks reads whether its search is empty or over the bound",
	"internal/dispatch/api/search_item_arms.go: searchItemPostHits":                    "the related-item check's row arm reads the row's own vector through the small items' partial GIN, and its chunked arms whether a row's vector is in the row",
	"internal/dispatch/store/search_items.go: upsertSearchItemsQuery":                  "the worker's write compares the row it writes with the row there",
	"internal/dispatch/store/search_items.go: upsertSearchItems":                       "the worker's write and the restore's run upsertSearchItemsQuery",
	"internal/dispatch/store/document_search_chunks.go: searchChunkRelease":            "an item's build gives the item back to its row only where the row holds the vector it built",
	"internal/dispatch/store/document_search_chunks.go: searchChunkUnit":               "a unit of an item's build runs searchChunkRelease",
	"internal/dispatch/store/document_search_chunks.go: itemSearchFillCandidates":      "the item fill sizes its batch by the stored bytes of each row's vector",
	"internal/dispatch/store/document_search_chunks.go: itemSearchFillOwe":             "the item fill owes each row whose own vector is over the bound",
	"internal/dispatch/store/document_search_chunks.go: itemSearchFillBatch":           "an item fill batch runs itemSearchFillCandidates and itemSearchFillOwe",
	"internal/dispatch/store/search_items_restore.go: searchItemsRestoreCandidates":    "a restore batch and a final drain step size their rows by the stored bytes of each row's vector",
	"internal/dispatch/store/search_items_restore.go: walkSearchItemsRestore":          "a restore batch and a final drain step run searchItemsRestoreCandidates",
	"internal/dispatch/store/search_items_restore.go: searchItemsRestoreEmptied":       "the restore finds the rows this release wrote with an empty search",
	"internal/dispatch/store/search_items_restore.go: searchItemsRestoreBatch":         "a restore batch runs searchItemsRestoreEmptied",
	"internal/dispatch/store/search_items_restore.go: searchItemsFinalDrainQueue":      "the final drain queues the rows that still hold an empty search",
	"internal/dispatch/store/search_items_restore.go: Store.StepSearchItemsFinalDrain": "a final drain step runs searchItemsFinalDrainQueue",
}

var (
	// qualified matches the column named by its table; \b keeps a longer name (search_items_queue,
	// .search_whole) out.
	qualified = regexp.MustCompile(`\bsearch_items\.search\b`)
	// named matches search_items as a statement names it, with the alias it gives it, if any.
	named = regexp.MustCompile(`\b(?:from|join|update|into|using)\s+(?:only\s+)?(?:public\.)?search_items\b(?:\s+(?:as\s+)?(\w+))?`)
	// boundS matches a relation a statement names s: a table, its name the first group; a subquery
	// or a function's rows, which end in `)`; or a relation the fold could not read, a call whose
	// text is no part of the statement's, which leaves its alias straight after the from or join.
	boundS = regexp.MustCompile(`(?:\b(?:from|join)\s+(?:only\s+)?(?:public\.)?(\w+)\s+(?:as\s+)?|\)\s+(?:as\s+)?|\b(?:from|join)\s+)s\b`)
	// fragmentRead matches a read of the column of s.
	fragmentRead = regexp.MustCompile(`\bs\.search\b`)
	// throughVector matches the vector a row is read by, which reads the column for its reader.
	throughVector = regexp.MustCompile(`\bsearch_items_vector\(\s?\w+\.kind,\s?\w+\.id,\s?\w+\.search\s?\)`)
)

// clauseWords are the words named can take for an alias where search_items has none.
var clauseWords = map[string]bool{
	"set": true, "where": true, "on": true, "using": true, "join": true, "left": true, "right": true,
	"inner": true, "full": true, "cross": true, "natural": true, "order": true, "group": true,
	"limit": true, "union": true, "returning": true, "values": true, "select": true, "offset": true,
	"for": true, "window": true, "having": true, "except": true, "intersect": true, "default": true,
}

// apiPackage is the package whose statements name a row of search_items s.
const apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"

// Reads reports whether statement, lower-cased with its whitespace collapsed, reads the search
// column of search_items: by the table's name, or by an alias the statement gives the table; and,
// where fragments holds, as the column of s where the statement binds s to no other relation. A
// read through search_items_vector is none.
func Reads(statement string, fragments bool) bool {
	statement = throughVector.ReplaceAllString(statement, "search_items_vector()")
	if qualified.MatchString(statement) {
		return true
	}
	for _, match := range named.FindAllStringSubmatch(statement, -1) {
		alias := match[1]
		if alias == "" || clauseWords[alias] {
			continue
		}
		if regexp.MustCompile(`\b` + regexp.QuoteMeta(alias) + `\.search\b`).MatchString(statement) {
			return true
		}
	}
	if !fragments || !fragmentRead.MatchString(statement) {
		return false
	}
	for _, match := range boundS.FindAllStringSubmatch(statement, -1) {
		if match[1] != "search_items" {
			return false
		}
	}
	return true
}

// viaVector is what a read does before it is allowed.
const viaVector = "a document's row and an item's over the row bound hold an empty search, whose lexemes their search chunks hold. " +
	"Test the vector the row is read by (store.SearchItemVector), or name the reader in searchvector.Allowed with the reason"

func run(pass *analysis.Pass, allowed map[string]string) error {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	fragments := pass.Pkg.Path() == apiPackage
	seen := map[string]bool{}
	files := map[string]*ast.File{}
	directory := ""
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		files[site.Path] = file.Syntax
		directory = path.Dir(site.Path)
		for _, statement := range file.Statements() {
			if !Reads(statement.Text, fragments) {
				continue
			}
			where := site.Path + ": " + cmp.Or(statement.Function, statement.Value)
			if _, ok := allowed[where]; ok {
				seen[where] = true
				continue
			}
			report.Reportf(pass, statement.Expr.Pos(), "%s reads the search column of search_items: %q. %s", where, statement.Text, viaVector)
		}
	}
	if directory == "" {
		return nil
	}
	for _, where := range slices.Sorted(maps.Keys(allowed)) {
		file, holder, _ := strings.Cut(where, ": ")
		if path.Dir(file) != directory || seen[where] {
			continue
		}
		function := holder
		if dot := strings.LastIndex(holder, "."); dot >= 0 {
			function = holder[dot+1:]
		}
		report.Absence(pass, astread.DeclarationOf(files[file], function), "%s is an entry of searchvector.Allowed, and the rule no longer sees it read the search column of search_items: take it off the list", where)
	}
	return nil
}
