package capabilitycensus

import (
	"maps"
)

type corpusTable struct {
	walk            map[string]corpusStop
	routes          map[string]map[string]corpusStop
	sites           map[string]map[string]corpusCount
	oneRow          map[string]map[string]string
	built           map[string]map[string]string
	sameRead        map[string]map[string]corpusSameRead
	statusAnswerers map[string]string
	statusReaders   map[string]string
	noStatus        map[string]string
	serveHTTP       map[corpusSite]string
	carryHelpers    map[string]corpusResult
	translations    map[corpusSite]corpusTranslation
	guard           map[corpusSite]string
	joins           map[corpusSite]corpusResult
	results         map[corpusSite]corpusResult
	rewrites        map[corpusSite]corpusResult
	docsReads       map[string]string
	outboundReads   map[string]string
	valueMethods    map[string]string
	depsFields      map[string]string
	calls           map[corpusSite]corpusCall
	contexts        map[string]corpusResult
	seams           map[string]string
	resultOnlyFuncs map[string]string
	resultOnly      map[string]string
	notFoundReads   map[string]string
	mappings        []corpusMapping
	atCalls         map[corpusSite][]string
	atCallReasons   map[string]string
	resolution      []corpusWrite
	builtReads      map[corpusSite]BuiltRead
	paramSent       map[string]ParamSent
	callbacks       map[string]corpusCallback
	writerReads     map[string]corpusWriterRead
	bindingStops    map[BindingKey]BindingStop
	views           map[string][]string
	requestScoped   map[string]string
	requestStrips   map[string]string
	rowIndependent  map[string]string
	renderings      map[string]CarryEntry
}

const paramSentReason = "the corpus's timeouts.queueAround hands its func value three transaction-local set_config calls (is_local true) of " +
	"statement_timeout and of the placeholder dispatch.statement_timeout_before, which change nothing another transaction reads and write no row"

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

type corpusKind int

const (
	corpusNoKind corpusKind = iota
	corpusHolds
	corpusDrops
)

type corpusStop struct {
	kind         corpusKind
	reason       string
	unreadWrites map[string]string
}

type corpusCount struct {
	count  int
	reason string
	code   string
}

type corpusSameRead struct {
	earlier      map[string]string
	code, reason string
}

type corpusSite struct {
	function, form string
	ordinal        int
}

type corpusTranslation struct {
	reason, later, code string
	holds               map[string]string
	handed              map[string]HandOff
}

type corpusResult struct {
	reason, code string
}

type corpusWriterRead struct {
	reason, code string
	beneath      map[string]string
}

type corpusCall struct {
	read     bool
	followed []string
	reason   string
}

type corpusCallback struct {
	arg, param int
	runs       []string
	reason     string
	code       map[string]string
}

type corpusMapping struct {
	in, err, constraint, code, reason string
}

type corpusWrite struct {
	site           corpusSite
	table          string
	columns, takes []string
}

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
			"api.readBuiltPinned":   {"a6e22f202ca10862": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readBuiltEdited":   {"70c1208ceec642b7": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readBuiltConst":    {"d9eea5bb61113fcb": "the subselect answers one row, and the constant's limit 1 keeps it"},
			"api.readFilterRequest": {"0000000000000000": "count(*) answers one row whatever the filter"},
			"api.readFilterCallers": {"5bcb2929e7c8d566": "count(*) answers one row whatever the filter"},
			"api.readLimitRequest":  {"0000000000000000": "the subselect answers one row under a limit of at least 1"},
			"api.readLimitOne":      {"9413214e74738444": "the subselect answers one row, and the builder's limit 1 keeps it"},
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
			"api.watchersLabel": {kind: corpusDrops,
				reason: "the write drops it at watchersLabel too: a refusal of the label rule is logged and answered empty, and the write goes on"},
			"api.heldWatchersLabel": {kind: corpusDrops,
				reason: "the write drops it at heldWatchersLabel too: a refusal of the label rule is logged and answered muted, and the write goes on"},
			"api.describedWatchersLabel": {kind: corpusDrops,
				reason: "the write drops it at describedWatchersLabel too: a refusal of the label rule is logged as text, and the write goes on"},
			"api.valuedWatchersLabel": {kind: corpusDrops,
				reason: "the write drops it at valuedWatchersLabel too: a refusal of the label rule is logged and answered empty, and the write goes on"},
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
			{"api.handProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "8e10c01542be7c71", holds: map[string]string{
				"api.handJudged": "fdb6b5e2484a0406", "api.handWrite": "b1c26b22b8230bb8", "api.newHandBasis": "67fa05c70af4965b"}, handed: map[string]HandOff{
				"api.handCheck": {Reason: "a corpus row of the judgecarry tree: handed ctx, a string and a basis newHandBasis makes",
					Builders: map[string]string{"api.newHandBasis": "67fa05c70af4965b"}}}},
			{"api.handInputProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "8c79c6789577ca09", holds: map[string]string{
				"api.handInputJudged": "39924b58ab825b5b", "api.handInputWrite": "0eca7071e59c94d9", "api.handBasisOf": "c40ba41bb61a1b78"},
				handed: map[string]HandOff{"api.handCheck": {Reason: "a corpus row of the judgecarry tree: its builder returns its input's pointer",
					Builders: map[string]string{"api.handBasisOf": "c40ba41bb61a1b78"}}}},
			{"api.handOperandProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "8a94ae756ec9c8fb", holds: map[string]string{
				"api.handOperandJudged": "366d3576342fedba", "api.handOperandWrite": "f74f29755509918f"}, handed: map[string]HandOff{
				"api.handMoveCheck": {Reason: "a corpus row of the judgecarry tree: handed the later call's own operand"}}},
			{"api.handReceiverProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "3057a9a14f78bbaf", holds: map[string]string{
				"api.handReceiverJudged": "3e691200521c87ca", "api.handReceiverWrite": "5272486bd16497a0"}, handed: map[string]HandOff{
				"api.pinnedMove.handOwnCheck": {Reason: "a corpus row of the judgecarry tree: its receiver is the later call's operand"}}},
			{"api.handWrittenProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "4820ea728eacbfbc", holds: map[string]string{
				"api.handWrittenJudged": "d7d27c1c53b5a584", "api.handWrittenWrite": "4cd39ebc58b53bc4", "api.newHandBasis": "67fa05c70af4965b"},
				handed: map[string]HandOff{"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the basis is written between its build and the hand-off",
					Builders: map[string]string{"api.newHandBasis": "67fa05c70af4965b"}}}},
			{"api.handPairedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "82a95b80fc447c71", holds: map[string]string{
				"api.handPairedJudged": "ce6694f887ceaaa7", "api.handPairedWrite": "760421681cac470f", "api.pairBasis": "7be83afa7b4e3fa7",
				"api.pairedBasis": "68880c1239533340"}, handed: map[string]HandOff{
				"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the builder takes its basis as one of two call results",
					Builders: map[string]string{"api.pairedBasis": "68880c1239533340"}}}},
			{"api.handRangedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "72d883bf213295a2", holds: map[string]string{
				"api.handRangedJudged": "3cb6f993c1deda3e", "api.handRangedWrite": "e5dc15470f1e1f3c", "api.rangedBasis": "be42112cc4c6eaca"},
				handed: map[string]HandOff{"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the builder takes its basis from what it ranges over",
					Builders: map[string]string{"api.rangedBasis": "be42112cc4c6eaca"}}}},
			{"api.handKeptProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "0ff8dc51793ea4cc", holds: map[string]string{
				"api.handKeptJudged": "096868c3319da662", "api.handKeptWrite": "add5f02c3feefdeb"}, handed: map[string]HandOff{
				"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the builder hands its basis to a method",
					Builders: map[string]string{"api.keptBasis": "d557239b5a4dace0"}}}},
			{"api.handNamedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
				"and holds to the write's position", later: "api.pinnedPlan", code: "4ec9cbe55c7b983d", holds: map[string]string{
				"api.handNamedJudged": "9cd2033edda61123", "api.handNamedWrite": "533be1114e5264e7"}, handed: map[string]HandOff{
				"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the builder takes a name, which holds no reference, as one of two call results",
					Builders: map[string]string{"api.namedBasis": "cec82c2c3e7db2ed"}}}},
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
		atCallReasons: map[string]string{
			"api.claimRefusal":         "a corpus rule of the judgecarry tree",
			"api.askedAboveRefusal":    "a corpus rule of the judgecarry tree",
			"api.heldClaimRefusal":     "a corpus rule of the judgecarry tree",
			"api.droppedAnchorRefusal": "a corpus rule of the judgecarry tree",
			"api.laterMapper":          "a corpus rule of the judgecarry tree",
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
			{site: corpusSite{"api.sendTokenLock", "Exec", 1}, takes: []string{"pg_advisory_xact_lock"}},
		},
		builtReads: map[corpusSite]BuiltRead{
			{"api.readStepsHeld", "Exec", 1}:       {Code: "5038fc2ac5d9beff", Reason: "heldStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsSeeded", "Exec", 1}:     {Code: "58f70c409a8160d6", Reason: "seededStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsLocked", "Exec", 1}:     {Code: "a972c7c008068fc5", Reason: "lockedStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsSeenBefore", "Exec", 1}: {Code: "a196b58ca5046e57", Reason: "seenStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsGuardedPlain", "Exec", 1}: {Code: "a9419b0382765d1e",
				Reason: "guardedStepsStatement reads the keys of the table its caller names, a constant, and seeds nothing where its caller passes false"},
			{"api.readStepsGuardedSeeded", "Exec", 1}: {Code: "50a042866eda7427",
				Reason: "guardedStepsStatement reads the keys of the table its caller names, a constant"},
			{"api.readStepsDigested", "Exec", 1}: {Code: "f7210d8139b460ff",
				Reason: "digestedStepsStatement reads a digest of each key of the table its caller names, a constant"},
			{"api.readStepsDigestedLocked", "Exec", 1}: {Code: "662f026dc0fedb7e",
				Reason: "lockedDigestStatement reads a digest of each key of the table its caller names, a constant"},
			{"api.readStepsSprawled", "Exec", 1}: {Code: "3afc6fbea6f6260a",
				Reason: "sprawledStepsStatement reads digests and columns of each key of the table its caller names, a constant"},
			{"api.readStepsSprawledSeeded", "Exec", 1}: {Code: "d2e6a224171f3914",
				Reason: "sprawledSeededStatement reads the keys of the table its caller names, a constant, and columns of it"},
			{"api.readStepsSprawledDigested", "Exec", 1}: {Code: "05e567925f382fe9",
				Reason: "sprawledDigestStatement reads a digest of each key of the table its caller names, a constant, and columns of it"},
			{"api.readStepsSprawledQualified", "Exec", 1}: {Code: "a9ca30c9d296bbcc",
				Reason: "sprawledQualifiedStatement reads a timestamp and keys and columns of the table its caller names, a constant"},
			{"api.readStepsSprawledQuoted", "Exec", 1}: {Code: "6e4824e4ed6a5a55",
				Reason: "sprawledQuotedStatement reads a timestamp and keys and columns of the table its caller names, a constant"},
			{"api.readStepsSprawledQuotedSchema", "Exec", 1}: {Code: "6c7f71ec3dc1f7f1",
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
	"writesparam": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesFuncResultOnly,
		mappings:        []corpusMapping{frameNoRows},
		paramSent: map[string]ParamSent{
			"timeouts.QueueBound": {Code: "39e7a9a94aa8c6ed", Reason: paramSentReason,
				Functions: []string{dispatchPath + "/timeouts.queueAround", dispatchPath + "/timeouts.Config", dispatchPath + "/timeouts.Save",
					dispatchPath + "/timeouts.Restore", dispatchPath + "/timeouts.before"}},
			"timeouts.QueueSessionBound": {Code: "8d9d05e5b4312bd2", Reason: paramSentReason,
				Functions: []string{dispatchPath + "/timeouts.queueAround", dispatchPath + "/timeouts.SessionConfig", dispatchPath + "/timeouts.Save",
					dispatchPath + "/timeouts.Restore", dispatchPath + "/timeouts.before"}},
			"timeouts.QueueRepinned": {Code: "0123456789abcdef", Reason: paramSentReason,
				Functions: []string{dispatchPath + "/timeouts.queueAround", dispatchPath + "/timeouts.Config", dispatchPath + "/timeouts.Save",
					dispatchPath + "/timeouts.Restore", dispatchPath + "/timeouts.before"}},
		},
		builtReads: map[corpusSite]BuiltRead{
			{"api.readCaseKeys", "Exec", 1}: {Code: "29b143e2e922acf5",
				Reason: "caseKeysStatement reads the keys of the table its caller names, a constant, each through a case expression where named"},
			{"api.readLeafCaseKeys", "Exec", 1}: {Code: "0000000000000000",
				Reason: "leafCaseKeysStatement reads the keys of the table its caller names, a constant, each through a case expression where named",
				Leaves: []string{"the call strings.ToUpper in " + dispatchPath + "/api.leafCaseKeysStatement"}},
		},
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
		atCallReasons: map[string]string{
			"api.checkProvedByCI":       "a corpus rule of the route tree",
			"api.refuseAfterProofNamed": "a corpus rule of the route tree",
		},
	},
	"atcall": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		atCalls: map[corpusSite][]string{
			{function: "api.server.judgeHeld", form: "ruleAtCallOf", ordinal: 1}:          {"plantstore.Store.Hold"},
			{function: "api.server.judgeStamped", form: "ruleAtCallOf", ordinal: 1}:       {"plantstore.Store.Stamp"},
			{function: "api.server.judgeMarked", form: "ruleAtCallOf", ordinal: 1}:        {"plantstore.Store.Mark"},
			{function: "api.server.sealAtCall", form: "ruleAtCallOf", ordinal: 1}:         {"plantstore.Store.Seal"},
			{function: "api.server.judgeLocked", form: "ruleAtCallOf", ordinal: 1}:        {"plantstore.Store.Lock"},
			{function: "api.server.judgeNoted", form: "ruleAtCallOf", ordinal: 1}:         {"plantstore.Store.Note"},
			{function: "api.server.judgeBranchedClose", form: "ruleAtCallOf", ordinal: 1}: {"plantstore.Store.Close"},
			{function: "api.server.judgeReopenedClose", form: "ruleAtCallOf", ordinal: 1}: {"plantstore.Store.Reopen"},
			{function: "api.server.judgeReopenedPlain", form: "ruleAtCallOf", ordinal: 1}: {"plantstore.Store.Reopen"},
			{function: "api.server.judgeArchivedClose", form: "ruleAtCallOf", ordinal: 1}: {"plantstore.Store.Archive"},
			{function: "api.holdAtCall", form: "ruleAtCallOf", ordinal: 1}:                {"plantstore.Store.Hold"},
			{function: "api.stampAtCall", form: "ruleAtCallOf", ordinal: 1}:               {"plantstore.Store.Stamp"},
		},
		bindingStops: map[BindingKey]BindingStop{
			{Route: "POST /api/v2/atcall/transit-held", Judge: "api.server.judgeHeldTransitClose", Leaves: "api.server.heldTransitPlain"}: {
				Transition: "api.heldTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleHeldTransit if (branchedInput).closing then": "8a0ae17ef603b453",
					"api.server.heldTransitClose":                                  "c2fb825f71969abe", "api.server.heldTransitPlain": "220b0f7a334aded4",
					"api.server.runHeldTransit": "b074bc6b6e36db32"}},
			{Route: "POST /api/v2/atcall/transit-held", Judge: "api.server.judgeHeldTransitPlain", Leaves: "api.server.heldTransitClose"}: {
				Transition: "api.heldTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleHeldTransit if (branchedInput).closing else": "1c3f44053be3f019",
					"api.server.heldTransitClose":                                  "c2fb825f71969abe", "api.server.heldTransitPlain": "220b0f7a334aded4",
					"api.server.runHeldTransit": "b074bc6b6e36db32"}},
			{Route: "POST /api/v2/atcall/transit-wrong", Judge: "api.server.judgeWrongTransitClose", Leaves: "api.server.wrongTransitPlain"}: {
				Transition: "api.wrongTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleWrongTransit if (branchedInput).closing then": "e607e19568dad7da",
					"api.server.runWrongTransit":                                    "674ff7c0f48d8e96", "api.server.wrongTransitClose": "ecab5435cb372c9e",
					"api.server.wrongTransitPlain": "525fd9d4e8f3d880", "api.stampTransit": "74e568fbf7c29705"}},
			{Route: "POST /api/v2/atcall/transit-every", Judge: "api.server.judgeEveryTransitClose", Leaves: "api.server.everyTransitOther"}: {
				Transition: "api.everyTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleEveryTransit if (branchedInput).closing then": "fe528b6fa5a8d566",
					"api.server.everyTransitClose":                                  "464d44846bba20f6", "api.server.everyTransitOther": "2127e84a83981fd7",
					"api.server.runEveryTransit": "e95cca4dbab37213"}},
			{Route: "POST /api/v2/atcall/transit-every", Judge: "api.server.judgeEveryTransitPlain", Leaves: "api.server.everyTransitOther"}: {
				Transition: "api.everyTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleEveryTransit if (branchedInput).closing else": "518a30728ec5c615",
					"api.server.everyTransitPlain":                                  "74915566c49fba2d", "api.server.everyTransitOther": "2127e84a83981fd7",
					"api.server.runEveryTransit": "e95cca4dbab37213"}},
			{Route: "POST /api/v2/atcall/transit-saved", Judge: "api.server.judgeSavedTransitClose", Leaves: "api.server.savedTransitPlain"}: {
				Transition: "api.savedTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleSavedTransit if (branchedInput).closing then": "7df753f78552310a",
					"api.server.runSavedTransit":                                    "6f9cba73a9a81b55", "api.server.savedTransitPlain": "e54d4d142c68b8e1"}},
			{Route: "POST /api/v2/atcall/transit-retargeted", Judge: "api.server.judgeRetargetTransitClose", Leaves: "api.server.retargetTransitPlain"}: {
				Transition: "api.retargetTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleRetargetTransit if (branchedInput).closing then": "6ba7aa5b0e986089",
					"api.server.retargetTransitClose":                                  "3ad5450e25d2957f", "api.server.retargetTransitPlain": "8ce31cddcf8b97bf",
					"api.server.runRetargetTransit": "7e098d3e3a16f98e"}},
			{Route: "POST /api/v2/atcall/transit-fallback", Judge: "api.server.judgeFallbackTransitClose", Leaves: "api.server.fallbackTransitPlain"}: {
				Transition: "api.fallbackTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleFallbackTransit if (branchedInput).closing then": "070dc1785ef03356",
					"api.server.fallbackTransitClose":                                  "19d76fdd31b9d930", "api.server.fallbackTransitPlain": "e4ddb6f9e5e6d582",
					"api.server.runFallbackTransit": "7b9e3c6095ff483f"}},
			{Route: "POST /api/v2/atcall/transit-embedded", Judge: "api.server.judgeEmbeddedTransitClose", Leaves: "api.server.embeddedTransitPlain"}: {
				Transition: "api.embeddedTransit", Reason: "a corpus row of the atcall tree", Code: map[string]string{
					"api.server.handleEmbeddedTransit if (branchedInput).closing then": "0e5e1313bc16faa0",
					"api.server.embeddedTransitClose":                                  "f2b9fbd40acc91df", "api.server.embeddedTransitPlain": "a4a205f942a8587a",
					"api.server.runEmbeddedTransit": "717932d80ee587e1"}},
		},
		atCallReasons: map[string]string{
			"plantstore.Store.Hold":    "a corpus rule of the atcall tree",
			"plantstore.Store.Stamp":   "a corpus rule of the atcall tree",
			"plantstore.Store.Mark":    "a corpus rule of the atcall tree",
			"plantstore.Store.Seal":    "a corpus rule of the atcall tree",
			"plantstore.Store.Lock":    "a corpus rule of the atcall tree",
			"plantstore.Store.Close":   "a corpus rule of the atcall tree",
			"plantstore.Store.Reopen":  "a corpus rule of the atcall tree",
			"plantstore.Store.Archive": "a corpus rule of the atcall tree",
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
		renderings: map[string]CarryEntry{
			"api.namingLost.Error": {Code: "c85022b30069c1db", Reason: "viewerReads only filters which people of the project it renders; " +
				"it returns a string and makes no refusal"},
		},
		mappings: []corpusMapping{
			frameNoRows,
		},
		writerReads: map[string]corpusWriterRead{
			"api.server.shownParticipants": {reason: "it reads the people of the lost edit's project only where viewerReads admits that project, and keeps the " +
				"error's own participants", code: "3be0b08ad981eab7"},
			"api.server.throughParticipants": {reason: "it reads the people of the lost edit's project only where viewerReads admits that project, and " +
				"answers the error as handed or a copy with no participants", code: "ae37e4489f2cab0f"},
			"api.server.pinnedParticipants": {reason: "it reads the people of the lost edit's project only where viewerReads admits that project, and " +
				"keeps the error's own participants", code: "0123456789abcdef"},
			"api.server.quietParticipants":   {reason: "it answers a copy of the lost edit with no participants", code: "b849145392f1eb78"},
			"api.server.literalParticipants": {reason: "it reads the people of the lost edit's project only where viewerReads admits that project, in a function literal it calls, and keeps the error's own participants", code: "08bf9a05a1be4e11"},
			"api.recipientAnswer.writeJSON": {reason: "it reads rows only for a status from 200 to 299, and hands any other status to WriteJSON on the " +
				"writer it wraps before any read; a refusal is no such status", code: "831b41bba0ae5460"},
			"api.server.relayedParticipants": {reason: "it answers what shownParticipants answers", code: "ddd8bb338f859b08"},
			"api.server.storedParticipants": {reason: "it answers the lost edit as handed, and keeps beside it a reload that reads the people of " +
				"its project, which nothing runs", code: "c8cf22fe343f9d64"},
			"api.server.keptParticipants": {reason: "it reads the people of the lost edit's project, through keptNames, only where viewerReads " +
				"admits that project, and keeps the error's own participants", code: "5ad32107731908fb",
				beneath: map[string]string{"api.server.keptNames": "0caec2187cbeafb3"}},
			"api.server.changedParticipants": {reason: "it reads the people of the lost edit's project, through changedNames, only where " +
				"viewerReads admits that project, and keeps the error's own participants", code: "46c10b6c0624d521",
				beneath: map[string]string{"api.server.changedNames": "b3ec487d4c0c8e5f"}},
			"api.server.unpinnedParticipants": {reason: "it reads the people of the lost edit's project, through unpinnedNames, only where " +
				"viewerReads admits that project, and keeps the error's own participants", code: "fffb95bcda6a7c2e"},
			"api.server.overPinnedParticipants": {reason: "it reads the people of the lost edit's project only where viewerReads admits that " +
				"project, and keeps the error's own participants", code: "b54d8905b3949787",
				beneath: map[string]string{"api.server.keptNames": "426868e85933cccd"}},
			"api.server.poolParticipants": {reason: "it reads the people of the lost edit's project, through poolNames on the module's pool and " +
				"queryerNames on its Queryer, only where viewerReads admits that project, and keeps the error's own participants",
				code: "17f7fd5317229daf", beneath: map[string]string{"api.server.poolNames": "7c85198bea7ee643", "api.server.queryerNames": "8bf40820c0cb0dc4"}},
			"api.namedLostPeople": {reason: "it reads whether the project the lost edit names holds people only where viewerReads admits that " +
				"project, and the error's text says only that", code: "259e3f19452b1e84"},
			"api.server.opaqueParticipants": {reason: "it reads the people of the lost edit's project only where viewerReads admits that project, and " +
				"answers only a text", code: "9852dd45d67f0c6d"},
			"api.server.appliedParticipants": {reason: "it reads the people of the lost edit's project only where viewerReads admits that project, and " +
				"answers only a text", code: "fcc9526d4571646e"},
		},
	},
	"shared": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings:        []corpusMapping{frameNoRows},
		requestScoped: map[string]string{
			"store.beforeRequestWriteCommitKey": "WithBeforeRequestWriteCommit chains a route's step onto its request's context, which only that " +
				"request's own path holds",
		},
		requestStrips: map[string]string{
			"store.WithoutRequestWriteCommit": "store.beforeRequestWriteCommitKey",
		},
	},
	"readfirst": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings:        []corpusMapping{frameNoRows},
		rowIndependent:  map[string]string{},
	},
}
