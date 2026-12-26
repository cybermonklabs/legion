package capabilitycensus

import (
	"fmt"
	"go/ast"
	"io/fs"
	"maps"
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

const apiTree = "github.com/sjawhar/envoy/internal/dispatch/api"

const serverTree = "github.com/sjawhar/envoy/cmd/dispatch"

const pass = "internal/dispatch/api [internal/dispatch/api.test]: "

func held(t *testing.T, census Census, module string) Census {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(analysistest.TestData(), module, "stops_held.txt"))
	if err != nil {
		t.Fatal(err)
	}
	census.Held = string(text)
	return census
}

var answerers = map[string]string{"api.refusalPair": "it answers the status of the code it is given"}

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
	AtCalls:       plantedAtCalls,
	AtCallReasons: plantedAtCallReasons,
}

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

var plantedAtCallReasons = map[string]string{
	"api.server.decideBeneath": "a planted rule only the call decides",
	"api.checkProvedByCI":      "a planted rule only the call decides",
	"api.refuseAfterAtCall":    "a planted rule only the call decides",
	"api.writeRefusalDirectly": "a planted rule only the call decides",
	"api.noRefusal":            "a planted rule only the call decides",
	"plantstore.Store.Quiet":   "a planted rule only the call decides",
	"plantstore.checker.Check": "a planted rule only the call decides",
	"api.refuseClosedIssue":    "a planted rule only the call decides",
	"plantstore.Store.Stamp":   "a planted rule only the call decides",
}

func handler(file string, line int, route, rule, codes string) string {
	return fmt.Sprintf("%s%s:%d: capabilitycensus: rule: %s: %s: %s (%s:%d) %s, from its handler, is not reached from its judge", pass, file, line, rule, route, rule, file, line, codes)
}

func reported(file string, line int, check, subject, message string) string {
	return fmt.Sprintf("%s%s:%d: capabilitycensus: %s: %s: %s", pass, file, line, check, subject, message)
}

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

var persisting = []string{
	handler(census, 188, routeA, "api.server.handleA", "403 ACTOR_SESSION_MISMATCH, 409 ISSUE_CLAIMED, 409 ISSUE_CLOSED") + "; the handler makes it inline",
	handler(census, 451, routeB, "api.refuseSharedRule", "409 ALREADY_ACTIONED"),
	handler(census, 518, routeA, "api.refuseBeneath", "403 PROJECT_SCOPE"),
	handler(census, 532, routeB, "api.refuseAfterAtCall", "409 ISSUE_CLAIMED"),
	handler(census, 539, routeC, "api.refuseLateRule", "409 ISSUE_CLOSED"),
	reported(census, 554, "stop", "api.server.createProject", "the site stop of its refusals of PROJECT_EXISTS counts 1, and it makes 2"),
	handler(census, 571, routeB, "api.server.createProjectWith", "409 PROJECT_EXISTS"),
}

var fallbacks = []string{
	reported(census, 125, "rule", "api.server.writeClaimError", "its fallback answers 403 PROJECT_SCOPE to an error none of its branches maps"),
	reported(census, 89, "rule", "api.server.writeHandlerError", "its fallback answers 409 ALREADY_ACTIONED to an error none of its branches maps"),
}

var renderingRefusals = []string{
	reported(plantstore, 25, "rule", "plantstore.WordsError.Error", "a method that renders or unwraps a value makes 409 ISSUE_CLOSED"),
	reported(plantstore, 38, "rule", "plantstore.SealedWrap.Unwrap", "a method that renders or unwraps a value makes 409 ISSUE_CLOSED"),
}

func TestWhileNoJudgeReachesARuleEachIsReported(t *testing.T) {
	t.Parallel()
	blind := planted
	blind.AtCalls, blind.AtCallReasons = nil, nil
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
		renderingRefusals[0], renderingRefusals[1],
		handler(plantstore, 46, routeA, "plantstore.Store.Apply", "400 ARTIFACT_LINKED, 400 LABELS_INPUT, 400 PARENT_INPUT, 409 ISSUE_CLOSED, 409 PRECONDITION_FAILED; "+
			"beneath it plantdeep.Check (internal/dispatch/plantdeep/deep.go:8) 400 PARENT_INPUT; plantstore.locked (internal/dispatch/plantstore/store.go:75) 409 PRECONDITION_FAILED; "+
			"plantstore.pointerCheck.decide (internal/dispatch/plantstore/store.go:105) 400 ARTIFACT_LINKED; plantstore.sealed (internal/dispatch/plantstore/store.go:68) 409 ISSUE_CLOSED; "+
			"plantstore.worded (internal/dispatch/plantstore/store.go:96) 400 LABELS_INPUT; plantstore.wrapSealed (internal/dispatch/plantstore/store.go:82) 409 ISSUE_CLOSED; "+
			"plantstore.wrapped (internal/dispatch/plantstore/store.go:89) 409 ISSUE_CLOSED"),
	)
}

var readFirstCensus = Census{RowIndependent: map[string]string{
	"api.server.requireAuthenticated":            "it refuses a request with no credential",
	"api.requireUUIDPath":                        "it refuses a path id that is no UUID",
	"api.server.writeHandlerError":               "it writes the error its caller hands it",
	"api.isServiceAccount":                       "it reads the request credential's class",
	"api.server.refuseKeyed":                     "it refuses a reused key, read off the key's own record",
	"api.heldRequestKey.answeredBeforeReadCheck": "a kept answer made before the read check passed read no row",
	"api.server.replayAnswer under api.heldRequestKey.answeredBeforeReadCheck": "under the flag the kept answer is a refusal that read no row",
}}

func TestEachHiddenRowRouteReadsItsRowAfterItsReadCheck(t *testing.T) {
	t.Parallel()
	file := "internal/dispatch/api/readfirst.go"
	first := "comes before its read check (api.server.requireCallerReads): only the request's shape and the caller's class and scopes may come first"
	inArgument := "comes before its read check (api.server.requireCallerReads) in an argument of the check"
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
		reported(file, 445, checkRule, "api.server.resolveAskBeforeReadCheck", "POST /api/v1/asks/{id}/resolve-before-check: a call of api.server.lockedRowForCorrection "+first),
		reported(file, 468, checkRule, "api.server.resolveAskInCheck", "POST /api/v1/asks/{id}/resolve-in-check: a call of api.server.rowRequest, which reads rows, "+inArgument),
		reported(file, 474, checkRule, "api.server.resolveAskInCheckLiteral", "POST /api/v1/asks/{id}/resolve-in-check-literal: a call of a function literal, which reads rows, "+
			inArgument),
		reported(file, 483, checkRule, "api.server.requireRowRequestReads", "POST /api/v1/asks/{id}/resolve-in-helper-check: a call of api.server.rowRequest, which reads rows, "+
			inArgument),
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
		renderingRefusals[0], renderingRefusals[1],
	)
}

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
		fallbacks[0], persisting[0], persisting[1], persisting[2], persisting[3], persisting[4],
		reported(census, 546, "atcall", "api.writeRefusalDirectly", "Census.AtCallReasons gives a reason for api.writeRefusalDirectly, which no entry of Census.AtCalls names"),
		reported(census, 550, "atcall", "api.noRefusal", "Census.AtCallReasons gives a reason for api.noRefusal, which no entry of Census.AtCalls names"),
		persisting[5], persisting[6],
		reported(census, 6, "held", "api.writeRefusalDirectly", "Census.Held pins what atcall api.writeRefusalDirectly holds, and the census has no such stop"),
		reported(census, 6, "matrix", states, noMatrix),
		fallbacks[1],
		reported(judges, 19, "atcall", "api.server.judgeA", "Census.AtCalls names its ruleAtCallOf call 8, and it makes 7 ruleAtCallOf calls"),
		reported(judges, 21, "atcall", "api.server.judgeA", "names at-call api.checkProvedByCI with 409 ISSUE_CLOSED, which the census finds nowhere beneath it"),
		reported(judges, 24, "atcall", "api.server.judgeA", "names at-call api.server.decideBeneath with 409 CHECK_PROVED_BY_CI, which the census finds nowhere beneath it"),
		reported(judges, 83, "atcall", "api.server.judgeA", "its ruleAtCallOf call 3 has no entry in Census.AtCalls"),
		reported(judges, 84, "atcall", "api.server.judgeA", "the entry of its ruleAtCallOf call 4 in Census.AtCalls names api.renamedAway, which has no reason in Census.AtCallReasons"),
		reported(judges, 84, "atcall", "api.server.judgeA", "the entry of its ruleAtCallOf call 4 in Census.AtCalls names api.renamedAway, which is no function of package api"),
		reported(judges, 85, "atcall", "api.server.judgeA", "the entry of its ruleAtCallOf call 5 in Census.AtCalls names no rule"),
		reported(judges, 86, "atcall", "api.server.judgeA", "names at-call plantstore.checker.Check, an unexported function of another package"),
		reported(judges, 87, "atcall", "api.server.judgeA", "names at-call api.refuseClosedIssue with 410 ARTIFACT_DELETED, which the census finds nowhere beneath it"),
		renderingRefusals[0], renderingRefusals[1],
		reported(plantstore, 5, "atcall", "plantstore.Store.Quiet", "Census.AtCallReasons gives a reason for plantstore.Store.Quiet, which no entry of Census.AtCalls names"),
	)
}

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
		renderingRefusals[0], renderingRefusals[1],
		reported(plantstore, 5, "stop", "plantstore.Store.Renamed", "the walk stop names no function"),
	)
}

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
	AtCalls: map[SiteKey][]string{{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 1}: {"plantstore.Store.Hold", "plantstore.Store.Note"}},
	AtCallReasons: map[string]string{
		"plantstore.Store.Hold": "a planted rule only the call decides",
		"plantstore.Store.Note": "a planted rule only the call decides",
	},
	BatchCallbacks: map[string]string{"plantstore.statement.fn": "Send copies it from the batch it sends, so Close runs that batch's own callbacks"},
}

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

func TestEachRuleWithNoStateInTheVerdictMatrixIsReported(t *testing.T) {
	t.Parallel()
	matrix := "internal/dispatch/api/capability_matrix_test.go"
	table := held(t, Census{StatusAnswerers: answerers, AtCalls: map[SiteKey][]string{{Function: "api.server.judgeA", Form: atCallForm, Ordinal: 1}: {"api.refuseFive"}},
		AtCallReasons: map[string]string{"api.refuseFive": "a planted rule only the call decides"}}, "matrix")
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "matrix"), newAnalyzer(table), linttest.Unmatched, apiTree),
		reported(matrix, 18, "matrix", "capabilityMatrixCase", "a capabilityMatrixCase whose tool or state is not written"),
		reported(matrix, 30, "matrix", "api.refuseOne", "the state of api.refuseOne names dispatch_a/ghost, which no capabilityMatrixCase literal declares"),
		reported(matrix, 33, "matrix", "api.refuseFour", "POST /api/v2/m/b: the states of api.refuseFour (dispatch_a/one) ask no tool bound to this route"),
		reported(matrix, 35, "matrix", states, "a capabilityMatrixStates entry whose rule or state is not written"),
		reported(census, 157, "matrix", "api.refuseTwo", "POST /api/v2/m/a: api.refuseTwo has no state in a capabilityMatrixStates literal"),
		reported(census, 50, "rule", "api.server.writeHandlerError", "its fallback answers 409 ISSUE_CLOSED to an error none of its branches maps"),
	)
}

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

func TestACallThatRunsNothingARuleReadsCallsNothing(t *testing.T) {
	t.Parallel()
	census := inertCensus(t)
	census.Implementers = map[string][]string{"plantinert.Pinger": nil}
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "inert"), newAnalyzer(census), linttest.Unmatched, apiTree), inertReports...)
}

func TestAnInterfaceTheTableNamesRunsTheTypesItLists(t *testing.T) {
	t.Parallel()
	census := inertCensus(t)
	census.Implementers = map[string][]string{"plantinert.Pinger": {"plantinert.ghost"}, "plantinert.Unmet": nil}
	plant := "internal/dispatch/plantinert/inert.go"
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "inert"), newAnalyzer(census), linttest.Unmatched, apiTree),
		slices.Concat(inertReports[:23],
			[]string{reported(plant, 330, checkUnread, "plantinert.Pinged", "it calls plantinert.Pinger.Ping, whose implementers in Census.Implementers include "+
				"plantinert.ghost, which package api's program does not hold")},
			inertReports[23:25],
			[]string{reported(plant, 3, checkUnread, "plantinert.Unmet", "Census.Implementers names it, and no call a walk enters runs a method of it")},
			inertReports[25:])...,
	)
}

func TestAnAdmissionEntryFaultsOnChangedCodeNoFunctionOrAnUnpinnedGate(t *testing.T) {
	t.Parallel()
	census := inertCensus(t)
	census.Implementers = map[string][]string{"plantinert.Pinger": nil}
	census.Admission.Code["api.admitsController"] = "0123456789abcdef"
	census.Admission.Code["api.server.gateGone"] = "0123456789abcdef"
	delete(census.Admission.Code, "api.server.gateControllerRule")
	want := append(slices.Clone(inertReports),
		reported(controllerFile, 11, checkStop, "api.server.gateControllerRule", "routeLayers' walk enters it, and it calls the installer "+
			"api.server.withControllerAdmission, whose install Census.Admission holds to the routes that name a controller rule, and the entry pins no code of it"),
		reported(controllerFile, 20, checkStop, "api.admitsController", "the entry of Census.Admission pins the code of api.admitsController as "+
			"0123456789abcdef, and that code now hashes to "+inertAdmission["api.admitsController"]),
		reported("internal/dispatch/api/census.go", 4, checkStop, "api.server.gateGone", "Census.Admission pins its code, and the program holds no such function"))
	slices.Sort(want)
	linttest.Expect(t, linttest.Reported(t, filepath.Join(analysistest.TestData(), "inert"), newAnalyzer(census), linttest.Unmatched, apiTree), want...)
}

func TestEveryRouteNamesTheControllerRuleWherePackageAPIDeclaresNoConstantOfIt(t *testing.T) {
	t.Parallel()
	census := inertCensus(t)
	census.Implementers = map[string][]string{"plantinert.Pinger": nil}
	tree := inertTreeWith(t, "const (\n\tnoScopeRule scopeRule = iota\n\tcontrollerRule\n)", "const noScopeRule scopeRule = iota\n\nvar controllerRule = noScopeRule + 1")
	linttest.Expect(t, linttest.Reported(t, tree, newAnalyzer(census), linttest.Unmatched, apiTree), everyRouteAdmits()...)
}

func TestAControllerRuleOfItsTypesZeroValueFaultsAndEveryRouteNamesIt(t *testing.T) {
	t.Parallel()
	census := inertCensus(t)
	census.Implementers = map[string][]string{"plantinert.Pinger": nil}
	tree := inertTreeWith(t, "\tnoScopeRule scopeRule = iota\n\tcontrollerRule\n", "\tcontrollerRule scopeRule = iota\n\tnoScopeRule\n")
	linttest.Expect(t, linttest.Reported(t, tree, newAnalyzer(census), linttest.Unmatched, apiTree), everyRouteAdmits(
		reported("internal/dispatch/api/routes_table.go", 27, checkInput, "api.controllerRule", "it holds its type's zero value, so a declaration that "+
			"leaves out OAuthAlternative, or an authority that leaves out Alternative, names it where the census reads no value"))...)
}

func inertTreeWith(t *testing.T, old, replacement string) string {
	t.Helper()
	tree := copiedTree(t, filepath.Join(analysistest.TestData(), "inert"))
	file := filepath.Join(tree, "src", "github.com", "sjawhar", "envoy", "internal", "dispatch", "api", "routes_table.go")
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), old) {
		t.Fatalf("routes_table.go of the inert tree holds no %q", old)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(text), old, replacement, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	return tree
}

func everyRouteAdmits(extra ...string) []string {
	want := slices.DeleteFunc(slices.Clone(inertReports), func(line string) bool {
		return strings.Contains(line, controllerFile+":32: ") || strings.Contains(line, controllerFile+":40: ")
	})
	want = append(want, extra...)
	want = append(want,
		reported(controllerFile, 32, checkRule, "api.server.withControllerAdmission", "each covered route: api.server.withControllerAdmission "+
			"(internal/dispatch/api/controller.go:32) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
		reported(controllerFile, 40, checkRule, "api.recheckAdmittedController", "each covered route: the function literal #1 in "+
			"api.recheckAdmittedController (internal/dispatch/api/controller.go:40) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"))
	slices.Sort(want)
	return want
}

const controllerFile = "internal/dispatch/api/controller.go"

var inertAdmission = map[string]string{
	"api.server.gateControllerRule":      "667a0102d461e8a2",
	"api.admitsController":               "c1d214db15ab8556",
	"api.server.withControllerAdmission": "d0da91c4aab12247",
}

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
			{"api.checkInertForms", "plantinert.NewHook", 1}: {reason: "the Hook it answers is run at once, and Run's error returned", code: "ba0047482ee8671c"},
			{"api.checkInertForms", "plantinert.HookOf", 1}:  {reason: "the Hook it answers is run at once, and Run's error returned", code: "ba0047482ee8671c"},
			{"plantinert.HookOf", "plantinert.NewHook", 1}:   {reason: "returns the Hook it builds, whose caller runs it and returns Run's error", code: "fd573c4f7a819f4b"},
			{"api.checkInertForms", "plantinert.NewProbe", 1}: {reason: "the Probe it answers is run at once; the check Run calls is one the walk " +
				"cannot follow, which the census reports at Probe.Run", code: "ba0047482ee8671c"},
		},
	}
	census := frame.census(held(t, Census{}, "inert").Held)
	census.RequestScoped = map[string]string{
		"plantinert.Queue":     "each route's handler declares its own Queue and runs it before it answers",
		"plantcommit.stepKey":  "each route's handler stores its own steps on its request's context and commits under it before it answers",
		"plantcommit.auditKey": "each route's handler stores its own audit on its request's context and commits under it before it answers",
		"api.Gone":             "it names no type, which the census reports",
	}
	census.Admission = Admission{
		Reason: "withControllerAdmission refuses and installs its step on every call, and its one caller is the literal gateControllerRule returns " +
			"only where admitsController holds for the route, which is where its OAuthAlternative or an authority's Alternative is controllerRule",
		Code: maps.Clone(inertAdmission),
	}
	return census
}

var inertReports = []string{
	reported("internal/dispatch/api/census.go", 4, checkStop, "api.Gone", "Census.RequestScoped names it, and package api declares no type of that name"),
	reported("internal/dispatch/api/commits.go", 36, checkRule, "api.server.handleInertAudited", "POST /api/v2/inert/audited: "+
		"api.server.handleInertAudited (internal/dispatch/api/commits.go:36) a code it cannot read, from its handler, is not reached from its judge"),
	reported("internal/dispatch/api/commits.go", 45, checkRule, "api.refuseInstalledStep", "POST /api/v2/inert/installs: api.refuseInstalledStep "+
		"(internal/dispatch/api/commits.go:45) 409 ISSUE_CLOSED, from its handler, is not reached from its judge"),
	reported("internal/dispatch/api/commits.go", 61, checkStop, "plantcommit.stepKey", "a context plantcommit.WithStep stores a value under it on "+
		"can outlive the run that makes it here, assigned to parked.ctx"),
	reported("internal/dispatch/api/commits.go", 66, checkStop, "plantcommit.stepKey", "it stores a value under it in api.server.startCommits, "+
		"which no route's handler or route layer reaches on its request path"),
	reported(controllerFile, 32, checkRule, "api.server.withControllerAdmission", "POST /api/v2/inert/admitted: api.server.withControllerAdmission "+
		"(internal/dispatch/api/controller.go:32) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
	reported(controllerFile, 32, checkRule, "api.server.withControllerAdmission", "POST /api/v2/inert/authorized: api.server.withControllerAdmission "+
		"(internal/dispatch/api/controller.go:32) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
	reported(controllerFile, 32, checkRule, "api.server.withControllerAdmission", "POST /api/v2/inert/reassigned: api.server.withControllerAdmission "+
		"(internal/dispatch/api/controller.go:32) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
	reported(controllerFile, 32, checkRule, "api.server.withControllerAdmission", "POST /api/v2/inert/unread: api.server.withControllerAdmission "+
		"(internal/dispatch/api/controller.go:32) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
	reported(controllerFile, 40, checkRule, "api.recheckAdmittedController", "POST /api/v2/inert/admitted: the function literal #1 in "+
		"api.recheckAdmittedController (internal/dispatch/api/controller.go:40) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
	reported(controllerFile, 40, checkRule, "api.recheckAdmittedController", "POST /api/v2/inert/authorized: the function literal #1 in "+
		"api.recheckAdmittedController (internal/dispatch/api/controller.go:40) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
	reported(controllerFile, 40, checkRule, "api.recheckAdmittedController", "POST /api/v2/inert/reassigned: the function literal #1 in "+
		"api.recheckAdmittedController (internal/dispatch/api/controller.go:40) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
	reported(controllerFile, 40, checkRule, "api.recheckAdmittedController", "POST /api/v2/inert/unread: the function literal #1 in "+
		"api.recheckAdmittedController (internal/dispatch/api/controller.go:40) 403 OAUTH_SCOPE_REQUIRED, from routeLayers, is not reached from judgeStep"),
	reported(controllerFile, 45, checkStop, "api.stampAdmitted", "routeLayers' walk enters it, and it calls a setter whose parameter a key of "+
		"Census.RequestScoped stores, so the walk that answers a covered route that names no controller rule leaves it out only where Census.Admission "+
		"pins its code, and the entry pins no code of it"),
	reported(controllerFile, 46, checkRule, "api.stampAdmitted", "each covered route: the function literal #1 in api.stampAdmitted "+
		"(internal/dispatch/api/controller.go:46) 409 ISSUE_CLOSED, from routeLayers, is not reached from judgeStep"),
	reported("internal/dispatch/api/inert.go", 189, checkUnread, "api.checkInertForms", "it calls tieredChecks[0][\"closed\"], a func value that is "+
		"no function literal, which a judge's walk and a stop's pin walk follow only where they can name the literal it runs"),
	reported("internal/dispatch/api/inert.go", 294, checkStop, "plantinert.Queue", "a value of it can outlive the run that makes it here, in the "+
		"package-level variable api.parkedQueue"),
	reported("internal/dispatch/api/inert.go", 71, checkMatrix, "api.lateStates.States", "POST /api/v2/inert/late: api.lateStates.States has no state "+
		"in a capabilityMatrixStates literal"),
	reported("internal/dispatch/api/inert.go", 71, checkRule, "api.lateStates.States", "POST /api/v2/inert/late: api.lateStates.States "+
		"(internal/dispatch/api/inert.go:71) 409 ISSUE_CLOSED, from its handler, is not reached from its judge"),
	reported("internal/dispatch/plantcommit/commit.go", 29, checkUnread, "plantcommit.Audit", "it calls audit, which plantcommit.WithAudit stores "+
		"from its parameter 1, and a call of plantcommit.WithAudit passes there a value the census cannot follow"),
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

func TestFilteredGenericCallbackResultsStayUnread(t *testing.T) {
	const callbackPath = "github.com/sjawhar/envoy/internal/callback"
	const supplierPath = "github.com/sjawhar/envoy/internal/callbacksupplier"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		apiPath + "/api.go": `package api
import "github.com/sjawhar/envoy/internal/callback"
func Run(fn func()) { callback.Use(fn) }
`,
		apiPath + "/api_test.go": `package api
import _ "github.com/sjawhar/envoy/internal/callbacksupplier"
`,
		callbackPath + "/callback.go": `package callback
func Use(fn func()) { fn() }
`,
		supplierPath + "/supplier.go": `package callbacksupplier
import "github.com/sjawhar/envoy/internal/callback"
var tick func()
var opaque any
func Any[T any](seed bool) T { tick(); var result T; return result }
func Constrained[F ~func()](seed bool) F { tick(); var result F; return result }
func Tuple[T any](seed bool) (func(), T) { tick(); var result T; return func() { tick() }, result }
func Known(seed bool) func() { return func() { tick() } }
func Mixed(seed bool) func() {
	if seed { return opaque.(func()) }
	return func() { tick() }
}
func Scalar[T ~int](seed bool) T { tick(); return 0 }
func NoResult(seed bool) { tick() }
func PassAny() { callback.Use(Any[func()](true)) }
func PassConstrained() { callback.Use(Constrained[func()](true)) }
func PassTupleKnown() { fn, _ := Tuple[func()](true); callback.Use(fn) }
func PassTupleUnknown() { _, fn := Tuple[func()](true); callback.Use(fn) }
func PassKnown() { callback.Use(Known(true)) }
func PassMixed() { callback.Use(Mixed(true)) }
func PassMerged(seed bool) {
	fn := Known(true)
	if seed { fn = Any[func()](true) }
	callback.Use(fn)
}
func NoCallback() { NoResult(true); _ = Scalar[int](true) }
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	var inspected bool
	inspect := &analysis.Analyzer{
		Name:     "genericcallbackorigins",
		Doc:      "checks unknown generic callback results after production filtering",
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
			for _, name := range []string{"Any", "Constrained", "Scalar", "NoResult"} {
				fn := prog.Func(supplierPath, name)
				if fn == nil || r.nodes[fn] == nil {
					t.Fatalf("the summary omitted callbacksupplier.%s", name)
				}
				if r.inProduction(r.nodes[fn]) || len(fn.Function.FuncReturns) != 0 {
					t.Fatalf("callbacksupplier.%s must be test-only with no function-result summary", name)
				}
			}
			r.readFuncCallees()
			for _, row := range []struct {
				caller, literal string
				unread          bool
			}{
				{caller: "PassAny", unread: true},
				{caller: "PassConstrained", unread: true},
				{caller: "PassTupleKnown", literal: "Tuple"},
				{caller: "PassTupleUnknown", unread: true},
				{caller: "PassKnown", literal: "Known"},
				{caller: "PassMixed", literal: "Mixed", unread: true},
				{caller: "PassMerged", literal: "Known", unread: true},
			} {
				caller := r.nodes[prog.Func(supplierPath, row.caller)]
				if caller == nil {
					t.Fatalf("the summary omitted callbacksupplier.%s", row.caller)
				}
				var found bool
				for _, c := range caller.calls {
					if c.site.Callee.Path != callbackPath || c.site.Callee.Name != "Use" {
						if len(c.callees) != 0 {
							t.Errorf("%s keeps a test-only supplier as a production callee", row.caller)
						}
						continue
					}
					found = true
					got := r.argumentFuncs(caller, c, 0)
					wantFunctions := 0
					if row.literal != "" {
						wantFunctions = 1
					}
					if got.unread != row.unread || got.inert || len(got.fns) != wantFunctions {
						t.Errorf("%s callback origins = %+v, want %d function(s), unread %t and not inert", row.caller, got, wantFunctions, row.unread)
					}
					if row.literal != "" && len(got.fns) == 1 && got.fns[0].fn.Declaring != prog.Func(supplierPath, row.literal) {
						t.Errorf("%s callback comes from %s, want %s's literal", row.caller, got.fns[0].name, row.literal)
					}
					if row.unread && !slices.Equal(c.unreadArgs, []int{0}) || !row.unread && len(c.unreadArgs) != 0 {
						t.Errorf("%s unread callback arguments = %v, want unread %t at argument 0", row.caller, c.unreadArgs, row.unread)
					}
				}
				if !found {
					t.Errorf("%s has no summarized callback.Use call", row.caller)
				}
			}
			control := r.nodes[prog.Func(supplierPath, "NoCallback")]
			if control == nil || len(control.calls) != 2 {
				t.Fatal("the summary omitted the non-callback control calls")
			}
			for _, c := range control.calls {
				if len(r.funcArguments(control, c)) != 0 || len(c.unreadArgs) != 0 {
					t.Errorf("non-callback call %s has unread function arguments %v", c.site.Callee.Name, c.unreadArgs)
				}
			}
			return nil, nil
		},
	}
	analysistest.Run(t, dir, inspect, apiPath)
	if !inspected {
		t.Fatal("the analyzer did not inspect the API test pass")
	}
}
