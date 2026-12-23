package capabilitycensus

import (
	"database/sql"
	"database/sql/driver"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/testcheckout"
)

const writesRows = "internal/dispatch/api/rows_writes.go"

// The walk of the capability route's writes (testdata/writes) runs what the check runs: the rule
// ruleAtCallOf is handed is stored for the answer and never run, so its write is no write of the
// check, while an argument the call evaluates runs, and a function handed to any other call is
// one it may run. A read whose SQL starts with a block comment, nested or not, is a read; a write
// or a commit behind one reports as the statement it is, and a statement behind a line comment,
// whose end the collapsed SQL no longer holds, reports as one the census cannot read. A range over
// a value of iter.Seq runs what the value holds: strings.SplitSeq's iterator writes nothing, here
// and through plantranges.CountParts' parameter, and removals' literal, an iterator of the module,
// reports its os.Remove (ranges_writes.go).
func TestTheWritesWalkRunsNoRuleAtCallAndReadsPastALeadingComment(t *testing.T) {
	t.Parallel()
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, Mappings: []Mapping{noRowsMapping}, AtCalls: map[SiteKey][]string{
		{Function: "api.server.judgeSteps", Form: atCallForm, Ordinal: 1}: {"api.server.recordStep"},
		{Function: "api.server.judgeSteps", Form: atCallForm, Ordinal: 2}: {"api.auditStep"},
	}}, "writes")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "writes"), newAnalyzer(census), linttest.Unmatched, apiTree),
		reported("internal/dispatch/api/ranges_writes.go", 30, "writes", "api.removals", "it calls os.Remove, outside the module, which Census.ResultOnly does not name"),
		reported(writesRows, 107, "writes", "api.readLineCommentDraft", `it sends "-- drafts: whether the draft is held select exists (select 1 from drafts where key = $1)", which holds a line comment whose end its collapsed text no longer holds`),
		reported(writesRows, 39, "writes", "api.server.stepDetail", `it sends "update step_details set read_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(writesRows, 56, "writes", "api.auditComment", `it sends "insert into comment_audits (key) values ($1)", a write off the check's read-only transaction`),
		reported(writesRows, 93, "writes", "api.touchCommentedDraft", `it sends "update drafts set seen_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(writesRows, 99, "writes", "api.commitCommented", `it sends "commit", which begins or ends a transaction`),
	)
}

// A statement is read past the block comments it starts with, each to its own end, and no
// further: a comment that does not end, or one after the statement's start, stays.
func TestAStatementIsReadPastTheCommentsItStartsWith(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		" /**/ /* a /* b */ c */ select 1": "select 1",
		"/* a */ select 1 /* b */":         "select 1 /* b */",
		"/* a /* b */ select 1":            "/* a /* b */ select 1",
		"select '/*' /* a */":              "select '/*' /* a */",
		"/*/ commit":                       "/*/ commit",
	} {
		if got := uncommented(text); got != want {
			t.Errorf("uncommented(%q) = %q, want %q", text, got, want)
		}
	}
}

const textsRows = "internal/dispatch/api/rows_texts.go"

// countStepsCode, countOrAuditCode and countJobsCode are the hashes of the code that builds the
// statements of countSteps, countOrAudit and countJobs in testdata/writetexts.
const (
	countStepsCode   = "4ce04e21a128c5df"
	countOrAuditCode = "eb27ec720a89dce6"
	countJobsCode    = "4a685a5a437aca2b"
)

// A statement whose SQL the fold cannot read passes the walk of the capability route's writes
// (testdata/writetexts) only as each constant it may hold, or as its entry of Census.BuiltReads
// pins it. A local or a function's result that only ever holds constant reads passes; one that
// holds a write reports it, and one a value built at run time feeds is unread. A statement built
// at run time passes while the code that builds it hashes as its entry pins it, and reports once
// that code hashes otherwise or holds a string that reads as a write; an entry for a statement the
// walk reads is stale. A builder that returns another builder's results builds what that one does
// (countJobs).
func TestASQLTheFoldCannotReadPassesOnlyAsItsConstantsOrItsPin(t *testing.T) {
	t.Parallel()
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, Mappings: []Mapping{noRowsMapping}, BuiltReads: map[SiteKey]BuiltRead{
		{Function: "api.countSteps", Form: "Exec", Ordinal: 1}:     {Code: countStepsCode, Reason: "countStatement reads the count of a table its caller names, a constant"},
		{Function: "api.countDrafts", Form: "Exec", Ordinal: 1}:    {Code: "0000000000000000", Reason: "the count of a table, read when its code hashed otherwise"},
		{Function: "api.countOrAudit", Form: "Exec", Ordinal: 1}:   {Code: countOrAuditCode, Reason: "an entry whose builder also writes"},
		{Function: "api.countJobs", Form: "Exec", Ordinal: 1}:      {Code: countJobsCode, Reason: "checkedCountStatement reads the count of a table its caller names, a constant"},
		{Function: "api.readHeldOrOpen", Form: "Exec", Ordinal: 1}: {Code: "0000000000000000", Reason: "an entry for a statement the walk reads"},
	}}, "writetexts")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "writetexts"), newAnalyzer(census), linttest.Unmatched, apiTree),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.readHeldOrOpen",
			"Census.BuiltReads names its statement Exec 1, which the walk of the capability route's writes does not meet as a statement whose SQL it cannot read"),
		reported(textsRows, 104, "writes", "api.countDrafts", "Census.BuiltReads pins the code that builds its statement as 0000000000000000, and that code now hashes to "),
		reported(textsRows, 114, "writes", "api.countOrAudit",
			`it sends a statement whose SQL the census cannot read, so it cannot tell it from a write, and the code that builds it holds "insert into audits (name) select '", which reads as a write`),
		reported(textsRows, 72, "writes", "api.touchByKey", `it sends "update steps set seen_at = now() where key = $1", a write off the check's read-only transaction`),
		reported(textsRows, 82, "writes", "api.readFedLocal", "it sends a statement whose SQL the census cannot read, so it cannot tell it from a write: name the statement with a constant"),
	)
}

const settleRows = "internal/dispatch/api/rows_settle.go"

// The caller resolution's list admits on the walk from the capability route's handler alone
// (testdata/writesettle): a function Census.ResolutionCalls names passes there and reports where a
// judge calls it, and a transaction's begin and commit its Census.Resolution entries name pass in
// the resolution's own function and report in one a judge reaches too. Such an entry holds while
// the handler's walk reaches its statement, and is stale where a judge alone reaches it. A
// statement that takes a lock beside its one write passes under an entry of that write's table and
// columns (tieSession's insert in its with), and reports, its entry stale, where it writes another
// table (tieOtherSession). A
// third-party call whose entry follows into the module's implementation is walked into it, and one
// whose entry follows an interface of its own module into each type of the module that implements
// it, so a write either makes there reports. A followed function of the program no summary keeps
// passes where its package's summary lists it as running nothing (settings.Window.Seconds, and
// settings.skew.Seconds, a method of an unexported type), and reports where no summary lists it
// (settings.lockName, unexported); a hook its summary holds (settings.Cleanup.Fire) is walked as
// any function. A call of an interface method, of an interface declared outside the module or of
// one of its own, enters the method of a type of the module only where a function the walk ran
// converts that type to an interface (rows_gate.go: the judge's stepBuffer, never the ledgerWriter
// another route's handler converts, neither its Write nor its markStep, which noteStep reaches by
// an assertion), and only where the type implements the interface the call's operand has, one that
// embeds the method's own included (sealStep's strategy.SealedSink, never stepSink, a Sink
// alone). A row's Scan on a row read on the server's pool, whose rows the census cannot tell,
// enters every admitted row type's Scan (rows_built.go's reads reach stashRow, which stash, a
// function no route runs, makes). A pgx QueuedQuery's Query registers the function that scans the queued
// statement's rows, which the walk follows, and sends nothing. A local that takes a
// package-level variable passes as its declared text only while no function assigns the variable
// or takes its address. A judgment whose locking form is a path of its own (lockedSpecForm) takes
// no lock on a judge's walk. A statement built at run time passes under its entry of
// Census.BuiltReads where its text takes a string field every literal sets to a constant and no
// function stores into, an element of a map whose literal holds only constants and no function
// writes, or a leaf the entry names while no non-test file calls the function that sets it
// (rows_built.go; a test file alone calls WithStepRewrite). The call of that leaf, a func value a
// context's value holds, is followed into the one context.WithValue of its key, which stores
// WithStepRewrite's parameter: no call of the program runs WithStepRewrite, and Census.Seams names
// the key a test seam, so the call calls nothing on either walk. A helper
// whose only effect is a call outside the module, which no summary keeps, reports that call
// wherever a func value or an interface runs it (journal: a literal in a local, os.Remove in a
// local, os.WriteFile in a field, the one type of an interface, and the one type of its package
// with a method of an unexported name), a value of a type outside the module runs its method (an
// *os.File's Sync), and a call of an interface the program makes no value of but in a package only
// tests import, which only main wires in, reports. An interface's call runs the method of no type
// of a package only tests import, nor of a test file's type, whose value no route makes (a
// journaltest sink, which runs the method it embeds, and api's fileNamer, which writes a file).
// An interface whose types Census.Implementers names runs each, as main makes it, and reports a
// type package api's program does not hold (journal.Pacer); a walk of the writes meets its entry.
// The walk passes store.endRead, which Census.AtCut names as run only under a cut, while the
// capability route's row declares no as-of read: here its Read answers as_of, so the entry reports.
func TestTheResolutionAloneReachesWhatItsListAdmits(t *testing.T) {
	t.Parallel()
	entry := func(function, form string) ResolutionWrite {
		return ResolutionWrite{Site: SiteKey{Function: function, Form: form, Ordinal: 1}}
	}
	tie := func(function string) ResolutionWrite {
		return ResolutionWrite{Site: SiteKey{Function: function, Form: "Exec", Ordinal: 1}, Table: "ties", Columns: []string{"login", "session_id"}}
	}
	resultOnly := maps.Clone(Stops.ResultOnly)
	resultOnly["api.noteStep io.Writer.Write"] = "a test entry"
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: resultOnly, Mappings: []Mapping{noRowsMapping},
		ThirdParty: map[string]ThirdPartyRead{
			"example.com/strategy.New": {Module: "example.com/strategy", Version: "v1.0.0", Reason: "it builds the strategy"},
			"example.com/strategy.Strategy.Check": {Module: "example.com/strategy", Version: "v1.0.0", Reason: "it records the key in the store it was handed",
				Followed: []string{"api.proofStore.Record", "settings.Window.Seconds", "settings.skew.Seconds", "settings.lockName"}},
			"example.com/strategy.Run": {Module: "example.com/strategy", Version: "v1.0.0", Reason: "it fires each hook registered with it",
				FollowedInterfaces: []string{"example.com/strategy.Hook"}},
			"example.com/strategy.Sink.Put": {Module: "example.com/strategy", Version: "v1.0.0", Reason: "a test entry"},
		},
		ResolutionCalls: map[string]string{"api.server.refreshSignIn": "the resolution's own renewal of the caller's sign-in"},
		Seams:           map[string]string{"api.stepRewriteKey{}": "only WithStepRewrite stores it, and only tests call that"},
		AtCut:           map[string]string{cutEnd: "a test entry"},
		BuiltReads: map[SiteKey]BuiltRead{
			{Function: "api.readFromTable", Form: "QueryRow", Ordinal: 1}: {Code: builtTableCode, Reason: "a test entry"},
			{Function: "api.readFromKind", Form: "QueryRow", Ordinal: 1}:  {Code: builtKindCode, Reason: "a test entry"},
			{Function: "api.readRewritten", Form: "QueryRow", Ordinal: 1}: {Code: builtRewrittenCode, Reason: "a test entry",
				Functions: []string{settleAPI + ".stepQuery"}, Leaves: []string{"the call rewrite in " + settleAPI + ".readRewritten"},
				Uncalled: []string{settleAPI + ".WithStepRewrite"}},
		},
		Resolution: []ResolutionWrite{
			entry("api.endSession", "BeginTx"), entry("api.endSession", "Commit"), entry("api.endSignIn", "BeginTx"), entry("api.endSignIn", "Commit"),
			entry("api.endJudgedSession", "BeginTx"), entry("api.endJudgedSession", "Commit"), tie("api.tieSession"), tie("api.tieOtherSession"),
		},
		Implementers: map[string][]string{"journal.Pacer": {"journal.filePacer", "journal.lostPacer"}},
	}, "writesettle")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "writesettle"), newAnalyzer(census), linttest.Unmatched, apiTree),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.endJudgedSession",
			"Census.Resolution names its BeginTx 1, which the walk from the capability route's handler does not reach as a statement that writes nothing"),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.endJudgedSession",
			"Census.Resolution names its Commit 1, which the walk from the capability route's handler does not reach as a statement that writes nothing"),
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.tieOtherSession",
			"Census.Resolution names its Exec 1, which the walk from the capability route's handler does not reach as a statement that writes ties (login, session_id)"),
		reported("internal/dispatch/api/rows_gate.go", 79, "writes", "api.stashRow.Scan",
			`it sends "insert into stash_reads (key) values ($1)", a write off the check's read-only transaction`),
		reported("internal/dispatch/api/rows_journal.go", 18, "writes", "api.journalStep", "it calls os.WriteFile through journal.fileSink.Take, outside the module"),
		reported(settleRows, 103, "writes", "api.readSettledQueries", "it sends a statement whose SQL the census cannot read"),
		reported(settleRows, 108, "writes", "api.readSettledQueries", "it sends a statement whose SQL the census cannot read"),
		reported(settleRows, 116, "writes", "api.auditHook.Fire", `it sends "insert into hook_audits (fired_at) values (now())", a write off the check's read-only transaction`),
		reported(settleRows, 155, "writes", "api.endJudgedSession", "it begins a transaction beside the capability route's own read-only one"),
		reported(settleRows, 159, "writes", "api.endJudgedSession", "it commits a transaction"),
		reported(settleRows, 173, "writes", "api.tieOtherSession", `it sends "with locked as (select pg_advisory_xact_lock_shared(1)), written as (insert into other_ties`),
		reported(settleRows, 25, "writes", "api.server.judgeSteps", "it calls api.server.refreshSignIn, which Census.ResolutionCalls admits only on the walk from the capability route's handler"),
		reported(settleRows, 35, "writes", "api.server.judgeSteps",
			"it calls example.com/strategy.Strategy.Check, which Census.ThirdParty follows into settings.lockName, a function outside package api's closure"),
		reported(settleRows, 63, "writes", "api.endSignIn", "it begins a transaction beside the capability route's own read-only one"),
		reported(settleRows, 67, "writes", "api.endSignIn", "it commits a transaction"),
		reported(settleRows, 74, "writes", "api.proofStore.Record", `it sends "insert into proofs (key) values ($1)", a write off the check's read-only transaction`),
		reported("internal/dispatch/journal/journal.go", 114, "writes", "journal.Pace",
			"it calls journal.Pacer.Pace, whose implementers in Census.Implementers include journal.lostPacer, which package api's program does not hold"),
		reported("internal/dispatch/journal/journal.go", 114, "writes", "journal.Pace", "it calls os.WriteFile through journal.filePacer.Pace, outside the module"),
		reported("internal/dispatch/journal/journal.go", 12, "writes", "journal.Note",
			"it calls os.WriteFile through journal.function literal at journal.go:11:11, outside the module"),
		reported("internal/dispatch/journal/journal.go", 18, "writes", "journal.Drop", "it calls os.Remove, outside the module"),
		reported("internal/dispatch/journal/journal.go", 33, "writes", "journal.Journal.Mark", "it calls os.WriteFile, outside the module"),
		reported("internal/dispatch/journal/journal.go", 68, "writes", "journal.MarkStep", "it calls os.WriteFile through journal.fileMarker.mark, outside the module"),
		reported("internal/dispatch/journal/journal.go", 80, "writes", "journal.Flush", "it calls os.File.Sync, outside the module"),
		reported("internal/dispatch/journal/journal.go", 91, "writes", "journal.Wait",
			"it calls journal.Clock.Tick, a method of an interface of the module the program makes no value of, which only main wires in"),
		reported("internal/dispatch/queued/queued.go", 21, "writes", "queued.scanSteps",
			`it sends "insert into step_counts (seen_at) values (now())", a write off the check's read-only transaction`),
		reported("internal/dispatch/settings/settings.go", 29, "writes", "settings.Cleanup.Fire", "it calls os.Remove, outside the module"),
		reported("internal/dispatch/store/store.go", 3, "writes", cutEnd,
			"Census.AtCut names store.endRead as run only under a cut, which holds only while no cut reaches the capability route's context, "+
				"and the route's row declares an as-of read (Read.AsOf asOfAnswers)"),
	)
}

// The walk of the capability route's writes admits the types that the wrappers of the rows of
// routeLayerTable Census.CheckLayers names convert, and no other row's (testdata/writelayers): the
// writer of the row that wraps every route writes at the handler's answer and reports, and the
// writer of a row that wraps no route is never the handler's, so it is silent. A name that is the
// wrap of no row reports. A statement sent on the check's transaction runs only the types the
// transaction can be, and a row's Scan on a row read on it only the row types a statement on the
// transaction can answer, on every walk. judgeStep scans the step's count on q itself, then hands
// the judge q or, in its place, an unreadQueryer it stores in q. The judge passes its read through
// readWith and invokeRead to a literal of scanLater's (capability.go). Only their actual invocation
// arguments establish the callback's q; an escape gives no such proof. label's stepName and
// stepNote have no statement method and answer nothing. So no walk enters poolQueryer's
// QueryRow, nor the stashRow that stash, a function no route runs, makes (rows_rows.go: scanStep),
// and neither their hooks, which no walk could follow, nor stashRow's write reports. The capability
// route's row holds no history (Read.AsOf asOfNoHistory), so Census.AtCut's entry of store.endRead
// holds, and one that names no function of the program reports.
func TestTheCheckAdmitsTheWritersOfItsOwnLayersAlone(t *testing.T) {
	t.Parallel()
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, CheckLayers: []string{"api.server.countAnswers", "api.server.goneLayer"},
		AtCut: map[string]string{cutEnd: "a test entry", "store.goneRead": "a test entry"}}, "writelayers")
	var writes []string
	for _, line := range linttest.Reported(t, filepath.Join(analysistest.TestData(), "writelayers"), newAnalyzer(census), linttest.Unmatched, apiTree) {
		if strings.Contains(line, "capabilitycensus: writes:") || strings.Contains(line, "api.stashRow") || strings.Contains(line, "api.poolQueryer") {
			writes = append(writes, line)
		}
	}
	linttest.Expect(t, writes,
		reported("internal/dispatch/api/capability.go", 1, "writes", "api.server.goneLayer",
			"Census.CheckLayers names api.server.goneLayer, which is the wrap of no row of routeLayerTable"),
		reported("internal/dispatch/api/layers.go", 37, "writes", "api.countingWriter.WriteHeader",
			`it sends "insert into answer_counts (status) values ($1)", a write off the check's read-only transaction`),
		reported("internal/dispatch/store/store.go", 3, "writes", "store.goneRead", "Census.AtCut names a function the program does not hold"),
	)
}

func TestDecoderStateDoesNotReadButDecoderReadsRunTheModuleReader(t *testing.T) {
	t.Parallel()
	const rows = "internal/dispatch/api/rows_rows.go"
	tree := filepath.Join(analysistest.TestData(), "writelayers")
	source, err := os.ReadFile(filepath.Join(tree, "src", filepath.FromSlash(apiTree), "rows_rows.go"))
	if err != nil {
		t.Fatal(err)
	}
	census := held(t, Census{StatusAnswerers: answerers, ResultOnly: Stops.ResultOnly, CheckLayers: []string{"api.server.countAnswers"},
		AtCut: map[string]string{cutEnd: "a test entry"}}, "writelayers")
	for _, row := range []struct {
		method, call string
		reads        bool
	}{
		{"StackDepth", "_ = decoder.StackDepth()", false},
		{"ReadToken", "_, _ = decoder.ReadToken()", true},
		{"ReadValue", "_, _ = decoder.ReadValue()", true},
	} {
		t.Run(row.method, func(t *testing.T) {
			dir := copiedTree(t, tree)
			path := filepath.Join(dir, "src", filepath.FromSlash(apiTree), "rows_rows.go")
			if err := os.WriteFile(path, []byte(strings.Replace(string(source), "_ = decoder.StackDepth()", row.call, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			var writes []string
			for _, line := range linttest.Reported(t, dir, newAnalyzer(census), linttest.Unmatched, apiTree) {
				if strings.Contains(line, "capabilitycensus: writes:") {
					writes = append(writes, line)
				}
			}
			want := []string{
				reported("internal/dispatch/api/layers.go", 37, "writes", "api.countingWriter.WriteHeader",
					`it sends "insert into answer_counts (status) values ($1)", a write off the check's read-only transaction`),
			}
			if row.reads {
				want = append(want, reported(rows, 68, "writes", "api.stepJSONReader.Read",
					`it sends "insert into step_json_reads (read_at) values (now())", a write off the check's read-only transaction`))
			}
			linttest.Expect(t, writes, want...)
		})
	}
}

// settleAPI is the path of the writesettle tree's package api, and the hashes of the code that
// builds the texts of its three built reads (rows_built.go).
const (
	settleAPI          = "github.com/sjawhar/envoy/internal/dispatch/api"
	builtTableCode     = "e89ab1d6bb22c21b"
	builtKindCode      = "9713867dd9d21c35"
	builtRewrittenCode = "af43c6cfffa21860"
)

// A call outside the module passes the walk of the capability route's writes only where the
// census table names it: a third-party method by its exact name, never by its package or its
// type, and a standard-library call by its package, its type or its name, a package of another
// module named in ResultOnly passing nothing. An unnamed method of a named package or type still
// reports. A function named with its constant first argument passes only with that argument, and
// a call named in one function passes there alone, a function literal of its body included. A
// method of an interface of another module passes as the operand's own interface names it (a
// hash.Hash's Write, which io.Writer declares), and not as the declaring interface alone. A call
// of pgx passes as pgxReads names it, by its exact name, so a method of a type it names other
// methods of still reports.
func TestACallOutsideTheModulePassesOnlyAsTheTableNamesIt(t *testing.T) {
	t.Parallel()
	table := Census{
		ResultOnly: map[string]string{"reflect.Value.Kind": "a test entry", "example.com/md": "a test entry", "runtime.GOMAXPROCS(0)": "a test entry",
			"api.spill os.File.Write": "a test entry", "hash.Hash.Write": "a test entry"},
		ThirdParty: map[string]ThirdPartyRead{"example.com/md/ast.Node.Kind": {Module: "example.com/md", Version: "v1.0.0", Reason: "a test entry"}},
	}
	for _, row := range []struct {
		in      string
		call    outsideCall
		reports bool
	}{
		{"api.judge", outsideCall{path: "example.com/md/ast", recv: "Node", name: "Kind", iface: true}, false},
		{"api.judge", outsideCall{path: "example.com/md/ast", recv: "Node", name: "SetKind", iface: true}, true},
		{"api.judge", outsideCall{path: "example.com/md", name: "Parse"}, true},
		{"api.judge", outsideCall{path: "reflect", recv: "Value", name: "Kind"}, false},
		{"api.judge", outsideCall{path: "reflect", recv: "Value", name: "Call"}, true},
		{"api.judge", outsideCall{path: "runtime", name: "GOMAXPROCS", arg: "0"}, false},
		{"api.judge", outsideCall{path: "runtime", name: "GOMAXPROCS", arg: "4"}, true},
		{"api.judge", outsideCall{path: "runtime", name: "GOMAXPROCS"}, true},
		{"api.spill", outsideCall{path: "os", recv: "File", name: "Write", pointer: true}, false},
		{"the function literal #1 in api.spill", outsideCall{path: "os", recv: "File", name: "Write", pointer: true}, false},
		{"api.judge", outsideCall{path: "os", recv: "File", name: "Write", pointer: true}, true},
		{"the function literal #1 in api.judge", outsideCall{path: "os", recv: "File", name: "Write", pointer: true}, true},
		{"api.judge", outsideCall{path: "io", recv: "Writer", name: "Write", iface: true, within: "hash.Hash"}, false},
		{"api.judge", outsideCall{path: "io", recv: "Writer", name: "Write", iface: true}, true},
		{"api.judge", outsideCall{path: pgxModule + "/pgconn", recv: "CommandTag", name: "RowsAffected"}, false},
		{"api.judge", outsideCall{path: pgxModule + "/pgconn", recv: "CommandTag", name: "Hijack"}, true},
		{"api.judge", outsideCall{path: pgxModule, recv: "BatchResults", name: "QueryRow", iface: true}, false},
		{"api.judge", outsideCall{path: pgxModule, recv: "BatchResults", name: "Hijack", iface: true}, true},
	} {
		w := &writesWalk{table: table}
		if reported := !w.passes(&node{name: row.in}, row.call, ""); reported != row.reports {
			t.Errorf("a call of %s (first argument %q) in %s reports %v, want %v", row.call, row.call.arg, row.in, reported, row.reports)
		}
	}
}

// Each third-party entry of the census table, and each call of pgx pgxReads and methodsRun name,
// was read against the version of its module that go.mod requires, or replaces it with, so a bump
// is read again before the entry passes, an entry of methodsRun for another module's call by that
// call's own entry of Census.ThirdParty; each result-only entry names the standard library; and
// each entry of methodsRun says why its list is what its call runs.
func TestEachThirdPartyReadIsOfTheVersionGoModRequires(t *testing.T) {
	t.Parallel()
	gomod, err := os.ReadFile(testcheckout.In(t, "../../../go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, fault := range thirdPartyFaults("Census.ThirdParty", Stops.ThirdParty, string(gomod)) {
		t.Error(fault)
	}
	pgx := map[string]ThirdPartyRead{}
	for _, name := range append(slices.Clone(pgxReads), slices.Collect(maps.Keys(methodsRun))...) {
		if _, read := Stops.ThirdParty[name]; !standardLibrary(name) && !read {
			pgx[name] = ThirdPartyRead{Module: pgxModule, Version: pgxVersion}
		}
	}
	for _, fault := range thirdPartyFaults("pgxReads", pgx, string(gomod)) {
		t.Error(fault)
	}
	for _, name := range slices.Sorted(maps.Keys(Stops.ResultOnly)) {
		if call := name[strings.LastIndex(name, " ")+1:]; !standardLibrary(call) {
			t.Errorf("Census.ResultOnly names %s, which is no call of the standard library: name each of its functions in Census.ThirdParty", name)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(methodsRun)) {
		if methodsRun[key].reason == "" {
			t.Errorf("methodsRun's entry %s gives no reason: say why its call runs what it lists of the values it is handed", key)
		}
	}
	bumped := map[string]ThirdPartyRead{"github.com/google/uuid.Parse": {Module: uuidModule, Version: "v0.0.1", Reason: "a test entry"}}
	if faults := thirdPartyFaults("Census.ThirdParty", bumped, string(gomod)); len(faults) != 1 || !strings.Contains(faults[0], "github.com/google/uuid.Parse") {
		t.Errorf("an entry read against another version than go.mod's gives %q, want one fault naming it", faults)
	}
}

// thirdPartyFaults is the fault of each entry of reads, of the table table, whose module go.mod,
// gomod, requires at another version than the entry was read against, or does not require, or
// whose name is no function of its module.
func thirdPartyFaults(table string, reads map[string]ThirdPartyRead, gomod string) []string {
	versions := goModVersions(gomod)
	var faults []string
	for _, name := range slices.Sorted(maps.Keys(reads)) {
		read := reads[name]
		switch version, required := versions[read.Module]; {
		case !strings.HasPrefix(name, read.Module+"/") && !strings.HasPrefix(name, read.Module+"."):
			faults = append(faults, table+" names "+name+" for module "+read.Module+", which does not hold it")
		case !required:
			faults = append(faults, table+" names "+name+" of "+read.Module+", which go.mod does not require")
		case version != read.Version:
			faults = append(faults, table+" names "+name+" as read against "+read.Module+" "+read.Version+", and go.mod takes "+version+
				": read it again against that version and set the entry's version")
		}
	}
	return faults
}

// A method a call runs through an interface is built from the interface's type, so the compiler
// resolves its package and its name, and each one of the census's own lists names a method its
// type holds. It resolves where the pass loads its package (resolveRuns): to a named interface that
// holds the method, to an interface of the method alone with the signature of the type's method it
// stands for, or to the interface of the signature it is shaped by. One the census is built with no
// such method of is a fault, whether or not the pass loads its package: a misspelt method, a type
// that is no interface, or no type at all. One whose package the pass does not load, or loads in a
// build that declares no such interface, resolves to none, so the walk runs it by its name.
func TestAMethodACallRunsResolvesToItsInterfaceOrIsAFault(t *testing.T) {
	t.Parallel()
	for _, list := range runLists() {
		for _, method := range list {
			if fault := compiledFault(method); method.in != (runSpec{}) && fault != "" {
				t.Error(fault)
			}
		}
	}
	loaded := map[string]*types.Package{}
	for path, source := range map[string]string{
		"io":       "package io\n\ntype Reader interface{ Read(p []byte) (int, error) }\n",
		"net/http": "package http\n\ntype ResponseController struct{}\n\nfunc (*ResponseController) Flush() error { return nil }\n",
	} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path+".go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		pkg, err := (&types.Config{}).Check(path, fset, []*ast.File{file}, nil)
		if err != nil {
			t.Fatal(err)
		}
		loaded[path] = pkg
	}
	lookup := func(path string) *types.Package { return loaded[path] }
	read := through(reflect.TypeFor[io.Reader](), "Read")[0]
	flushError := alone(reflect.TypeFor[http.ResponseController](), "Flush", "FlushError")
	afterFunc := shaped(reflect.TypeFor[func(func()) func() bool](), "AfterFunc")
	unloaded := asserted(reflect.TypeFor[sql.Scanner](), "Scan")[0]
	otherBuild := through(reflect.TypeFor[io.ByteReader](), "ReadByte")[0]
	faulty := []runMethod{
		through(reflect.TypeFor[driver.Valuer](), "Valeu")[0],
		through(reflect.TypeFor[http.ResponseController](), "Flush")[0],
		alone(reflect.TypeFor[http.ResponseController](), "Flsuh", "FlushError"),
		{name: "Read", in: runSpec{method: "Read"}},
	}
	resolved, faults := resolveRuns(lookup, append([]runMethod{read, flushError, afterFunc, unloaded, otherBuild}, faulty...))
	if got := resolved[read]; got != loaded["io"].Scope().Lookup("Reader").Type() {
		t.Errorf("Read through io.Reader resolves to %v, want io.Reader", got)
	}
	if got := resolved[flushError]; got == nil || !types.Identical(methodSignature(t, got, "FlushError"), methodSignature(t, loaded["net/http"].Scope().Lookup("ResponseController").Type(), "Flush")) {
		t.Errorf("FlushError through ResponseController.Flush resolves to %v, want an interface of FlushError with Flush's signature", got)
	}
	if got := resolved[afterFunc]; got == nil || types.TypeString(methodSignature(t, got, "AfterFunc"), nil) != "func(func()) func() bool" {
		t.Errorf("AfterFunc shaped by func(func()) func() bool resolves to %v, want an interface of AfterFunc of that signature", got)
	}
	if resolved[unloaded] != nil || resolved[otherBuild] != nil {
		t.Errorf("a method of a package the pass does not load, and one its loaded package declares no interface of, resolve to %v and %v, want none",
			resolved[unloaded], resolved[otherBuild])
	}
	if len(faults) != len(faulty) {
		t.Fatalf("the methods the census is built with none of give %d faults (%q), want %d", len(faults), faults, len(faulty))
	}
	for _, method := range faulty {
		if resolved[method] != nil || !slices.ContainsFunc(faults, func(fault string) bool {
			return strings.Contains(fault, method.name+" through "+method.in.String()+",")
		}) {
			t.Errorf("%s through %s resolves to %v with faults %q, want none and a fault naming it", method.name, method.in, resolved[method], faults)
		}
	}
}

// methodSignature is the signature of t's method name, failing the test where it holds none.
func methodSignature(t *testing.T, of types.Type, name string) *types.Signature {
	t.Helper()
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(of), true, nil, name)
	if object == nil {
		object, _, _ = types.LookupFieldOrMethod(of, true, nil, name)
	}
	fn, ok := object.(*types.Func)
	if !ok {
		t.Fatalf("%s holds no method %s", of, name)
	}
	return fn.Signature()
}

// goModVersions is the version go.mod takes of each module it requires: its replacement's where a
// replace names one with a version.
func goModVersions(gomod string) map[string]string {
	versions := map[string]string{}
	replaced := map[string]string{}
	inRequire := false
	for line := range strings.SplitSeq(gomod, "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
		case fields[0] == ")":
			inRequire = false
		case fields[0] == "require" && len(fields) == 2 && fields[1] == "(":
			inRequire = true
		case fields[0] == "require" && len(fields) == 3:
			versions[fields[1]] = fields[2]
		case inRequire && len(fields) == 2:
			versions[fields[0]] = fields[1]
		case fields[0] == "replace":
			if arrow := slices.Index(fields, "=>"); arrow > 0 && len(fields) == arrow+3 {
				replaced[fields[1]] = fields[arrow+2]
			}
		}
	}
	for module, version := range replaced {
		if _, required := versions[module]; required {
			versions[module] = version
		}
	}
	return versions
}
