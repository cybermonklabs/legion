//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen is the check t-routes: each route of
// kind answers, read with as_of at the cut, answers exactly what it answered at the cut, and
// nothing written after it, for each of four callers. Every read at the cut is made first, once
// the world has settled and the event horizon has reached it; the cut is the database's clock
// after the last of them; once that clock has passed the cut (awaitDatabasePast) the world is
// written again; and once that has settled, and the keyword table's fill has read every event
// past the cut (fillTextVersionsPast), each route is read with as_of at the cut. The as_of read
// is held to the read at the cut by asOfComparison, and every statement it sends is held to the
// writes a read may make (asOfReadWrites): the DPoP proof's replay row, a personal token's
// last_used_at and the caches Dispatch rebuilds. The callers' sessions were tied when they were
// verified, so before the rows a read-only token of a session no request has tied reads the first
// route with as_of (asOfRig.untiedCaller): its read must send its session's tie, and that insert
// must be one an as_of read may make.
//
// Each route is then read once more, with no as_of, by a fifth caller: a read-only token whose
// cut is the harness's cut and that is otherwise alice's read-only token that holds person
// (asOfRig.cutCaller). Its answer is held to that token's read at the cut, as an as_of read is.
//
// Each read at the cut must reach the row's own route (the mux names its pattern) and be served:
// 200 for a caller its scopes admit, 403 OAUTH_SCOPE_REQUIRED for a caller without person on a
// person route, which the as_of read must then be refused alike, and 404 for a read of what only
// the writes after the cut made. And the writes after the cut must change what each row reads at
// the present, for one caller at least, so no row passes because nothing it reads moved.
//
// Before the cut, the world gains a comment of alice's that its search word matches and whose
// node is reserved for her (seedHiddenComment), so INFRA-1149's visibility hides it from one of
// the callers, bob's (asOfOtherPerson). Each search read whose query matches it (asOfRead.hidden)
// must show it to alice's caller and not to bob's, at the cut and as of it (hiddenShown), so a
// search row cannot pass because the comment matched nothing or because no caller had it hidden.
//
// Before the cut, the world also gains an ask answered and then resolved
// (seedAnsweredThenResolved), whose answer's words the keyword table's version of it at the cut
// holds. Each search read whose query matches its question (asOfRead.resolved) must show that ask
// with a snippet that holds no word of its answer, at the cut and as of it (resolvedAnswerShown),
// so the row cannot pass because the ask matched nothing.
func everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T, table []core.ApiRoute) {
	testserver.WithMeaningVectorArms(t, func(t *testing.T, options testserver.TestServerOptions) {
		answersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, table, options)
	})
}

func answersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T, table []core.ApiRoute, options testserver.TestServerOptions) {
	rig := testserver.NewTracedAsOfRig(t, options)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	world.SeedHiddenComment(t, rig.Handler, rig.Database)
	world.SeedAnsweredThenResolved(t, rig.Handler, rig.Database)
	callers := rig.Callers(t)
	author := slices.IndexFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Login == apitest.BrokerTestPerson })
	if author < 0 || !slices.ContainsFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Login == apitest.AsOfOtherPerson }) {
		t.Fatalf("the callers name no %s or no %s, so the comment %s keeps to herself is shown to none of them or hidden from none, and the cut token's reads have no read at the cut to be held to",
			apitest.BrokerTestPerson, apitest.AsOfOtherPerson, apitest.BrokerTestPerson)
	}
	rows := testserver.GetRowsOf(table)
	rig.Settle(t)

	type readKey struct{ row, read, caller int }
	then := map[readKey]apitest.AsOfAnswer{}
	for rowIndex, row := range testserver.AsOfEqualityRows {
		for readIndex, read := range row.Reads(world) {
			if _, pattern := rows.Handler(httptest.NewRequest(http.MethodGet, read.Target, nil)); pattern != row.Route {
				t.Fatalf("%s: the read %s reaches %q, not the row's route", row.Route, read.Target, pattern)
			}
			for callerIndex, caller := range callers {
				answer := rig.Read(t, caller, read.Target, false)
				if problem := servedAtTheCut(row.Route, read, caller, answer); problem != "" {
					t.Fatalf("%s as %s, %s: %s", row.Route, caller.Name, read.Target, problem)
				}
				if problem := world.HiddenShown(read, caller, answer); problem != "" {
					t.Fatalf("%s as %s, %s: at the cut, %s", row.Route, caller.Name, read.Target, problem)
				}
				if problem := world.ResolvedAnswerShown(read, answer); problem != "" {
					t.Fatalf("%s as %s, %s: at the cut, %s", row.Route, caller.Name, read.Target, problem)
				}
				then[readKey{rowIndex, readIndex, callerIndex}] = answer
			}
		}
	}
	cut := rig.Cut(t)
	cutCaller := rig.CutCaller(t, cut)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	type recordedRead struct {
		answer     apitest.AsOfAnswer
		statements []string
	}
	searchBeforeWrites := map[readKey]recordedRead{}
	searchCallers := append(slices.Clone(callers), cutCaller)
	for rowIndex, row := range testserver.AsOfEqualityRows {
		if !apitest.AsOfSearchRoutes[row.Route] {
			continue
		}
		for readIndex, read := range row.Reads(world) {
			for callerIndex, caller := range searchCallers {
				rig.Statements.Take()
				target := read.Target
				if callerIndex < len(callers) {
					target = testserver.WithAsOf(t, target, cut)
				}
				answer := rig.Read(t, caller, target, true)
				searchBeforeWrites[readKey{rowIndex, readIndex, callerIndex}] = recordedRead{
					answer: answer, statements: rig.Statements.Take(),
				}
			}
		}
	}
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	rig.Settle(t)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time().Add(time.Second))
	untied := rig.UntiedCaller(t)
	first := testserver.AsOfEqualityRows[0].Reads(world)[0]
	rig.Statements.Take()
	if answer := rig.Read(t, untied, testserver.WithAsOf(t, first.Target, cut), true); answer.Status != http.StatusOK {
		t.Fatalf("%s as %s, %s: status %d, want 200: %s", testserver.AsOfEqualityRows[0].Route, untied.Name, first.Target, answer.Status, apitest.AbbreviateAnswer(answer.Body))
	}
	statements := rig.Statements.Take()
	if !slices.ContainsFunc(statements, func(statement string) bool {
		return strings.Contains(strings.ToLower(statement), "insert into session_owners")
	}) {
		t.Fatalf("%s as %s: the as_of read sent no insert into session_owners among its %d statements, want its session's tie", testserver.AsOfEqualityRows[0].Route, untied.Name, len(statements))
	}
	if problems := asOfReadWrites(statements); len(problems) > 0 {
		t.Errorf("%s as %s, %s:\n  %s", testserver.AsOfEqualityRows[0].Route, untied.Name, first.Target, strings.Join(problems, "\n  "))
	}
	t.Logf("the cut is %s; %d rows, %d callers and the token cut at the cut; the comment %s reserved for %s",
		cut, len(testserver.AsOfEqualityRows), len(callers), world.Hidden, apitest.BrokerTestPerson)

	for rowIndex, row := range testserver.AsOfEqualityRows {
		t.Run(row.Route, func(t *testing.T) {
			moved := false
			for readIndex, read := range row.Reads(world) {
				for callerIndex, caller := range callers {
					atTheCut := then[readKey{rowIndex, readIndex, callerIndex}]
					moved = moved || movedSinceTheCut(atTheCut, rig.Read(t, caller, read.Target, false))
					rig.Statements.Take()
					answer := rig.Read(t, caller, testserver.WithAsOf(t, read.Target, cut), true)
					statements := rig.Statements.Take()
					if apitest.AsOfSearchRoutes[row.Route] {
						before := searchBeforeWrites[readKey{rowIndex, readIndex, callerIndex}]
						checkSearchAtCut(t, row.Route, cut, world, read, caller, "before the later writes", before.answer, before.statements)
						checkSearchAtCut(t, row.Route, cut, world, read, caller, "after the later writes", answer, statements)
						continue
					}
					comparison := testserver.AsOfComparison{Route: row.Route, Cut: cut, World: world, Window: row.Window, Removed: read.Removed}
					problems := comparison.Problems(atTheCut, answer)
					problems = append(problems, asOfReadWrites(statements)...)
					if problem := world.HiddenShown(read, caller, answer); problem != "" {
						problems = append(problems, "as of the cut, "+problem)
					}
					if problem := world.ResolvedAnswerShown(read, answer); problem != "" {
						problems = append(problems, "as of the cut, "+problem)
					}
					if len(problems) > 0 {
						t.Errorf("%s as %s, %s:\n  %s", row.Route, caller.Name, read.Target, strings.Join(problems, "\n  "))
					}
				}
				rig.Statements.Take()
				answer := rig.Read(t, cutCaller, read.Target, true)
				statements := rig.Statements.Take()
				if apitest.AsOfSearchRoutes[row.Route] {
					before := searchBeforeWrites[readKey{rowIndex, readIndex, len(callers)}]
					checkSearchAtCut(t, row.Route, cut, world, read, cutCaller, "before the later writes with a cut token", before.answer, before.statements)
					checkSearchAtCut(t, row.Route, cut, world, read, cutCaller, "after the later writes with a cut token", answer, statements)
					continue
				}
				comparison := testserver.AsOfComparison{Route: row.Route, Cut: cut, World: world, Window: row.Window, Removed: read.Removed}
				problems := comparison.Problems(then[readKey{rowIndex, readIndex, author}], answer)
				problems = append(problems, asOfReadWrites(statements)...)
				if problem := world.ResolvedAnswerShown(read, answer); problem != "" {
					problems = append(problems, "with the token cut at the cut, "+problem)
				}
				if len(problems) > 0 {
					t.Errorf("%s as %s, %s:\n  %s", row.Route, cutCaller.Name, read.Target, strings.Join(problems, "\n  "))
				}
			}
			if !moved {
				t.Errorf("%s: the writes after the cut changed nothing this row reads at the present, so it cannot tell an answer at the cut from the present's", row.Route)
			}
		})
	}
}

func checkSearchAtCut(t *testing.T, route string, cut asof.Cut, world *testserver.AsOfWorld, read apitest.AsOfRead, caller apitest.AsOfReader, phase string, answer apitest.AsOfAnswer, statements []string) {
	t.Helper()
	problems := fixedSearchProblems(route, cut, world, read, caller, answer)
	problems = append(problems, asOfReadWrites(statements)...)
	if problem := world.HiddenShown(read, caller, answer); problem != "" {
		problems = append(problems, problem)
	}
	if problem := world.ResolvedAnswerShown(read, answer); problem != "" {
		problems = append(problems, problem)
	}
	if len(problems) > 0 {
		t.Errorf("%s as %s, %s (%s):\n  %s", route, caller.Name, read.Target, phase, strings.Join(problems, "\n  "))
	}
}

func checkFixedSearchKnownMatches(read apitest.AsOfRead, caller apitest.AsOfReader, fixed []apitest.AsOfFixedSearchHit) []string {
	if read.EmptySearch {
		return nil
	}
	var known []apitest.AsOfKnownMatch
	if read.KnownMatches != nil {
		known = read.KnownMatches(caller)
	}
	if len(known) == 0 {
		return []string{fmt.Sprintf("the fixed answer for %s names no known match to hold", read.Target)}
	}
	var problems []string
	for _, match := range known {
		if match.ID == "" {
			problems = append(problems, fmt.Sprintf("the known match %s for %s has an empty id", match.Field, read.Target))
			continue
		}
		if !slices.ContainsFunc(fixed, func(hit apitest.AsOfFixedSearchHit) bool { return hit.Kind == match.Kind && hit.ID == match.ID }) {
			problems = append(problems, fmt.Sprintf("the fixed answer for %s holds no hit of %s (%s %s): a fixed answer for a read that matches at the cut must hold its known match",
				read.Target, match.Field, match.Kind, match.ID))
		}
	}
	return problems
}

func fixedSearchProblems(route string, cut asof.Cut, world *testserver.AsOfWorld, read apitest.AsOfRead, caller apitest.AsOfReader, answer apitest.AsOfAnswer) []string {
	if read.FixedSearch == nil {
		return []string{fmt.Sprintf("the search read %s has no fixed answer", read.Target)}
	}
	fixed := read.FixedSearch(caller)
	problems := checkFixedSearchKnownMatches(read, caller, fixed)
	if answer.Status != http.StatusOK {
		return append(problems, fmt.Sprintf("answers %d %s as of the cut, want 200", answer.Status, apitest.AbbreviateAnswer(answer.Body)))
	}
	if named := answer.Header.Get(contracts.DispatchAsOfHeader); named != cut.String() {
		problems = append(problems, fmt.Sprintf("its %s header is %q, want the cut %s", contracts.DispatchAsOfHeader, named, cut))
	}
	absent := apitest.AbsentPointers(answer.Header.Get(contracts.DispatchAsOfAbsentHeader))
	if err := testserver.ValidAbsent(route, testserver.DeclaredAbsent(route), absent); err != nil {
		problems = append(problems, "it names a field absent that the plan's list does not hold: "+err.Error())
	}
	doc, err := apitest.DecodeAsOfBody(answer.Body)
	if err != nil {
		return append(problems, fmt.Sprintf("its body is not JSON (%v): %s", err, apitest.AbbreviateAnswer(answer.Body)))
	}
	problems = append(problems, (testserver.AsOfComparison{World: world}).DeletedBodies(doc)...)
	problems = append(problems, apitest.AbsentButGiven(doc, absent)...)
	root, ok := doc.(map[string]any)
	if !ok {
		return append(problems, "its body is not a search response object")
	}
	for _, member := range []string{"total", "reachable"} {
		if want := json.Number(strconv.Itoa(len(fixed))); root[member] != want {
			problems = append(problems, fmt.Sprintf("/%s is %v as of the cut, want %s", member, root[member], want))
		}
	}
	var page displaymodel.SearchResponse
	if err := json.Unmarshal(answer.Body, &page); err != nil {
		return append(problems, fmt.Sprintf("decode search answer (%v): %s", err, apitest.AbbreviateAnswer(answer.Body)))
	}
	if page.TotalCapped {
		problems = append(problems, "/total_capped is true as of the cut, want false")
	}
	if page.Query.Broadened {
		problems = append(problems, "/query/broadened is true as of the cut, want false")
	}
	if len(page.Results) != len(fixed) {
		return append(problems, fmt.Sprintf("/results holds %d hits as of the cut, want %d: %s", len(page.Results), len(fixed), apitest.AbbreviateAnswer(answer.Body)))
	}
	for index, want := range fixed {
		got := page.Results[index]
		if got.Kind != want.Kind || got.ID != want.ID {
			problems = append(problems, fmt.Sprintf("/results/%d is %s %s as of the cut, want %s %s", index, got.Kind, got.ID, want.Kind, want.ID))
		}
		if got.Rank != want.Rank {
			problems = append(problems, fmt.Sprintf("/results/%d/rank is %s as of the cut, want %s",
				index, strconv.FormatFloat(got.Rank, 'g', -1, 64), strconv.FormatFloat(want.Rank, 'g', -1, 64)))
		}
		if got.Snippet != want.Snippet {
			problems = append(problems, fmt.Sprintf("/results/%d/snippet is %q as of the cut, want %q", index, got.Snippet, want.Snippet))
		}
		if got.Owner != want.Owner {
			problems = append(problems, fmt.Sprintf("/results/%d/owner is %+v as of the cut, want %+v", index, got.Owner, want.Owner))
		}
		if got.Href != want.Href {
			problems = append(problems, fmt.Sprintf("/results/%d/href is %q as of the cut, want %q", index, got.Href, want.Href))
		}
	}
	return problems
}

func movedSinceTheCut(then, present apitest.AsOfAnswer) bool {
	if then.Status != present.Status {
		return true
	}
	thenDoc, thenErr := apitest.DecodeAsOfBody(then.Body)
	presentDoc, presentErr := apitest.DecodeAsOfBody(present.Body)
	if thenErr != nil || presentErr != nil {
		return !bytes.Equal(then.Body, present.Body)
	}
	apitest.DropFreshSearchMembers(thenDoc, presentDoc)
	return !reflect.DeepEqual(thenDoc, presentDoc)
}

func servedAtTheCut(route string, read apitest.AsOfRead, caller apitest.AsOfReader, answer apitest.AsOfAnswer) string {
	needsPerson := slices.Contains(api.CallerRuleScopesForTest(testserver.Declared(route).Caller), model.ScopePerson)
	if needsPerson && !caller.Person {
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(answer.Body, &refusal)
		if answer.Status != http.StatusForbidden || refusal.Code != apitest.ReadWalkScopeCode {
			return fmt.Sprintf("a caller without person answered %d %s, want 403 %s", answer.Status, apitest.AbbreviateAnswer(answer.Body), apitest.ReadWalkScopeCode)
		}
		return ""
	}
	want := http.StatusOK
	if read.Missing {
		want = http.StatusNotFound
	}
	if answer.Status != want {
		return fmt.Sprintf("answered %d %s at the cut, want %d", answer.Status, apitest.AbbreviateAnswer(answer.Body), want)
	}
	return ""
}

var asOfWriteTable = regexp.MustCompile(`(?is)\b(?:insert\s+into|delete\s+from|merge\s+into|truncate(?:\s+table)?)\s+"?([a-z_][a-z0-9_."]*)` +
	`|\bupdate\s+(?:only\s+)?"?([a-z_][a-z0-9_."]*)"?(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?\s+set\b`)

var lastUsedAtOnly = regexp.MustCompile(`(?is)^\s*update\s+agent_tokens\s+set\s+last_used_at\s*=\s*now\(\)\s+where\b`)

func asOfReadWrites(statements []string) []string {
	allowed := map[string]bool{"dpop_proofs": true, "agent_sessions": true, "text_trees": true, "route_roster": true, "search_records": true}
	var problems []string
	proofSpent := false
	for _, statement := range statements {
		for _, match := range asOfWriteTable.FindAllStringSubmatch(statement, -1) {
			table := strings.ToLower(strings.ReplaceAll(match[1]+match[2], `"`, ""))
			if dot := strings.LastIndexByte(table, '.'); dot >= 0 {
				table = table[dot+1:]
			}
			proofSpent = proofSpent || table == "dpop_proofs"
			tie := table == "session_owners" && strings.HasPrefix(strings.ToLower(match[0]), "insert")
			if allowed[table] || tie || (table == "agent_tokens" && lastUsedAtOnly.MatchString(statement)) {
				continue
			}
			problems = append(problems, "the read wrote "+table+", which a read at a past time may not: "+apitest.AbbreviateAnswer([]byte(statement)))
		}
	}
	if !proofSpent {
		problems = append(problems, fmt.Sprintf("the trace holds no insert into dpop_proofs among the read's %d statements: it did not see the read", len(statements)))
	}
	return problems
}
