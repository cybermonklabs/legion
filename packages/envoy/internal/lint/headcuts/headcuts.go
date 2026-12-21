// Package headcuts holds the inventory of the plain cuts of Dispatch text: every call of
// text.HeadRunes, text.HeadWords or contracts.OneLineSummary in a function of a non-test file under
// internal/dispatch is at a site Exempt lists, and each site Exempt lists still makes one.
//
// A head of stored text that a reader draws with its references is cut by
// internal/dispatch/refs/heads.go (FirstLine, itemExcerpt, BlockExcerpt, findingExcerpt), which cut
// where no reference crosses the cut, so a head never shows half a key as a working link to another
// issue.
// Every other call of the plain cuts is listed in Exempt, by its file and function, with the reason
// no reader draws its head with references. A new call is refused until it is one or the other, so
// a head a reader draws is never cut by the plain rule unnoticed; a listed site that makes no plain
// cut any more is refused too, so the list stays the inventory it says it is.
//
// A call is read as it is written: a call of a selector whose left side is the name text and whose
// right side is HeadRunes or HeadWords, or whose left side is contracts and whose right side is
// OneLineSummary, inside the body of a declared function or method (a function literal in it
// counts as its own). A cut named in a comment is no call.
package headcuts

import (
	"go/ast"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each plain cut of Dispatch text at a site Exempt does not list, and each listed
// site that makes none.
var Analyzer = &analysis.Analyzer{
	Name: "headcuts",
	Doc:  "reports a call of text.HeadRunes, text.HeadWords or contracts.OneLineSummary in a non-test file under internal/dispatch at a site headcuts.Exempt does not list, and a listed site that makes no such call",
	Run:  run,
}

// Exempt is every site under internal/dispatch allowed a plain cut of Dispatch text, keyed by the
// site's file, from internal/dispatch, a space and the function's own name (a method's without its
// receiver), each with the reason no reader draws the head it cuts with its references.
var Exempt = map[string]string{
	"api/check_states_ci.go checkStatesCIAt":            "the check states settler's own words on a read of the listener's CI record it could not make, quoting the bus's error, cut as the results route cuts its own (ciUnreadDetailRunes); no reader draws them, since a check.state_changed event carries the read's CI case alone (checkStateAt)",
	"api/delivery_live_hub_freshness.go freshnessError": "the reconcile error a live hub's freshness frame carries, cut as migration 0156's delivery_freshness notification cuts it (left(new.last_error, 1000)) so a frame and a notification carry one text, which the page draws as its characters in plain strings (web/src/features/delivery/lib/freshness.ts, reconciledRow)",
	"api/going_items.go goingItemText":                  "the search snippet is sent in the card's model prompt (going.writeItem), not drawn by a reader; the answer's links are separate item frames",
	"api/messages.go messageReplyPreview":               "the parent's text a reply's event and delivery frame carry, which an agent reads as written",
	"api/priorities.go priorityChangedQuote":            "the stored title or description a 409 PRIORITY_CHANGED refusal quotes in its error message, which a caller reads as its characters, and which the page names by its code alone (web/src/features/writes/conflicts.ts)",
	"api/results.go cut":                                "a check's line in the pull request body, which GitHub draws, not Dispatch",
	"api/results_ci.go ciAnswerOfSelection":             "the selection's own words on a CI read it could not decide (read_failed), naming the suites the listener's record lacks, cut as ciUnreadDetail cuts its own",
	"api/results_ci.go ciMapUnreadDetail":               "the server's own words on a read of the CI checks maps it could not make, quoting the store's error, cut as ciUnreadDetail cuts its own",
	"api/results_ci.go ciObserved":                      "a CI run's output, a check result's observed text drawn as the characters it is",
	"api/results_ci.go ciUnreadDetail":                  "the server's own words on a CI read it could not make, quoting GitHub's error",
	"api/status_change.go claimedSessionName":           "a session id a request's body named, which the comment Dispatch signs quotes as an inline code span, so every reader draws it as its characters and reads no reference in it",
	"docs/edits.go boundedReadBack":                     "a document edit's read-back, the edits route's written field: the markdown the writer just wrote, which the dispatch command prints back to that writer as its characters and no page draws",
	"embed/embed.go boundBatch":                         "the input of an embedding, which no person reads",
	"itemblocks/windows.go windowText":                  "the text of an embedding window, which no person reads",
	"mergewindow/checkrun.go unreadText":                "the read's failure reason in a merge-window check summary, which GitHub draws, not Dispatch",
	"outbox/publisher.go payloadSummary":                "an envelope's one-line summary, which an agent's notification carries",
}

// dispatchDirectory is the directory, within the module, whose packages the rule reads, and the
// prefix of each Exempt file.
const dispatchDirectory = "internal/dispatch"

// plain is each plain cut, by the name a call qualifies it with and its own name.
var plain = map[string]map[string]bool{
	"text":      {"HeadRunes": true, "HeadWords": true},
	"contracts": {"OneLineSummary": true},
}

func run(pass *analysis.Pass) (any, error) {
	found := map[string]bool{}
	files := map[string]*ast.File{}
	directory := ""
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		relative, ok := strings.CutPrefix(site.Path, dispatchDirectory+"/")
		if !ok {
			continue
		}
		files[relative] = file
		directory = path.Dir(relative)
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			key := relative + " " + function.Name.Name
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				qualifier, ok := selector.X.(*ast.Ident)
				if !ok || !plain[qualifier.Name][selector.Sel.Name] {
					return true
				}
				found[key] = true
				if _, listed := Exempt[key]; !listed {
					report.Reportf(pass, call.Pos(), "%s cuts Dispatch text with %s.%s: cut a head a reader draws with refs.FirstLine, itemExcerpt or BlockExcerpt, or list the site in headcuts.Exempt with the reason no reader draws it with its references",
						key, qualifier.Name, selector.Sel.Name)
				}
				return true
			})
		}
	}
	if directory == "" {
		return nil, nil
	}
	for _, key := range slices.Sorted(maps.Keys(Exempt)) {
		file, function, _ := strings.Cut(key, " ")
		if path.Dir(file) != directory || found[key] {
			continue
		}
		report.Absence(pass, astread.DeclarationOf(files[file], function), "%s is an entry of headcuts.Exempt and makes no plain cut any more: take it off the list", key)
	}
	return nil, nil
}
