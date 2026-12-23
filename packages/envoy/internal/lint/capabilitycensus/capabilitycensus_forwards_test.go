package capabilitycensus

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

// The census over the forwards tree (testdata/forwards) under its table (forwarded): an error a
// handler hands the writer through a helper, the stops that hold a read's not-found, the facts a
// route stop leans on, and the server's whole program its pass checks.

// forwarded is the census of the forwards module: a route stop of keep on one route; one-row
// stops of pinnedRow's statement, of stalePinned's statement before its edit and of
// updatedPinned's UPDATE (onerow.go), and of the INSERT ... RETURNING a package outside api reads
// through a scan helper after a read whose not-found a switch answers (indexer/deploys.go);
// built-statement stops (built.go); same-read stops of a SELECT, of an UPDATE (sameread.go) and
// of two statements built at run time (built.go); site stops that pin the code that builds an
// upsert, one of them before its edit (built.go); writeHandlerError's mapping of
// pgx.ErrNoRows; indexer.Endpoint.Token, a field main wires in and the program writes too, with
// main's function that stores it pinned (dial); strings, a package whose calls compute only their
// result; and indexer.Steps, whose values each route's handler and the package's wiring make for
// their own run.
var forwarded = Census{
	StatusAnswerers: answerers,
	Mappings:        []Mapping{noRowsMapping},
	DepsFields:      map[string]string{endpointToken: "main sets a literal that indexes"},
	MainHashes:      map[string]string{endpointToken: dialHash},
	ResultOnly:      map[string]string{"strings": "its functions compute their result from their arguments"},
	RequestScoped:   map[string]string{"indexer.Steps": "each route's handler and bootBoth declare their own Steps and run it before they return"},
	Walk: map[string]WalkStop{
		"api.stoppedStep": {Kind: Holds, Reason: "the literal it returns runs a step the forwards module stops"},
		"api.peek":        {Kind: Holds, Reason: "it reads the title and the count of a key, and its caller drops what it returns"},
	},
	Routes: map[string]map[string]RouteStop{
		"POST /api/v2/forwards/cut": {"api.keep": {Kind: Holds, Reason: "it returns the error it is given, which the route's step never meets"}},
	},
	Sites: map[string]map[string]SiteStop{
		"api.server.handleEncoded": {"": {Count: 1, Reason: "json.Marshal's error, its origin's kind's reason"}},
		"api.server.handleDecoded": {"": {Count: 1, Reason: "json.Unmarshal's error, whose kind no reason holds"}},
		"api.upsertTitle":          {"NOT_FOUND": {Count: 1, Reason: upsertReason, Code: "3d4228b9014cd075", Insert: "rows"}},
		"api.upsertStale":          {"NOT_FOUND": {Count: 1, Reason: upsertReason, Code: "0000000000000000", Insert: "rows"}},
	},
	Origins: map[string]string{"call encoding/json.Marshal": "the forwards module marshals a request's text"},
	OneRow: map[string]map[string]OneRowStop{
		"api.handedRow":        {"f0528dc1d8f1d357": {Reason: withOneRow}},
		"api.pinnedRow":        {"f0528dc1d8f1d357": {Reason: withOneRow}},
		"api.stalePinned":      {"f0528dc1d8f1d357": {Reason: withOneRow}},
		"api.updatedPinned":    {"875b7d91512fb180": {Reason: "the key names one row"}},
		"indexer.RecordDeploy": {"0154d25375bc98b7": {Reason: oneValuesRow, Insert: "deploys"}},
	},
	Built: map[string]map[string]string{
		"api.builtLimited": {"0000000000000000": "its limit is whatever the request names"},
		"api.builtTitle":   {"9beb79b99681b310": "it selects from (select 1) with only a left join, so it answers that one row"},
	},
	SameRead: map[string]map[string]SameReadStop{
		"api.laterName": {"5d8ce4eb86c50a77": {Earlier: map[string]string{"api.earlierTitle": "70d9814d5d9286b4"},
			Reason: "earlierTitle reads the row by the same key first, and this read selects it by that key"}},
		"api.laterClaim": {"875b7d91512fb180": {Earlier: map[string]string{"api.earlierTitle": "70d9814d5d9286b4"},
			Reason: "earlierTitle reads the row by the same key first, and this update matches it by that key"}},
		"api.builtRow": {"2fdaca2615b6b111": {Earlier: map[string]string{"api.builtRow": ""},
			Reason: "the judge runs the same read first, by the same key"}},
		"api.builtOther": {"d68c9a273211de6a": {Earlier: map[string]string{"api.earlierTitle": ""},
			Reason: "earlierTitle reads the row by the same key first"}},
		"api.twoPaths": {"70d9814d5d9286b4": {Earlier: map[string]string{"api.earlierTitle": "70d9814d5d9286b4"},
			Reason: "earlierTitle reads the row by the same statement first"}},
		"api.twoPathsPinned": {
			"70d9814d5d9286b4": {Earlier: map[string]string{"api.earlierTitle": "70d9814d5d9286b4"}, Reason: "earlierTitle reads the row by the same statement first"},
			"36678b79adc75e18": {Earlier: map[string]string{"api.earlierTitle": ""}, Reason: "earlierTitle reads the row first, and this read finds it by its name"},
		},
		"api.stepRead": {"70d9814d5d9286b4": {Earlier: map[string]string{"api.stepRead": ""},
			Reason: "judgeStep reads the step's target by this same read first"}},
		"api.stepOther": {"5d8ce4eb86c50a77": {Earlier: map[string]string{"api.stepRead": ""},
			Reason: "judgeStep reads the step's target first, by another statement"}},
		"api.parentTitle": {"354139c9a3b6a162": {Earlier: map[string]string{"api.childParent": ""},
			ForeignKeys: []ForeignKey{{Constraint: "children_parent_id_fkey", Column: "children.parent_id", Key: "parents.id"}},
			Reason:      "childParent reads the child first, whose parent_id this read selects by, and the foreign key keeps that parent while the child stands"}},
	},
}

// endpointToken is the forwards module's field main wires in that the program writes too, and
// dialHash the hash of main's dial, which stores it.
const (
	endpointToken = "indexer.Endpoint.Token"
	dialHash      = "9dae6b392ef96bf2"
)

// upsertReason is why the forwards module's upsert answers one row.
const upsertReason = "its one VALUES row is inserted, or on its key's conflict the stored row is updated with no WHERE; either is returned"

// withOneRow is why the forwards module's WITH statement answers one row.
const withOneRow = "its WITH binds one row, and the select over it has no FROM"

// noRowsMapping is the test trees' named mapping of pgx.ErrNoRows, which their writeHandlerError
// answers 404 NOT_FOUND.
var noRowsMapping = Mapping{In: handlerErrorName, Err: notFoundName, Code: "NOT_FOUND", Reason: "a read of a row the request names that no row holds"}

// An error a handler hands a helper that hands it to the writer through its parameter keeps what
// the path to the writer carries (testdata/forwards): a read's not-found the helper tests and
// leaves is no 404, and one a route stop returns on the way is that stop's on its route. The 404
// belongs to the routes whose walk runs the function that hands the writer the read's error, so
// the read both routes run is a rule only where its error is answered. A sentinel the writer maps
// only through a helper it decides through (one whose result replaces the error, one whose results
// it tests) is a refusal with that helper's code; and an error that comes back through func
// parameters of another package is followed into the function passed there, so a sentinel no
// writer maps carries no refusal (POST /api/v2/forwards/validate reports nothing). A variable
// assigned twice carries to a read only the values that reach it, and its test of pgx.ErrNoRows
// holds where nothing assigns it after the test (claimRow is silent, reclaimRow is not), as does a
// test through a helper of the package whose one return holds wherever the error is a not-found
// (scanKey is silent, scanKeyTwice, whose helper needs a second condition, is not). A one-row
// stop makes its statement's not-found the database's own (pinnedRow), also where the function
// that runs the QueryRow hands the row to another's Scan (handedRow), and one whose statement was
// edited after its pin is a fault, with the read's 404 (stalePinned). A read's not-found beneath
// an entry of another package is a rule only where the walk runs the function that hands the
// writer the error (indexer.Index logs it and is silent; indexer.ReadTitle is not). A statement
// built at run time is held by a built-statement stop that pins the code that builds it
// (builtTitle; fromKey, another caller of its builder, feeds it nothing, since a builder's
// parameters bind to the arguments of the call the follow enters it by), and one
// whose text takes a request's value cannot be pinned (builtLimited). A row
// read again after an earlier read is held by a same-read stop where the route's judge reaches
// the earlier read (POST /api/v2/forwards/reread), and is a fault where it does not. A same-read
// stop holds an UPDATE ... RETURNING by its statement's hash (laterClaim), which a one-row stop
// cannot hold (updatedPinned, a fault, with the read's 404). One of a statement built at run time
// pins the code that builds it, and leans only on the same read function (builtRow) or on one
// whose statement the same code builds: an earlier read of another statement is a fault
// (builtOther). A site stop that pins the code that builds its function's statements holds the
// read's not-found while that code hashes as pinned (upsertTitle), and is a fault after an edit
// (upsertStale). judgeStep's own read of a step's target, which runs before every judge, is an
// earlier read where it is the write's read again (stepRead), and not where it reads the row by
// another statement (stepOther, a fault). A site stop of a code the census cannot read holds
// each origin its function hands a writer, pinned once under its kind with a reason for the kind
// (handleEncoded); an origin whose kind has no reason, and one no pin holds, are faults
// (handleDecoded). The census follows a row to its QueryRow where it is handed straight from the
// QueryRow into a helper of another package (indexer.HandedTitle), scanned into a slice its
// function builds of local addresses and of its variadic parameter (scanInto, unread where a call
// gives that parameter a destination that is not inert: handleSpreadNoted), also where a wrapper
// spreads its own variadic parameter on and its caller gives it the destinations (scanWrapped:
// wrappedRow's are inert, handleWrappedNoted's are not), scanned into the fields a method lists
// (methodRow), and given by a QueryRow on each of two paths, each read pinned on its own (twoPaths
// pins one statement, twoPathsPinned both). A field the table names a field main wires in holds
// what the program writes there too, so indexer.Dial's call of a token the program writes as a
// value the census cannot follow reports. The cancel function a context.WithTimeout call given a
// context answers runs the Value of each type of the module that implements context.Context, so
// the refusal answeringContext's Value writes is a rule of the route whose handler defers that
// cancel (POST /api/v2/forwards/cancel). A stop holds a read's not-found only where it reaches a
// writer through the stop: walk stop api.peek holds readCount's, which it returns, and not
// readTitle's, which it drops and which handleAnswered alone hands a writer. A step a route hands
// a setter is entered on every route that calls through what holds it where the setter stores it
// into a value of a type Census.RequestScoped does not name (hookList, a field of the server:
// hooks-run reaches the HookB that hooks-add stores), and only on the route that makes the call
// where it stores into a value of a type the table names, whoever else makes such a call
// (later-both, through AddBoth, and the package's wiring, bootBoth, each store LaterBoth into a
// Steps of their own: steps-other, which runs a Steps of its own, does not reach LaterBoth). Later is
// no such type (Startup, a package-level Later, outlives any run), so each later-* route's run of a
// Later reaches every step a route or the wiring gives a Later.
func TestAReadsNotFoundIsARuleOnlyWhereAWriterAnswersIt(t *testing.T) {
	t.Parallel()
	rows, decides, onerow := "internal/dispatch/api/rows.go", "internal/dispatch/api/decides.go", "internal/dispatch/api/onerow.go"
	indexer, built, follows := "internal/dispatch/indexer/indexer.go", "internal/dispatch/api/built.go", "internal/dispatch/api/follows.go"
	funcvalues, steps := "internal/dispatch/api/funcvalues.go", "internal/dispatch/indexer/steps.go"
	narrowing, narrowed := "internal/dispatch/api/narrowing.go", "internal/dispatch/indexer/narrowing.go"
	titleStep := "the function literal #1 in indexer.TitleStep (" + steps + ":52) 404 NOT_FOUND"
	laterAll := "404 NOT_FOUND; beneath it indexer.LaterOther (" + narrowed + ":66) 404 NOT_FOUND; indexer.LaterOwn (" + narrowed + ":61) 404 NOT_FOUND; " +
		"indexer.LaterStartup (" + narrowed + ":71) 404 NOT_FOUND"
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(held(t, forwarded, "forwards")), linttest.Unmatched, apiTree),
		reported(built, 112, checkStop, "api.upsertStale", "its site stop of NOT_FOUND pins the code that builds its statements as 0000000000000000, "+
			"and that code now hashes to 908ca4aee3f99c6a"),
		reported(built, 1, checkHeld, "call encoding/json.Unmarshal", "the origin pins of call encoding/json.Unmarshal hold none of these; "+
			"the site stops now reach api.server.handleDecoded call encoding/json.Unmarshal error (1)"),
		reported(built, 1, checkStop, "call encoding/json.Unmarshal", "a site stop of a code the census cannot read holds origins of this kind, which "+
			"Census.Origins gives no reason"),
		handler(built, 45, "POST /api/v2/forwards/limited", "api.builtLimited", "404 NOT_FOUND"),
		reported(built, 45, checkStop, "api.builtLimited", "its built-statement stop 0000000000000000 cannot pin a statement it builds at run time, whose text takes "+
			"the local count, which a result of a call gives in github.com/sjawhar/envoy/internal/dispatch/api.server.handleLimited, which no hash of code holds"),
		reported(built, 80, checkStop, "api.builtOther", "its same-read stop of the statement built at run time as d68c9a273211de6a leans on api.earlierTitle, "+
			"which is neither the same read function nor a read whose statement the same code builds"),
		reported("internal/dispatch/api/cancel.go", 17, checkMatrix, "api.answeringContext.Value", "POST /api/v2/forwards/cancel: api.answeringContext.Value "+
			"has no state in a capabilityMatrixStates literal"),
		handler("internal/dispatch/api/cancel.go", 17, "POST /api/v2/forwards/cancel", "api.answeringContext.Value", "409 (no code)"),
		handler(decides, 33, "POST /api/v2/forwards/retired", "api.checkRetired", "409 ISSUE_CLOSED"),
		handler(decides, 40, "POST /api/v2/forwards/run", "api.checkSchema", "409 DOC_SCHEMA"),
		handler(decides, 40, "POST /api/v2/forwards/schema", "api.checkSchema", "409 DOC_SCHEMA"),
		handler(follows, 151, "POST /api/v2/forwards/wrapped-noted", "api.server.handleWrappedNoted", "a code it cannot read"),
		handler(follows, 25, "POST /api/v2/forwards/spread-row", "api.scanInto", "404 NOT_FOUND"),
		handler(follows, 25, "POST /api/v2/forwards/wrapped-row", "api.scanInto", "404 NOT_FOUND"),
		handler(follows, 60, "POST /api/v2/forwards/spread-noted", "api.server.handleSpreadNoted", "a code it cannot read"),
		handler(follows, 73, "POST /api/v2/forwards/method-row", "api.methodRow", "404 NOT_FOUND"),
		handler(follows, 86, "POST /api/v2/forwards/two-paths", "api.twoPaths", "404 NOT_FOUND"),
		handler(funcvalues, 21, "POST /api/v2/forwards/flusher", "api.server.handleFlusher", "a code it cannot read"),
		handler(funcvalues, 69, "POST /api/v2/forwards/open-step", "api.server.handleOpenStep", "a code it cannot read"),
		handler(narrowing, 113, "POST /api/v2/forwards/generic-collect", "api.server.handleGenericCollect", "a code it cannot read"),
		reported(narrowing, 23, checkUnread, "api.runCaptured", "it calls its parameter step, which api.server.handleCapturedLocal passes the local variable step"),
		handler(narrowing, 79, "POST /api/v2/forwards/closers-own", "api.server.handleClosersOwn", "a code it cannot read"),
		handler(narrowing, 86, "POST /api/v2/forwards/closers-other", "api.server.handleClosersOther", "a code it cannot read"),
		handler(narrowing, 97, "POST /api/v2/forwards/stopped-literal", "api.server.handleStoppedLiteral", "a code it cannot read"),
		reported(narrowing, 98, checkUnread, "api.server.handleStoppedLiteral", "it calls stoppedStep(), a func value the census cannot follow"),
		handler(onerow, 138, "POST /api/v2/forwards/keyed-twice", "api.scanKeyTwice", "404 NOT_FOUND"),
		handler(onerow, 167, "POST /api/v2/forwards/updated", "api.updatedPinned", "404 NOT_FOUND"),
		reported(onerow, 167, checkStop, "api.updatedPinned", "its one-row stop pins the statement 875b7d91512fb180, which a one-row stop cannot hold"),
		handler(onerow, 40, "POST /api/v2/forwards/reclaim", "api.reclaimRow", "404 NOT_FOUND"),
		handler(onerow, 71, "POST /api/v2/forwards/stale", "api.stalePinned", "404 NOT_FOUND"),
		reported(onerow, 71, checkStop, "api.stalePinned", "its one-row stop pins the statement f0528dc1d8f1d357, which no read of one row in it runs; "+
			"the statements of its reads a one-row stop can pin (a SELECT, or an INSERT ... RETURNING of one VALUES row with no ON CONFLICT) hash to 95fcf424d331c193"),
		handler(rows, 15, "POST /api/v2/forwards/answered", "api.readTitle", "404 NOT_FOUND"),
		handler(rows, 48, "POST /api/v2/forwards/uncut", "api.readCount", "404 NOT_FOUND"),
		reported("internal/dispatch/api/sameread.go", 16, checkStop, "api.laterName", "POST /api/v2/forwards/reread-unjudged: its same-read stop of the statement "+
			"5d8ce4eb86c50a77 leans on api.earlierTitle, which the route's judge does not reach"),
		reported("internal/dispatch/api/sameread.go", 74, checkStop, "api.stepOther", "POST /api/v2/forwards/step-other: its same-read stop of the statement "+
			"5d8ce4eb86c50a77 leans on api.stepRead, which the route's judge does not reach"),
		reported("internal/dispatch/indexer/endpoints.go", 16, checkUnread, "indexer.Dial", "it calls e.Token, a func value the census cannot follow"),
		handler(indexer, 14, "POST /api/v2/forwards/titled", "indexer.ReadTitle", "404 NOT_FOUND; beneath it indexer.ReadTitle ("+indexer+":14) 404 NOT_FOUND"),
		handler(indexer, 35, "POST /api/v2/forwards/handed-title", "indexer.HandedTitle", "404 NOT_FOUND; beneath it indexer.scanTitle ("+indexer+":27) 404 NOT_FOUND"),
		handler(narrowed, 109, "POST /api/v2/forwards/closers-own", "indexer.closeAssigned.Close", "409 STEP_REFUSED; beneath it indexer.closeAssigned.Close ("+narrowed+":109) 409 STEP_REFUSED"),
		handler(narrowed, 112, "POST /api/v2/forwards/closers-own", "indexer.closeArgument.Close", "409 STEP_REFUSED; beneath it indexer.closeArgument.Close ("+narrowed+":112) 409 STEP_REFUSED"),
		handler(narrowed, 115, "POST /api/v2/forwards/closers-own", "indexer.closeReturned.Close", "409 STEP_REFUSED; beneath it indexer.closeReturned.Close ("+narrowed+":115) 409 STEP_REFUSED"),
		handler(narrowed, 118, "POST /api/v2/forwards/closers-own", "indexer.closeField.Close", "409 STEP_REFUSED; beneath it indexer.closeField.Close ("+narrowed+":118) 409 STEP_REFUSED"),
		handler(narrowed, 119, "POST /api/v2/forwards/closers-own", "indexer.closeMapped.Close", "409 STEP_REFUSED; beneath it indexer.closeMapped.Close ("+narrowed+":119) 409 STEP_REFUSED"),
		handler(narrowed, 120, "POST /api/v2/forwards/closers-own", "indexer.closeSliced.Close", "409 STEP_REFUSED; beneath it indexer.closeSliced.Close ("+narrowed+":120) 409 STEP_REFUSED"),
		handler(narrowed, 121, "POST /api/v2/forwards/closers-own", "indexer.closeSent.Close", "409 STEP_REFUSED; beneath it indexer.closeSent.Close ("+narrowed+":121) 409 STEP_REFUSED"),
		handler(narrowed, 122, "POST /api/v2/forwards/closers-own", "indexer.closeGeneric.Close", "409 STEP_REFUSED; beneath it indexer.closeGeneric.Close ("+narrowed+":122) 409 STEP_REFUSED"),
		handler(narrowed, 125, "POST /api/v2/forwards/closers-other", "indexer.closeOther.Close", "409 STEP_REFUSED; beneath it indexer.closeOther.Close ("+narrowed+":125) 409 STEP_REFUSED"),
		handler(narrowed, 126, "POST /api/v2/forwards/closers-other", "indexer.closeStartup.Close", "409 STEP_REFUSED; beneath it indexer.closeStartup.Close ("+narrowed+":126) 409 STEP_REFUSED"),
		handler(narrowed, 126, "POST /api/v2/forwards/closers-own", "indexer.closeStartup.Close", "409 STEP_REFUSED; beneath it indexer.closeStartup.Close ("+narrowed+":126) 409 STEP_REFUSED"),
		handler(narrowed, 199, "POST /api/v2/forwards/table-step", "indexer.TableStep", "409 STEP_REFUSED; beneath it indexer.TableStep ("+narrowed+":199) 409 STEP_REFUSED"),
		handler(narrowed, 208, "POST /api/v2/forwards/closers-own", "indexer.closeTyped.Close", "409 STEP_REFUSED; beneath it indexer.closeTyped.Close ("+narrowed+":208) 409 STEP_REFUSED"),
		handler(narrowed, 247, "POST /api/v2/forwards/later-both", "indexer.AddBoth", "404 NOT_FOUND; beneath it indexer.LaterBoth ("+narrowed+":241) 404 NOT_FOUND"),
		handler(narrowed, 24, "POST /api/v2/forwards/stepper", "indexer.poolStepper.Step", "404 NOT_FOUND; beneath it indexer.poolStepper.Step ("+narrowed+":24) 404 NOT_FOUND"),
		handler(narrowed, 259, "POST /api/v2/forwards/steps-other", "indexer.StepsOther", "404 NOT_FOUND; beneath it indexer.StepsOther ("+narrowed+":259) 404 NOT_FOUND"),
		handler(narrowed, 265, "POST /api/v2/forwards/hooks-run", "indexer.HookB", "404 NOT_FOUND; beneath it indexer.HookB ("+narrowed+":265) 404 NOT_FOUND"),
		handler(narrowed, 33, "POST /api/v2/forwards/captured-local", "indexer.OwnStep", "404 NOT_FOUND; beneath it indexer.OwnStep ("+narrowed+":33) 404 NOT_FOUND"),
		handler(narrowed, 33, "POST /api/v2/forwards/captured-own", "indexer.OwnStep", "404 NOT_FOUND; beneath it indexer.OwnStep ("+narrowed+":33) 404 NOT_FOUND"),
		handler(narrowed, 38, "POST /api/v2/forwards/captured-other", "indexer.OtherStep", "404 NOT_FOUND; beneath it indexer.OtherStep ("+narrowed+":38) 404 NOT_FOUND"),
		handler(narrowed, 50, "POST /api/v2/forwards/later-other", "indexer.Later.Run", laterAll),
		handler(narrowed, 50, "POST /api/v2/forwards/later-own", "indexer.Later.Run", laterAll),
		handler(narrowed, 50, "POST /api/v2/forwards/later-startup", "indexer.Later.Run", laterAll),
		handler(narrowed, 61, "POST /api/v2/forwards/later-own", "indexer.LaterOwn", "404 NOT_FOUND; beneath it indexer.LaterOwn ("+narrowed+":61) 404 NOT_FOUND"),
		handler(narrowed, 66, "POST /api/v2/forwards/later-other", "indexer.LaterOther", "404 NOT_FOUND; beneath it indexer.LaterOther ("+narrowed+":66) 404 NOT_FOUND"),
		handler(steps, 122, "POST /api/v2/forwards/queued-step", "indexer.QueuedStep", "404 NOT_FOUND; beneath it "+titleStep),
		reported(steps, 144, checkUnread, "indexer.OpenStep", "it calls o.step, a func value the census cannot follow"),
		reported(steps, 149, checkUnread, "indexer.OpenedStep", "it calls newOpened(pool).step, a func value the census cannot follow"),
		handler(steps, 167, "POST /api/v2/forwards/kind-step", "indexer.KindStep", "404 NOT_FOUND; beneath it the function literal #2 in steps.go of package indexer ("+steps+
			":160) 404 NOT_FOUND"),
		handler(steps, 20, "POST /api/v2/forwards/titler", "indexer.poolTitler.Title", "404 NOT_FOUND; beneath it indexer.poolTitler.Title ("+steps+":20) 404 NOT_FOUND"),
		handler(steps, 51, "POST /api/v2/forwards/captured-here", "indexer.TitleStep", "404 NOT_FOUND; beneath it "+titleStep),
		reported(steps, 52, checkRule, "indexer.TitleStep", "POST /api/v2/forwards/captured-here: "+titleStep+"; beneath it "+titleStep),
		handler(steps, 59, "POST /api/v2/forwards/returned-step", "indexer.ReturnedStep", "404 NOT_FOUND; beneath it "+titleStep),
		handler(steps, 71, "POST /api/v2/forwards/receiver-step", "indexer.ReceiverStep", "404 NOT_FOUND; beneath it "+titleStep),
		handler(steps, 82, "POST /api/v2/forwards/captured-step", "indexer.UsesCaptured", "404 NOT_FOUND; beneath it "+titleStep),
		handler(steps, 99, "POST /api/v2/forwards/stored-step", "indexer.StoredStep", "404 NOT_FOUND; beneath it the function literal #1 in indexer.newStepper ("+steps+
			":92) 404 NOT_FOUND"),
	)
}

// A route stop's facts hold the module to what its reason reads of the code (testdata/forwards,
// facts.go): a code pin holds while the code hashes as pinned (addKept, and titleColumn, a
// declaration), and is a fault after an edit (dropKept) or where the program holds no one function
// or declaration by its name (noSuchCode); a write of a table the facts name the deleters or the
// inserters of is a fault outside them (strayKept's insert and its truncate), as is a call of a
// function they name the callers of (strayKept's keepGate); a delete of a table of
// Census.Undeleted is a fault anywhere (dropAsk); and a delete of a table named at run time is a
// fault but in a function Census.UnreadDeletes lists (sweepAny; sweepKept is listed), whose entry
// pins the code of the function and of what gives the table's name as a code pin does (sweepKept's
// own holds, sweptTables' is stale). Only the test pass's lines are held here: the plain pass of
// package api reads the same files. The rest of the tree reports what
// TestAReadsNotFoundIsARuleOnlyWhereAWriterAnswersIt holds it to.
func TestEachFactAStopLeansOnIsHeld(t *testing.T) {
	t.Parallel()
	facts, rows := "internal/dispatch/api/facts.go", "internal/dispatch/api/rows.go"
	census := forwarded
	census.Routes = map[string]map[string]RouteStop{
		"POST /api/v2/forwards/cut": {"api.keep": {Kind: Holds, Reason: "it returns the error it is given, which the route's step never meets",
			Facts: Facts{
				Code: map[string]string{"api.addKept": "b4a9e00a62bc5642", "api.titleColumn": "b6cd608dbcda2967", "api.dropKept": "0000000000000000",
					"api.noSuchCode": "1111111111111111"},
				Deleters:  map[string][]string{"kept_rows": {"api.dropKept"}},
				Inserters: map[string][]string{"kept_rows": {"api.addKept"}},
				Callers:   map[string][]string{"api.keepGate": {"api.addKept", "api.dropKept"}},
			}}},
	}
	census.Undeleted = map[string][]string{"asks": {"route POST /api/v2/forwards/cut api.keep"}}
	census.UnreadDeletes = map[string]UnreadDelete{"api.sweepKept": {Reason: "its table is one of sweptTables, kept_rows",
		Code: map[string]string{"api.sweepKept": "de589a8b868145aa", "api.sweptTables": "0000000000000000"}}}
	var got []string
	for _, line := range linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(held(t, census, "forwards")), linttest.Unmatched, apiTree) {
		if strings.HasPrefix(line, pass) && (strings.Contains(line, facts+":") || strings.Contains(line, "pins the code of")) {
			got = append(got, line)
		}
	}
	cut := "the stop of api.keep on POST /api/v2/forwards/cut claims that only "
	pins := "its stop on POST /api/v2/forwards/cut pins the code of "
	linttest.Expect(t, got,
		reported(facts, 22, checkStop, "api.strayKept", "it inserts rows of kept_rows, and "+cut+"api.addKept may insert its rows"),
		reported(facts, 25, checkStop, "api.strayKept", "it deletes rows of kept_rows, and "+cut+"api.dropKept may delete its rows"),
		reported(facts, 26, checkStop, "api.strayKept", "it calls api.keepGate, and "+cut+"api.addKept and api.dropKept may call it"),
		reported(facts, 30, checkStop, "api.dropAsk", "it deletes rows of asks, and route POST /api/v2/forwards/cut api.keep lean on no statement "+
			"of the module deleting a row of it (Census.Undeleted)"),
		reported(facts, 42, checkStop, "api.sweepKept", "its entry of Census.UnreadDeletes pins the code of api.sweptTables as 0000000000000000, "+
			"and that code now hashes to 18c5ff95c23bce5a"),
		reported(facts, 53, checkStop, "api.sweepAny", "it deletes rows of a table it names at run time, which the census cannot read"),
		reported(rows, 54, checkStop, "api.keep", pins+"api.dropKept as 0000000000000000, and that code now hashes to ab04d322a6191f87"),
		reported(rows, 54, checkStop, "api.keep", pins+"api.noSuchCode, which is no one function or package-level declaration of the program"),
	)
}

// A deleter a stop's facts name by its package's path holds only in that package
// (testdata/forwards' two packages named versions): the declaration of DeleteKeptOf in the package
// of that path passes, and the same declaration in the other package is a fault, once for its
// name and once for its value, each a statement of the declaration.
func TestADeleterNamedByItsPathHoldsOnlyInItsPackage(t *testing.T) {
	t.Parallel()
	claimed, other := "github.com/sjawhar/envoy/internal/dispatch/versions", "github.com/sjawhar/envoy/internal/dispatch/kept/versions"
	census := forwarded
	census.Routes = map[string]map[string]RouteStop{
		"POST /api/v2/forwards/cut": {"api.keep": {Kind: Holds, Reason: "it returns the error it is given, which the route's step never meets",
			Facts: Facts{Deleters: map[string][]string{"kept_rows": {"api.dropKept", claimed + ".DeleteKeptOf"}}}}},
	}
	var got []string
	for _, line := range linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(held(t, census, "forwards")), linttest.Unmatched, claimed, other) {
		if _, at, found := strings.Cut(line, ": "); found && strings.Contains(at, "kept_rows") {
			got = append(got, at)
		}
	}
	fault := "internal/dispatch/kept/versions/versions.go:5: capabilitycensus: stop: versions.DeleteKeptOf: it deletes rows of kept_rows, and the stop of " +
		"api.keep on POST /api/v2/forwards/cut claims that only api.dropKept and " + claimed + ".DeleteKeptOf may delete its rows"
	linttest.Expect(t, got, fault, fault)
}

// The module-wide checks read every package the server links (testdata/forwards' cmd/dispatch):
// in a package that package api's program does not hold, the server's pass reports a change to a
// package-level variable of a package outside the module that can hand it code of the module, but
// not a lock's, an assignment of a package-level error of the module after its declaration, a
// type that implements context.Context with an Err of its own while no type of package api's
// program does (a type that only embeds a context is none), a conversion to an interface whose
// calls package api's pass follows, a write of a variable that program writes func values into
// and reads (OnTitle, which indexer.KindStep calls), a call of a function of that program that
// writes its parameter there, one of a function that writes there a literal running a func
// value it captures from what the call passes (notes' indexer.NewNotes), and one of a function
// that hands its parameter on to such a function (gates' first indexer.Gate, which no run of
// that program reaches, and which hands it to keepGated, which writes indexer.gated). A call or
// a read counts only where a walk of the census reaches it, from the handler of a route but a
// GET no row of goingToolRoutesV2 binds, routeLayers, judgeStep or a judge: served's conversion to
// indexer.Pager and write of indexer.OnPage, which no function of package api reaches, its
// conversion to indexer.Bell, which only ringUnwalked reaches, a function of package api no walk
// reaches, and its conversion to indexer.Chime, which only the handler of the unbound GET
// /api/v2/forwards/chime reaches, are not reported, and its conversion to indexer.Gong, which
// judgeTitler alone reaches, is. A type none of whose methods of the interface runs
// something a rule reads (quietTitler), or whose method runs only what it is handed and calls the
// table names as computing only their result (paramSigner), a write of a function that runs
// nothing (indexer.OnQuiet), a write of a field the table names a field main wires in
// (indexer.Endpoint.Token, which main's dial writes), a setter's call that passes only such a
// function (rings' Queue.Add), a call of a function whose literal runs nothing the call hands it
// (notes' indexer.KeyNotes), and a func value that runs nothing handed on to a setter (gates'
// second indexer.Gate) are not reported either, while a type whose method of the interface an
// interface it embeds answers (wrappedTitler), and one whose method also runs a function of the
// module (loudSigner) or a call outside it the table does not name (fileSigner), is. The server
// has test files of its own package, as the real one does, so the checks run once, in its test
// variant, which go vet vets in its place.
func TestTheServedProgramIsCheckedWhole(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(forwarded), linttest.Unmatched, serverTree),
		servedReports...)
}

// servedReports are the reports of the forwards tree's server under its table (forwarded), all in
// the server's test variant.
var servedReports = []string{
	servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: rule: internal/dispatch/served: internal/dispatch/served.erringContext implements context.Context with an Err of its own",
	servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: rule: internal/dispatch/served: it converts internal/dispatch/served.fileSigner to internal/dispatch/indexer.Signer",
	servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: rule: internal/dispatch/served: it converts internal/dispatch/served.gong to internal/dispatch/indexer.Gong",
	servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: rule: internal/dispatch/served: it converts internal/dispatch/served.loudSigner to internal/dispatch/indexer.Signer",
	servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: rule: internal/dispatch/served: it converts internal/dispatch/served.titler to internal/dispatch/indexer.Titler",
	servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: rule: internal/dispatch/served: it converts internal/dispatch/served.wrappedTitler to internal/dispatch/indexer.Titler",
	servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: rule: internal/dispatch/served: it writes internal/dispatch/indexer.OnTitle",
	servedVariant + "internal/dispatch/served/served.go:135: capabilitycensus: rule: served.notes: it calls indexer.NewNotes, which writes internal/dispatch/indexer.Notes.note",
	servedVariant + "internal/dispatch/served/served.go:155: capabilitycensus: rule: served.gates: it calls indexer.Gate, which writes internal/dispatch/indexer.gated",
	servedVariant + "internal/dispatch/served/served.go:18: capabilitycensus: rule: served.installTransport: it changes net/http.DefaultTransport",
	servedVariant + "internal/dispatch/served/served.go:27: capabilitycensus: rule: served.resetServed: it assigns internal/dispatch/served.ErrServed",
	servedVariant + "internal/dispatch/served/served.go:50: capabilitycensus: rule: served.install: it calls indexer.Queue.Add, which writes internal/dispatch/indexer.Queue.steps",
}

// servedVariant is how a report of the server's test variant begins.
const servedVariant = "cmd/dispatch [cmd/dispatch.test]: "

// Each interface Census.Implementers names lists every type of the server's whole program whose
// method of it runs something a rule reads: the server's pass reports a type the list misses
// (served.pinger, an indexer.Pinger in a package package api's program does not hold), a type it
// names that is no such type (served.titler), and an entry that names no interface the program
// holds (served.Absent); it is silent where the list is whole.
func TestEachInterfaceTheTableNamesListsTheServersWholeProgram(t *testing.T) {
	t.Parallel()
	whole := forwarded
	whole.Implementers = map[string][]string{"indexer.Pinger": {"served.pinger"}}
	dir := filepath.Join(analysistest.TestData(), "forwards")
	linttest.Expect(t, linttest.Reported(t, dir, newAnalyzer(whole), linttest.Unmatched, serverTree), servedReports...)
	wrong := forwarded
	wrong.Implementers = map[string][]string{"indexer.Pinger": {"served.titler"}, "served.Absent": nil}
	linttest.Expect(t, linttest.Reported(t, dir, newAnalyzer(wrong), linttest.Unmatched, serverTree), slices.Concat(servedReports[:7], []string{
		servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: unread: indexer.Pinger: Census.Implementers lists served.titler, which is no type of the server's " +
			"program whose method of it runs something a rule reads",
		servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: unread: indexer.Pinger: served.pinger implements it with a method that runs something a rule reads, " +
			"and Census.Implementers does not list it",
		servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: unread: served.Absent: Census.Implementers names it, and the server's program holds no " +
			"interface of that name",
	}, servedReports[7:])...)
}

// Each field the table names a field main wires in pins main's functions that store it
// (Census.MainHashes): the server's pass is silent where they hash as pinned (served.Options.Now,
// which wire stores, and which a test file stores too, which the pin leaves out; and
// served.Options.Later, which later stores through served.Wiring's field, which served.Wire copies
// into it), and reports an entry whose functions hash otherwise, naming them and their hash
// (served.Options.Then, pinned before wire changed).
func TestMainsStoresOfAFieldItWiresInArePinned(t *testing.T) {
	t.Parallel()
	wired := forwarded
	wired.DepsFields = map[string]string{
		endpointToken:          forwarded.DepsFields[endpointToken],
		"served.Options.Later": "main sets a literal that answers later, through served.Wiring",
		"served.Options.Now":   "main sets a literal that answers now",
		"served.Options.Then":  "main sets a literal that answers then",
	}
	wired.MainHashes = map[string]string{endpointToken: dialHash, "served.Options.Later": "18401f563c8265c9", "served.Options.Now": "2febdfe7b0a4ae83",
		"served.Options.Then": "0000000000000000"}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(wired), linttest.Unmatched, serverTree),
		slices.Concat(servedReports[:7], []string{
			servedVariant + `cmd/dispatch/main.go:3: capabilitycensus: unread: served.Options.Then: Census.MainHashes pins main's functions that store it at ` +
				`"0000000000000000", and they hash to "2febdfe7b0a4ae83" (wire)`,
		}, servedReports[7:])...)
}

func TestMainWiredDepsInputAliasesKeepCanonicalChecks(t *testing.T) {
	const field = "api.Deps.BeforeCommit"
	const apiSource = `package api

import "net/http"

type DepsInput struct {
	BeforeCommit func() string
	Unsupported func() string
}

type Deps struct {
	BeforeCommit func() string
	Unsupported func() string
}

type inputHooks struct{ beforeCommit func() string }

var wiredInput DepsInput
var wiredDeps Deps
var wiredHooks inputHooks

func NewInputDeps(input DepsInput) Deps {
	return Deps{BeforeCommit: input.BeforeCommit, Unsupported: input.Unsupported}
}

func RegisterInputHooks(deps Deps) {
	hook := deps.BeforeCommit
	wiredHooks.beforeCommit = func() string { return hook() }
}

func (s *server) handleDepsInput(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, wiredInput.BeforeCommit())
	WriteJSON(w, http.StatusOK, wiredHooks.beforeCommit())
	WriteJSON(w, http.StatusOK, wiredDeps.BeforeCommit())
}

func (s *server) judgeDepsInput(input string) (*ruleAtCall, error) { return nil, nil }

func (s *server) handleUnsupportedInput(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, wiredInput.Unsupported())
}

func (s *server) judgeUnsupportedInput(input string) (*ruleAtCall, error) { return nil, nil }

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/deps-input", Handler: s.handleDepsInput, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/unsupported-input", Handler: s.handleUnsupportedInput, Versions: onlyV2}
})

func init() {
	declareCapabilityJudge("POST /api/v2/forwards/deps-input", (*server).judgeDepsInput)
	declareCapabilityJudge("POST /api/v2/forwards/unsupported-input", (*server).judgeUnsupportedInput)
}
`
	const optionsSource = `package served

import "github.com/sjawhar/envoy/internal/dispatch/api"

type AppContextOptions struct{ BeforeCommit func() string }

func BuildInputContext(opts AppContextOptions) api.Deps {
	return api.NewInputDeps(api.DepsInput{BeforeCommit: opts.BeforeCommit})
}
`
	const mainSource = `package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/served"
)

func appContextOptions() served.AppContextOptions {
	return served.AppContextOptions{BeforeCommit: func() string { return "main" }}
}

func prepareInputContext() {
	api.RegisterInputHooks(served.BuildInputContext(appContextOptions()))
}
`
	tree := filepath.Join(analysistest.TestData(), "forwards")
	baseline := linttest.Reported(t, tree, newAnalyzer(held(t, forwarded, "forwards")), linttest.Unmatched, apiTree, serverTree)
	for _, row := range []struct {
		name, extra, want string
	}{
		{name: "main-wired"},
		{name: "module-written", extra: `
var unknownInputCallback func() string

func replaceInputCallback() {
	wiredInput.BeforeCommit = func() string { return unknownInputCallback() }
}
`, want: "api.unknownInputCallback"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := copiedTree(t, tree)
			for name, source := range map[string]string{
				"internal/dispatch/api/z_deps_input.go":       apiSource + row.extra,
				"internal/dispatch/served/z_input_context.go": optionsSource,
				"cmd/dispatch/z_input_context.go":             mainSource,
			} {
				path := filepath.Join(dir, "src", "github.com/sjawhar/envoy", filepath.FromSlash(name))
				if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			tools := filepath.Join(dir, "src", "github.com/sjawhar/envoy/internal/dispatch/goingtools/tools.go")
			source, err := os.ReadFile(tools)
			if err != nil {
				t.Fatal(err)
			}
			source = []byte(strings.Replace(string(source), "var writeRoutesV2 = map[string][]Route{", `var writeRoutesV2 = map[string][]Route{
	"dispatch_forwards_deps_input": {{Method: http.MethodPost, Pattern: "/api/v2/forwards/deps-input"}},
	"dispatch_forwards_unsupported_input": {{Method: http.MethodPost, Pattern: "/api/v2/forwards/unsupported-input"}},`, 1))
			if err := os.WriteFile(tools, source, 0o644); err != nil {
				t.Fatal(err)
			}
			table := held(t, forwarded, "forwards")
			table.DepsFields = map[string]string{
				endpointToken: forwarded.DepsFields[endpointToken],
				field:         "appContextOptions stores the callback through AppContextOptions and DepsInput",
			}
			table.MainHashes = map[string]string{endpointToken: dialHash, field: "0000000000000000"}
			found := linttest.Reported(t, dir, newAnalyzer(table), linttest.Unmatched, apiTree, serverTree)
			remaining := make(map[string]int, len(baseline))
			for _, line := range baseline {
				remaining[line]++
			}
			var admitted, unsupported, pins, module, servedStores []string
			for _, line := range found {
				if remaining[line] > 0 {
					remaining[line]--
					continue
				}
				switch {
				case strings.Contains(line, "Census.MainHashes") && strings.Contains(line, field):
					pins = append(pins, line)
				case strings.Contains(line, "z_deps_input.go:") && strings.Contains(line, "api.server.handleUnsupportedInput:") && strings.Contains(line, "Census.DepsFields"):
					unsupported = append(unsupported, line)
				case strings.Contains(line, "z_deps_input.go:") && row.want != "" && strings.Contains(line, row.want):
					module = append(module, line)
				case row.want != "" && strings.Contains(line, "it writes internal/dispatch/api.DepsInput.BeforeCommit, whose func values"):
					servedStores = append(servedStores, line)
				default:
					admitted = append(admitted, line)
				}
			}
			for line, count := range remaining {
				if count != 0 {
					t.Errorf("the fixture lost an existing diagnostic:\n%s", line)
				}
			}
			if len(admitted) != 0 {
				t.Errorf("the canonical main-wired callback reports:\n%s", strings.Join(admitted, "\n"))
			}
			if len(unsupported) == 0 {
				t.Errorf("an unlisted input field has no canonical dependency diagnostic:\n%s", strings.Join(found, "\n"))
			}
			if len(pins) != 1 || !strings.Contains(pins[0], "(appContextOptions)") || !strings.Contains(pins[0], `pins main's functions that store it at "0000000000000000"`) {
				t.Errorf("the canonical main-writer pin reports %q, want appContextOptions' changed pin", pins)
			}
			if row.want != "" && len(module) == 0 {
				t.Errorf("the module-written input callback is hidden:\n%s", strings.Join(found, "\n"))
			}
			if row.want != "" && len(servedStores) != 1 {
				t.Errorf("the module-written input has %d served-store diagnostics, want one:\n%s", len(servedStores), strings.Join(found, "\n"))
			}
		})
	}
}
