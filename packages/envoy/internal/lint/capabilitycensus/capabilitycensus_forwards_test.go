package capabilitycensus

import (
	"go/ast"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

var forwarded = Census{
	StatusAnswerers: answerers,
	Mappings:        []Mapping{noRowsMapping},
	DepsFields:      map[string]string{endpointToken: "main sets a literal that indexes"},
	MainHashes:      map[string]string{endpointToken: dialHash},
	DepsReads:       map[string]map[string]string{endpointToken: dialReads},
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
		"indexer.RecordDeploy": {"0154d25375bc98b7": {Reason: "an INSERT ... RETURNING of one VALUES row with no ON CONFLICT inserts the row and returns it, or fails with its own error; no trigger or rule of its table drops a row", Insert: "deploys"}},
	},
	Built: map[string]map[string]string{
		"api.builtLimited": {"0000000000000000": "its limit is whatever the request names"},
		"api.builtTitle":   {"6b75551b74159cef": "it selects from (select 1) with only a left join, so it answers that one row"},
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

const (
	endpointToken = "indexer.Endpoint.Token"
	dialHash      = "9dae6b392ef96bf2"
)

const upsertReason = "its one VALUES row is inserted, or on its key's conflict the stored row is updated with no WHERE; either is returned"

const withOneRow = "its WITH binds one row, and the select over it has no FROM"

var noRowsMapping = Mapping{In: handlerErrorName, Err: notFoundName, Code: "NOT_FOUND", Reason: "a read of a row the request names that no row holds"}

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
			"the call r.Header.Get in github.com/sjawhar/envoy/internal/dispatch/api.server.handleLimited; the local count, which a result of a call gives in "+
			"github.com/sjawhar/envoy/internal/dispatch/api.server.handleLimited, which no hash of code holds"),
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
		handler(indexer, 18, "POST /api/v2/forwards/titled", "indexer.ReadTitle", "404 NOT_FOUND; beneath it indexer.ReadTitle ("+indexer+":18) 404 NOT_FOUND"),
		handler(indexer, 39, "POST /api/v2/forwards/handed-title", "indexer.HandedTitle", "404 NOT_FOUND; beneath it indexer.scanTitle ("+indexer+":31) 404 NOT_FOUND"),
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

func TestEachFactAStopLeansOnIsHeld(t *testing.T) {
	t.Parallel()
	facts, rows := "internal/dispatch/api/facts.go", "internal/dispatch/api/rows.go"
	census := forwarded
	census.Routes = map[string]map[string]RouteStop{
		"POST /api/v2/forwards/cut": {"api.keep": {Kind: Holds, Reason: "it returns the error it is given, which the route's step never meets",
			Facts: Facts{
				Code: map[string]string{"api.addKept": "b4a9e00a62bc5642", "api.titleColumn": "b6cd608dbcda2967", "api.dropKept": "0000000000000000",
					"api.noSuchCode": "1111111111111111"},
			}}},
	}
	census.RouteFacts = map[string]map[string]RouteFacts{
		"POST /api/v2/forwards/cut": {"api.keep": {
			Deleters:  map[string][]string{"kept_rows": {"api.dropKept"}},
			Inserters: map[string][]string{"kept_rows": {"api.addKept"}},
			Callers:   map[string][]string{"api.keepGate": {"api.addKept", "api.dropKept"}},
		}},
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
		reported(facts, 16, checkStop, "api.strayKept", "it inserts rows of kept_rows, and "+cut+"api.addKept may insert its rows"),
		reported(facts, 19, checkStop, "api.strayKept", "it deletes rows of kept_rows, and "+cut+"api.dropKept may delete its rows"),
		reported(facts, 20, checkStop, "api.strayKept", "it calls api.keepGate, and "+cut+"api.addKept and api.dropKept may call it"),
		reported(facts, 24, checkStop, "api.dropAsk", "it deletes rows of asks, and route POST /api/v2/forwards/cut api.keep lean on no statement "+
			"of the module deleting a row of it (Census.Undeleted)"),
		reported(facts, 32, checkStop, "api.sweepKept", "its entry of Census.UnreadDeletes pins the code of api.sweptTables as 0000000000000000, "+
			"and that code now hashes to 18c5ff95c23bce5a"),
		reported(facts, 42, checkStop, "api.sweepAny", "it deletes rows of a table it names at run time, which the census cannot read"),
		reported(facts, 59, checkStop, "api.writeClaimedTables", "it deletes rows of asks, and route POST /api/v2/forwards/cut api.keep lean on no statement "+
			"of the module deleting a row of it (Census.Undeleted)"),
		reported(facts, 60, checkStop, "api.writeClaimedTables", "it deletes rows of asks, and route POST /api/v2/forwards/cut api.keep lean on no statement "+
			"of the module deleting a row of it (Census.Undeleted)"),
		reported(facts, 61, checkStop, "api.writeClaimedTables", "it deletes rows of asks, and route POST /api/v2/forwards/cut api.keep lean on no statement "+
			"of the module deleting a row of it (Census.Undeleted)"),
		reported(facts, 62, checkStop, "api.writeClaimedTables", "it deletes rows of asks, and route POST /api/v2/forwards/cut api.keep lean on no statement "+
			"of the module deleting a row of it (Census.Undeleted)"),
		reported(facts, 63, checkStop, "api.writeClaimedTables", "it deletes rows of asks, and route POST /api/v2/forwards/cut api.keep lean on no statement "+
			"of the module deleting a row of it (Census.Undeleted)"),
		reported(facts, 63, checkStop, "api.writeClaimedTables", "it deletes rows of kept_rows, and "+cut+"api.dropKept may delete its rows"),
		reported(facts, 64, checkStop, "api.writeClaimedTables", "it inserts rows of kept_rows, and "+cut+"api.addKept may insert its rows"),
		reported(facts, 65, checkStop, "api.writeClaimedTables", "it inserts rows of kept_rows, and "+cut+"api.addKept may insert its rows"),
		reported(facts, 66, checkStop, "api.writeClaimedTables", "it inserts rows of kept_rows, and "+cut+"api.addKept may insert its rows"),
		reported(rows, 54, checkStop, "api.keep", pins+"api.dropKept as 0000000000000000, and that code now hashes to ab04d322a6191f87"),
		reported(rows, 54, checkStop, "api.keep", pins+"api.noSuchCode, which is no one function or package-level declaration of the program"),
	)
}

func TestADeleterNamedByItsPathHoldsOnlyInItsPackage(t *testing.T) {
	t.Parallel()
	claimed, other := "github.com/sjawhar/envoy/internal/dispatch/versions", "github.com/sjawhar/envoy/internal/dispatch/kept/versions"
	census := forwarded
	census.Routes = map[string]map[string]RouteStop{
		"POST /api/v2/forwards/cut": {"api.keep": {Kind: Holds, Reason: "it returns the error it is given, which the route's step never meets"}},
	}
	census.RouteFacts = map[string]map[string]RouteFacts{
		"POST /api/v2/forwards/cut": {"api.keep": {Deleters: map[string][]string{"kept_rows": {"api.dropKept", claimed + ".DeleteKeptOf"}}}},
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

func TestTheServedProgramIsCheckedWhole(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(forwarded), linttest.Unmatched, serverTree),
		servedReports...)
}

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

const servedVariant = "cmd/dispatch [cmd/dispatch.test]: "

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

var dialReads = map[string]string{"indexer.Index": "e89b501b31db1024", "indexer.ReadTitle": "a3d97bccaf507bea", "main.dial": "879c4d531432edab"}

func TestTheReadsBeneathAFieldMainWiresInArePinned(t *testing.T) {
	t.Parallel()
	moved := forwarded
	moved.DepsReads = map[string]map[string]string{endpointToken: {"indexer.Index": dialReads["indexer.Index"], "indexer.ReadTitle": "0000000000000000"}}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "forwards"), newAnalyzer(moved), linttest.Unmatched, serverTree),
		slices.Concat(servedReports[:7], []string{
			servedVariant + "cmd/dispatch/main.go:3: capabilitycensus: unread: " + endpointToken + ": Census.DepsReads pins the code beneath main's " +
				"implementation of it that reads rows as indexer.Index e89b501b31db1024, indexer.ReadTitle 0000000000000000, and it now hashes to " +
				"indexer.Index e89b501b31db1024, indexer.ReadTitle a3d97bccaf507bea, main.dial 879c4d531432edab",
		}, servedReports[7:])...)
}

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

func TestTupleConstructorOptionsAreUnreadRatherThanAbsent(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/cistore"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/reader.go": `package cistore
type Client struct{}
type ReaderOption func()
type ClientReader struct { opts []ReaderOption }
func NewClientReader(client *Client, opts ...ReaderOption) *ClientReader { return &ClientReader{opts: opts} }
func pair() (*Client, ReaderOption) { return nil, func() {} }
func use() { NewClientReader(pair()) }
func (r *ClientReader) Run() { for _, option := range r.opts { option() } }
`})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	inspect := &analysis.Analyzer{
		Name:     "tupleoptions",
		Doc:      "checks tuple-supplied retained options remain unread",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
			caller := prog.Func(path, "use")
			callee := prog.Func(path, "NewClientReader")
			if caller == nil || callee == nil {
				t.Fatal("the summary omitted the caller or constructor")
			}
			r := &reader{}
			var summarized bool
			for _, site := range caller.Calls {
				if site.Callee.Name != "NewClientReader" {
					continue
				}
				summarized = true
				got := r.paramArgument(&node{fn: caller}, &call{site: site}, &node{fn: callee}, 1, 1)
				if got.kind != program.ReadUnread {
					t.Errorf("summary NewClientReader(pair()) option = %v, want ReadUnread, not absent", got.kind)
				}
			}
			if !summarized {
				t.Fatal("the summary omitted NewClientReader(pair())")
			}
			r.pass = pass
			var syntax bool
			for _, file := range pass.Files {
				ast.Inspect(file, func(visited ast.Node) bool {
					expr, ok := visited.(*ast.CallExpr)
					if !ok || len(expr.Args) != 1 {
						return true
					}
					name, ok := expr.Fun.(*ast.Ident)
					if !ok || name.Name != "NewClientReader" {
						return true
					}
					syntax = true
					got := r.paramArgument(&node{api: true}, &call{expr: expr}, &node{fn: callee}, 1, 1)
					if got.kind != program.ReadUnread {
						t.Errorf("API NewClientReader(pair()) option = %v, want ReadUnread, not absent", got.kind)
					}
					return true
				})
			}
			if !syntax {
				t.Fatal("the API syntax check found no NewClientReader(pair())")
			}
			return nil, nil
		},
	}
	analysistest.Run(t, dir, inspect, path)
}

func TestServedVariadicSettersProveEmptyActualCalls(t *testing.T) {
	const readerSource = `package indexer
type VariadicOption func()
type VariadicReader struct { options []VariadicOption }
func NewVariadicReader(options ...VariadicOption) *VariadicReader { return &VariadicReader{options: options} }
func NewVariadicReaders(options ...VariadicOption) (*VariadicReader, *VariadicReader) {
	return NewVariadicReader(), NewVariadicReader(append([]VariadicOption{func() {}}, options...)...)
}
func NewCapturedVariadicReaders(_ int, options ...VariadicOption) (*VariadicReader, *VariadicReader) {
	return func() (*VariadicReader, *VariadicReader) {
		return NewVariadicReader(), NewVariadicReader(append([]VariadicOption{func() {}}, options...)...)
	}()
}
func NewReassignedCapturedVariadicReaders(_ int, options ...VariadicOption) (*VariadicReader, *VariadicReader) {
	return func() (*VariadicReader, *VariadicReader) {
		options = append([]VariadicOption{func() {}}, options...)
		return NewVariadicReader(), NewVariadicReader(options...)
	}()
}
func (r *VariadicReader) Run() { for _, option := range r.options { option() } }
`
	const apiSource = `package api
import (
	"net/http"
	"github.com/sjawhar/envoy/internal/dispatch/indexer"
)
var variadicReader *indexer.VariadicReader
func (s *server) handleVariadicReader(w http.ResponseWriter, r *http.Request) {
	variadicReader.Run()
	WriteJSON(w, http.StatusOK, nil)
}
func (s *server) judgeVariadicReader(input string) (*ruleAtCall, error) { return nil, nil }
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/forwards/variadic-reader", Handler: s.handleVariadicReader, Versions: onlyV2}
})
func init() { declareCapabilityJudge("POST /api/v2/forwards/variadic-reader", (*server).judgeVariadicReader) }
`
	const mainSource = `package main
import "github.com/sjawhar/envoy/internal/dispatch/indexer"
var opaqueVariadicOption func()
func forwardedReaders(options ...indexer.VariadicOption) {
	CALL
}
func actualReaders() { forwardedReaders(ACTUAL) }
`
	for _, row := range []struct {
		name, actual, call, constructor string
		rejected                        bool
	}{
		{name: "empty actual call", call: "indexer.NewVariadicReaders(options...)", constructor: "NewVariadicReaders"},
		{name: "opaque actual callback", actual: "opaqueVariadicOption", call: "indexer.NewVariadicReaders(options...)", constructor: "NewVariadicReaders", rejected: true},
		{name: "captured empty actual call", call: "indexer.NewCapturedVariadicReaders(7, options...)", constructor: "NewCapturedVariadicReaders"},
		{name: "captured opaque actual callback", actual: "opaqueVariadicOption", call: "indexer.NewCapturedVariadicReaders(7, options...)", constructor: "NewCapturedVariadicReaders", rejected: true},
		{name: "reassigned captured opaque actual callback", actual: "opaqueVariadicOption", call: "indexer.NewReassignedCapturedVariadicReaders(7, options...)", constructor: "NewReassignedCapturedVariadicReaders", rejected: true},
		{name: "reassigned captured nonempty actual callback", actual: "func() {}", call: "indexer.NewReassignedCapturedVariadicReaders(7, options...)", constructor: "NewReassignedCapturedVariadicReaders", rejected: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := copiedTree(t, filepath.Join(analysistest.TestData(), "forwards"))
			for name, source := range map[string]string{
				"internal/dispatch/indexer/z_variadic.go": readerSource,
				"internal/dispatch/api/z_variadic.go":     apiSource,
				"cmd/dispatch/z_variadic.go":              strings.NewReplacer("ACTUAL", row.actual, "CALL", row.call).Replace(mainSource),
			} {
				path := filepath.Join(dir, "src", "github.com/sjawhar/envoy", filepath.FromSlash(name))
				if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			found := linttest.Reported(t, dir, newAnalyzer(held(t, forwarded, "forwards")), linttest.Unmatched, serverTree)
			var setters []string
			for _, line := range found {
				if strings.Contains(line, "main.forwardedReaders: it calls indexer."+row.constructor+", which writes internal/dispatch/indexer.VariadicReader.options") {
					setters = append(setters, line)
				}
			}
			if (len(setters) > 0) != row.rejected {
				t.Errorf("variadic setter diagnostics = %v, want rejected %t; all diagnostics:\n%s", setters, row.rejected, strings.Join(found, "\n"))
			}
		})
	}
}

func TestReturnedCallbackOriginsSurviveProductionFiltering(t *testing.T) {
	const oidcPath = "github.com/sjawhar/envoy/internal/oidc"
	const helperPath = "github.com/sjawhar/envoy/internal/armhelper"
	const originPath = "github.com/sjawhar/envoy/internal/armorigin"
	const oidcSource = `package oidc
import (
	"context"
	"time"
)
type WaitArm func(context.Context, time.Duration) (context.Context, context.CancelFunc)
type options struct { arm WaitArm }
func WithWaitArm(arm WaitArm) func(*options) {
	return func(o *options) { o.arm = arm }
}
func Use(o *options) { o.arm(context.Background(), time.Second) }
`
	const helperSource = `package armhelper
import (
	"github.com/sjawhar/envoy/internal/armorigin"
	"github.com/sjawhar/envoy/internal/oidc"
)
type config struct { arm oidc.WaitArm }
func forward(arm oidc.WaitArm) { oidc.WithWaitArm(arm) }
func Direct() { forward(armorigin.BoundArm(true)) }
func Stored() {
	c := config{arm: armorigin.BoundArm(true)}
	forward(c.arm)
}
`
	const originSource = `package armorigin
import (
	"context"
	"time"
)
var opaque any
func BoundArm(seed bool) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	UNKNOWN
	return func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		if seed { return context.WithCancel(ctx) }
		return context.WithTimeout(ctx, time.Second)
	}
}
`
	const diagnostic = "it calls o.arm, which oidc.WithWaitArm stores from its parameter 0, and a call of oidc.WithWaitArm passes there a value the census cannot follow: " +
		"pass the function itself, or a variable or a field whose every store names one"
	for _, row := range []struct {
		name, unknown string
		unread        bool
	}{
		{name: "returned literal"},
		{name: "unknown returned alternative", unknown: "if !seed { return opaque.(func(context.Context, time.Duration) (context.Context, context.CancelFunc)) }", unread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{
				apiPath + "/api.go": `package api
import "github.com/sjawhar/envoy/internal/oidc"
func Run() { oidc.Use(nil) }
`,
				apiPath + "/api_test.go": `package api
import _ "github.com/sjawhar/envoy/internal/armhelper"
`,
				oidcPath + "/arm.go":      oidcSource,
				helperPath + "/helper.go": helperSource,
				originPath + "/arm.go":    strings.Replace(originSource, "UNKNOWN", row.unknown, 1),
			})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			var inspected bool
			inspect := &analysis.Analyzer{
				Name:     "callbackorigins",
				Doc:      "checks returned callbacks independently of production walk edges",
				Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					if pass.Pkg.Path() != apiPath || !slices.ContainsFunc(pass.Files, func(file *ast.File) bool {
						return strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go")
					}) {
						return nil, nil
					}
					inspected = true
					prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
					r := &reader{
						pass: pass, prog: prog, nodes: map[*program.Func]*node{}, named: map[string][]*node{},
						funcsRead: map[funcsKey]funcs{}, storedNames: map[string]string{},
					}
					r.declare(nil)
					for _, n := range r.all {
						r.readCalls(n)
					}
					bound := prog.Func(originPath, "BoundArm")
					setter := r.nodes[prog.Func(oidcPath, "WithWaitArm")]
					consumer := r.nodes[prog.Func(oidcPath, "Use")]
					if bound == nil || r.nodes[bound] == nil || setter == nil || consumer == nil {
						t.Fatal("the summary omitted the callback supplier, setter or consumer")
					}
					if r.inProduction(r.nodes[bound]) {
						t.Fatal("the callback supplier must be imported only by the API test")
					}
					for _, name := range []string{"Direct", "Stored"} {
						caller := r.nodes[prog.Func(helperPath, name)]
						if caller == nil {
							t.Fatalf("the summary omitted armhelper.%s", name)
						}
						var found bool
						for _, c := range caller.calls {
							if c.site.Callee.Path == originPath && c.site.Callee.Name == "BoundArm" {
								found = true
								if len(c.callees) != 0 {
									t.Errorf("armhelper.%s keeps a test-only supplier as a production callee", name)
								}
								got := r.resultFuncs(caller, value{kind: program.ReadResult, call: c}, true, false, map[any]bool{})
								if got.unread != row.unread || len(got.fns) != 1 || got.fns[0].fn.Declaring != bound {
									t.Errorf("armhelper.%s result origins = %+v, want BoundArm's literal and unread %t", name, got, row.unread)
								}
							}
						}
						if !found {
							t.Errorf("armhelper.%s has no summarized BoundArm call", name)
						}
					}
					got := r.paramFuncs(setter, 0, map[any]bool{})
					if got.unread != row.unread || len(got.fns) != 1 || got.fns[0].fn.Declaring != bound {
						t.Errorf("WithWaitArm parameter origins = %+v, want BoundArm's literal and unread %t", got, row.unread)
					}
					run := &run{
						c: &checker{reader: r},
						unread: &unreading{
							shapes: map[*call]*shape{}, params: map[paramKey]bool{},
						},
					}
					var checked bool
					for _, c := range consumer.calls {
						if callText(consumer, c) != "o.arm" {
							continue
						}
						checked = true
						var messages []string
						for _, fault := range run.shapeOf(consumer, c).faults {
							messages = append(messages, fault.message())
						}
						if row.unread {
							if len(messages) != 1 || messages[0] != diagnostic {
								t.Errorf("stored callback diagnostics = %q, want %q", messages, diagnostic)
							}
						} else if len(messages) != 0 {
							t.Errorf("known returned callback is unread: %q", messages)
						}
					}
					if !checked {
						t.Error("the summary omitted the stored callback call")
					}
					return nil, nil
				},
			}
			analysistest.Run(t, dir, inspect, apiPath)
			if !inspected {
				t.Fatal("the analyzer did not inspect the API test pass")
			}
		})
	}
}
