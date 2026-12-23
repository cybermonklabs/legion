package capabilitycensus

import (
	"maps"
)

// The trees' census tables (corpusTables): each tree's corpusTable, which the adapter maps to the
// census's Census, with the entries the frame writes into every tree.

// corpusTable is a tree's census table, which the adapter maps to the census's Census.
type corpusTable struct {
	// walk are the walk stops, by function; routes the route stops, by route and function.
	walk   map[string]corpusStop
	routes map[string]map[string]corpusStop
	// sites are the site stops, by function, or literal (literalName), and code.
	sites map[string]map[string]corpusCount
	// oneRow are the one-row stops, by function and statement hash, each with its reason;
	// built the built-statement stops, by function and the hash of the code that builds the statement;
	// sameRead the same-read stops, by function or literal and statement hash.
	oneRow   map[string]map[string]string
	built    map[string]map[string]string
	sameRead map[string]map[string]corpusSameRead
	// statusAnswerers name each function that answers a code's status, with its reason;
	// statusReaders each function outside the module and how it reads its status ("argument 2",
	// "404", "412 416"); noStatus each function outside the module that writes no status; and
	// serveHTTP each named call of an outside handler's ServeHTTP, by site.
	statusAnswerers map[string]string
	statusReaders   map[string]string
	noStatus        map[string]string
	serveHTTP       map[corpusSite]string
	// carryHelpers name each carry helper, translations judgeStep's admitted translations, each
	// with the later call it leaves its dropped error to and the code of each function its Holds
	// pins, and guard its named guard, joins the named errors.Join uses, results the named
	// second-result and struct-result sites, and rewrites the named defer statements, each by site,
	// each with its reason and, but guard, with the code it pins.
	carryHelpers map[string]corpusResult
	translations map[corpusSite]corpusTranslation
	guard        map[corpusSite]string
	joins        map[corpusSite]corpusResult
	results      map[corpusSite]corpusResult
	rewrites     map[corpusSite]corpusResult
	// docsReads and outboundReads name the reads of docs.Service and of outbound clients;
	// valueMethods the methods the writes walk does not enter where it reaches them through a value
	// alone; depsFields each func-typed Deps field that only main stores, with its
	// reason; calls each call the writes walk names a read or follows.
	docsReads     map[string]string
	outboundReads map[string]string
	valueMethods  map[string]string
	depsFields    map[string]string
	calls         map[corpusSite]corpusCall
	// contexts name each module function on a judge's walk that returns a context.Context it
	// derived with a cause or a value, with its reason and the code it pins, and seams each
	// func-typed field or variable that only a test file stores, with its reason.
	contexts map[string]corpusResult
	seams    map[string]string
	// resultOnlyFuncs name the standard-library functions whose only output is their result, which
	// are no leave site; resultOnly the standard-library packages, and the functions or a
	// type's value methods of one ("fmt.Sprintf", "time.Time"), that compute only their result, whose
	// calls the writes walk passes; notFoundReads each function outside pgx whose
	// pgx.ErrNoRows is a read's own not-found, as a pgx read's is. Each with its reason.
	resultOnlyFuncs map[string]string
	resultOnly      map[string]string
	notFoundReads   map[string]string
	// mappings name each 4xx mapping of an error declared outside the module, and each unique
	// violation by function, constraint and code; one function may map several.
	mappings []corpusMapping
	// atCalls is each ruleAtCallOf site's entry, by the judge, the form
	// "ruleAtCallOf" and the site's ordinal: the predicate whose rule it answers, then the rules
	// that follow it at the same point.
	atCalls map[corpusSite][]string
	// resolution is the caller resolution's list of writes, by site, table and columns.
	resolution []corpusWrite
	// builtReads are the statements built at run time the walk of the capability route's writes
	// passes, by site (Census.BuiltReads).
	builtReads map[corpusSite]BuiltRead
	// callbacks are, by a function outside the module, the func parameter it hands a callback and
	// the functions of the module a call of it runs.
	callbacks map[string]corpusCallback
	// views is each view of the tree, with each call of its query provenCall cannot prove
	// (Census.Views), for a tree with no migrations to read them from.
	views map[string][]string
}

// frameStatusAnswerers and frameNoRows are the entries of the frame gen.py writes into every
// tree: writeError answers the status refusalPair reads from its code, and a tree with pgx maps
// pgx.ErrNoRows to 404 in writeHandlerError. frameResultOnlyFuncs and frameResultOnly are the census
// table's standard-library lists, the same in every tree.
var (
	frameResultOnlyFuncs = map[string]string{
		"fmt.Errorf":    "it answers a new error and writes nowhere else",
		"errors.Is":     "it answers a bool and writes nothing",
		"errors.Unwrap": "it answers the wrapped error and writes nothing",
		"errors.Join":   "it answers a new error and writes nowhere else",
	}
	frameResultOnly = map[string]string{
		"strings":                   "its functions compute their result from their arguments",
		"strconv":                   "its functions compute their result from their arguments",
		"errors":                    "its functions compute their result from their arguments; errors.As writes only through its pointer argument",
		"slices":                    "its functions compute their result from their arguments",
		"maps":                      "its functions compute their result from their arguments",
		"sort":                      "it orders the slice it is given and writes nothing else",
		"encoding/json":             "it encodes and decodes values and writes nothing outside them",
		"context.Background":        "it answers the empty context",
		"context.TODO":              "it answers the empty context",
		"context.WithValue":         "it derives a new context from the one it is given and writes nothing",
		"context.WithCancel":        "it derives a new context from the one it is given and writes nothing",
		"context.WithCancelCause":   "it derives a new context from the one it is given and writes nothing",
		"context.WithoutCancel":     "it derives a new context from the one it is given and writes nothing",
		"context.WithTimeout":       "it derives a new context from the one it is given and writes nothing",
		"context.WithDeadline":      "it derives a new context from the one it is given and writes nothing",
		"context.WithTimeoutCause":  "it derives a new context from the one it is given and writes nothing",
		"context.WithDeadlineCause": "it derives a new context from the one it is given and writes nothing",
		"context.Cause":             "it answers the cause of the context's end",
		"context.Context":           "its methods answer the context's deadline, end, error and values",
		"context.CancelFunc":        "it ends the context it was made with, which only the work under that context reads",
		"context.CancelCauseFunc":   "it ends the context it was made with, which only the work under that context reads",
		"fmt.Sprint":                "it formats its arguments into its result",
		"fmt.Sprintf":               "it formats its arguments into its result",
		"fmt.Sprintln":              "it formats its arguments into its result",
		"fmt.Errorf":                "it formats its arguments into a new error",
		"time.Time":                 "its value methods compute their result from the time",
		"time.Duration":             "its value methods compute their result from the duration",
	}
	frameStatusAnswerers = map[string]string{
		"api.refusalPair": "it answers the status of the code it is given (code.Status()), so the code it is given is the refusal",
	}
	frameNoRows = corpusMapping{in: "api.server.writeHandlerError", err: "github.com/jackc/pgx/v5.ErrNoRows", code: "NOT_FOUND",
		reason: "a read of a row the request names that no row holds, which the judge reads as the target"}
)

// writesLogResultOnly is the writeslog tree's standard-library list: frameResultOnly, and slog,
// whose logger hands its handler each record. writesFormatResultOnly is the
// writesformat tree's: frameResultOnly and a judge's fmt.Fprintf into the writer it makes;
// writesTeeResultOnly the writestee tree's: frameResultOnly, and io's read to the end of a reader
// and its reader that copies into a writer; writesHandedResultOnly the writeshanded tree's:
// frameResultOnly, and the base64 encoder, the byte order and the reader of bytes its rows hand
// values of the module; writesRequestResultOnly, writesSliceResultOnly, writesKeptResultOnly
// and writesBoxedResultOnly the writesrequest, writesslice, writeskept (and writesmethodexpr) and
// writesboxed trees': frameResultOnly, and the dump of a request, the gob encoder, the buffered
// writer and the gob encoder and the buffer it writes into that their rows hand values of the
// module; and writesFuncResultOnly the writesfunc (and writespool) tree's: frameResultOnly, and the
// registry of zip's compressors, the func that calls another once and the pull of a sequence its
// rows hand funcs, and the pool whose New its rows store funcs in.
var (
	writesLogResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["log/slog"] = "a log line, which the logger hands its handler"
		return held
	}()
	writesFormatResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["api.server.noteStepJudged fmt.Fprintf"] = "it formats into the note log the function makes"
		return held
	}()
	writesTeeResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["io.ReadAll"] = "it reads the reader it is handed to its end into its result"
		held["io.TeeReader"] = "it wraps a reader and the writer it copies into, reading nothing until its result is read"
		return held
	}()
	writesHandedResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["encoding/base64"] = "it encodes and decodes into its result, the slice it is given, or the writer or reader it wraps"
		held["encoding/binary"] = "it encodes and decodes through the byte order it is given, into its result, the value it is given or the writer or reader it is given"
		held["bytes"] = "a Reader reads only the slice it was made with"
		return held
	}()
	writesRequestResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["net/http/httputil.DumpRequest"] = "it renders the request it is handed, its body among it, into its result"
		return held
	}()
	writesSliceResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["encoding/gob"] = "it encodes values into the writers its encoder was made with"
		return held
	}()
	writesKeptResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["bufio"] = "it buffers what it is written and flushes it into the writer it was made with"
		return held
	}()
	writesBoxedResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["encoding/gob"] = "it encodes values into the writers its encoder was made with"
		held["bytes"] = "a Buffer holds what is written into it, in the caller's memory"
		return held
	}()
	writesFuncResultOnly = func() map[string]string {
		held := maps.Clone(frameResultOnly)
		held["archive/zip"] = "it registers the compressors an archive writes its files through, and writes into the writers it is given"
		held["sync.OnceValue"] = "it answers a func that calls the func it is handed once and answers its result"
		held["iter.Pull"] = "it answers a func that runs the sequence it is handed to its next value, and a func that stops the sequence"
		held["sync.Pool.Get"] = "it answers a value the pool keeps, or what its New makes"
		return held
	}()
)

// corpusKind is a walk or route stop's kind: Drops, whose claim is that a refusal beneath it never
// reaches the answer, or Holds, whose pinned refusals no step's inputs can make refuse.
type corpusKind int

const (
	corpusNoKind corpusKind = iota
	corpusHolds
	corpusDrops
)

// corpusStop is one walk or route stop, with the code of each function beneath it that writes what
// the census cannot read, where its reason names its writes (WalkStop.UnreadWrites).
type corpusStop struct {
	kind         corpusKind
	reason       string
	unreadWrites map[string]string
}

// corpusCount is one site stop: the refusals of its code it counts, and, for a literal, the hash of
// the literal's code (SiteStop.Code).
type corpusCount struct {
	count  int
	reason string
	code   string
}

// corpusSameRead is one same-read stop: each earlier read by its function, with its statement's
// hash or "", and, for a literal, the hash of the literal's code (SameReadStop.Code).
type corpusSameRead struct {
	earlier      map[string]string
	code, reason string
}

// corpusSite is a site keyed by the function, the form and the site's ordinal among that
// function's sites of that form, counted from 1 so that a missing ordinal is no site.
type corpusSite struct {
	function, form string
	ordinal        int
}

// corpusTranslation is a translation: its reason, the later call it leaves its dropped error to,
// the hash of its function's code it pins, and the hash of each other function's code its Holds
// pins, by name.
type corpusTranslation struct {
	reason, later, code string
	holds               map[string]string
}

// corpusResult is an entry of a carry table that pins its function's code: its reason (how the
// judge carries a named result, or why a helper, a join, a context or a defer statement holds), and
// the hash of the code it pins.
type corpusResult struct {
	reason, code string
}

// corpusCall is a call the writes walk names: a read, or followed into the implementations named.
type corpusCall struct {
	read     bool
	followed []string
	reason   string
}

// corpusCallback is a func parameter a function outside the module hands the callback at argument
// arg, its index param in the callback, and the functions of the module a call of it runs.
type corpusCallback struct {
	arg, param int
	runs       []string
	reason     string
	// code pins the code of each literal runs names (Callback.Code).
	code map[string]string
}

// corpusMapping is a named mapping: the function that maps, the error it maps, its constraint where
// it is a unique violation, its code and its reason.
type corpusMapping struct {
	in, err, constraint, code, reason string
}

// corpusWrite is one write of the caller resolution's list: its site, table and columns.
type corpusWrite struct {
	site    corpusSite
	table   string
	columns []string
}

// corpusTables is each tree's census table.
var corpusTables = map[string]corpusTable{
	"sinkwrap": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkmsg": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkfall": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkctx": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkglobal": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkreassign": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkserved": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"rowparam": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"rowdispatch": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"builtsql": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings:        []corpusMapping{frameNoRows},
		built: map[string]map[string]string{
			"api.readBuiltPinned":   {"9d15bee3c1d96a6e": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readBuiltEdited":   {"70c1208ceec642b7": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readBuiltConst":    {"d9eea5bb61113fcb": "the subselect answers one row, and the constant's limit 1 keeps it"},
			"api.readFilterRequest": {"0000000000000000": "count(*) answers one row whatever the filter"},
			"api.readFilterCallers": {"5bcb2929e7c8d566": "count(*) answers one row whatever the filter"},
			"api.readLimitRequest":  {"0000000000000000": "the subselect answers one row under a limit of at least 1"},
			"api.readLimitOne":      {"3afce51ff0e205e5": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readLimitArgument": {"bff0b9d90321e60c": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readCountWhere":    {"351f50270d829618": "count(*) answers one row whatever the condition"},
			"api.readCountWhereOf":  {"0000000000000000": "count(*) answers one row whatever the condition"},
		},
	},
	"sinkstore": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		walk: map[string]corpusStop{
			"api.server.recordFailure":     {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: it keeps the rule's error in a server field"},
			"api.server.recordUnread":      {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: it keeps the rule's error in a field no write reads"},
			"api.recordPackage":            {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: it keeps the rule's error in a package variable"},
			"api.fillFailures":             {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: it writes the rule's error into its slice parameter"},
			"api.server.keptFailure":       {kind: corpusHolds, reason: "a corpus row of the sinkstore tree: it returns the failure keepFailed kept"},
			"api.server.keptFailurePinned": {kind: corpusHolds, reason: "a corpus row of the sinkstore tree: it returns the failure keepFailedPinned kept"},
			"api.readRetired":              {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: its result is an error only through its pointer"},
			"api.readPrintable":            {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: its result is an fmt.Stringer holding an error"},
		},
	},
	"judgestep": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"judgecarry": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		contexts: map[string]corpusResult{
			"api.callerContext":      {reason: "it adds the caller's name, a plain string, which carries no refusal", code: "f042034d2ec1e6f7"},
			"api.movedCallerContext": {reason: "it adds the caller's name, a plain string, which carries no refusal", code: "0123456789abcdef"},
		},
		walk: map[string]corpusStop{
			"api.notifyWatchers": {kind: corpusDrops,
				reason: "the write drops it at notifyWatchers too: a refusal of the watch rule is only logged, and the write goes on"},
			"api.notifyFollowers": {kind: corpusDrops,
				reason: "the write drops it at notifyFollowers too: a refusal of the follow rule is only logged, and the write goes on"},
			"api.watchNotice.notify": {kind: corpusDrops,
				reason: "the write drops it at watchNotice.notify too: a refusal of the watch rule is only logged, and the write goes on"},
		},
		carryHelpers: map[string]corpusResult{
			"api.claimAtCall": {reason: "it names the claim rule at-call where the claim cannot be read, and answers any other error as it stands", code: "c5b8f4abbd51afcc"},
			"api.ownerAtCall": {reason: "it answers the owner rule's error as it stands", code: "870572156ee7836d"},
			"api.movedAtCall": {reason: "it answers the error it is handed as it stands", code: "0123456789abcdef"},
		},
		joins: map[corpusSite]corpusResult{
			{"api.movedJoinedClaim", "errors.Join", 1}: {reason: "errStepUnplanned carries no code, so the join answers the claim rule's", code: "0123456789abcdef"},
		},
		rewrites: map[corpusSite]corpusResult{
			{"api.recoveredClaim", "(func() literal)", 1}: {reason: "the deferred literal sets the result only where the rule panicked", code: "0123456789abcdef"},
		},
		translations: map[corpusSite]corpusTranslation{
			{"api.laterProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "0b8bc79c2ea30997"},
			{"api.laterConditionProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "af5670fb0f1ef0d2"},
			{"api.laterArgumentProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "c63728d4a2df3965"},
			{"api.laterAssignedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "9d031af63e9fb97e"},
			{"api.laterReturnProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "8cdffe457985f004"},
			{"api.laterLoopProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "bbf411a422cc96c4"},
			{"api.laterDroppedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the judge runs next",
				later: "api.laterDroppedPlanMove", code: "29404301fb8d2ea5"},
			{"api.laterHeldProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "9cccdc5116ba03ca", holds: map[string]string{"api.laterHeldJudged": "0da7269b2cc9cdbe"}},
			{"api.heldBetweenProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "66320396410f4b37"},
			{"api.heldAddressedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
				later: "api.laterPlanMove", code: "85379509c82f7644"},
			{"api.heldFieldProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to heldMovePlan, which the judge runs next",
				later: "api.heldMovePlan", code: "e122e2d169e65d93"},
			{"api.heldProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next and " +
				"holds to the write's position", later: "api.laterPlanMove", code: "263d2be967e61919", holds: map[string]string{
				"api.heldJudged": "1c866997189a41b5", "api.heldWrite": "6e7b8857442daa25"}},
			{"api.heldFailureProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next " +
				"and holds to the write's position", later: "api.laterPlanMove", code: "5d814683324e1338", holds: map[string]string{
				"api.heldFailureJudged": "a85c85cbcf234efa", "api.heldFailureWrite": "148ee0c85c5f547c"}},
			{"api.reachProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "516eda5781fb8d0a", holds: map[string]string{
				"api.reachJudged": "1713313f4cd6bd36", "api.reachWrite": "890797bd88893ec0", "api.pinnedRefusal": "f2d04ebce7d4238f",
				"api.pinnedDeeper": "d8d67bf2f919c263", "api.pinnedLabelled": "11280855e79453b0"}},
			{"api.heldPinProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "c37cc86734ebfa90", holds: map[string]string{
				"api.heldPinJudged": "fd1c2eb5bf59fbc7", "api.heldPinWrite": "c54cc2cb734a3e44", "api.pinnedRefusal": "0123456789abcdef",
				"api.pinnedDeeper": "d8d67bf2f919c263"}},
			{"api.heldDeeperProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "ae52bffc7905ce83", holds: map[string]string{
				"api.heldDeeperJudged": "aa1ed51516368605", "api.heldDeeperWrite": "72192e20d18c93a4", "api.pinnedRefusal": "f2d04ebce7d4238f",
				"api.pinnedDeeper": "0123456789abcdef"}},
			{"api.tablesProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.tablesPlan", code: "04188ad2003691d9", holds: map[string]string{
				"api.tablesWrite": "581c7cbce643102a"}},
			{"api.tablesUnreadProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
				"next and holds to the write's position", later: "api.tablesPlan", code: "79c69e70ab5f2e17", holds: map[string]string{
				"api.tablesUnreadWrite": "7c4189f518b3c48a"}},
			{"api.tablesTwoProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
				"next and holds to the write's position", later: "api.tablesPlan", code: "83abc33d36eaf598", holds: map[string]string{
				"api.tablesTwoWrite": "2b47230d9f5f8d73"}},
			{"api.tablesSettleProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the write " +
				"makes after a statement the census cannot read, so the judge answers it at call time right after the probe through tablesAtCall, which " +
				"answers it at-call for each move with a key, and returns that at-call where the write plans", later: "api.tablesPlan",
				code: "dade7cca9cab6da7", holds: map[string]string{
					"api.tablesAtCallJudged": "d62f8659b51b58cd", "api.tablesSettleWrite": "21ea02bd6350a669", "api.tablesAtCall": "051e57be91d960a1"}},
			{"api.tablesDocsProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
				"next and holds to the write's position", later: "api.tablesPlan", code: "2b1883946742fa0c", holds: map[string]string{
				"api.tablesDocsWrite": "70dd57621fc3a718"}},
			{"api.tablesPausedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
				"next and holds to the write's position", later: "api.tablesPlan", code: "d994707d262be5ac", holds: map[string]string{
				"api.tablesPausedWrite": "e3d1e2cb731ac82c"}},
			{"api.tablesQuotedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
				"next and holds to the write's position", later: "api.tablesPlan", code: "e320f9f5777eb5d1", holds: map[string]string{
				"api.tablesQuotedWrite": "e1f95baf106a86b6"}},
			{"api.tablesViewProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesViewPlan, which the judge runs " +
				"next and holds to the write's position", later: "api.tablesViewPlan", code: "7c58d00e561438cb", holds: map[string]string{
				"api.tablesViewWrite": "f415f0188f25531e"}},
			{"api.tablesCopyProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
				"next and holds to the write's position", later: "api.tablesPlan", code: "1e966d05876b7fae", holds: map[string]string{
				"api.tablesCopyWrite": "77662d2d8c14c11e"}},
			{"api.tablesIntoProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
				"next and holds to the write's position", later: "api.tablesPlan", code: "18b716dadf9ec961", holds: map[string]string{
				"api.tablesIntoWrite": "39eeec1598552a3e"}},
			{"api.tablesShadowProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesShadowPlan, which the judge " +
				"runs next and holds to the write's position", later: "api.tablesShadowPlan", code: "a85fe737cdeb94f9", holds: map[string]string{
				"api.tablesShadowWrite": "55047dd019917867"}},
			{"api.tablesNestedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesNestedPlan, which the judge " +
				"runs next and holds to the write's position", later: "api.tablesNestedPlan", code: "2efcaf26c3b7ab36", holds: map[string]string{
				"api.tablesNestedJudged": "303426b78615432d", "api.tablesNestedWrite": "5acd4f167ff641b3"}},
			{"api.tablesUnscannedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge " +
				"runs next and holds to the write's position", later: "api.tablesPlan", code: "dbab4d17364c810a", holds: map[string]string{
				"api.tablesUnscannedWrite": "839e41408881d53f"}},
			{"api.tablesKeyedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge " +
				"runs next and holds to the write's position", later: "api.tablesPlan", code: "8f4e318de09e6c64", holds: map[string]string{
				"api.tablesKeyedWrite": "ddd3932529270c72"}},
			{"api.tablesOracleProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge " +
				"runs next and holds to the write's position", later: "api.tablesPlan", code: "f54c3c4522fe4ba1", holds: map[string]string{
				"api.tablesOracleWrite": "ec26eb244a3a8434"}},
			{"api.tablesNeverProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the write " +
				"makes after a statement the census cannot read, so the judge answers it at call time right after the probe through tablesNeverAtCall, " +
				"whose code, as its pin holds it, answers it at-call for each move with a key", later: "api.tablesPlan", code: "7b1dccc0d37edd07",
				holds: map[string]string{
					"api.tablesNeverJudged": "0f4fad24e31cf11b", "api.tablesNeverWrite": "515b6b4b881fec67", "api.tablesNeverAtCall": "0123456789abcdef"}},
			{"api.tablesCountedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesCountedPlan, which the " +
				"judge runs next and holds to the write's position", later: "api.tablesCountedPlan", code: "e1f507b0d7573bc5", holds: map[string]string{
				"api.tablesCountedJudged": "f1a66b701c212798", "api.tablesCountedWrite": "1b31d0b919a62c06"}},
			{"api.heldEarlyProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next " +
				"and holds to the write's position", later: "api.laterPlanMove", code: "f6ce27b54c453a94", holds: map[string]string{
				"api.heldEarlyJudged": "54bde6d1d5d2bd0d"}},
			{"api.heldReassignedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the " +
				"judge runs next", later: "api.laterDroppedPlanMove", code: "7f812b26990619c5"},
			{"api.heldUnreturnedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the " +
				"judge runs next", later: "api.laterDroppedPlanMove", code: "7f74679b8f229ab5"},
			{"api.heldBranchProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the " +
				"judge runs next", later: "api.laterDroppedPlanMove", code: "f5812e024b53b83d"},
			{"api.heldAllowedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the " +
				"judge runs next", later: "api.laterDroppedPlanMove", code: "47a1e738d888b7ca"},
			{"api.labelsOfMerge", "api.labelsCapRefusal", 1}: {reason: "the cap only decides here whether the merge is written; the judge refuses it later, through labelsMergeRefused",
				later: "api.labelsMergeRefused", code: "b20dfb2c46f6fa95"},
			{"api.pinnedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make answers no refusal of the probe; a move that is not between equal neighbours has none",
				code: "189bb094ac945ae5"},
			{"carrystore.Span", "err != nil", 1}: {reason: "carryunits.Offset answers a plain error, which carries no refusal, and Span answers ErrHeld in its place",
				code: "a0c81513775cebf7"},
			{"carrystore.Skip", "carryunits.Offset", 1}: {reason: "carryunits.Offset answers a plain error, which carries no refusal, and only for an empty body, " +
				"which Skip refuses before the call", code: "eb3405ceeb3951dd"},
		},
		results: map[corpusSite]corpusResult{
			{"api.closureJudged", "api.laterRefusal", 1}: {reason: "the function laterRefusal answers is called at once, and its error returned", code: "da20146ad49990b0"},
			{"api.pinnedMoveChecked", "api.planMove", 1}: {reason: "the plan's conflict is returned after the plan's error", code: "724ae6dc8e034273"},
		},
		atCalls: map[corpusSite][]string{
			{"api.claimAtCall", "ruleAtCallOf", 1}:               {"api.claimRefusal"},
			{"api.askedAtCall", "ruleAtCallOf", 1}:               {"api.askedAboveRefusal"},
			{"api.server.judgeHeldAtCall", "ruleAtCallOf", 1}:    {"api.heldClaimRefusal"},
			{"api.server.judgeDroppedAtCall", "ruleAtCallOf", 1}: {"api.droppedAnchorRefusal"},
			{"api.tablesAtCall", "ruleAtCallOf", 1}:              {"api.laterMapper"},
			{"api.tablesNeverAtCall", "ruleAtCallOf", 1}:         {"api.laterMapper"},
		},
		views: map[string][]string{"moves_view": nil},
		sites: map[string]map[string]corpusCount{
			"api.server.handleContexts": {"": {count: 2, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
		},
	},
	"writes": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		walk: map[string]corpusStop{
			"api.server.storeTreesDetached": {kind: corpusDrops,
				reason: "the display tree is a cache the next read builds again: the store runs detached from the request, drops its failure, " +
					"and the write answers on; its insert of display_trees skips a key already held, so no later insert meets it as 23505"},
			"api.server.storeStepTree": {kind: corpusDrops,
				reason: "the display tree is a cache the next read builds again: the store drops its failure, and the write answers on"},
			"api.server.storeStepTreeQuoted": {kind: corpusDrops,
				reason: "the display tree is a cache the next read builds again: the store drops its failure, and the write answers on"},
			"api.server.runStepHook": {kind: corpusHolds,
				reason: "a hook a deployment registers for a step's route answers no refusal of the write"},
			"api.server.storeCommentTree": {kind: corpusDrops,
				reason: "the display tree is a cache the next read builds again: the store runs detached from the request and drops its failure"},
			"api.server.storeCommentTreeRows": {kind: corpusDrops,
				reason: "the display tree is a cache the next read builds again: the store drops its failure, and the write answers on"},
			"api.server.markCommentsSeen": {kind: corpusDrops,
				reason: "the seen mark is a hint the next read sets again: the mark drops its failure, and the write answers on"},
			"api.server.markStepsSeen": {kind: corpusDrops,
				reason: "the seen mark is a hint the next read sets again: the mark drops its failure, and the write answers on"},
			"api.server.markStepsPinned": {kind: corpusDrops,
				reason:       "the pinned mark is a hint the next read sets again: the mark drops its failure, and the write answers on; its write is the steps table's pinned column",
				unreadWrites: map[string]string{"api.server.markStepsPinned": "9df0fac6d5640c26"}},
			"api.server.markStepsMoved": {kind: corpusDrops,
				reason:       "the moved mark is a hint the next read sets again: the mark drops its failure, and the write answers on; its write is the steps table's moved column",
				unreadWrites: map[string]string{"api.server.markStepsMoved": "0123456789abcdef"}},
			"api.server.markStepsHidden": {kind: corpusDrops,
				reason:       "the hidden mark is a hint the next read sets again: the mark drops its failure, and the write answers on; its write is the steps table's hidden column",
				unreadWrites: map[string]string{"api.server.markStepsHidden": "e6ceffefa84c4bab"}},
			"api.server.gateCommentKey": {kind: corpusHolds,
				reason: "the layer judges the request's Idempotency-Key, which no step sends"},
			"api.server.answerCommentLate": {kind: corpusHolds,
				reason: "a write comes too late only after the issue's close, which no step of the comment's write makes"},
		},
		docsReads: map[string]string{
			"docs.Service.ReadDocument": "it reads the document's current body and writes nothing",
		},
		outboundReads: map[string]string{
			"net/http.Client.Head": "a HEAD request reads the hook host's headers and changes nothing there",
		},
		valueMethods: map[string]string{
			"api.stepSocket.Write": "it writes a step's socket, which a package-level declaration makes at the start and only the socket's own connection writes",
			"api.stepRelay.Write":  "it writes a step's relay, which a package-level declaration makes at the start and only the relay's own connection writes",
			"api.stepEcho.Write":   "it writes a step's echo, which a package-level declaration makes at the start; a judge's call of it by name is walked",
			"api.stepTap.Deliver":  "it delivers to a step's tap, which a package-level declaration makes at the start and only the tap's own feed reads",
		},
		calls: map[corpusSite]corpusCall{
			{"api.server.readStoredFile", "Get", 1}: {read: true,
				reason: "files.Store's Get, which main wires in, opens a stored object and writes nothing"},
			{"api.server.sendStepMail", "Send", 1}: {followed: []string{"mailer.Sender.Send"},
				reason: "main wires the mail relay's sender, mailer.Sender, whose Send sends the step's mail"},
		},
		mappings: []corpusMapping{
			frameNoRows,
		},
		resolution: []corpusWrite{
			{site: corpusSite{"api.server.touchAgentToken", "Exec", 1}, table: "agent_tokens", columns: []string{"last_used_at"}},
			{site: corpusSite{"api.server.touchQualifiedToken", "Exec", 1}, table: "public.agent_tokens", columns: []string{"last_used_at"}},
			{site: corpusSite{"api.server.spendProof", "Exec", 1}, table: "dpop_proofs", columns: []string{"expires_at", "htu", "jti"}},
			{site: corpusSite{"api.sendTokenWrite", "Exec", 1}, table: "agent_tokens", columns: []string{"last_used_at"}},
			{site: corpusSite{"api.sendTokenLock", "Exec", 1}},
		},
		builtReads: map[corpusSite]BuiltRead{
			{"api.readStepsHeld", "Exec", 1}:       {Code: "5038fc2ac5d9beff", Reason: "heldStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsSeeded", "Exec", 1}:     {Code: "58f70c409a8160d6", Reason: "seededStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsLocked", "Exec", 1}:     {Code: "a972c7c008068fc5", Reason: "lockedStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsSeenBefore", "Exec", 1}: {Code: "8f20e06d0188d0db", Reason: "seenStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsGuardedPlain", "Exec", 1}: {Code: "efef9c3c3f6f42a3",
				Reason: "guardedStepsStatement reads the keys of the table its caller names, a constant, and seeds nothing where its caller passes false"},
			{"api.readStepsGuardedSeeded", "Exec", 1}: {Code: "50a042866eda7427",
				Reason: "guardedStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsDigested", "Exec", 1}: {Code: "7f8a595ff96c1f88",
				Reason: "digestedStepsStatement reads a digest of each key of the table its caller names, a constant"},
			{"api.readStepsDigestedLocked", "Exec", 1}: {Code: "fcecb6b217439042",
				Reason: "lockedDigestStatement reads a digest of each key of the table its caller names, a constant"},
			{"api.readStepsSprawled", "Exec", 1}: {Code: "f3b6e2e44477b855",
				Reason: "sprawledStepsStatement reads digests and columns of each key of the table its caller names, a constant"},
			{"api.readStepsSprawledSeeded", "Exec", 1}: {Code: "2854694f14958e9a",
				Reason: "sprawledSeededStatement reads the keys of the table its caller names, a constant, and columns of it"},
			{"api.readStepsSprawledDigested", "Exec", 1}: {Code: "ab5375b8c6cbea96",
				Reason: "sprawledDigestStatement reads a digest of each key of the table its caller names, a constant, and columns of it"},
			{"api.readStepsSprawledQualified", "Exec", 1}: {Code: "0e3624a7a1917a3a",
				Reason: "sprawledQualifiedStatement reads a timestamp and keys and columns of the table its caller names, a constant"},
			{"api.readStepsSprawledQuoted", "Exec", 1}: {Code: "4fc228301a441dcb",
				Reason: "sprawledQuotedStatement reads a timestamp and keys and columns of the table its caller names, a constant"},
			{"api.readStepsSprawledQuotedSchema", "Exec", 1}: {Code: "7df83c0c037a613b",
				Reason: "sprawledQuotedSchemaStatement reads a timestamp and keys and columns of the table its caller names, a constant"},
		},
	},
	"writesformat": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesFormatResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writestee": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesTeeResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writeshanded": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesHandedResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writesrequest": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesRequestResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writesslice": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesSliceResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writeskept": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesKeptResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writesboxed": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesBoxedResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writesfunc": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesFuncResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writespool": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesFuncResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writesmethodexpr": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesKeptResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"writeslog": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesLogResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"unread": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		seams: map[string]string{
			"api.lockHook": "a hook only the package's test file stores, to stand in for the lock's holder in a test",
		},
		depsFields: map[string]string{
			"api.Deps.ResolveReviewers": "reviewersOf (rows_unread.go) reads who a write would notify and, on the field's error, answers " +
				"Known false and refuses nothing; only main wires the field in, through DepsInput",
		},
		callbacks: map[string]corpusCallback{
			"example.com/applier.Apply": {arg: 0, param: 0, runs: []string{"api.observeApplied"},
				reason: "run runs the function it is handed and then each observer Observe registered, observeApplied alone"},
			"example.com/applier.ApplyEach": {arg: 0, param: 0,
				runs: []string{"the function literal #1 in api.server.handleAppliedSwapped", "the function literal #2 in api.server.handleAppliedSwapped"},
				code: map[string]string{
					"the function literal #1 in api.server.handleAppliedSwapped": "87510605dc9b4cfb",
					"the function literal #2 in api.server.handleAppliedSwapped": "803bf6cd1ee7cd20",
				},
				reason: "run runs the function it is handed and then each observer Observe registered, handleAppliedSwapped's two"},
		},
		sites: map[string]map[string]corpusCount{
			"api.server.handleTypeParamMethod":   {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleGoroutineChannel":  {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleChannelFunc":       {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleIsMethod":          {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleStoredVariable":    {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleInterfaceUnlisted": {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
		},
	},
	"sink": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		statusReaders: map[string]string{
			"net/http.Error":        "argument 2",
			"net/http.Redirect":     "argument 3",
			"net/http.NotFound":     "404",
			"net/http.ServeContent": "412 416",
			"net/http.ServeFile":    "412 416",
			"net/http.ServeFileFS":  "412 416",
		},
		noStatus: map[string]string{
			"net/http.MaxBytesReader": "it bounds the body's reads: a read past the bound returns *http.MaxBytesError to its caller, " +
				"and it writes no status",
			"net/http.NewResponseController": "it builds the controller over the ResponseWriter and writes nothing; each method is " +
				"judged at its own call, and a Hijack call is a status site of its own",
			"net/http.ResponseController.Flush": "it sends what the writer holds, with 200 where no status was written yet, " +
				"which is no refusal",
			"net/http.ResponseController.SetReadDeadline":  "it sets the connection's read deadline and writes nothing",
			"net/http.ResponseController.SetWriteDeadline": "it sets the connection's write deadline and writes nothing",
			"net/http.ResponseController.EnableFullDuplex": "it lets the handler read the body while it writes, and writes nothing",
		},
		sites: map[string]map[string]corpusCount{
			"api.server.handleUpload": {"": {count: 2, reason: "io.ReadAll's error over http.MaxBytesReader and ResponseController.Flush's error, the calls of the admitted rows, which test that neither writes a status"}},
		},
	},
	"mapping": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		oneRow: map[string]map[string]string{
			"api.readOneRowPinned": {"7e8dab0c9c5ac4b5": "the subselect (select 1 as x) answers one row, and limit 1 keeps it"},
			"api.readOneRowEdited": {"7e8dab0c9c5ac4b5": "the subselect (select 1 as x) answers one row, and limit 1 keeps it"},
			"api.readHandedRank":   {"7e8dab0c9c5ac4b5": "the subselect (select 1 as x) answers one row, and limit 1 keeps it"},
		},
		sites: map[string]map[string]corpusCount{
			"api.server.handleInline23505": {"PROJECT_EXISTS": {count: 1,
				reason: "a second insert of one key violates rows_key_key (23505), which no judge can read before the insert runs"}},
			"api.server.handleUnnamedConstraint": {"PROJECT_EXISTS": {count: 1,
				reason: "a second insert of one key violates rows_key_key (23505), which no judge can read before the insert runs"}},
			"api.server.handleNamedConstraint": {"PROJECT_EXISTS": {count: 1,
				reason: "a second insert of one key violates rows_key_key (23505), which no judge can read before the insert runs"}},
		},
		mappings: []corpusMapping{
			frameNoRows,
			{in: "api.server.writeOutOfModuleNamedError", err: "net/http.MaxBytesError", code: "REQUEST_TOO_LARGE",
				reason: "http.MaxBytesReader answers a body past the route's limit, which no stored row decides"},
			{in: "api.server.handleUnnamedConstraint", err: "github.com/jackc/pgx/v5/pgconn.PgError", constraint: "rows_key_key", code: "PROJECT_EXISTS",
				reason: "the insert's second row of one key, which the handler's site stop holds"},
			{in: "api.server.handleNamedConstraint", err: "github.com/jackc/pgx/v5/pgconn.PgError", constraint: "rows_key_key", code: "PROJECT_EXISTS",
				reason: "the insert's second row of one key, which the handler's site stop holds"},
		},
	},
	"layers": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"site": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		sites: map[string]map[string]corpusCount{
			"api.server.createProject":     {"PROJECT_EXISTS": {count: 2, reason: "a corpus row of the site tree"}},
			"api.server.createProjectFrom": {"PROJECT_EXISTS": {count: 2, reason: "a corpus row of the site tree"}},
		},
	},
	"literal": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		walk: map[string]corpusStop{
			"the function literal #1 in api.server.retryWalked": {kind: corpusHolds, reason: "a corpus row of the literal tree"},
		},
		sites: map[string]map[string]corpusCount{
			"the function literal #1 in api.server.retryWrite":    {"PARENT_CONTENDED": {count: 2, reason: "a corpus row of the literal tree", code: "1881bf619d351a10"}},
			"the function literal #1 in api.server.retryThird":    {"PARENT_CONTENDED": {count: 2, reason: "a corpus row of the literal tree", code: "ed5897315765a001"}},
			"the function literal #1 in api.server.retryMoved":    {"PARENT_CONTENDED": {count: 2, reason: "a corpus row of the literal tree", code: "bd922a92b6656480"}},
			"the function literal #1 in api.server.retrySwapped":  {"PARENT_CONTENDED": {count: 2, reason: "a corpus row of the literal tree", code: "09d552d49ce705a7"}},
			"the function literal #2 in api.server.retrySwapped":  {"PARENT_CONTENDED": {count: 2, reason: "a corpus row of the literal tree", code: "2f1e0a8f2bad5c8b"}},
			"the function literal #1 in api.server.retryUnpinned": {"PARENT_CONTENDED": {count: 2, reason: "a corpus row of the literal tree"}},
		},
		sameRead: map[string]map[string]corpusSameRead{
			"the function literal #1 in api.readTitleAgain": {"70d9814d5d9286b4": {earlier: map[string]string{"api.readTitleFirst": ""},
				code: "c28810abcc59c42d", reason: "a corpus row of the literal tree"}},
			"the function literal #1 in api.readTitleUnpinned": {"70d9814d5d9286b4": {earlier: map[string]string{"api.readTitleFirst": ""},
				reason: "a corpus row of the literal tree"}},
		},
	},
	"route": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		routes: map[string]map[string]corpusStop{
			"POST /api/v2/route/plain": {"plantstore.Store.Mark": {kind: corpusHolds, reason: "a corpus row of the route tree"}},
		},
		atCalls: map[corpusSite][]string{
			{function: "api.server.judgeUnnamed", form: "ruleAtCallOf", ordinal: 1}: {"api.checkProvedByCI"},
			{function: "api.server.judgeNamed", form: "ruleAtCallOf", ordinal: 1}:   {"api.checkProvedByCI", "api.refuseAfterProofNamed"},
		},
	},
	"atcall": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		atCalls: map[corpusSite][]string{
			{function: "api.server.judgeHeld", form: "ruleAtCallOf", ordinal: 1}:    {"plantstore.Store.Hold"},
			{function: "api.server.judgeStamped", form: "ruleAtCallOf", ordinal: 1}: {"plantstore.Store.Stamp"},
			{function: "api.server.judgeMarked", form: "ruleAtCallOf", ordinal: 1}:  {"plantstore.Store.Mark"},
			{function: "api.server.sealAtCall", form: "ruleAtCallOf", ordinal: 1}:   {"plantstore.Store.Seal"},
			{function: "api.server.judgeLocked", form: "ruleAtCallOf", ordinal: 1}:  {"plantstore.Store.Lock"},
		},
	},
	"holds": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		walk: map[string]corpusStop{
			"api.checkWords":             {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.suggestionKindFound":    {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.decodeBody":             {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.server.optionalActor":   {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.answerLimit":            {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.refuseCoded":            {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.answerConflict":         {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.suggestionKindRemoved":  {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.suggestionKindIndirect": {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.suggestionKindEqual":    {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.refuseThroughMap":       {kind: corpusHolds, reason: "a corpus row of the holds tree"},
		},
		routes: map[string]map[string]corpusStop{
			"POST /api/v2/holds/main":   {"api.stampRouted": {kind: corpusHolds, reason: "a corpus row of the holds tree"}},
			"POST /api/v2/holds/shared": {"api.commitShared": {kind: corpusHolds, reason: "a corpus row of the holds tree"}},
			"POST /api/v2/holds/other":  {"api.commitShared": {kind: corpusHolds, reason: "a corpus row of the holds tree"}},
		},
	},
	"drops": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		walk: map[string]corpusStop{
			"api.scanPage":                 {kind: corpusDrops, reason: "it refuses nothing a write answers: its caller logs a page it could not scan and goes on"},
			"api.countLogged":              {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleError":              {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleCode":               {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleConcrete":           {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleWriter":             {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleWithCallback":       {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleThroughCallback":    {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleThroughChannel":     {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleLoggedBeneath":      {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleWithChannel":        {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleStruct":             {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleSlice":              {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleMapKey":             {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settlePointer":            {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleFunc":               {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleChan":               {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleAny":                {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"plantstore.Store.Settle":      {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.readBlocks":               {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleReturns":     {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleWrapped":     {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleJoined":      {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleAssigned":    {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleBuilt":       {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleClosure":     {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleGroup":       {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleDeferred":    {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleSwitched":    {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleAsserted":    {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleAsOwn":       {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleAsOther":     {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleIsOther":     {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleNamed":       {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleMethodValue": {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.settleThrough":     {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.treeStore.countChannel":   {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.countNode":                {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.countPanics":              {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.countGoChannel":           {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.countIntoHolder":          {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.countIntoWriter":   {kind: corpusDrops, reason: "a corpus row of the drops tree"},
		},
		routes: map[string]map[string]corpusStop{
			"POST /api/v2/drops/main": {"api.settleRouted": {kind: corpusDrops, reason: "a corpus row of the drops tree"}},
		},
	},
	"nostop": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings: []corpusMapping{
			frameNoRows,
		},
	},
}
