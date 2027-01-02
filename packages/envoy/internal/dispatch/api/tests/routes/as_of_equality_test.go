//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The parts of TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen are the check t-routes:
// each route of kind answers, read with as_of at the cut, answers exactly what it answered at the cut, and
// nothing written after it, for each of three callers: alice, bob and a token with no person. Every
// read at the cut is made first, once the world has settled and the event horizon has reached it;
// the cut is the database's clock after the last of them; once that clock has passed the cut (awaitDatabasePast) the world is
// written again; and once that has settled, and the keyword table's fill has read every event
// past the cut (fillTextVersionsPast), each route is read with as_of at the cut. The as_of read
// is held to the read at the cut by asOfComparison, and every statement it sends is held to the
// writes a read may make (asOfReadWrites): the DPoP proof's replay row, a personal token's
// last_used_at and the caches Dispatch rebuilds. The callers' sessions were tied when they were
// verified, so before the rows a read-only token of a session no request has tied reads the first
// route with as_of (asOfRig.untiedCaller): its read must send its session's tie, and that insert
// must be one an as_of read may make.
//
// Each route is then read once more, with no as_of, by a fourth caller: a read-only token whose
// cut is the harness's cut and that is otherwise alice's read-only token that holds person
// (asOfRig.cutCaller). Its answer is held to that token's read at the cut, as an as_of read is.
//
// A row names a route or the entry of a case, which is read at the address of its route with cases
// (testserver.AsOfRow.ReadsAt). Each read at the cut must reach that address (the mux names its
// pattern) and be served:
// 200 for a caller its scopes admit, 403 OAUTH_SCOPE_REQUIRED for a caller without person on a
// person route, which the as_of read must then be refused alike, and 404 for a read of what only
// the writes after the cut made. And the writes after the cut must change what each row reads at
// the present for alice, so no row passes because nothing it reads moved.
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
//
// The check runs with the meaning vector arms off and on, and each arm in asOfParts parts, each a
// top-level test TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen<Arm>Part<N> with a world
// of its own: a part reads the rows (AsOfEqualityRows, then MadeUpAsOfRow) whose index is its number
// less one, modulo asOfParts, and the part that reads the first row also reads it with the untied
// caller. On one test each arm read every row one after another for more than 45 seconds on four
// CPUs.
func everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThenPart(t *testing.T, table []core.ApiRouteForTest, arms bool, part int) {
	t.Helper()
	if part < 1 || part > asOfParts {
		t.Fatalf("the as_of check has no part %d: want a part from 1 to %d", part, asOfParts)
	}
	inPart := func(rowIndex int) bool { return rowIndex%asOfParts == part-1 }
	searches := false
	for rowIndex, row := range testserver.AsOfEqualityRows {
		searches = searches || inPart(rowIndex) && apitest.AsOfSearchRoutes[row.Route]
	}
	testserver.WithMeaningVectorArm(t, arms, searches, func(t *testing.T, options testserver.TestServerOptions) {
		answersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, table, options, inPart)
	})
}

// asOfParts is the count of parts of each arm of the as_of check
// (everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThenPart). A part test added or removed in
// route_inventory_test.go needs the count changed with it.
const asOfParts = 3

// asOfPartVisits is the class of the routes a part of the as_of check must visit: each route that
// answers as of a cut (testserver.RowAnswersAsOf) and that a row of the part names, or that no row
// names at all, so that a route with no row is missed in every part.
func asOfPartVisits(rows []testserver.AsOfRow, inPart func(rowIndex int) bool) func(core.ApiRouteForTest) bool {
	named, ofPart := map[string]bool{}, map[string]bool{}
	for rowIndex, row := range rows {
		named[row.Route] = true
		ofPart[row.Route] = ofPart[row.Route] || inPart(rowIndex)
	}
	return func(route core.ApiRouteForTest) bool {
		name := apptest.RouteName(route)
		return testserver.RowAnswersAsOf(route) && (ofPart[name] || !named[name])
	}
}

func answersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T, table []core.ApiRouteForTest, options testserver.TestServerOptions, inPart func(rowIndex int) bool) {
	rows := append(slices.Clone(testserver.AsOfEqualityRows), testserver.MadeUpAsOfRow)
	visits := apptest.VisitsOfEntries(t, true, asOfPartVisits(rows, inPart))
	options.Register = apptest.RegisterModules
	rig := testserver.NewTracedAsOfRig(t, options)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	world.SeedHiddenComment(t, rig.Handler, rig.Database)
	world.SeedAnsweredThenResolved(t, rig.Handler, rig.Database)
	callers := slices.DeleteFunc(rig.Callers(t), func(caller apitest.AsOfReader) bool { return caller.Token == "asof-read-only" })
	author := slices.IndexFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Login == apitest.BrokerTestPerson })
	if author < 0 || !slices.ContainsFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Login == apitest.AsOfOtherPerson }) {
		t.Fatalf("the callers name no %s or no %s, so the comment %s keeps to herself is shown to none of them or hidden from none, and the cut token's reads have no read at the cut to be held to",
			apitest.BrokerTestPerson, apitest.AsOfOtherPerson, apitest.BrokerTestPerson)
	}
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range core.RoutesAndEntries(table) {
		routes[apptest.RouteName(route)] = route
	}
	reads := make([][]apitest.AsOfRead, len(rows))
	for index, row := range rows {
		reads[index] = row.ReadsAt(t, table, world)
	}
	rig.Settle(t)

	type readKey struct{ row, read, caller int }
	then := map[readKey]apitest.AsOfAnswer{}
	partRows := 0
	for rowIndex, row := range rows {
		if !inPart(rowIndex) {
			continue
		}
		partRows++
		for readIndex, read := range reads[rowIndex] {
			for callerIndex, caller := range callers {
				answer := rig.Read(t, caller, read.Target, false)
				if problem := servedAtTheCut(routes[row.Route], read, caller, answer); problem != "" {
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
	for rowIndex, row := range rows {
		if !inPart(rowIndex) || !apitest.AsOfSearchRoutes[row.Route] {
			continue
		}
		for readIndex, read := range reads[rowIndex] {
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
	if inPart(0) {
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
	}
	t.Logf("the cut is %s; %d rows, %d callers and the token cut at the cut; the comment %s reserved for %s",
		cut, partRows, len(callers), world.Hidden, apitest.BrokerTestPerson)

	for rowIndex, row := range rows {
		if !inPart(rowIndex) {
			continue
		}
		t.Run(row.Route, func(t *testing.T) {
			moved := false
			for readIndex, read := range reads[rowIndex] {
				for callerIndex, caller := range callers {
					atTheCut := then[readKey{rowIndex, readIndex, callerIndex}]
					if callerIndex == author {
						moved = moved || movedSinceTheCut(atTheCut, rig.Read(t, caller, read.Target, false))
					}
					rig.Statements.Take()
					answer := rig.Read(t, caller, testserver.WithAsOf(t, read.Target, cut), true)
					statements := rig.Statements.Take()
					if apitest.AsOfSearchRoutes[row.Route] {
						before := searchBeforeWrites[readKey{rowIndex, readIndex, callerIndex}]
						checkSearchAtCut(t, routes[row.Route], cut, world, read, caller, "before the later writes", before.answer, before.statements)
						checkSearchAtCut(t, routes[row.Route], cut, world, read, caller, "after the later writes", answer, statements)
						continue
					}
					comparison := testserver.AsOfComparison{Route: routes[row.Route], Cut: cut, World: world, Window: row.Window, Removed: read.Removed}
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
					checkSearchAtCut(t, routes[row.Route], cut, world, read, cutCaller, "before the later writes with a cut token", before.answer, before.statements)
					checkSearchAtCut(t, routes[row.Route], cut, world, read, cutCaller, "after the later writes with a cut token", answer, statements)
					continue
				}
				comparison := testserver.AsOfComparison{Route: routes[row.Route], Cut: cut, World: world, Window: row.Window, Removed: read.Removed, ByToken: true}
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
			visits.AddNamed(row.Route)
		})
	}
}

func checkSearchAtCut(t *testing.T, route core.ApiRouteForTest, cut asof.Cut, world *testserver.AsOfWorld, read apitest.AsOfRead, caller apitest.AsOfReader, phase string, answer apitest.AsOfAnswer, statements []string) {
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
		t.Errorf("%s as %s, %s (%s):\n  %s", apptest.RouteName(route), caller.Name, read.Target, phase, strings.Join(problems, "\n  "))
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

func fixedSearchProblems(route core.ApiRouteForTest, cut asof.Cut, world *testserver.AsOfWorld, read apitest.AsOfRead, caller apitest.AsOfReader, answer apitest.AsOfAnswer) []string {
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
	if err := testserver.ValidAbsent(apptest.RouteName(route), route.AbsentFields, absent); err != nil {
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

func servedAtTheCut(route core.ApiRouteForTest, read apitest.AsOfRead, caller apitest.AsOfReader, answer apitest.AsOfAnswer) string {
	needsPerson := slices.Contains(requestkit.CallerRuleScopesForTest(route.Caller), model.ScopePerson)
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

var (
	asOfWriteTable = regexp.MustCompile(`(?is)\b(?:insert\s+into|delete\s+from|merge\s+into|truncate(?:\s+table)?)\s+"?([a-z_][a-z0-9_."]*)` +
		`|\bupdate\s+(?:only\s+)?"?([a-z_][a-z0-9_."]*)"?(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?\s+set\b`)
	lastUsedAtOnly = regexp.MustCompile(`(?is)^\s*update\s+agent_tokens\s+set\s+last_used_at\s*=\s*now\(\)\s+where\b`)
)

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

// TestAWindowCountsFromTheCut: a window a route counts back from now counts back from the cut
// (decision 12). The cut is taken after an open ask and a message the listener took for its
// session. The test then waits until the database's clock, which counts an ask's age at the
// present, and Go's clock, which the answers read takes its now from, are both more than a second
// past the cut, and sends a second such message, so a window counted from now differs from one
// counted from the cut. GET /api/v1/asks/open answers as_of the cut and each ask's age_seconds
// from the cut. GET /api/v1/agents/{session_id}/answers takes since as the cut less 72 hours when
// the request names none and lists the message sent before the cut and not the one after; it
// takes a since a second less than seven days before the cut, which is more than seven days
// before now, and refuses one a second more than seven days before the cut 400.
func TestAWindowCountsFromTheCut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: apitest.NewAsOfListener(t)})
	const project = "ASOW"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "The window"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Windows count from the cut"}).Key
	send := func(body string) string {
		t.Helper()
		sent := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
			"body": body, "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw",
		}, "alice"))
		if len(sent.Deliveries) != 1 {
			t.Fatalf("the message %q's deliveries = %+v, want one attempt", body, sent.Deliveries)
		}
		if attempt := testserver.SettledMessageDelivery(t, database, sent.ID, 1); attempt.State != "sent" {
			t.Fatalf("the message %q's attempt = %+v, want sent", body, attempt)
		}
		return sent.ID
	}
	open := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Is the window counted from the cut?"})).ID
	before := send("Sent before the cut.")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	past := cut.Time().Add(time.Second)
	apitest.AwaitDatabasePast(t, database, past)
	apitest.AwaitGoClockPast(t, "the answers read", past)
	send("Sent after the cut.")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)

	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		if response.Code == http.StatusOK && response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
			t.Errorf("GET %s answered 200 with %s %q, want the cut %s: the route answers the present",
				target, contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader), cut)
		}
		return response
	}
	listed := func(t *testing.T, response *httptest.ResponseRecorder) (time.Time, []string) {
		t.Helper()
		answer := apitest.DecodeBody[struct {
			Since time.Time `json:"since"`
			From  time.Time `json:"from"`
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}](t, response)
		ids := []string{}
		for _, item := range answer.Items {
			ids = append(ids, item.ID)
		}
		if answer.Since.IsZero() {
			return answer.From, ids
		}
		return answer.Since, ids
	}

	t.Run("open asks", func(t *testing.T) {
		response := read(t, "/api/v1/asks/open?project="+project)
		if response.Code != http.StatusOK {
			t.Fatalf("open asks as of the cut: status=%d body=%s", response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[struct {
			AsOf string `json:"as_of"`
			Asks []struct {
				ID         string    `json:"id"`
				CreatedAt  time.Time `json:"created_at"`
				AgeSeconds int64     `json:"age_seconds"`
			} `json:"asks"`
		}](t, response)
		if !apitest.NamesInstant(answer.AsOf, cut.Time()) {
			t.Errorf("as_of = %s, want the cut %s", answer.AsOf, cut)
		}
		var ids []string
		for _, ask := range answer.Asks {
			want := max(0, (cut.Time().UnixMicro()-ask.CreatedAt.UnixMicro())/int64(time.Second/time.Microsecond))
			if ask.AgeSeconds != want {
				t.Errorf("ask %s: age_seconds = %d, want %d, its age at the cut", ask.ID, ask.AgeSeconds, want)
			}
			ids = append(ids, ask.ID)
		}
		if !slices.Equal(ids, []string{open}) {
			t.Errorf("open asks as of the cut = %v, want the one ask open then, %s", ids, open)
		}
	})
	for _, window := range []struct{ answers, start string }{
		{"/api/v1/agents/" + apitest.AsOfListenerSession + "/answers", "since"},
		{"/api/v2/agents/" + apitest.AsOfListenerSession + "/answers", "from"},
	} {
		starting := func(at time.Time) string {
			return window.answers + "?" + url.Values{window.start: {at.Format(time.RFC3339Nano)}}.Encode()
		}
		t.Run("the default "+window.start+" of the answers", func(t *testing.T) {
			response := read(t, window.answers)
			if response.Code != http.StatusOK {
				t.Fatalf("answers as of the cut: status=%d body=%s", response.Code, response.Body.String())
			}
			start, ids := listed(t, response)
			if want := cut.Time().Add(-conversations.SessionAnswersWindowForTest); !start.Equal(want) {
				t.Errorf("%s = %s, want the cut less 72 hours, %s", window.start, start.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
			}
			if !slices.Equal(ids, []string{before}) {
				t.Errorf("answers as of the cut = %v, want the one message sent before it, %s", ids, before)
			}
		})
		t.Run("a "+window.start+" a week before the cut", func(t *testing.T) {
			week := cut.Time().Add(-conversations.SessionAnswersOldestForTest)
			taken := read(t, starting(week.Add(time.Second)))
			if taken.Code != http.StatusOK {
				t.Errorf("a %s a second inside the week before the cut: status=%d body=%s, want 200: the week counts back from the cut",
					window.start, taken.Code, taken.Body.String())
			}
			refused := read(t, starting(week.Add(-time.Second)))
			if refused.Code != http.StatusBadRequest {
				t.Errorf("a %s a second before the week before the cut: status=%d body=%s, want 400", window.start, refused.Code, refused.Body.String())
			}
		})
		t.Run("a "+window.start+" after the cut", func(t *testing.T) {
			response := read(t, starting(cut.Time().Add(time.Second)))
			if response.Code != http.StatusOK {
				t.Fatalf("answers from a second after the cut: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			if _, ids := listed(t, response); len(ids) != 0 {
				t.Errorf("answers from a second after the cut = %v, want none", ids)
			}
		})
	}
}

// TestThePastTimeIssueListingRefusesAFilterWithNoHistory: the issue listing serves route_status
// and pinned at the present, and refuses each with a cut 400 AS_OF_NOT_SERVED naming the
// parameter, since the route roster and a person's pins keep no history (decision 5).
func TestThePastTimeIssueListingRefusesAFilterWithNoHistory(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const project = "ASOL"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "The listing"}, "alice")
	apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "An issue the listing lists"})
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	for _, filter := range []struct{ parameter, value string }{
		{"route_status", model.RouteNoHolder},
		{"pinned", "true"},
	} {
		t.Run(filter.parameter, func(t *testing.T) {
			target := "/api/v1/issues?" + url.Values{"project": {project}, filter.parameter: {filter.value}}.Encode()
			if present := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); present.Code != http.StatusOK {
				t.Fatalf("%s at the present: status=%d body=%s, want 200: the listing serves the filter", target, present.Code, present.Body.String())
			}
			past := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal(past.Body.Bytes(), &refusal)
			if past.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.Contains(refusal.Error, filter.parameter) {
				t.Errorf("%s as of the cut: status=%d body=%s, want 400 %s naming %s",
					target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed, filter.parameter)
			}
		})
	}
}

// TestAPastTimeThreadListRefusesAPageOfThreads: the three issue thread lists answer a page of
// threads (?order=activity) at the present, and refuse it at a cut 400 AS_OF_NOT_SERVED naming
// order (refuseThreadPageAtCut), before the list parses the page. A page whose
// limit the present refuses 400 INVALID_QUERY is refused at the cut for its order all the same.
// The same list at the cut with no order answers
// 200.
func TestAPastTimeThreadListRefusesAPageOfThreads(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const project = "ASOP"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "The thread pages"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "An issue whose threads are paged"})
	testserver.SettlePendingDocuments(t, database, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	for _, list := range []string{"asks", "comments", "messages"} {
		t.Run(list, func(t *testing.T) {
			base := "/api/v1/issues/" + issue.Key + "/" + list
			page := base + "?" + url.Values{"order": {"activity"}}.Encode()
			if present := testserver.ListRead(t, handler, page, apitest.ListReadOptions{}); present.Code != http.StatusOK || !strings.Contains(present.Body.String(), `"threads"`) {
				t.Fatalf("%s at the present: status=%d body=%s, want 200 with a page of threads", page, present.Code, present.Body.String())
			}
			unparsed := base + "?" + url.Values{"order": {"activity"}, "limit": {"0"}}.Encode()
			if present := testserver.ListRead(t, handler, unparsed, apitest.ListReadOptions{}); present.Code != http.StatusBadRequest {
				t.Fatalf("%s at the present: status=%d body=%s, want 400: the page's limit is out of range", unparsed, present.Code, present.Body.String())
			}
			for _, target := range []string{page, unparsed} {
				past := testserver.ListRead(t, handler, testserver.WithAsOf(t, target, cut), apitest.ListReadOptions{})
				var refusal apitest.RefusalAnswer
				_ = json.Unmarshal(past.Body.Bytes(), &refusal)
				if past.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, "order: ") {
					t.Errorf("%s as of the cut: status=%d body=%s, want 400 %s naming order",
						target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed)
				}
			}
			if past := testserver.ListRead(t, handler, testserver.WithAsOf(t, base, cut), apitest.ListReadOptions{}); past.Code != http.StatusOK {
				t.Errorf("%s as of the cut: status=%d body=%s, want 200: the list with no order answers at a cut", base, past.Code, past.Body.String())
			}
		})
	}
}
