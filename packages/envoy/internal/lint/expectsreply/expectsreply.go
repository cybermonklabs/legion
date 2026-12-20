// Package expectsreply holds the rule that no source of the Dispatch server under
// internal/dispatch names ExpectsReplyNone, the one value of a message's expects_reply that
// marshals to the JSON literal false (listenerwire/expects_reply.go).
//
// A listener built before #2903 reads the field only as a string: a targeted send carrying false
// is answered 400, and a bus envelope carrying it fails that listener's decode and is
// acknowledged and dropped. So a server rolled ahead of the listeners of its deployment must say
// nothing about a reply rather than say false, until every listener of a deployment is at or
// after #2903. The subtest of TestNoDispatchServerPathWritesExpectsReplyFalse
// (internal/dispatch/outbox) holds the outbox's own envelopes to that at run time; this rule holds
// every source of the server, which covers the paths no envelope of the outbox builds too, such as
// the comment and message deliveries' HTTP body (internal/dispatch/api, internal/dispatch/envoy),
// whatever their delivery mode.
//
// It reads each non-test file of every package under internal/dispatch for a selector
// ExpectsReplyNone on a package named listenerwire, which declares it, or contracts, which names
// listenerwire's. It reads the syntax, so the constant named in a comment, as the comments that
// say what removes the workaround name it, is not a finding.
package expectsreply

import (
	"go/ast"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each name of contracts.ExpectsReplyNone or listenerwire.ExpectsReplyNone in a
// non-test file of a package under internal/dispatch.
var Analyzer = &analysis.Analyzer{
	Name: "expectsreply",
	Doc:  "reports a non-test file under internal/dispatch that names contracts.ExpectsReplyNone or listenerwire.ExpectsReplyNone, the expects_reply that marshals to false, which a listener built before #2903 cannot read",
	Run:  run,
}

const (
	// server is the import path of the Dispatch server's tree, whose packages the rule reads.
	server = "github.com/sjawhar/envoy/internal/dispatch"
	// falseReply is the name of the value that marshals to false.
	falseReply = "ExpectsReplyNone"
)

// qualifiers are the package names a selector of falseReply is read on: listenerwire, which
// declares it, and contracts, which names listenerwire's.
var qualifiers = []string{"contracts", "listenerwire"}

func run(pass *analysis.Pass) (any, error) {
	if path := pass.Pkg.Path(); path != server && !strings.HasPrefix(path, server+"/") {
		return nil, nil
	}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != falseReply {
				return true
			}
			qualifier, ok := selector.X.(*ast.Ident)
			if !ok || !slices.Contains(qualifiers, qualifier.Name) {
				return true
			}
			report.Reportf(pass, selector.Pos(), "%s.%s marshals to the JSON literal false, which no listener built before #2903 can read: leave the field out instead",
				qualifier.Name, falseReply)
			return false
		})
	}
	return nil, nil
}
