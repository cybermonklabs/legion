package batchreads

import (
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "batchreads",
	Doc:      "reports, in a non-test file, a statement on merge_bot_groups or merge_bot_queue_reads that is in no function batchreads.Server names and that lacks the marker of its reader's condition (batchreads.Admitted) for a mention of the tables, and a function of batchreads.Server that sends no such statement",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Admitted is where mergebotstore puts the condition that leaves out each row whose pull requests its caller may not all
// read. PostgreSQL refuses a statement that is sent with it.
const Admitted = "<admitted>"

// Server names, for each file, the functions that read or write the tables as the server for its own work, and so for no
// caller. A row lists many pull requests, no request has a right on it, and no policy would hide it from an owner's read.
var Server = map[string][]string{
	"internal/dispatch/delivery/window_queue.go":          {"carryAgainstHeld", "recordQueueRead"},
	"internal/dispatch/mergebot/mergebotstore/staging.go": {"Store.StartStaging"},
	"internal/dispatch/mergebot/mergebotstore/store.go":   {"Store.LastGroup", "Store.QueueReadsAfter", "Store.RecordGroup"},
	"internal/dispatch/mergebot/mergebotstore/tells.go":   {"StagingModeTx"},
	"internal/dispatch/store/storedrowstest/relations.go": {"relations"},
}

var mention = regexp.MustCompile(`\b(?:from|join|into|update|truncate|table|copy)\s+(?:only\s+)?(?:` +
	sqltext.TablePattern("merge_bot_groups") + `|` + sqltext.TablePattern("merge_bot_queue_reads") + `)`)

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	sending := map[string]map[string]bool{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		sending[site.Path] = map[string]bool{}
		for _, statement := range file.Statements() {
			mentions := len(mention.FindAllString(statement.Text, -1))
			if mentions == 0 {
				continue
			}
			name := statement.Function
			if name == "" {
				name = statement.Value
			}
			if slices.Contains(Server[site.Path], name) {
				sending[site.Path][name] = true
				continue
			}
			if strings.Count(statement.Text, Admitted) < mentions {
				report.Reportf(pass, statement.Expr.Pos(), "%s reads merge_bot_groups or merge_bot_queue_reads without the condition of its reader: %q. "+
					"One row lists up to a hundred pull requests, and some can be hidden from the caller. Read it through mergebotstore.NewReader, "+
					"or name the function in batchreads.Server if the server reads it for no caller", name, statement.Text)
			}
		}
	}
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil, nil
	}
	for _, file := range slices.Sorted(maps.Keys(Server)) {
		if path.Dir(file) != within {
			continue
		}
		for _, name := range Server[file] {
			if !sending[file][name] {
				report.Absence(pass, token.NoPos, "%s of %s, which batchreads.Server names, sends no statement on merge_bot_groups or merge_bot_queue_reads: drop or move its entry",
					name, file)
			}
		}
	}
	return nil, nil
}
