package capabilitycensus

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
)

const apiTree = "github.com/sjawhar/envoy/internal/dispatch/api"

// serverTree is the server's main package in a tree that plants one (testdata/forwards).
const serverTree = "github.com/sjawhar/envoy/cmd/dispatch"

// pass names the test pass of package api, where the rule is judged.
const pass = "internal/dispatch/api [internal/dispatch/api.test]: "

// held is census with the holdings the module of testdata pins, its stops_held.txt.
func held(t *testing.T, census Census, module string) Census {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(analysistest.TestData(), module, "stops_held.txt"))
	if err != nil {
		t.Fatal(err)
	}
	census.Held = string(text)
	return census
}

// answerers are the test trees' status answerers: refusalPair answers the status of the code it is
// given, as the server's does.
var answerers = map[string]string{"api.refusalPair": "it answers the status of the code it is given"}

// planted is the planted module's census: one stop of each shape, and the rules each at-call of
// the full module's judges names, refuseAfterAtCall after checkProvedByCI's.
var planted = Census{
	StatusAnswerers: answerers,
	Walk: map[string]WalkStop{
		"api.visibleProjects":    {Kind: Holds, Reason: "a viewer filter: its access predicate leaves out what the viewer may not read, and answers no not-found"},
		"api.server.notifyLater": {Kind: Holds, Reason: "work after the commit, which no step meets"},
	},
	Sites: map[string]map[string]SiteStop{
		"api.server.handleA":                               {"PARENT_CONTENDED": {Count: 1, Reason: "only another writer's concurrent change decides it"}},
		"api.refuseHiddenMention":                          {"api.viewerReads": {Count: 1, Reason: "the read of a target readStepTargets judges"}},
		"api.server.requireDocument":                       {"NOT_FOUND": {Count: 1, Reason: "the resolution of a path's target, which judgeStep answers through the same core"}},
		"api.server.createProject":                         {"PROJECT_EXISTS": {Count: 1, Reason: "the unique index's own branch, the answer to a race after the write read the row it guards"}},
		"api.server.createProjectWith":                     {"PROJECT_EXISTS": {Count: 1, Reason: "the unique index's own branch, the answer to a race after the write read the row it guards"}},
		"the function literal #1 in api.server.retryWrite": {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target moved at every attempt"}},
	},
	Routes: map[string]map[string]RouteStop{
		"PATCH /api/v2/plant/c": {
			"plantstore.Store.Mark": {Kind: Holds, Reason: "no input of the step and no stored row can make it refuse"},
		},
	},
	AtCalls: plantedAtCalls,
}

// plantedAtCalls are the rules each ruleAtCallOf call of the full module's judges names: judgeA's
// five wrong ones among them.
var plantedAtCalls = map[SiteKey][]string{
	{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 1}: {"api.server.decideBeneath"},
	{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 2}: {"api.checkProvedByCI", "api.refuseAfterAtCall"},
	{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 3}: {"api.writeRefusalDirectly"},
	{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 4}: {"api.noRefusal"},
	{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 5}: {"plantstore.Store.Quiet"},
	{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 6}: {"plantstore.checker.Check"},
	{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 7}: {"api.refuseClosedIssue"},
	{Function: "api.server.judgeC", Form: atCallForm, Ordinal: 1}: {"plantstore.Store.Stamp"},
}

// handler is the start of the report of a rule the walk reaches from route's handler, declared at
// file:line, that its judge does not reach.
func handler(file string, line int, route, rule, codes string) string {
	return fmt.Sprintf("%s%s:%d: capabilitycensus: rule: %s: %s: %s (%s:%d) %s, from its handler, is not reached from its judge", pass, file, line, rule, route, rule, file, line, codes)
}

// reported is the start of a report at file:line of check about subject.
func reported(file string, line int, check, subject, message string) string {
	return fmt.Sprintf("%s%s:%d: capabilitycensus: %s: %s: %s", pass, file, line, check, subject, message)
}

// untested is reported's report in package api's pass without its tests, which a check every
// package's pass makes (scopedEscapes) reports in too.
func untested(file string, line int, check, subject, message string) string {
	return "internal/dispatch/api: " + strings.TrimPrefix(reported(file, line, check, subject, message), pass)
}

const (
	census     = "internal/dispatch/api/census.go"
	judges     = "internal/dispatch/api/judges.go"
	plantstore = "internal/dispatch/plantstore/store.go"
	routeA     = "POST /api/v2/plant/a"
	routeB     = "POST /api/v2/plant/b"
	routeC     = "PATCH /api/v2/plant/c"
	noMatrix   = "no test file of package api declares a capabilityMatrixStates literal"
	states     = "capabilityMatrixStates"
)

// persisting are what the census reports whatever the judges reach: a rule the handler makes
// inline, which no judge can call; a rule two calls deep that a judge names at-call through the
// function above it, whose other route reaches it alone; a rule two routes share that one judge
// reaches; a rule one route's judge names after an at-call's predicate that the other route
// reaches with no at-call; a rule the handler reaches after an at-call that the route's judge does
// not name; a site stop whose function makes a second refusal of its code beside the one the stop
// counts, a call of a constructor that makes the code on two paths, which counts once; and a
// refusal of a stopped code that a parameter brings, which no site stop holds.
var persisting = []string{
	handler(census, 188, routeA, "api.server.handleA", "403 ACTOR_SESSION_MISMATCH, 409 ISSUE_CLAIMED, 409 ISSUE_CLOSED") + "; the handler makes it inline",
	handler(census, 451, routeB, "api.refuseSharedRule", "409 ALREADY_ACTIONED"),
	handler(census, 518, routeA, "api.refuseBeneath", "403 PROJECT_SCOPE"),
	handler(census, 532, routeB, "api.refuseAfterAtCall", "409 ISSUE_CLAIMED"),
	handler(census, 539, routeC, "api.refuseLateRule", "409 ISSUE_CLOSED"),
	reported(census, 554, "stop", "api.server.createProject", "the site stop of its refusals of PROJECT_EXISTS counts 1, and it makes 2"),
	handler(census, 571, routeB, "api.server.createProjectWith", "409 PROJECT_EXISTS"),
}

// fallbacks are the planted writers' fallbacks that answer a refusal to an error no branch maps,
// which the census reports at the writer (sinkFaults): writeClaimError's 403 on one branch that
// tests no error, and writeHandlerError's own last refusal.
var fallbacks = []string{
	reported(census, 125, "rule", "api.server.writeClaimError", "its fallback answers 403 PROJECT_SCOPE to an error none of its branches maps"),
	reported(census, 89, "rule", "api.server.writeHandlerError", "its fallback answers 409 ALREADY_ACTIONED to an error none of its branches maps"),
}

// While no judge reaches a rule, the census reports each shape of "makes a refusal" and each
// condition of "rule" (inventory) over the planted module (testdata/blind): a 403, a 409 and a 410
// through errorf, an error type writeHandlerError maps (SPEC_FORM) and a forwarding writer maps
// (ISSUE_CLAIMED), writeError's code, a fixed-code writer's, an access predicate's not-found, a
// package-level refusal, a code a parameter holds, its caller's, a code read off a constructor,
// a code it cannot read, a 400 that takes a queryer, follows a read, or is passed a row's field or
// a read's local, the refusals beneath an entry of another package (a package-level error returned
// and wrapped, an error type built, by an unexported method, through Unwrap, and two packages
// deep), the rule a judge of the full module names at-call and the rules its handler meets after
// it, and routeLayers' literal on every route. It never names a check of the body alone, the
// refusals inside the writers and the constructors, a viewer filter, a walk stop with a rule
// beneath it, the reads that refuse nothing, a contention refusal in a retry's literal, an entry a
// route stop names, or a method that renders an error.
func TestWhileNoJudgeReachesARuleEachIsReported(t *testing.T) {
	t.Parallel()
	blind := planted
	blind.AtCalls = nil
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "blind"), newAnalyzer(held(t, blind, "blind")), linttest.Unmatched, apiTree),
		fallbacks[0],
		reported(census, 179, "rule", "api.server.refuseForeignSession", "each covered route: the function literal #1 in api.server.refuseForeignSession "+
			"(internal/dispatch/api/census.go:179) 403 ACTOR_SESSION_MISMATCH, from routeLayers, is not reached from judgeStep"),
		persisting[0],
		handler(census, 300, routeA, "api.refuseWithoutProject", "403 PROJECT_SCOPE"),
		handler(census, 307, routeA, "api.refuseSpecForm", "409 SPEC_FORM"),
		handler(census, 314, routeA, "api.refuseHeldClaim", "409 ISSUE_CLAIMED"),
		handler(census, 321, routeA, "api.requirePerson", "403 BROWSER_SIGN_IN_REQUIRED"),
		handler(census, 329, routeA, "api.requireP0Scope", "403 OAUTH_SCOPE_REQUIRED"),
		handler(census, 337, routeA, "api.refuseUncoveredProject", "404 NOT_FOUND, 404 (access.CredentialCovers)"),
		handler(census, 346, routeA, "api.refuseClosedIssue", "409 ISSUE_CLOSED"),
		handler(census, 361, routeA, "api.refuseP0WithoutScope", "403 OAUTH_SCOPE_REQUIRED"),
		handler(census, 368, routeA, "api.refuseStateChange", "a code it cannot read"),
		handler(census, 379, routeA, "api.server.refuseUnknownParent", "400 PARENT_INPUT"),
		handler(census, 392, routeA, "api.server.parseAssignee", "400 ASSIGNEE_NOT_ALLOWED"),
		handler(census, 401, routeA, "api.refuseHiddenMention", "400 INVALID_ISSUE"),
		handler(census, 423, routeA, "api.refuseClosedRow", "409 ISSUE_CLOSED"),
		handler(census, 430, routeA, "api.refuseLinkedDocument", "400 ARTIFACT_LINKED"),
		handler(census, 437, routeA, "api.mergeLabels", "400 LABELS_INPUT"),
		handler(census, 444, routeA, "api.limitLabels", "400 LABELS_INPUT"),
		handler(census, 451, routeA, "api.refuseSharedRule", "409 ALREADY_ACTIONED"),
		persisting[1],
		handler(census, 479, routeA, "api.server.requireDocument", "410 ARTIFACT_DELETED"),
		handler(census, 504, routeA, "api.refuseStoredState", "409 PRECONDITION_FAILED"),
		handler(census, 511, routeA, "api.server.decideBeneath", "409 ISSUE_CLOSED"),
		persisting[2],
		handler(census, 525, routeA, "api.checkProvedByCI", "409 CHECK_PROVED_BY_CI"),
		handler(census, 532, routeA, "api.refuseAfterAtCall", "409 ISSUE_CLAIMED"),
		persisting[3],
		persisting[4],
		persisting[5],
		persisting[6],
		reported(census, 6, "matrix", states, noMatrix),
		fallbacks[1],
		handler(plantstore, 112, routeC, "plantstore.Store.Stamp", "409 PRECONDITION_FAILED; beneath it plantstore.Store.Stamp (internal/dispatch/plantstore/store.go:112) 409 PRECONDITION_FAILED"),
		handler(plantstore, 126, routeC, "plantstore.Store.Visibility", "409 PRECONDITION_FAILED; beneath it plantstore.Store.Visibility (internal/dispatch/plantstore/store.go:126) 409 PRECONDITION_FAILED"),
		handler(plantstore, 46, routeA, "plantstore.Store.Apply", "400 ARTIFACT_LINKED, 400 LABELS_INPUT, 400 PARENT_INPUT, 409 ISSUE_CLOSED, 409 PRECONDITION_FAILED; "+
			"beneath it plantdeep.Check (internal/dispatch/plantdeep/deep.go:8) 400 PARENT_INPUT; plantstore.locked (internal/dispatch/plantstore/store.go:75) 409 PRECONDITION_FAILED; "+
			"plantstore.pointerCheck.decide (internal/dispatch/plantstore/store.go:105) 400 ARTIFACT_LINKED; plantstore.sealed (internal/dispatch/plantstore/store.go:68) 409 ISSUE_CLOSED; "+
			"plantstore.worded (internal/dispatch/plantstore/store.go:96) 400 LABELS_INPUT; plantstore.wrapSealed (internal/dispatch/plantstore/store.go:82) 409 ISSUE_CLOSED; "+
			"plantstore.wrapped (internal/dispatch/plantstore/store.go:89) 409 ISSUE_CLOSED"),
	)
}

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

// readFirstCensus is the readfirst module's census: the calls its routes may make before their
// read check.
var readFirstCensus = Census{RowIndependent: map[string]string{
	"api.server.requireAuthenticated":            "it refuses a request with no credential",
	"api.requireUUIDPath":                        "it refuses a path id that is no UUID",
	"api.server.writeHandlerError":               "it writes the error its caller hands it",
	"api.isServiceAccount":                       "it reads the request credential's class",
	"api.server.refuseKeyed":                     "it refuses a reused key, read off the key's own record",
	"api.heldRequestKey.answeredBeforeReadCheck": "a kept answer made before the read check passed read no row",
	"api.server.replayAnswer under api.heldRequestKey.answeredBeforeReadCheck": "under the flag the kept answer is a refusal that read no row",
}}

// The READ-FIRST rule reads each route that sets HidesRow (testdata/readfirst) and the keyed
// layer's answer from a held key: a read check that comes first in the handler, or in the worker a
// handler calls after its request's shape alone, is found, and Census.Held pins it; the handler's
// statements after a worker that runs on every path (editAsk) come after the check. An existence
// check a helper makes before the read check, a refusal by the row a worker of a comment, a
// message, an ask or a result makes before it, and a route with no read check are reported; so are
// a write to the http.ResponseWriter and a return no refusal comes before, ahead of the check
// (handAskOn), an operand of the check's condition that takes its branch with no refusal
// (declineAsk) or skips the check (editAskV2), and in the keyed layer a replay ahead of the check
// that no flag the table names admits. The keyed layer's KEY_REUSED, its replay of a refusal kept
// before the check, under the flag, and its `return false` come before the check unreported.
func TestEachHiddenRowRouteReadsItsRowAfterItsReadCheck(t *testing.T) {
	t.Parallel()
	file := "internal/dispatch/api/readfirst.go"
	first := "comes before its read check (api.server.requireCallerReads): only the request's shape and the caller's class and scopes may come first"
	early := "it returns before its read check (api.server.requireCallerReads) where no refusal came first"
	operand := "an operand of the condition of its read check, "
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "readfirst"), newAnalyzer(held(t, readFirstCensus, "readfirst")), linttest.Unmatched, apiTree),
		reported(file, 141, checkRule, "api.server.reopenCommentAs", "a call of api.server.loadRow "+first),
		reported(file, 146, checkRule, "api.server.reopenCommentAs", "a call of api.reopenRefusal "+first),
		reported(file, 172, checkRule, "api.server.editMessageAs", "a call of api.server.messageDeleted "+first),
		reported(file, 217, checkRule, "api.server.handAskOn", "a write to the http.ResponseWriter, w.WriteHeader, "+first),
		reported(file, 218, checkRule, "api.server.handAskOn", early),
		reported(file, 227, checkRule, "api.server.declineAsk", operand+"isServiceAccount(r), takes the branch with no refusal of its own"),
		reported(file, 266, checkRule, "api.server.recordAnswer", "a call of api.server.askClosed "+first),
		reported(file, 287, checkRule, "api.server.retractCheckResultAs", "a call of api.server.loadRow "+first),
		reported(file, 328, checkRule, "api.server.answerHeldKey", "a call of api.server.replayAnswer "+first),
		reported(file, 329, checkRule, "api.server.answerHeldKey", early),
		reported(file, 359, checkRule, "api.server.editAskV2", operand+"!isServiceAccount(r), skips the check where it is false"),
		reported(file, 4, checkInput, "access.CredentialCovers", ""),
		reported(file, 4, checkInput, "api.goingToolRoutesV2", ""),
		reported(file, 4, checkInput, "api.handlerErrorWriters", ""),
		reported(file, 4, checkInput, "api.refuseMissingScope", ""),
		reported(file, 4, checkInput, "api.server.judgeStep", ""),
		reported(file, 4, checkInput, "api.server.routeLayers", ""),
		reported(file, 4, checkInput, "api.viewerReads", ""),
		reported(file, 4, checkInput, "apicode", ""),
		reported(file, 4, "matrix", "capabilityMatrixStates", ""),
		reported(file, 67, checkRule, "api.server.requireRowThenReadV2", "a call of api.server.requireRowV2 "+first),
		reported(file, 89, checkRule, "api.server.putAskStateV2", "PUT /api/v2/asks/{id}/state: no read check (api.server.requireCallerReads) comes first in its handler"),
		reported(file, 93, checkRule, "api.server.putAskStateV2", "a call of api.server.loadRow "+first),
	)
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

// Once each judge reaches every planted rule a judge may reach (testdata/full), the census reports
// only what persists and each wrong at-call: a rule that takes a writer, a function of package api
// that makes no refusal, an entry of another package whose walk reaches no rule, an unexported
// method of another package, and a code the rule makes nowhere. An entry named at-call by a method
// expression is reached, with the code it is named with, and so is a rule an at-call's entry names
// after its predicate (refuseAfterAtCall on POST /api/v2/plant/a); a rule the handler reaches after
// an at-call whose entry does not name it is reported (refuseLateRule).
func TestOnceEachJudgeReachesWhatAJudgeMayOnlyTheWrongOnesAreReported(t *testing.T) {
	t.Parallel()
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "full"), newAnalyzer(held(t, planted, "full")), linttest.Unmatched, apiTree),
		fallbacks[0], persisting[0], persisting[1], persisting[2], persisting[3], persisting[4], persisting[5], persisting[6],
		reported(census, 6, "matrix", states, noMatrix),
		fallbacks[1],
		reported(judges, 83, "atcall", "api.server.judgeA", "names at-call api.writeRefusalDirectly, which takes an http.ResponseWriter"),
		reported(judges, 84, "atcall", "api.server.judgeA", "names at-call api.noRefusal, a function of package api that makes no refusal"),
		reported(judges, 85, "atcall", "api.server.judgeA", "names at-call plantstore.Store.Quiet, an entry of another package whose walk reaches no rule"),
		reported(judges, 86, "atcall", "api.server.judgeA", "names at-call plantstore.checker.Check, an unexported function of another package"),
		reported(judges, 87, "atcall", "api.server.judgeA", "names at-call api.refuseClosedIssue with 410 ARTIFACT_DELETED, which the census finds nowhere beneath it"),
	)
}

// An at-call names the rules of its entry of Census.AtCalls, by the function that makes the call
// and its ordinal among that function's ruleAtCallOf calls, whatever the call's arguments name
// (testdata/full): an entry of an ordinal the function has no call of, a call with no entry, whose
// at-call names nothing so that the pin of the rule it named before is stale, an entry that names
// no rule, and one that names no function of the module are reported; and so are two
// entries shifted by one call, whose first rules make no refusal of the codes their calls pass.
func TestAnAtCallNamesTheRulesOfItsEntry(t *testing.T) {
	t.Parallel()
	shifted := planted
	shifted.AtCalls = maps.Clone(plantedAtCalls)
	judgeA := func(ordinal int) SiteKey {
		return SiteKey{Function: "api.server.judgeA", Form: atCallForm, Ordinal: ordinal}
	}
	shifted.AtCalls[judgeA(1)], shifted.AtCalls[judgeA(2)] = plantedAtCalls[judgeA(2)], plantedAtCalls[judgeA(1)]
	delete(shifted.AtCalls, judgeA(3))
	shifted.AtCalls[judgeA(4)] = []string{"api.renamedAway"}
	shifted.AtCalls[judgeA(5)] = []string{}
	shifted.AtCalls[judgeA(8)] = []string{"api.checkProvedByCI"}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "full"), newAnalyzer(held(t, shifted, "full")), linttest.Unmatched, apiTree),
		fallbacks[0], persisting[0], persisting[1], persisting[2], persisting[3], persisting[4], persisting[5], persisting[6],
		reported(census, 6, "held", "api.writeRefusalDirectly", "Census.Held pins what atcall api.writeRefusalDirectly holds, and the census has no such stop"),
		reported(census, 6, "matrix", states, noMatrix),
		fallbacks[1],
		reported(judges, 19, "atcall", "api.server.judgeA", "Census.AtCalls names its ruleAtCallOf call 8, and it makes 7 ruleAtCallOf calls"),
		reported(judges, 21, "atcall", "api.server.judgeA", "names at-call api.checkProvedByCI with 409 ISSUE_CLOSED, which the census finds nowhere beneath it"),
		reported(judges, 24, "atcall", "api.server.judgeA", "names at-call api.server.decideBeneath with 409 CHECK_PROVED_BY_CI, which the census finds nowhere beneath it"),
		reported(judges, 83, "atcall", "api.server.judgeA", "its ruleAtCallOf call 3 has no entry in Census.AtCalls"),
		reported(judges, 84, "atcall", "api.server.judgeA", "the entry of its ruleAtCallOf call 4 in Census.AtCalls names api.renamedAway, which is no function of package api"),
		reported(judges, 85, "atcall", "api.server.judgeA", "the entry of its ruleAtCallOf call 5 in Census.AtCalls names no rule"),
		reported(judges, 86, "atcall", "api.server.judgeA", "names at-call plantstore.checker.Check, an unexported function of another package"),
		reported(judges, 87, "atcall", "api.server.judgeA", "names at-call api.refuseClosedIssue with 410 ARTIFACT_DELETED, which the census finds nowhere beneath it"),
	)
}

// A stop that names a function or a route the program does not hold is reported, at the clause of
// the package it names, so a rename cannot leave one behind: a walk stop, a site stop and a route
// stop of a function of api, a walk stop of a function of another package, a route stop's route;
// a site stop of a literal at a place its function declares none is reported at the function; a
// site stop, of a function or of a literal, that counts more refusals of its code than it makes,
// or counts none, is reported at it; and so is a walk stop with no kind.
func TestAStaleStopIsReported(t *testing.T) {
	t.Parallel()
	stale := planted
	stale.Walk = maps.Clone(planted.Walk)
	stale.Walk["api.renamedAway"] = WalkStop{Kind: Holds, Reason: "gone"}
	stale.Walk["plantstore.Store.Renamed"] = WalkStop{Kind: Holds, Reason: "gone"}
	stale.Walk["api.server.notifyLater"] = WalkStop{Reason: "work after the commit, written with no kind"}
	stale.Sites = maps.Clone(planted.Sites)
	stale.Sites["api.server.renamedAway"] = map[string]SiteStop{"ISSUE_CLOSED": {Count: 1, Reason: "gone"}}
	stale.Sites["api.server.requireDocument"] = map[string]SiteStop{"NOT_FOUND": {Count: 2, Reason: "one of them gone"}}
	stale.Sites["api.server.handleB"] = map[string]SiteStop{"ISSUE_CLOSED": {Reason: "a stop written with no count"}}
	stale.Sites["the function literal #1 in api.server.retryWrite"] = map[string]SiteStop{"PARENT_CONTENDED": {Count: 2, Reason: "one of them gone"}}
	stale.Sites["the function literal #1 in api.server.handleB"] = map[string]SiteStop{"ISSUE_CLOSED": {Count: 1, Reason: "gone"}}
	stale.Routes = maps.Clone(planted.Routes)
	stale.Routes["POST /api/v2/plant/gone"] = map[string]RouteStop{}
	stale.Routes[routeA] = map[string]RouteStop{"api.renamedAway": {Kind: Holds, Reason: "gone"}}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "full"), newAnalyzer(held(t, stale, "full")), linttest.Unmatched, apiTree),
		fallbacks[0], persisting[0],
		reported(census, 259, "stop", "api.server.handleB", "the site stop of its refusals of ISSUE_CLOSED counts 0, and it makes 0"),
		reported(census, 259, "stop", "the function literal #1 in api.server.handleB", "the site stop names no function"),
		persisting[1],
		reported(census, 458, "stop", "api.server.notifyLater", "the walk stop of api.server.notifyLater has no kind"),
		reported(census, 479, "stop", "api.server.requireDocument", "the site stop of its refusals of NOT_FOUND counts 2, and it makes 1"),
		reported(census, 494, "stop", "api.server.retryWrite", "the site stop of the refusals of PARENT_CONTENDED in the function literal #1 in api.server.retryWrite "+
			"counts 2, and it makes 1"),
		persisting[2], persisting[3], persisting[4], persisting[5], persisting[6],
		reported(census, 6, "matrix", states, noMatrix),
		reported(census, 6, "stop", "POST /api/v2/plant/gone", "a route stop names this route, which the census does not cover"),
		reported(census, 6, "stop", "api.renamedAway", routeA+": the route stop names no function"),
		reported(census, 6, "stop", "api.renamedAway", "the walk stop names no function"),
		reported(census, 6, "stop", "api.server.renamedAway", "the site stop names no function"),
		fallbacks[1],
		reported(judges, 83, "atcall", "api.server.judgeA", "names at-call api.writeRefusalDirectly"),
		reported(judges, 84, "atcall", "api.server.judgeA", "names at-call api.noRefusal"),
		reported(judges, 85, "atcall", "api.server.judgeA", "names at-call plantstore.Store.Quiet"),
		reported(judges, 86, "atcall", "api.server.judgeA", "names at-call plantstore.checker.Check"),
		reported(judges, 87, "atcall", "api.server.judgeA", "names at-call api.refuseClosedIssue"),
		reported(plantstore, 5, "stop", "plantstore.Store.Renamed", "the walk stop names no function"),
	)
}

// A census entry names a function literal by its place among the literals of the function that
// declares it (literalName), never by its line (testdata/corpus/literal, whose site stop names
// retryWrite's one literal): a line added above the literal leaves the census's reports of
// retryWrite as they are, none. A literal added before it in the function takes its place, so the
// stop names the new literal, which makes none of the refusals it counts, and the stopped
// literal's refusals are rules again; and a stop of a place no literal of the function holds is
// reported at the function.
func TestALiteralIsNamedByItsPlaceInItsFunction(t *testing.T) {
	t.Parallel()
	const (
		rows    = "internal/dispatch/api/rows.go"
		opening = "func (s *server) retryWrite(name string) error {\n"
		route   = "POST /api/v2/literal/main"
		stopped = "the function literal #1 in api.server.retryWrite"
	)
	tree := filepath.Join(analysistest.TestData(), "corpus", "literal")
	pins, err := os.ReadFile(filepath.Join(tree, "stops_held.txt"))
	if err != nil {
		t.Fatal(err)
	}
	table := corpusTables["literal"].census(string(pins))
	// retryWrite is what the census reports of retryWrite over the tree with its rows.go edited.
	retryWrite := func(table Census, edit func(source string) string) []string {
		dir := copiedTree(t, tree)
		path := filepath.Join(dir, "src", filepath.FromSlash(apiTree), "rows.go")
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(edit(string(source))), 0o644); err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, line := range linttest.Reported(t, dir, newAnalyzer(table), linttest.Unmatched, apiTree) {
			if strings.Contains(line, "retryWrite") {
				found = append(found, line)
			}
		}
		return found
	}
	asItIs := func(source string) string { return source }
	linttest.Expect(t, retryWrite(table, asItIs))
	linttest.Expect(t, retryWrite(table, func(source string) string {
		return strings.Replace(source, opening, opening+"\t// a line added above the literal\n", 1)
	}))
	linttest.Expect(t, retryWrite(table, func(source string) string {
		return strings.Replace(source, opening, opening+"\t_ = func() error { return nil }\n", 1)
	}),
		reported(rows, 15, "stop", "api.server.retryWrite", "the site stop of the refusals of PARENT_CONTENDED in "+stopped+" counts 2, and it makes 0"),
		reported(rows, 16, "matrix", "api.server.retryWrite", route+": the function literal #2 in api.server.retryWrite has no state in a capabilityMatrixStates literal"),
		reported(rows, 16, "rule", "api.server.retryWrite", route+": the function literal #2 in api.server.retryWrite ("+rows+":16) 409 PARENT_CONTENDED, "+
			"from its handler, is not reached from its judge"),
	)
	moved := table
	moved.Sites = maps.Clone(table.Sites)
	moved.Sites["the function literal #2 in api.server.retryWrite"] = moved.Sites[stopped]
	delete(moved.Sites, stopped)
	linttest.Expect(t, retryWrite(moved, asItIs),
		reported(rows, 14, "stop", "the function literal #2 in api.server.retryWrite", "the site stop names no function"),
		reported(rows, 15, "matrix", "api.server.retryWrite", route+": "+stopped+" has no state in a capabilityMatrixStates literal"),
		reported(rows, 15, "rule", "api.server.retryWrite", route+": "+stopped+" ("+rows+":15) 409 PARENT_CONTENDED, from its handler, is not reached from its judge"),
	)
}

// copiedTree is a copy of the tree at from, each file read through the link a Bazel runfiles tree
// holds it by, in a directory of its own the test can edit.
func copiedTree(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(to, relative), 0o755)
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, relative), text, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// counted is the census of the module of stops (testdata/stops): a stop of each shape, each beside
// a refusal, a caller or a test of an error it does not hold, and a Drops stop of each signature
// that fits the type rule or carries an error out.
var counted = Census{
	StatusAnswerers: answerers,
	RequestScoped:   map[string]string{"plantstore.Ledger": "each function that commits one declares its own Ledger and commits it before it returns"},
	Walk: map[string]WalkStop{
		"api.decodeBody":         {Kind: Holds, Reason: "the decoder judges the request's shape, and judgeStep decodes the step's body through it"},
		"api.answerWriter.begin": {Kind: Holds, Reason: "the drain's answer to a body past the route's limit, which decodeBody refuses too"},
		"api.server.settleKey":   {Kind: Holds, Reason: "the keyed layer judges the request's Idempotency-Key, which no step sends"},
		"api.answerLimit":        {Kind: Holds, Reason: "the limit of a name, whose code its caller gives it"},
		"api.server.storeTrees":  {Kind: Drops, Reason: "a store that logs its own failure and answers nothing"},
		"api.readBlocks":         {Kind: Drops, Reason: "a count of blocks that answers its context's error"},
		"api.treeCode":           {Kind: Drops, Reason: "the code of a tree store, which answers a code"},
		"api.sweepTrees":         {Kind: Drops, Reason: "a sweep whose results hold an error"},
		"api.failedTree":         {Kind: Drops, Reason: "a failed tree, an error by its pointer"},
		"api.eachTree":           {Kind: Drops, Reason: "a store of each tree through a callback whose error it logs"},
		"api.feedTrees":          {Kind: Drops, Reason: "a feed of each tree's failure to a channel"},
		"api.countTrees":         {Kind: Drops, Reason: "a count of trees whose hooks hold a callback"},
		"api.answerTrees":        {Kind: Drops, Reason: "an answer of trees through the writer"},
	},
	Sites: map[string]map[string]SiteStop{
		"api.server.createProject":                         {"PROJECT_EXISTS": {Count: 1, Reason: "the unique index's own branch, the answer to a race after the write read the row it guards"}},
		"api.server.handleB":                               {"": {Count: 1, Reason: "the errgroup's Wait answers the first error of readBoth's work, whose refusals the walk counts where that work makes them"}},
		"the function literal #1 in api.server.retryWrite": {"PARENT_CONTENDED": {Count: 1, Reason: "a bounded retry whose target moved at every attempt"}},
	},
	Routes: map[string]map[string]RouteStop{
		"POST /api/v2/stops/b": {
			"plantstore.Store.Stamp":    {Kind: Holds, Reason: "no input of the step and no stored row can make it refuse"},
			"plantstore.Store.Lock":     {Kind: Holds, Reason: "it sends a batch of its own statement, which nothing refuses"},
			"plantstore.Store.Sweep":    {Kind: Drops, Reason: "a sweep that drops the lock refusal of each name it meets"},
			"plantstore.Store.SweepAll": {Kind: Drops, Reason: "a sweep that answers the first lock refusal it met"},
		},
	},
	AtCalls:        map[SiteKey][]string{{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 1}: {"plantstore.Store.Hold", "plantstore.Store.Note"}},
	BatchCallbacks: map[string]string{"plantstore.statement.fn": "Send copies it from the batch it sends, so Close runs that batch's own callbacks"},
}

// Each stop holds only what it counts or Census.Held pins for it (testdata/stops), so each refusal,
// caller or test of an error planted beside one is reported: a second refusal inside a
// walk-stopped method, beneath a route-stopped entry, of a site stop's code in its function and of
// a literal stop's code in its literal; a refusal recoded under a walk stop; a new caller of a
// walk-stopped function; a test of an error, one call above a route-stopped entry, against a type
// that maps to a code a refusal beneath it carries; and a 403
// beneath an entry a judge names at-call. A rule of a method beside a walk-stopped one, of a
// function in the walk-stopped decoder's file, of the route layer that runs that decoder, of a
// caller that passes a stopped function a 403 code, inside work an errgroup runs, inside work
// handed to detached work (a go statement is its caller's own work), and of a 403 written with no
// code are reported too, and so is each way a Drops stop's signature can carry an error out: an
// error result, an apicode.Code, a slice of structs with an error field, a type that is an error
// by its value, a callback whose result is an error, a channel of errors, a struct value with a
// callback field, an http.ResponseWriter, and an error result of a function of another package,
// read from its summary. A test against a type whose code no refusal beneath the stop carries is
// not, nor a Drops stop that takes a context, a slice of structs that hold any value and a pointer
// to a struct with a callback, and answers nothing, nor one on a function of another package whose
// summary shows it answers a count alone, nor the refusal of a callback another batch queues, or of
// a step another ledger queues, beneath a route-stopped entry that closes a batch and commits a
// ledger of its own (plantstore.Store.Lock; Census.BatchCallbacks names the batch's callback
// field, and the pin walk enters a stored step only where it ran the call that stores it). The
// check plantstore.NewStore stores at construction, which no route walks (api's newServer), still
// runs beneath Store.Lock, so its refusal is pinned there.
func TestEachStopHoldsOnlyWhatItPins(t *testing.T) {
	t.Parallel()
	const (
		decode = "internal/dispatch/api/decode.go"
		group  = "internal/dispatch/api/group.go"
		keyed  = "internal/dispatch/api/keyed.go"
		limits = "internal/dispatch/api/limits.go"
		retry  = "internal/dispatch/api/retry.go"
		trees  = "internal/dispatch/api/trees.go"
		writer = "internal/dispatch/api/writer.go"
		store  = "internal/dispatch/plantstore/store.go"
		stopsA = "POST /api/v2/stops/a"
		stopsB = "POST /api/v2/stops/b"
		pinned = ". A stop holds only what Census.Held pins for it"
	)
	drops := func(line int, stop, way string) string {
		return reported(trees, line, "drops", stop, "the walk stop of "+stop+" is Drops, and "+way)
	}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "stops"), newAnalyzer(held(t, counted, "stops")), linttest.Unmatched, apiTree),
		handler(census, 110, stopsA, "api.server.handleA", "403 (no code)")+"; the handler makes it inline",
		reported(decode, 15, "rule", "api.server.readBody", "each covered route: the function literal #1 in api.server.readBody (internal/dispatch/api/decode.go:15) "+
			"403 ACTOR_SESSION_MISMATCH, from routeLayers, is not reached from judgeStep"),
		reported(decode, 28, "held", "api.decodeBody", "the walk stop of api.decodeBody holds none of these; beneath it now caller api.previewBody (1)"+pinned),
		handler(decode, 43, stopsB, "api.refuseForeignProject", "403 PROJECT_SCOPE"),
		reported(group, 19, "rule", "api.server.readBoth", stopsB+": the function literal #1 in api.server.readBoth (internal/dispatch/api/group.go:19) 403 PROJECT_SCOPE, "+
			"from its handler, is not reached from its judge"),
		reported(group, 30, "matrix", "api.refuseLater", stopsB+": api.refuseLater has no state in a capabilityMatrixStates literal"),
		handler(group, 30, stopsB, "api.refuseLater", "403 PROJECT_SCOPE"),
		reported(keyed, 7, "held", "api.server.settleKey", "the walk stop of api.server.settleKey holds api.server.settleKey 409 ISSUE_CLOSED (1); "+
			"beneath it now api.server.settleKey 409 PRECONDITION_FAILED (1)"+pinned),
		handler(limits, 14, stopsB, "api.server.limitName", "403 PROJECT_SCOPE"),
		reported(retry, 19, "stop", "api.server.retryWrite", "the site stop of the refusals of PARENT_CONTENDED in the function literal #1 in api.server.retryWrite "+
			"counts 1, and it makes 2"),
		reported(retry, 8, "stop", "api.server.createProject", "the site stop of its refusals of PROJECT_EXISTS counts 1, and it makes 2"),
		drops(38, "api.readBlocks", "its result 2 (error) can hold an error"),
		drops(45, "api.treeCode", "its result code (apicode.Code) can hold an error"),
		drops(54, "api.sweepTrees", "its result 1 ([]treeResult) can hold an error"),
		drops(66, "api.failedTree", "its result 1 (treeFailure) can hold an error"),
		drops(70, "api.eachTree", "its parameter store (func(string) error) is a func or a chan that can hold an error"),
		reported(trees, 72, checkUnread, "api.eachTree", "it calls its parameter store, which a call of api.eachTree passes a value the census cannot follow"),
		drops(78, "api.feedTrees", "its parameter failures (chan<- error) is a func or a chan that can hold an error"),
		drops(84, "api.countTrees", "its parameter hooks (treeHooks) is a struct value with a func or a chan field that can hold an error"),
		drops(88, "api.answerTrees", "its parameter w (http.ResponseWriter) is the answer's http.ResponseWriter"),
		reported(writer, 18, "held", "api.answerWriter.begin", "the walk stop of api.answerWriter.begin holds none of these; beneath it now api.answerWriter.begin 409 ISSUE_CLOSED (1)"+pinned),
		handler(writer, 28, stopsA, "api.answerWriter.refuseClosed", "409 ISSUE_CLOSED"),
		reported(store, 16, "held", "plantstore.Store.Stamp", stopsB+": the route stop of plantstore.Store.Stamp holds none of these; beneath it now "+
			"api.server.stampOrSkip tests errors.As plantstore.LockedError (1), plantstore.locked 409 PRECONDITION_FAILED (1)"+pinned),
		reported(store, 33, "held", "plantstore.Store.Hold", "the at-call of plantstore.Store.Hold holds none of these; beneath it now plantstore.foreign 403 PROJECT_SCOPE (1)"+pinned),
		reported(store, 62, "drops", "plantstore.Store.SweepAll", stopsB+": the route stop of plantstore.Store.SweepAll is Drops, and its result 2 (error) can hold an error"),
	)
}

// The verdict matrix (testdata/matrix): a rule with no state, a state that asks only a tool bound to
// another route, a state that names a case no literal declares, and a case and a state entry the
// census cannot read are reported; a state that asks a tool bound to the rule's route, one keyed by
// the route in place of the rule's own, one that names why no fixture can produce the rule, a rule
// the judge names at-call and a rule of routeLayers are not.
func TestEachRuleWithNoStateInTheVerdictMatrixIsReported(t *testing.T) {
	t.Parallel()
	matrix := "internal/dispatch/api/capability_matrix_test.go"
	table := held(t, Census{StatusAnswerers: answerers, AtCalls: map[SiteKey][]string{{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 1}: {"api.refuseFive"}}}, "matrix")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "matrix"), newAnalyzer(table), linttest.Unmatched, apiTree),
		reported(matrix, 18, "matrix", "capabilityMatrixCase", "a capabilityMatrixCase whose tool or state is not written"),
		reported(matrix, 30, "matrix", "api.refuseOne", "the state of api.refuseOne names dispatch_a/ghost, which no capabilityMatrixCase literal declares"),
		reported(matrix, 33, "matrix", "api.refuseFour", "POST /api/v2/m/b: the states of api.refuseFour (dispatch_a/one) ask no tool bound to this route"),
		reported(matrix, 35, "matrix", states, "a capabilityMatrixStates entry whose rule or state is not written"),
		reported(census, 157, "matrix", "api.refuseTwo", "POST /api/v2/m/a: api.refuseTwo has no state in a capabilityMatrixStates literal"),
		reported(census, 50, "rule", "api.server.writeHandlerError", "its fallback answers 409 ISSUE_CLOSED to an error none of its branches maps"),
	)
}

// The tables whose triggers and rules the migrated-database test reads: every table a one-row or
// a site stop names for its INSERT, and of those only a site stop's whose INSERT updates the row
// it conflicts on for the update triggers and rules.
func TestEachStoppedInsertNamesItsTableAndAnUpsertItsUpdates(t *testing.T) {
	t.Parallel()
	census := Census{
		OneRow: map[string]map[string]OneRowStop{"api.insertRow": {"0000000000000000": {Insert: "rows"}}, "api.selectRow": {"0000000000000001": {}}},
		Sites: map[string]map[string]SiteStop{
			"api.upsertRow":  {"NOT_FOUND": {Count: 1, Insert: "upserts", Upsert: true}},
			"api.insertOnce": {"NOT_FOUND": {Count: 1, Insert: "inserts"}},
			"api.refuse":     {"ISSUE_CLOSED": {Count: 1}},
		},
	}
	if got, want := census.insertTables(false), []string{"inserts", "rows", "upserts"}; !slices.Equal(got, want) {
		t.Errorf("the INSERT stops name %q, want %q", got, want)
	}
	if got, want := census.insertTables(true), []string{"upserts"}; !slices.Equal(got, want) {
		t.Errorf("the upsert stops name %q, want %q", got, want)
	}
}

// A call through a func value or an interface that runs nothing a rule reads is followed as
// calling nothing, so the census reports none of testdata/inert: a context's cancel function
// called from a local and from a field it is stored in, a field only time.Now is written to,
// time.Now passed to a parameter, a local function literal, a parameter's literal and a field's
// literal that the summary keeps none of, a literal that calls itself through the variable it is
// assigned to, and a method of an interface whose one type of the module runs nothing a rule reads
// and whose other values are requests, also where a context's value carries it in a struct
// (TimedFrom), and a generic function of another package instantiated in place (cmp.Or[string]). A
// field is followed to what a local or another field it copies holds: a cancel function a local
// holds, and a test seam the table names, whose copy is a test seam too, as is a field only a
// setter no function of the program calls sets (Client.other). A field a parameter stored is
// followed to what every call of its function passes there, through a parameter passed on too:
// named functions (Hook) are followed, and a type assertion's value (Probe) reports. The judge's
// carry still reports the parameter that stores what the judge passes (NewHook): the field holds
// what every call stores, so a call of it that carries cannot stand for the judge's own. A
// literal's parameter is read at the call through a parameter that runs it, by the walk and by
// the reading of the error the route answers (Loaded's literal and through), an element of a
// variadic parameter at each argument a call gives it, a spread slice's elements among them
// (RunAll, RunSpread, RunPassed; one such argument the census cannot follow reports,
// CheckEach), and a copy of a slice field (slices.Clone) as the field's elements (Bells). A field
// only main stores that Census.DepsFields names calls nothing (Ticker.Tick). A variable holds the
// literal sync.OnceValue is given (OnceBounded), and a method of an unexported name is listed by
// its own package's types though an assertion of any makes the value (Shaped), as is a method of
// an interface Census.Implementers names (Pinged). What a call through a test seam answers calls
// nothing either (relayHooks.read's ended), and what a method of a generic type answers is read
// from its returns (subscribeOnce's cancel). A test seam the table names whose setter a function
// of the program calls (Gate.open, which Wire sets) is reported. A literal held in a field a
// parameter stored has its parameter read at the call through the field that runs it, though the
// walk met the literal first with the function that declares it (Pager.Page, pageRetry). A
// captured slice's elements are read where the function that declares it gives them (AllOf's
// variadic parameter, RunSteps' made and appended local, runEach), and a local slice the body
// writes an element of by its index is unread (RunIndexed). The result of a call through a
// parameter is read through what each call of the function passes there (sendQueued). A route's
// walk enters a function a field's setter is passed only where it walks that function itself: the
// forms route's queue runs no step the late route queues (refuseLateClosed). A parameter of a
// function no run of the program reaches holds nothing (Gated's, which its stored literal runs),
// while the calls package-level variables' values make are the package's initialization's, so a
// parameter such a call passes is read there (initGated's, an element of a map no store writes,
// nothing; initOpen's, an element of a map a store the census cannot follow writes, unread;
// initNamed's, the function Step, followed), and a result such a call
// gives a variable is followed into the callee's returns (stepOf's literal, unread; quietStep's,
// which runs nothing). A method another package takes as a value runs through the value, so its
// parameter is unread (Valve.Open, which openValve takes). A captured variable the body gives a
// call's result after the literal that captures it holds that result too (Stopped's stop, the
// cancel of context.WithCancel), and a call of another package's function that holds no call or
// effect but returns a literal is kept, so its result is followed (Spent's plantlimit.Take). The
// judge's walk follows a named function a variable holds by its name, every one its stores name,
// as it follows a literal (namedHook's stepHook); a map's stays strict. A
// call through the func value a call gives is kept, and its result read: a test seam's, or
// context.WithTimeout's (Attempt). A field that stores the result of a call through a field is
// read through that call (heldCancel), and an interface's method value as its types' methods
// (Released's NewTimeouts().WithTimeout). A parameter a walk read through one call of a runner is
// read again at the runner's later call (LoadedTwice). The result of a call outside the module
// runs what its arguments can of the module: a context's runs the Value of a generic type of the
// module that implements context.Context (boxContext, which reports its unstored step); an
// argument of an interface with no method reports (Kept); and a method of an interface declared
// outside the module runs what each type of the module that implements it returns (HeldOutside
// runs releaseHeld, which reports, as the judge's walk does the named function it is). A call of
// an interface method runs a generic type's method that implements it, by its origin (Chimed runs
// chime.Chime, which reports its unstored tone). A literal taken as a value has its parameter
// read at each run of it its holder's summary follows: its own call, and a call through the
// parameter of a function it is handed to (Settings, Dial's literal), and a literal ranged over
// runs the loop body as its yield (Anchored); one handed to a function that stores the parameter
// is unread (Hold). A field's map or slice element at any depth holds each write of an element
// through the field or a local sharing the map (Hub, Viewers), and a map one hands to a function
// that writes it is unread (Board). A range over a func value is a call of it with the loop body
// as its yield: the late route's range runs lateStates.States, whose refusal is a rule the route's
// judge does not reach, and Toll's range over the method value Tones.Each runs Each, whose call of
// an unstored tone reports. A named function stored in a map, at any depth (tieredChecks, a map in
// a slice), is found by a key the census does not read, so a judge's walk does not follow it. A
// call through a func value no function, variable or field names is kept and read: an element of
// an element (tieredSteps), a type assertion's value (anyStep) and what a pointer a call answers
// holds (hookPointer), each reported. A step a route stores into a value only that run holds runs
// only on that route (plantinert.Queue, which Census.RequestScoped names: the forms route's queue
// runs no step the late route queues); a value of such a type kept past its run (parkedQueue, a
// package-level variable) is reported, and so is an entry that names no type of its package
// (api.Gone).
func TestACallThatRunsNothingARuleReadsCallsNothing(t *testing.T) {
	t.Parallel()
	census := inertCensus(t)
	census.Implementers = map[string][]string{"plantinert.Pinger": nil}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "inert"), newAnalyzer(census), linttest.Unmatched, apiTree), inertReports...)
}

// An interface Census.Implementers names runs the types it lists, each of which package api's
// program must hold (plantinert.ghost is none), and an entry that names no interface a call a walk
// met cannot list is reported (plantinert.Unmet).
func TestAnInterfaceTheTableNamesRunsTheTypesItLists(t *testing.T) {
	t.Parallel()
	census := inertCensus(t)
	census.Implementers = map[string][]string{"plantinert.Pinger": {"plantinert.ghost"}, "plantinert.Unmet": nil}
	plant := "internal/dispatch/plantinert/inert.go"
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "inert"), newAnalyzer(census), linttest.Unmatched, apiTree),
		inertReports[0], inertReports[1], inertReports[2], inertReports[3], inertReports[4], inertReports[5],
		inertReports[6], inertReports[7],
		reported(plant, 330, checkUnread, "plantinert.Pinged", "it calls plantinert.Pinger.Ping, whose implementers in Census.Implementers include "+
			"plantinert.ghost, which package api's program does not hold"),
		inertReports[8], inertReports[9],
		reported(plant, 3, checkUnread, "plantinert.Unmet", "Census.Implementers names it, and no call a walk enters runs a method of it"),
		inertReports[10], inertReports[11], inertReports[12], inertReports[13], inertReports[14], inertReports[15],
		inertReports[16], inertReports[17], inertReports[18], inertReports[19], inertReports[20], inertReports[21],
		inertReports[22], inertReports[23], inertReports[24], inertReports[25],
	)
}

// inertCensus is the census table of the inert tree.
func inertCensus(t *testing.T) Census {
	frame := corpusTable{statusAnswerers: frameStatusAnswerers, resultOnlyFuncs: frameResultOnlyFuncs, resultOnly: frameResultOnly,
		seams: map[string]string{
			"plantinert.options.hook":   "only the test file of internal/dispatch/plantinert sets it",
			"plantinert.Client.other":   "only SetOtherForTest sets it, which no function of the program calls",
			"plantinert.Gate.open":      "the census reports it: Wire, no test, calls its setter",
			"plantinert.armOptions.arm": "only WithArm sets it, which no function of the program calls",
			"api.relayHooks.around":     "no file of internal/dispatch/api sets it",
		},
		depsFields: map[string]string{"plantinert.Ticker.Tick": "main sets a literal that answers a tick, and no error"},
		results: map[corpusSite]string{
			{"api.checkInertForms", "plantinert.NewHook", 1}: "the Hook it answers is run at once, and Run's error returned",
			{"api.checkInertForms", "plantinert.HookOf", 1}:  "the Hook it answers is run at once, and Run's error returned",
			{"plantinert.HookOf", "plantinert.NewHook", 1}:   "returns the Hook it builds, whose caller runs it and returns Run's error",
			{"api.checkInertForms", "plantinert.NewProbe", 1}: "the Probe it answers is run at once; the check Run calls is one the walk " +
				"cannot follow, which the census reports at Probe.Run",
		},
	}
	census := frame.census(held(t, Census{}, "inert").Held)
	census.RequestScoped = map[string]string{
		"plantinert.Queue": "each route's handler declares its own Queue and runs it before it answers",
		"api.Gone":         "it names no type, which the census reports",
	}
	return census
}

// inertReports are the reports of the inert tree under its table (inertCensus).
var inertReports = []string{
	reported("internal/dispatch/api/census.go", 4, checkStop, "api.Gone", "Census.RequestScoped names it, and package api declares no type of that name"),
	reported("internal/dispatch/api/inert.go", 189, checkUnread, "api.checkInertForms", "it calls tieredChecks[0][\"closed\"], a func value that is "+
		"no function literal, which a judge's walk and a stop's pin walk follow only where they can name the literal it runs"),
	reported("internal/dispatch/api/inert.go", 294, checkStop, "plantinert.Queue", "a value of it can outlive the run that makes it here, in the "+
		"package-level variable api.parkedQueue"),
	reported("internal/dispatch/api/inert.go", 71, checkMatrix, "api.lateStates.States", "POST /api/v2/inert/late: api.lateStates.States has no state "+
		"in a capabilityMatrixStates literal"),
	reported("internal/dispatch/api/inert.go", 71, checkRule, "api.lateStates.States", "POST /api/v2/inert/late: api.lateStates.States "+
		"(internal/dispatch/api/inert.go:71) 409 ISSUE_CLOSED, from its handler, is not reached from its judge"),
	reported("internal/dispatch/plantinert/inert.go", 218, checkCarry, "plantinert.NewHook", "its parameter 0, which the judge passes a function, is stored, "+
		"returned or captured, so the census cannot tell that the judge carries what that function answers: call the parameter, or hand it on, and nothing else"),
	reported("internal/dispatch/plantinert/inert.go", 230, checkUnread, "plantinert.Probe.Run", "it calls p.check, which plantinert.NewProbe stores from its "+
		"parameter 0, and a call of plantinert.NewProbe passes there a value the census cannot follow"),
	reported("internal/dispatch/plantinert/inert.go", 288, checkUnread, "plantinert.CheckEach", "it calls its parameter 1, which api.checkInertForms passes a "+
		"value the census cannot follow"),
	reported("internal/dispatch/plantinert/inert.go", 390, checkUnread, "plantinert.RunIndexed", "it calls step, a func value the census cannot follow"),
	reported("internal/dispatch/plantinert/inert.go", 3, checkUnread, "plantinert.Gate.open", "Census.Seams names it a test seam, and "+
		"plantinert.Gate.SetOpenForTest, which a function of the program calls, sets it"),
	reported("internal/dispatch/plantinert/inert.go", 444, checkUnread, "plantinert.stepOf", "it calls initSteps[state], a func value that names no function"),
	reported("internal/dispatch/plantinert/inert.go", 564, checkUnread, "plantinert.boxContext.Value", "it calls b.step, plantinert.boxContext.step, "+
		"a func-typed variable or field that no non-test file of its package stores"),
	reported("internal/dispatch/plantinert/inert.go", 605, checkUnread, "plantinert.holdSteps", "it calls its parameter 0, which a call of "+
		"plantinert.holdSteps passes a value the census cannot follow"),
	reported("internal/dispatch/plantinert/inert.go", 712, checkUnread, "plantinert.Board.Show", "it calls pin, a func value the census cannot follow"),
	reported("internal/dispatch/plantinert/inert.go", 721, checkUnread, "plantinert.Tones.Each", "it calls t.ring, plantinert.Tones.ring, a func-typed "+
		"variable or field that no non-test file of its package stores"),
	reported("internal/dispatch/plantinert/outside.go", 20, checkUnread, "plantinert.releaseHeld", "it calls heldStep, plantinert.heldStep, a func-typed "+
		"variable or field that no non-test file of its package stores"),
	reported("internal/dispatch/plantinert/outside.go", 27, checkUnread, "plantinert.HeldOutside", "it calls release, a func value that is no function "+
		"literal, which a judge's walk and a stop's pin walk follow only where they can name the literal it runs"),
	reported("internal/dispatch/plantinert/outside.go", 41, checkUnread, "plantinert.chime.Chime", "it calls c.tone, plantinert.chime.tone, a func-typed "+
		"variable or field that no non-test file of its package stores"),
	reported("internal/dispatch/plantinert/outside.go", 9, checkUnread, "plantinert.Kept", "it calls release, a func value the census cannot follow "+
		"(argument 0 of the call of hold.Keep that gives it is a any, an interface with no method, which can hold a type of the module with methods)"),
	reported("internal/dispatch/plantinert/spent.go", 110, checkUnread, "plantinert.initOpen", "it calls its parameter 0, which a call of "+
		"plantinert.initOpen passes a value the census cannot follow"),
	reported("internal/dispatch/plantinert/spent.go", 39, checkUnread, "plantinert.Valve.Open", "it calls its parameter 0, which a call of "+
		"plantinert.Valve.Open passes a value the census cannot follow"),
	reported("internal/dispatch/plantinert/spent.go", 75, checkUnread, "plantinert.RunNamed", "it calls tieredSteps[0][\"closed\"], a func value that is "+
		"no function literal"),
	reported("internal/dispatch/plantinert/spent.go", 76, checkUnread, "plantinert.RunNamed", "it calls anyStep.(func()), a func value the census "+
		"cannot follow"),
	reported("internal/dispatch/plantinert/spent.go", 77, checkUnread, "plantinert.RunNamed", "it calls (*hookPointer()), a func value the census "+
		"cannot follow"),
	untested("internal/dispatch/api/census.go", 4, checkStop, "api.Gone", "Census.RequestScoped names it, and package api declares no type of that name"),
	untested("internal/dispatch/api/inert.go", 294, checkStop, "plantinert.Queue", "a value of it can outlive the run that makes it here, in the "+
		"package-level variable api.parkedQueue"),
}
