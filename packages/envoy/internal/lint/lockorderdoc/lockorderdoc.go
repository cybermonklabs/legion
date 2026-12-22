// Package lockorderdoc holds the rule that this repository's lock order is written in one place:
// the doc comment of api's markInboxReadThreads (internal/dispatch/api/inbox_read.go), which every
// other writer points at rather than saying it again, states each of the node and tuple store's
// invariants and the four things it has to say beside them (Clauses).
//
// graphstore's TestEveryStoreWriteTakesOneLockOrder (internal/dispatch/graphstore/lock_order_test.go)
// proves the invariants against Postgres. An invariant that test holds the code to but the comment
// does not state is an invariant the next writer breaks without reading anything that told it not
// to, and a clause missing is the order being written in two places, or in none. The revision
// fence's step is two clauses, the step named and its two locks in their order, because the order
// of the two is the step: a pass that took the document_block_versions row before its owner would
// hold the fence while it waited for a writer that holds the owner and waits for the fence.
//
// The comment is the run of // lines directly above `func (s *server) markInboxReadThreads(`,
// read as one lower-case line: its lines joined by a space, each // a space, and each run of
// whitespace one space, so a clause is found in the text whatever lines it wraps over, and a /* */
// comment above the run is not read. The rule is judged in api's own pass. A clause the comment
// does not hold is reported at the declaration; a declaration that is gone is reported at
// inbox_read.go's package clause, and a file that is gone at the package clause of api's first
// file.
package lockorderdoc

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each clause of Clauses that the doc comment of api's markInboxReadThreads does
// not hold, and a package api that declares no such method.
var Analyzer = &analysis.Analyzer{
	Name: "lockorderdoc",
	Doc:  "reports each clause of the store's lock order (lockorderdoc.Clauses) that the doc comment of func (s *server) markInboxReadThreads in internal/dispatch/api/inbox_read.go does not state",
	Run:  run,
}

const (
	// apiPackage is the package whose comment holds the order.
	apiPackage = routes.APIPackage
	// orderFile is the file that declares the method, and orderMethod the method whose doc
	// comment is the order, declared on *server.
	orderFile   = "inbox_read.go"
	orderMethod = "markInboxReadThreads"
	receiver    = "server"
)

// Clauses are the store's five invariants as the comment has to state them, plus the four things
// it has to say beside them, each lower-case and single-spaced as the folded comment reads. A frame
// of a run of the command bar takes a node's own row first, in place of the owner row a run does
// not have, and a write made for a run reads the changed_by_run its nodes hold only behind the rows
// that order it (graphstore's requireOneChangedByRunBehindTheNodeRow).
var Clauses = []string{
	"the owner's lock comes first, through store.lockowner (store/ownerlock.go) or lockartifactowner (docs/service.go)",
	"a node's graph_nodes row is written before any projection row whose foreign key names it",
	"the event is appended before the tuples whose cause it is",
	"a graph_nodes write touching several nodes takes them in ascending (kind, id)",
	"a writer under the revision fence",
	"takes the document's owner lock, through lockartifactowner or events.lockownerrows, then the document's document_block_versions row `for no key update`",
	"appending a tuple locks no row of another table",
	"takes no owner lock at all",
	"a frame of a run takes the run's interaction graph_nodes row `for no key update` first",
	"two writes of one node for one run are ordered by what each holds before it reads",
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	file := astread.FileNamed(pass, orderFile)
	if file == nil {
		report.Absence(pass, token.NoPos, "package api holds no %s, whose func (s *server) %s states the store's lock order in its doc comment: write the order there, in the one place every writer reads it", orderFile, orderMethod)
		return nil, nil
	}
	method := orderDeclaration(file)
	if method == nil {
		report.Absence(pass, file.Package, "%s declares no func (s *server) %s, whose doc comment states the store's lock order: write the order there, in the one place every writer reads it", orderFile, orderMethod)
		return nil, nil
	}
	comment := folded(method.Doc)
	for _, clause := range Clauses {
		if !strings.Contains(comment, clause) {
			report.Reportf(pass, method.Pos(), "the lock order on func (s *server) %s does not say %q: this store's steps belong in the one place the order is written (internal/dispatch/api/%s), where every other writer reads it",
				orderMethod, clause, orderFile)
		}
	}
	return nil, nil
}

// orderDeclaration is the method markInboxReadThreads of *server that file declares, or nil.
func orderDeclaration(file *ast.File) *ast.FuncDecl {
	for _, declaration := range file.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if !ok || function.Name.Name != orderMethod || function.Recv == nil || len(function.Recv.List) != 1 {
			continue
		}
		if pointer, ok := function.Recv.List[0].Type.(*ast.StarExpr); ok {
			if name, ok := pointer.X.(*ast.Ident); ok && name.Name == receiver {
				return function
			}
		}
	}
	return nil
}

// folded is the run of // lines that ends the doc comment, as one lower-case line: the lines
// joined by a space, each // a space, each run of whitespace one space (sqltext.Collapse).
func folded(doc *ast.CommentGroup) string {
	if doc == nil {
		return ""
	}
	first := len(doc.List)
	for first > 0 && strings.HasPrefix(doc.List[first-1].Text, "//") {
		first--
	}
	lines := make([]string, 0, len(doc.List)-first)
	for _, comment := range doc.List[first:] {
		lines = append(lines, comment.Text)
	}
	text := strings.ReplaceAll(strings.Join(lines, " "), "//", " ")
	return sqltext.Collapse(text)
}
