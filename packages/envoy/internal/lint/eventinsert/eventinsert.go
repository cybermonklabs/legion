// Package eventinsert holds the rule that only the event broker inserts a row of events.
//
// Every reader of the event log by id rests on it: each row of events is written by
// events.Broker.Append (internal/dispatch/events/broker.go), which keeps two invariants no other
// insert would.
//
// The writer invariant: Append's transaction holds its transaction id before the insert draws the
// row's id from events_id_seq (lockEventOwner takes it with pg_current_xact_id). The safe horizon's
// proof needs it (internal/dispatch/events/horizon.go): a transaction that drew an id at or below
// one an observer saw committed holds a transaction id below the observer's own, so once no event
// writer holding a transaction id below the observer's is open, that id is final. A bare insert,
// in a transaction that has written nothing before it, takes its transaction id only as it writes
// the row, after its default drew the id, so an observation taken between the two could prove a
// horizon above an id still open. The relay, the delivery hub and `GET /references?since=` would
// then read past that id, and its row, committed later, would reach no open subscription until
// the page subscribed again: a missing comment or ask on an open page, with nothing to show for
// it in any log.
//
// Owner sequence allocation: Append locks the event's owner row and takes the owner's next seq
// under that lock, so one owner's events commit in id order and their seqs run without a gap or a
// repeat. An insert elsewhere could write a seq out of that order, and the Legion daemon, which
// fences an issue's facts on their seq, would drop as stale an event whose seq it had already
// passed.
//
// The rule reads each statement as package sqltext folds it, in every non-test file of the
// module. A test inserts events directly on purpose (a backlog to page through, a row shape to
// serve), so test files are outside it. Writers names the files allowed an insert, each with the
// number of inserts it holds, so an insert that moves out of the fold's reach is reported rather
// than passing unseen.
package eventinsert

import (
	"go/token"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each insert of a row of events outside Writers, and each file of Writers that
// holds another number of them than its entry says.
var Analyzer = &analysis.Analyzer{
	Name:     "eventinsert",
	Doc:      "reports an insert of a row of events in a non-test file outside internal/dispatch/events/broker.go, the file of events.Broker.Append, and the fixture seeders of eventinsert.Writers, and a file of eventinsert.Writers that holds another number of inserts the fold can see than its entry says",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// Writers is each non-test file of the module allowed to insert a row of events, by its path
// within packages/envoy, with the number of such inserts it holds. The broker's is the one a write
// phase queues (events.Broker.QueueAppendWithLogins). The others are fixture seeders, each an
// ordinary package rather than a _test.go file only because Go cannot share test-only code across
// packages: legiontest bulk-inserts a synthetic Legion history into a test database; listseed
// (the roster's events, the big issue's, and each ask's ask.opened) seeds the list pages' corpus,
// which the api package's page tests clone; and issuelistseed (each issue's events, and the private
// project's access changes) seeds the issue list's corpus, which the issue-list tests write into a
// database of their own. The load stack writes both corpora before its measured run opens any
// subscription to the log. A file whose count changes (an insert moved, grew, or was written
// around a value the fold cannot resolve) is reported, so the entry is updated or the insert goes
// back through Append.
var Writers = map[string]int{
	"internal/dispatch/events/broker.go":                               1,
	"internal/dispatch/legion/legiontest/legiontest.go":                1,
	"internal/dispatch/store/storetest/issuelistseed/issuelistseed.go": 4,
	"internal/dispatch/store/storetest/listseed/listseed.go":           9,
}

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	held := map[string]int{}
	writers := map[string]sqltext.File{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		_, writer := Writers[site.Path]
		if writer {
			writers[site.Path] = file
		}
		for _, statement := range file.Statements() {
			// The text is folded to one space between words, so a match of package program's
			// pattern of an insert into events holds "into events"; the needle is no insert of its
			// own, which this package's own pass would report.
			if !strings.Contains(statement.Text, "into events") || !program.EventInsertStatement.MatchString(statement.Text) {
				continue
			}
			if writer {
				held[site.Path]++
				continue
			}
			report.Reportf(pass, statement.Expr.Pos(), "an insert of a row of events outside %s, the only file allowed one beside the fixture seeders of eventinsert.Writers: %q. "+
				"Append the event through events.Broker.Append, which takes its transaction id before the insert draws the event's id, as the safe horizon every reader of the log by id needs (events/horizon.go), "+
				"and allocates the owner's seq under the owner's row lock",
				"internal/dispatch/events/broker.go", statement.Text)
		}
	}
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil, nil
	}
	for _, writer := range slices.Sorted(maps.Keys(Writers)) {
		if path.Dir(writer) != within {
			continue
		}
		file, ok := writers[writer]
		if !ok {
			report.Absence(pass, token.NoPos, "%s, which eventinsert.Writers names with %d inserts of a row of events, is gone from its package: move its entry with its insert, or drop the entry with it",
				writer, Writers[writer])
			continue
		}
		if held[writer] != Writers[writer] {
			report.Absence(pass, file.Syntax.Package, "%s holds %d inserts of a row of events that the fold can see, and eventinsert.Writers says %d: "+
				"an insert that moved, grew, went, or was written around a value the fold cannot resolve would leave this rule seeing nothing, so update the entry to match",
				writer, held[writer], Writers[writer])
		}
	}
	return nil, nil
}
