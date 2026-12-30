// Package projectionwrites holds every writer of a projected table to the one rule the
// projections rest on (migration 20261109022248, internal/dispatch/store/migrations): a row of a
// table censustest.ProjectedColumns names is written only by a transaction that writes the row's
// node in the store first, and the two commit together or not at all. The Postgres halves of
// internal/dispatch/api/projection_store_test.go prove the store's side; this rule is the source
// half, so a new writer cannot arrive unnoticed.
//
// The rule reads the server program as package program summarises it, in each root pass (a main
// package, a test package), over the non-test files of every package of the module that root's
// closure holds. It names every statement that writes a projected table: an insert into or a
// delete from one, which makes or unmakes a row, and an update of one, held where it sets a column
// the store states (censustest.ProjectedColumns) or a set list the rule cannot read; an update of
// a comment's anchor that sets only keys its anchored_to tuple does not state is not held. The
// table may be qualified by ONLY and by its schema: `update only public.comments` writes comments.
// A held write must sit in a function that a store write covers: one that calls a graphstore
// writer (graphstoretest.WriteFunctions) itself, or one such a function reaches through its calls,
// the two then running in one call and so in one transaction. A function's body holds its function
// literals', as one function.
//
// A statement whose table is built at run time (a + chain or a fmt.Sprintf whose table is an
// expression, bare or after a schema the statement spells or builds: `update public.` + name,
// `update %s.%s`) is judged by RuntimeTableSites, which names each such site with the projected
// tables it reaches and what it sets there: a site it does not name is reported, and so is a site
// it names where no such statement stands any longer. The held writes of comments are held to
// CommentsRowWriters as well: another function that makes, unmakes or sets a projected column of
// a comments row is reported even where a store write reaches it, and so is an entry where the
// rule finds no such write. CoveredAbove names each writer whose store write comes from a caller
// in a package above it: a root whose closure holds the writer and not the caller takes the
// writer as covered, and a root that holds the caller reports the entry stale where the caller no
// longer calls a store writer or no longer reaches the writer.
package projectionwrites

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus/censustest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// Analyzer reports, in each root pass, each held write of a projected table no store write
// covers, each write whose table is built at run time that RuntimeTableSites does not name, and
// each writer of a comments row outside CommentsRowWriters, and each stale entry of the three
// censuses.
var Analyzer = newAnalyzer(Census{RuntimeTableSites: RuntimeTableSites, CommentsRowWriters: CommentsRowWriters, CoveredAbove: CoveredAbove})

// Census is what the rule judges by: the module's own (RuntimeTableSites, CommentsRowWriters,
// CoveredAbove), or a test's.
type Census struct {
	RuntimeTableSites  []RuntimeTableSite
	CommentsRowWriters []Function
	CoveredAbove       []Covered
}

func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "projectionwrites",
		Doc:      "reports a write of a non-test file that makes, unmakes or sets a projected column of a row of a table censustest.ProjectedColumns names in a function no graphstore write covers, a write whose table is built at run time that projectionwrites.RuntimeTableSites does not name, a writer of a comments row outside projectionwrites.CommentsRowWriters, and a stale entry of those censuses or of projectionwrites.CoveredAbove",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

// Function is a function of the module: the file, relative to packages/envoy, that declares it,
// and its name as the rule names a writer, "<package>.<name>", a method's
// "<package>.<receiver as its declaration writes it>.<name>" ("docs.*Service.refreshAnchors").
type Function struct {
	File, Name string
}

func (f Function) String() string { return f.File + "#" + f.Name }

// RuntimeTableSite is one statement whose table is built at run time, by the function that holds
// it, its verb and the expression its table is named by, and what the rule says of it: the
// projected tables that table can be, none for a site that never writes one, and, for an update of
// them, what it sets in each, as the rule names the set list it reads after the table.
type RuntimeTableSite struct {
	Function
	Verb, Table string
	Tables      []string
	Sets        []string
}

func (s RuntimeTableSite) String() string { return s.Function.String() + ": " + s.Verb + " " + s.Table }

// RuntimeTableSites names every statement of the module whose table is built at run time. The
// rule cannot read such a table, so a statement at a site this list does not name is reported,
// and so is a site it names where no such statement stands any longer. A site that reaches a
// projected table is then held as a statement naming that table is.
var RuntimeTableSites = []RuntimeTableSite{
	{Function: Function{"internal/dispatch/docs/anchor_blocks.go", "docs.*Service.backfillAnchorBlock"}, Verb: "update", Table: "table", Tables: []string{"comments"}, Sets: []string{"the anchor's block_id key"}},
	{Function: Function{"internal/dispatch/docs/anchor_refresh.go", "docs.*Service.refreshAnchors"}, Verb: "update", Table: "update.table", Tables: []string{"comments"}, Sets: []string{"the anchor's orphaned and quote keys"}},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.ItemIndexing.queueRecordIndexed"}, Verb: "update", Table: "i.tables.state"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.clearItemWindowsOwed"}, Verb: "update", Table: "tables.state"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.ItemIndexing.queueStateLock"}, Verb: "insert into", Table: "i.tables.state"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.ItemIndexing.queueBlocks"}, Verb: "update", Table: "tables.blocks"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.ItemIndexing.queueBlocks"}, Verb: "insert into", Table: "tables.blocks"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.ItemIndexing.queueBlocks"}, Verb: "insert into", Table: "tables.texts"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.ItemIndexing.queueBlockRefs"}, Verb: "delete from", Table: "tables.refs"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.ItemIndexing.queueBlockRefs"}, Verb: "insert into", Table: "tables.refs"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.markItemBlocksOwed"}, Verb: "update", Table: "tables.state"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.TombstoneItem"}, Verb: "update", Table: "tables.blocks"},
	{Function: Function{"internal/dispatch/refs/item_blocks.go", "refs.TombstoneItem"}, Verb: "update", Table: "tables.texts"},
	{Function: Function{"internal/dispatch/api/post_history.go", "api.queueDeletedPostSettlement"}, Verb: "update", Table: "read.table"},
	{Function: Function{"internal/dispatch/api/relay_intent.go", "api.intentClaimMirrorSQL"}, Verb: "update", Table: "table"},
	{Function: Function{"internal/dispatch/outbox/intents_adoption.go", "outbox.*Outbox.adoptAttempt"}, Verb: "update", Table: "claimed"},
	{Function: Function{"internal/dispatch/refs/refs.go", "refs.queueStamp"}, Verb: "update", Table: "tables.refs"},
	{Function: Function{"internal/dispatch/refs/rebuild.go", "refs.OwedQueue.settleOwedStatement"}, Verb: "delete from", Table: "queue.table"},
	{Function: Function{"internal/dispatch/store/cursor_fill.go", "store.*CursorFill.batch"}, Verb: "update", Table: "f.table"},
	{Function: Function{"internal/dispatch/store/meaning_vectors_partitions.go", "store.attachMeaningVectorPartitionInTx"}, Verb: "insert into", Table: "child"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases.go", "upkeeptest.Harness.makeTable"}, Verb: "insert into", Table: "name"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases.go", "upkeeptest.Harness.grow"}, Verb: "update", Table: "qualified(name)"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases.go", "upkeeptest.Harness.caseB"}, Verb: "insert into", Table: "qualified(name)"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases_guards.go", "upkeeptest.Harness.caseE"}, Verb: "update", Table: "qualified(t.name)"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases_release.go", "upkeeptest.Harness.caseG"}, Verb: "insert into", Table: "name"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases_release.go", "upkeeptest.Harness.deadlockRun"}, Verb: "insert into", Table: "name"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases_tools.go", "upkeeptest.Harness.consumeXIDs"}, Verb: "insert into", Table: `qualified("xids")`},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases.go", "upkeeptest.Harness.caseC"}, Verb: "update", Table: "public.b"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases.go", "upkeeptest.Harness.caseC"}, Verb: "delete from", Table: "public.b"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases.go", "upkeeptest.Harness.caseC"}, Verb: "update", Table: "public.c"},
	{Function: Function{"internal/dispatch/indexupkeep/upkeeptest/cases.go", "upkeeptest.Harness.caseC"}, Verb: "delete from", Table: "public.c"},
	{Function: Function{"internal/dispatch/hnswfreeze/freezetest/scenarios.go", "freezetest.Harness.makeTable"}, Verb: "insert into", Table: "freeze_proof.name"},
	{Function: Function{"internal/dispatch/hnswfreeze/freezetest/scenarios.go", "freezetest.Harness.makeTable"}, Verb: "delete from", Table: "freeze_proof.name"},
	{Function: Function{"internal/pgmigrate/baseline.go", "pgmigrate.RecordBaseline"}, Verb: "insert into", Table: "pgx.Identifier{…}.Sanitize()"},
	{Function: Function{"internal/pgmigrate/identity.go", "pgmigrate.writeFixes"}, Verb: "update", Table: "pgx.Identifier{…}.Sanitize()"},
	{Function: Function{"internal/pgmigrate/identity.go", "pgmigrate.Record"}, Verb: "insert into", Table: "pgx.Identifier{…}.Sanitize()"},
	{Function: Function{"internal/pgmigrate/pgmigratetest/identity.go", "pgmigratetest.RunIdentityChecks"}, Verb: "insert into", Table: "table"},
	{Function: Function{"internal/pgmigrate/pgmigratetest/identity.go", "pgmigratetest.RunIdentityChecks"}, Verb: "update", Table: "table"},
	{Function: Function{"internal/pgmigrate/pgmigratetest/identity.go", "pgmigratetest.CheckVersionsOfAnEarlierRunner"}, Verb: "update", Table: "table"},
	{Function: Function{"internal/pgmigrate/pgmigratetest/identity.go", "pgmigratetest.CheckVersionsOfAnEarlierRunner"}, Verb: "insert into", Table: "table"},
	{Function: Function{"internal/dispatch/store/cmd/baseline/cut.go", "main.freezeVarying"}, Verb: "update", Table: "table.sql"},
	{Function: Function{"internal/dispatch/store/cmd/baseline/cut.go", "main.recomputeVarying"}, Verb: "update", Table: "table.sql"},
	{Function: Function{"consumernames/pgstore/pgstore.go", "pgstore.*Store.put"}, Verb: "insert into", Table: "table"},
	{Function: Function{"consumernames/pgstore/pgstore.go", "pgstore.*Store.put"}, Verb: "update", Table: "table"},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.Move"}, Verb: "update", Table: `s.table("nats_hold")`},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.Move"}, Verb: "insert into", Table: `s.table("nats_hold_log")`},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.Restore"}, Verb: "insert into", Table: `s.table("nats_hold")`},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.Restore"}, Verb: "insert into", Table: `s.table("nats_hold_log")`},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.PutRecord"}, Verb: "insert into", Table: `s.table("nats_hold_records")`},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.PutRecord"}, Verb: "update", Table: `s.table("nats_hold_records")`},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.DeleteCohort"}, Verb: "delete from", Table: `s.table("nats_hold_records")`},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.DeleteCohort"}, Verb: "insert into", Table: `s.table("nats_hold_record_deletes")`},
	{Function: Function{"internal/cipher/natshold/store.go", "natshold.Store.PutCutover"}, Verb: "insert into", Table: `s.table("nats_cutover")`},
	{Function: Function{"loadtest/copy_multiply.go", "main.*copyTableMeta.replicaInsertSQL"}, Verb: "insert into", Table: "quoteIdent(meta.Name)"},
	{Function: Function{"loadtest/copy_multiply.go", "main.shiftTableTimes"}, Verb: "update", Table: "ident"},
	{Function: Function{"loadtest/copy_multiply.go", "main.*copyMultiplier.writeDeferred"}, Verb: "update", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_multiply.go", "main.restoreOwedQueues"}, Verb: "insert into", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_owed_marks.go", "main.renameOwedMarks"}, Verb: "update", Table: "savedOwedMarks(table)"},
	{Function: Function{"loadtest/copy_private_ids.go", "main.*copyPrivateIDs.rewriteRows"}, Verb: "update", Table: "quoteIdent(t.name)"},
	{Function: Function{"loadtest/copy_private_ids.go", "main.dropOldKeyRows"}, Verb: "delete from", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_private_text.go", "main.scrubPrivateValueTuples"}, Verb: "update", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_private_text.go", "main.scrubPrivateNodeAttributes"}, Verb: "update", Table: "quoteIdent(nodes)"},
	{Function: Function{"loadtest/copy_private_ids.go", "main.*copyPrivateIDs.rewriteAnswerers"}, Verb: "update", Table: "quoteIdent(t.name)"},
	{Function: Function{"loadtest/copy_private_text.go", "main.blankUnnamedRepoValues"}, Verb: "update", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_references.go", "main.copyVersionMaps.writeBranches"}, Verb: "update", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_rename.go", "main.renameWholeNames"}, Verb: "update", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_scrub.go", "main.keepPrivateKeptCols"}, Verb: "update", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_scrub.go", "main.keepPrivateRoleNames"}, Verb: "update", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_scrub.go", "main.scrubTableTextCols"}, Verb: "update", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_scrub.go", "main.reseedOneDocumentRoomTx"}, Verb: "delete from", Table: "quoteIdent(table)"},
	{Function: Function{"loadtest/copy_typed_json.go", "main.copyJSONColumn.rewritePrivate"}, Verb: "update", Table: "quoteIdent(c.table)"},
	{Function: Function{"loadtest/neighbour_fill.go", "main.*neighbourFill.rowsSQL"}, Verb: "insert into", Table: "t.ident"},
	{Function: Function{"loadtest/neighbour_fill.go", "main.*neighbourFill.rewrite"}, Verb: "update", Table: "t.ident"},
	{Function: Function{"loadtest/neighbour_seed.go", "main.applyNeighbourSchema"}, Verb: "insert into", Table: "pgx.Identifier{…}.Sanitize()"},
	{Function: Function{"loadtest/neighbour_writes.go", "main.neighbourWriteByKey"}, Verb: "update", Table: "t.ident"},
	{Function: Function{"loadtest/neighbour_writes.go", "main.neighbourWriteByKey"}, Verb: "delete from", Table: "t.ident"},
}

// CommentsRowWriters are the functions whose statements make or unmake a comments row or set a
// column of it a tuple projects, by the file each is in and the function that issues the
// statement: the comment create's row, which the comment route and the comment an issue write
// leaves both queue (queueCommentRow), the comment reply, the seed's batches of comments, each
// beside the nodes the batch's rows project, and the comment write of the backfill and of the
// block-index tick.
var CommentsRowWriters = []Function{
	{"internal/dispatch/api/comment_create.go", "api.queueCommentRow"},
	{"internal/dispatch/api/comment_delivery.go", "api.*server.answerCommentDelivery"},
	{"cmd/dispatch-seed/write_items.go", "main.*seedRun.writeComments"},
	{"going/eval/write.go", "eval.*seedWriter.writeComment"},
	{"internal/dispatch/refs/comment_nodes.go", "refs.CommentWrite.Queue"},
}

// Covered is a writer whose store write comes from a caller in a package above it, Caller, which
// reaches it through the call Through names.
type Covered struct {
	Writer, Caller Function
	Through        string
}

// CoveredAbove names each writer whose store write comes from a package above it: the stamp of
// block_refs' source_seq (refs.queueStamp), which the comment reply's store write reaches through
// refs.QueueStamp, and which no function of refs or below that writes the store reaches.
var CoveredAbove = []Covered{
	{
		Writer:  Function{"internal/dispatch/refs/refs.go", "refs.queueStamp"},
		Caller:  Function{"internal/dispatch/api/comment_delivery.go", "api.*server.answerCommentDelivery"},
		Through: "refs.QueueStamp",
	},
}

var projectedColumns = censustest.ProjectedColumns()

var anchorKeysOutsideTheTuple = []string{"block_id", "orphaned", "quote"}

var (
	setListEnd     = regexp.MustCompile(`(?i)\b(?:from|where|returning)\b`)
	assignedColumn = regexp.MustCompile(`^[a-z_][a-z0-9_$]*$`)
	anchorColumn   = regexp.MustCompile(`(?i)^(?:\w+\.)?anchor$`)
	anchorKeyPath  = regexp.MustCompile(`(?i)^'\{\s*"?([a-z_][a-z0-9_]*)"?\s*\}'(?:\s*::\s*text\s*\[\s*\])?$`)
)

type write struct {
	table  string
	clause string
	inside *unit
	at     program.Pos
	pkg    *program.Package
	held   bool
}

type unit struct {
	fn      *program.Func
	members []*program.Func
	name    string
	file    string
}

func run(pass *analysis.Pass, census Census) error {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root {
		return nil
	}
	p := result.Program()
	units := map[*program.Func]*unit{}
	byName := map[Function]*unit{}
	var order []*unit
	for _, fn := range p.Functions {
		declared := fn.Declared()
		if declared == nil {
			continue
		}
		u := units[declared]
		if u == nil {
			u = &unit{fn: declared, name: scanName(declared), file: declared.Package.Site(declared.Function.At).Path}
			units[declared] = u
			if _, held := byName[Function{u.file, u.name}]; !held {
				byName[Function{u.file, u.name}] = u
			}
			order = append(order, u)
		}
		u.members = append(u.members, fn)
	}
	lookup := func(f Function) (*unit, *program.Package) {
		pkg := p.Package(program.PackageOf(f.File))
		if pkg == nil {
			return nil, nil
		}
		return byName[f], pkg
	}
	stale := func(u *unit, pkg *program.Package, format string, args ...any) {
		var fn *program.Func
		if u != nil {
			fn = u.fn
		}
		program.Report(pass, program.Stale(fn, pkg), format, args...)
	}

	var seeds []*unit
	for _, entry := range census.CoveredAbove {
		writer, writerPkg := lookup(entry.Writer)
		caller, callerPkg := lookup(entry.Caller)
		switch {
		case callerPkg == nil:
			if writer != nil {
				seeds = append(seeds, writer)
			}
		case caller == nil:
			stale(nil, callerPkg, "projectionwrites.CoveredAbove names %s as the caller that covers %s, and the rule finds no such function: point the entry at the caller that covers the writer now, or drop it", entry.Caller, entry.Writer)
		case !writes(caller):
			stale(caller, callerPkg, "projectionwrites.CoveredAbove names %s as covering %s, and it no longer calls a store writer: point the entry at the caller that covers the writer now, or drop it", entry.Caller, entry.Writer)
		case writer == nil || !reaches(units, []*unit{caller})[writer]:
			if writer == nil && writerPkg != nil {
				stale(nil, writerPkg, "projectionwrites.CoveredAbove names %s, which the rule finds no more, as covered by %s: point the entry at the writer now, or drop it", entry.Writer, entry.Caller)
				continue
			}
			stale(caller, callerPkg, "projectionwrites.CoveredAbove names %s as covering %s through %s, and it no longer reaches that writer: point the entry at the caller that covers the writer now, or drop it", entry.Caller, entry.Writer, entry.Through)
		}
	}
	var writers []*unit
	for _, u := range order {
		if writes(u) {
			writers = append(writers, u)
		}
	}
	covered := reaches(units, append(writers, seeds...))

	var found []write
	matched := make([]bool, len(census.RuntimeTableSites))
	for _, u := range order {
		for _, member := range u.members {
			pkg := member.Package
			for _, literal := range member.Function.Projections {
				for _, clause := range projectionClauses(literal.Text) {
					at := literal.At
					if literal.Raw {
						if lines := strings.Count(literal.Text[:clause.offset], "\n"); lines > 0 {
							at.Line, at.Column = at.Line+lines, 1
						}
					}
					found = append(found, write{table: clause.table, clause: clause.text, inside: u, at: at, pkg: pkg, held: clause.held})
				}
			}
			for _, runtime := range member.Function.RuntimeWrites {
				site := RuntimeTableSite{Function: Function{u.file, u.name}, Verb: runtime.Verb, Table: runtime.Table}
				index := slices.IndexFunc(census.RuntimeTableSites, func(entry RuntimeTableSite) bool {
					return entry.Function == site.Function && entry.Verb == site.Verb && entry.Table == site.Table
				})
				if index < 0 {
					program.Report(pass, pkg.Site(runtime.At), "%s %s inside %s: the statement's table is built at run time, so the rule cannot read which table it writes: projectionwrites.RuntimeTableSites names each such site, here %q, with the projected tables it reaches and the columns it sets",
						runtime.Verb, runtime.Table, u.name, site)
					continue
				}
				matched[index] = true
				entry := census.RuntimeTableSites[index]
				for _, table := range entry.Tables {
					label := table + " (its table built at run time: " + runtime.Table + ")"
					clause, held := runtime.Verb+" "+label, true
					if runtime.Verb == "update" {
						var named []string
						named, held = updateSets(table, runtime.Rest)
						if !slices.Equal(named, entry.Sets) {
							program.Report(pass, pkg.Site(runtime.At), "update %s inside %s: projectionwrites.RuntimeTableSites says it sets %q in %s, and the rule reads it setting %q there",
								runtime.Table, u.name, entry.Sets, table, named)
						}
						clause = updateText(label, named)
					}
					found = append(found, write{table: table, clause: clause, inside: u, at: runtime.At, pkg: pkg, held: held})
				}
			}
		}
	}
	for index, entry := range census.RuntimeTableSites {
		if matched[index] {
			continue
		}
		if u, pkg := lookup(entry.Function); pkg != nil {
			stale(u, pkg, "projectionwrites.RuntimeTableSites names %q, and no statement whose table is built at run time stands there any longer: the list names the sites the rule cannot read, so that one comes out of it", entry)
		}
	}

	commentWrites := map[Function][]write{}
	for _, w := range found {
		if !w.held {
			continue
		}
		if w.table == "comments" {
			writer := Function{w.inside.file, w.inside.name}
			commentWrites[writer] = append(commentWrites[writer], w)
		}
		if !covered[w.inside] {
			program.Report(pass, w.pkg.Site(w.at), "%s inside %s, which no store write reaches: a row of a projected table is made, unmade or given a column a tuple projects only beside the store write that states it. "+
				"Where a caller in a package above covers it, name it in projectionwrites.CoveredAbove, as {Writer: %s, Caller: <the covering caller>}",
				w.clause, w.inside.name, Function{w.inside.file, w.inside.name})
		}
	}
	for _, writer := range slices.SortedFunc(maps.Keys(commentWrites), func(a, b Function) int { return strings.Compare(a.String(), b.String()) }) {
		if slices.Contains(census.CommentsRowWriters, writer) {
			continue
		}
		writes := commentWrites[writer]
		var clauses []string
		for _, w := range writes {
			clauses = append(clauses, fmt.Sprintf("%s at line %d", w.clause, w.at.Line))
		}
		program.Report(pass, writes[0].pkg.Site(writes[0].at), "%s makes, unmakes or sets a projected column of a comments row (%s), and it is none of the %d writers of comments the rule names (projectionwrites.CommentsRowWriters): a new writer of comments is one the check's own words name before this rule admits it",
			writer, strings.Join(clauses, "; "), len(census.CommentsRowWriters))
	}
	for _, writer := range census.CommentsRowWriters {
		if _, held := commentWrites[writer]; held {
			continue
		}
		if u, pkg := lookup(writer); pkg != nil {
			stale(u, pkg, "projectionwrites.CommentsRowWriters names %s, and the rule finds no statement there that makes, unmakes or sets a projected column of a comments row: that writer moved, and the list follows it", writer)
		}
	}
	return nil
}

func scanName(fn *program.Func) string {
	f := fn.Function
	if f.Receiver == "" {
		return fn.Package.Name + "." + f.Name
	}
	return fn.Package.Name + "." + f.Receiver + "." + f.Name[strings.LastIndex(f.Name, ".")+1:]
}

func writes(u *unit) bool {
	return slices.ContainsFunc(u.members, func(fn *program.Func) bool { return len(fn.Function.StoreWrites) > 0 })
}

func reaches(units map[*program.Func]*unit, from []*unit) map[*unit]bool {
	reached := map[*unit]bool{}
	queue := slices.Clone(from)
	for _, u := range from {
		reached[u] = true
	}
	for len(queue) > 0 {
		u := queue[0]
		queue = queue[1:]
		for _, member := range u.members {
			for _, call := range member.Calls {
				for target := range call.Runs() {
					declared := target.Declared()
					if declared == nil {
						continue
					}
					if next := units[declared]; next != nil && !reached[next] {
						reached[next] = true
						queue = append(queue, next)
					}
				}
			}
		}
	}
	return reached
}

type matchedClause struct {
	table, text string
	offset      int
	held        bool
}

func projectionClauses(text string) []matchedClause {
	var found []matchedClause
	for _, match := range program.ProjectionWriteHead.FindAllStringSubmatchIndex(text, -1) {
		verb := program.VerbOf(text[match[2]:match[3]])
		clause := matchedClause{table: strings.ToLower(text[match[4]:match[5]]), offset: match[0], held: true}
		clause.text = verb + " " + clause.table
		if verb == "update" {
			clause.text, clause.held = updateClause(clause.table, text[match[1]:])
		}
		found = append(found, clause)
	}
	return found
}

// Clause is one statement of a SQL text that writes a projected table: its table, how the rule
// names it, and whether a store write must cover it.
type Clause struct {
	Table, Text string
	Held        bool
}

// Clauses is each statement of text, a SQL text such as a migration's or a stored function's,
// that writes a projected table, in the text's order, as the rule reads each string of the
// module's Go: an insert and a delete are held, and an update is held when it sets a column a
// tuple projects or when the rule cannot read what it sets.
func Clauses(text string) []Clause {
	found := projectionClauses(text)
	clauses := make([]Clause, len(found))
	for index, clause := range found {
		clauses[index] = Clause{Table: clause.table, Text: clause.text, Held: clause.held}
	}
	return clauses
}

func updateClause(table, rest string) (string, bool) {
	named, held := updateSets(table, rest)
	return updateText(table, named), held
}

func updateText(label string, named []string) string {
	if named == nil {
		return fmt.Sprintf("update %s, whose assignments the rule cannot read", label)
	}
	return fmt.Sprintf("update %s setting %s", label, strings.Join(named, ", "))
}

func updateSets(table, rest string) ([]string, bool) {
	set := program.UpdateGoesOn.FindStringIndex(rest)
	if set == nil {
		return nil, true
	}
	assignments, _ := splitOutside(rest[set[1]:], setListEnd)
	named := []string{}
	held := false
	for _, assignment := range assignments {
		target, value, ok := strings.Cut(assignment, "=")
		columns := assignedColumns(target)
		if !ok || columns == nil {
			named = append(named, strconv.Quote(strings.Join(strings.Fields(assignment), " "))+", which the rule cannot read")
			held = true
			continue
		}
		for _, column := range columns {
			states, projected := projectedColumns[table][column]
			switch {
			case table == "comments" && column == "anchor" && len(columns) == 1:
				write, projects := anchorWrite(value)
				named = append(named, write)
				held = held || projects
			case projected:
				named = append(named, column+" ("+states+")")
				held = true
			default:
				named = append(named, column)
			}
		}
	}
	return named, held
}

func assignedColumns(target string) []string {
	target = strings.TrimSpace(target)
	if strings.HasPrefix(target, "(") && strings.HasSuffix(target, ")") {
		target = target[1 : len(target)-1]
	}
	var columns []string
	for _, name := range strings.Split(target, ",") {
		name = strings.TrimSpace(name)
		if cut := strings.IndexAny(name, "[."); cut >= 0 {
			name = name[:cut]
		}
		name = strings.ToLower(strings.Trim(name, `"`))
		if !assignedColumn.MatchString(name) {
			return nil
		}
		columns = append(columns, name)
	}
	return columns
}

func anchorWrite(value string) (string, bool) {
	keys, readable := anchorKeys(value)
	if !readable || len(keys) == 0 {
		return "anchor (" + projectedColumns["comments"]["anchor"] + ")", true
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	named := "the anchor's " + strings.Join(keys, " and ") + " key"
	if len(keys) > 1 {
		named += "s"
	}
	for _, key := range keys {
		if !slices.Contains(anchorKeysOutsideTheTuple, key) {
			return named + " (" + projectedColumns["comments"]["anchor"] + ")", true
		}
	}
	return named, false
}

func anchorKeys(value string) ([]string, bool) {
	value = strings.TrimSpace(value)
	if anchorColumn.MatchString(value) {
		return []string{}, true
	}
	open := strings.IndexByte(value, '(')
	if open < 0 || !strings.EqualFold(strings.TrimSpace(value[:open]), "jsonb_set") {
		return nil, false
	}
	inside := value[open+1:]
	arguments, end := splitOutside(inside, nil)
	if end == len(inside) || inside[end] != ')' || strings.TrimSpace(inside[end+1:]) != "" {
		return nil, false
	}
	if len(arguments) != 3 && len(arguments) != 4 {
		return nil, false
	}
	path := anchorKeyPath.FindStringSubmatch(strings.TrimSpace(arguments[1]))
	if path == nil {
		return nil, false
	}
	keys, readable := anchorKeys(arguments[0])
	if !readable {
		return nil, false
	}
	return append(keys, strings.ToLower(path[1])), true
}

func splitOutside(text string, stop *regexp.Regexp) ([]string, int) {
	ends := map[int]bool{}
	if stop != nil {
		for _, at := range stop.FindAllStringIndex(text, -1) {
			ends[at[0]] = true
		}
	}
	var parts []string
	depth, start := 0, 0
	for index := 0; index < len(text); index++ {
		switch char := text[index]; {
		case char == '\'' || char == '"':
			index = closingQuote(text, index)
		case strings.HasPrefix(text[index:], "--"):
			if newline := strings.IndexByte(text[index:], '\n'); newline >= 0 {
				index += newline
			} else {
				index = len(text)
			}
		case char == '(':
			depth++
		case char == ')' && depth > 0:
			depth--
		case depth > 0:
		case char == ')' || char == ';' || ends[index]:
			return append(parts, text[start:index]), index
		case char == ',':
			parts = append(parts, text[start:index])
			start = index + 1
		}
	}
	return append(parts, text[start:]), len(text)
}

func closingQuote(text string, open int) int {
	for index := open + 1; index < len(text); index++ {
		if text[index] != text[open] {
			continue
		}
		if index+1 < len(text) && text[index+1] == text[open] {
			index++
			continue
		}
		return index
	}
	return len(text)
}
