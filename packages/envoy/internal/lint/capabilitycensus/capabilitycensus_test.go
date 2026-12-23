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
		"the function literal #1 in api.server.retryWrite": {"PARENT_CONTENDED": {Count: 1, Code: "bd922a92b6656480", Reason: "a bounded retry whose target moved at every attempt"}},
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
		reported(file, 141, checkRule, "api.server.reopenCommentAs", "POST /api/v1/comments/{id}/reopen: a call of api.server.loadRow "+first),
		reported(file, 146, checkRule, "api.server.reopenCommentAs", "POST /api/v1/comments/{id}/reopen: a call of api.reopenRefusal "+first),
		reported(file, 172, checkRule, "api.server.editMessageAs", "PATCH /api/v1/messages/{id}: a call of api.server.messageDeleted "+first),
		reported(file, 217, checkRule, "api.server.handAskOn", "PUT /api/v1/asks/{id}/asked-of: a write to the http.ResponseWriter, w.WriteHeader, "+first),
		reported(file, 218, checkRule, "api.server.handAskOn", "PUT /api/v1/asks/{id}/asked-of: "+early),
		reported(file, 227, checkRule, "api.server.declineAsk", "POST /api/v1/asks/{id}/decline: "+operand+"isServiceAccount(r), takes the branch with no refusal of its own"),
		reported(file, 266, checkRule, "api.server.recordAnswer", "POST /api/v1/asks/{id}/answer: a call of api.server.askClosed "+first),
		reported(file, 287, checkRule, "api.server.retractCheckResultAs", "POST /api/v1/results/{id}/retract: a call of api.server.loadRow "+first),
		reported(file, 328, checkRule, "api.server.answerHeldKey", "a call of api.server.replayAnswer "+first),
		reported(file, 329, checkRule, "api.server.answerHeldKey", early),
		reported(file, 359, checkRule, "api.server.editAskV2", "PATCH /api/v2/asks/{id}: "+operand+"!isServiceAccount(r), skips the check where it is false"),
		reported(file, 384, checkRule, "api.server.recordResolution", "POST /api/v1/asks/{id}/resolve-chain: a call of api.server.askClosed "+first),
		reported(file, 384, checkRule, "api.server.recordResolution", "POST /api/v1/asks/{id}/resolve: a call of api.server.askClosed "+first),
		reported(file, 384, checkRule, "api.server.recordResolution", "PUT /api/v2/asks/{id}/resolved-state: a call of api.server.askClosed "+first),
		reported(file, 416, checkRule, "api.server.recordWithoutCheck", "POST /api/v1/asks/{id}/resolve-unchecked: no read check ("+readCheckName+") comes first in its worker"),
		reported(file, 417, checkRule, "api.server.recordWithoutCheck", "POST /api/v1/asks/{id}/resolve-unchecked: a call of api.server.loadRow "+first),
		reported(file, 441, checkRule, "api.server.resolveAskBeforeReadCheck", "POST /api/v1/asks/{id}/resolve-before-check: a call of api.server.lockedRowForCorrection "+first),
		reported(file, 4, checkInput, "access.CredentialCovers", ""),
		reported(file, 4, checkInput, "api.handlerErrorWriters", ""),
		reported(file, 4, checkInput, "api.refuseMissingScope", ""),
		reported(file, 4, checkInput, "api.server.judgeStep", ""),
		reported(file, 4, checkInput, "api.server.routeLayers", ""),
		reported(file, 4, checkInput, "api.viewerReads", ""),
		reported(file, 4, checkInput, "apicode", ""),
		reported(file, 4, checkInput, "goingtools.WritesV2", ""),
		reported(file, 4, "matrix", "capabilityMatrixStates", ""),
		reported(file, 67, checkRule, "api.server.requireRowThenReadV2", "DELETE /api/v2/comments/{id}: a call of api.server.requireRowV2 "+first),
		reported(file, 67, checkRule, "api.server.requireRowThenReadV2", "DELETE /api/v2/messages/{id}: a call of api.server.requireRowV2 "+first),
		reported(file, 89, checkRule, "api.server.putAskStateV2", "PUT /api/v2/asks/{id}/state: no read check (api.server.requireCallerReads) comes first in its handler"),
		reported(file, 93, checkRule, "api.server.putAskStateV2", "PUT /api/v2/asks/{id}/state: a call of api.server.loadRow "+first),
	)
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
	stale.Sites["the function literal #1 in api.server.retryWrite"] = map[string]SiteStop{"PARENT_CONTENDED": {Count: 2, Code: "bd922a92b6656480", Reason: "one of them gone"}}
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
// retryWrite's one literal and pins its code): a line added above the literal leaves the census's
// reports of retryWrite as they are, none. A literal added before it in the function takes its
// place, so the stop names the new literal, whose code its pin does not hold and which makes none
// of the refusals it counts, and the stopped literal's refusals are rules again; and a stop of a
// place no literal of the function holds is reported at the function.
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
		reported(rows, 15, "stop", "api.server.retryWrite", "its site stop of PARENT_CONTENDED names a function literal by its place and pins its code as "+
			"1881bf619d351a10, and the literal there now hashes to 803bf6cd1ee7cd20"),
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
		"the function literal #1 in api.server.retryWrite": {"PARENT_CONTENDED": {Count: 1, Code: "1881bf619d351a10", Reason: "a bounded retry whose target moved at every attempt"}},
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
// of the server's production closure calls (Gate.open, which Wire sets) is reported; one whose
// setter is called only from a package that only api's tests import stays a seam (Client.other,
// which plantrig.Rig sets). A literal held in a field a parameter stored has its parameter read at
// the call through the field that runs it, though the walk met the literal first with the function
// that declares it (Pager.Page, pageRetry). A captured slice's elements are read where the function
// that declares it gives them (AllOf's variadic parameter, RunSteps' made and appended local,
// runEach), and a local slice the body writes an element of by its index is unread (RunIndexed).
// The result of a call through a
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
			"plantinert.Client.other":   "only SetOtherForTest sets it, which only plantrig, a package only api's tests import, calls",
			"plantinert.Gate.open":      "the census reports it: Wire, no test, calls its setter",
			"plantinert.armOptions.arm": "only WithArm sets it, which no function of the program calls",
			"api.relayHooks.around":     "no file of internal/dispatch/api sets it",
		},
		depsFields: map[string]string{"plantinert.Ticker.Tick": "main sets a literal that answers a tick, and no error"},
		results: map[corpusSite]corpusResult{
			{"api.checkInertForms", "plantinert.NewHook", 1}: {reason: "the Hook it answers is run at once, and Run's error returned", code: "813ad76c02b34382"},
			{"api.checkInertForms", "plantinert.HookOf", 1}:  {reason: "the Hook it answers is run at once, and Run's error returned", code: "813ad76c02b34382"},
			{"plantinert.HookOf", "plantinert.NewHook", 1}:   {reason: "returns the Hook it builds, whose caller runs it and returns Run's error", code: "fd573c4f7a819f4b"},
			{"api.checkInertForms", "plantinert.NewProbe", 1}: {reason: "the Probe it answers is run at once; the check Run calls is one the walk " +
				"cannot follow, which the census reports at Probe.Run", code: "813ad76c02b34382"},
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
