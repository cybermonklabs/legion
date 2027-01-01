//go:build testhooks

package routes_test

import (
	"cmp"
	"fmt"
	"hash/crc32"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func witnessedTour(t *testing.T) *testserver.RouteTour {
	t.Helper()
	return witnessed(t, testserver.NewRouteTourServing(t, apptest.RegisterModules))
}

func witnessed(t *testing.T, tour *testserver.RouteTour) *testserver.RouteTour {
	t.Helper()
	apitest.InstallDependencyWitness(t, tour.Database)
	return tour
}

const tourWalkGroups = 2

func inTourWalkGroups(t *testing.T, walk func(t *testing.T, group int, steps []testserver.TourStep)) {
	t.Helper()
	steps := testserver.TourSteps()
	for group := range tourWalkGroups {
		t.Run(fmt.Sprintf("group %d of %d", group+1, tourWalkGroups), func(t *testing.T) {
			t.Parallel()
			var dealt []testserver.TourStep
			for index := group; index < len(steps); index += tourWalkGroups {
				dealt = append(dealt, steps[index])
			}
			walk(t, group, dealt)
		})
	}
}

// The parts of TestV2RouteTour (v2RouteTourPart) walk every /api/v2 route the rules of /api/v2 bind,
// one step at least each, and hold each step to what every route answers alike:
//
//   - contract: each step answers with the expected status. The same response must match the
//     committed /api/v2 document for that operation and status: required members, declared
//     members and content type. An access read whose statement answers only yes or no is on the
//     request's open timer (GateReads.UntimedQuestions), so a new route's gate cannot stay out of the
//     auth series unseen. TestEachAccessReadOfARequestIsOnItsOpenTimer judges the other access reads.
//   - unknown-keys: each step sent again with ?zz_undeclared=1 is answered 400 QUERY_KEY_UNKNOWN,
//     naming the key and every key the route declares, and writes nothing (R4). The document must
//     list this refusal on the operation, and those of missing-objects and unauthenticated
//     (HoldRefusalAnswer).
//   - undeclared-members: each write step sent with a body member, or an upload's field, the
//     route does not declare is answered the status the step names, as it is without it (R4).
//   - missing-objects: each step whose path names a stored object, sent naming one that does not
//     exist, is answered 404 with that object's code (decision 11, R7).
//   - refused-writer-on-a-key-of-no-issue: each step of a Legion daemon's write, sent by its own
//     writer naming an issue key no issue has, is answered the rule's 403, and every /api/v2 such
//     write is sent.
//   - unauthenticated: each step of a route that is not public, sent with no credential, is
//     answered 401 with the identity layer's code.
//   - replays: each write step sent twice under one Idempotency-Key is answered the same body the
//     second time (the same JSON value, for a route whose Replay or Reread answers the resource
//     afresh, but the members its step names as answered as they stand, ReplayMoves), marked a
//     replay, with no second event; a route whose answer holds a secret and declares no recovery
//     answers the repeat 409 KEY_COMMITTED (R8).
//   - conditional-reads: each GET step that answers 200 is read plain, under gzip, and then again
//     naming each read's ETag in If-None-Match (requireConditionalReads): a JSON answer carries a
//     strong ETag and Cache-Control: private, no-cache, or its route's own, and answers 304 with no
//     body to its own tag, and a row that names NoETag carries no ETag.
var v2TourFamilies = map[string]v2TourFamily{
	"contract":                            {parts: 6, walk: v2TourContract},
	"unknown-keys":                        {parts: 4, walk: v2TourUnknownKeys},
	"undeclared-members":                  {parts: 2, walk: v2TourUndeclaredMembers},
	"missing-objects":                     {parts: 3, walk: v2TourMissingObjects},
	"refused-writer-on-a-key-of-no-issue": {parts: 1, walk: v2TourRefusedWriterOnAKeyOfNoIssue},
	"unauthenticated":                     {parts: 3, walk: v2TourUnauthenticated},
	"replays":                             {parts: 2, walk: v2TourReplays},
	"command-sign-in-replays": {parts: 1, walk: func(t *testing.T, _ []core.ApiRouteForTest, _ func(core.ApiRouteForTest) bool) {
		testCommandSignInReplays(t)
	}},
	"conditional-reads": {parts: 2, walk: v2TourConditionalReads},
}

// v2TourFamily is one family of the tour's checks: the count of its parts, each a top-level test
// TestV2RouteTour<Family>PartN of its own (route_inventory_hooks_test.go), and the walk of one part.
// v2RouteTourPart refuses a part outside 1 to the count, but it cannot see a part function that is
// missing: a part function added or removed needs the count changed with it.
type v2TourFamily struct {
	parts int
	walk  func(t *testing.T, table []core.ApiRouteForTest, inPart func(core.ApiRouteForTest) bool)
}

// v2RouteTourPart runs part of family (v2TourFamilies) on a tour of its own: the family's checks of
// the steps whose routes v2TourPartOf deals to that part. On one top-level test the families ran
// beside each other for more than two minutes on four CPUs, each case timed with its wait for the
// others.
func v2RouteTourPart(t *testing.T, table []core.ApiRouteForTest, family string, part int) {
	t.Helper()
	walk, known := v2TourFamilies[family]
	if !known || part < 1 || part > walk.parts {
		t.Fatalf("the tour has no part %d of a family %q: want a family of v2TourFamilies and a part from 1 to its count", part, family)
	}
	walk.walk(t, table, func(route core.ApiRouteForTest) bool { return v2TourPartOf(route, walk.parts) == part })
}

// v2TourPartOf deals a route to a part from 1 to parts by its name (apptest.RouteName): each route is
// in one part, and the steps a part sends are those of the routes its contract's visits judge,
// whatever the order of the steps.
func v2TourPartOf(route core.ApiRouteForTest, parts int) int {
	return int(crc32.ChecksumIEEE([]byte(apptest.RouteName(route)))%uint32(parts)) + 1
}

func v2TourContract(t *testing.T, table []core.ApiRouteForTest, inPart func(core.ApiRouteForTest) bool) {
	visits := apptest.VisitsOf(t, true, func(route core.ApiRouteForTest) bool { return testserver.Toured(route) && inPart(route) })
	gates := &testserver.GateReads{Timed: map[string]bool{}, Untimed: map[string]string{}}
	tour := witnessed(t, testserver.NewRouteTourTimed(t, apptest.RegisterModules, gates)).Walking(table)
	contract := testserver.NewTourContract(t)
	for _, step := range testserver.TourSteps() {
		if !inPart(tour.StepRoute(t, step)) {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			route := tour.StepRoute(t, step)
			tour, request := step.SetupMethod(t, tour)
			gates.Taken()
			response := tour.Send(t, route, request, "")
			visits.Add(route)
			for sender, sql := range gates.UntimedQuestions(t, tour.Database) {
				t.Errorf("%s asks only whether the caller may see something, on no open timer: time it (core.AuthTimeOf(ctx).Span)\n\t%.300s", sender, sql)
			}
			if response.Code != step.Status {
				t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
			}
			contract.Hold(t, route, response)
		})
	}
}

func v2TourUnknownKeys(t *testing.T, table []core.ApiRouteForTest, inPart func(core.ApiRouteForTest) bool) {
	tour := witnessedTour(t).Walking(table)
	testserver.EnsureRelayBeside(t, tour.Database)
	contract := testserver.NewTourContract(t)
	for _, step := range testserver.TourSteps() {
		if !inPart(tour.StepRoute(t, step)) {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			route := tour.StepRoute(t, step)
			tour, request := step.SetupMethod(t, tour)
			write := route.Method != http.MethodGet
			request.Query = apitest.WithQueryValue(request.Query, "zz_undeclared", "1")
			sending := tour.Request(t, route, request, "")
			proof, carried := apitest.DpopProofOf(t, sending)
			var before map[string]string
			var proofsBefore map[apitest.DpopProof]bool
			var ownersBefore map[string]bool
			var sessionsBefore map[string]string
			if write {
				testserver.AwaitBackgroundWrites(t, tour.Served)
				testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
				if _, err := tour.Database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
					t.Fatalf("stamp the personal tokens' last use: %v", err)
				}
				before, proofsBefore, ownersBefore = apitest.DatabaseFingerprint(t, tour.Database), apitest.DpopProofRows(t, tour.Database), apitest.SessionOwnerRows(t, tour.Database)
				sessionsBefore = apitest.AgentSessionRows(t, tour.Database)
			}
			response := tour.Serve(sending)
			contract.HoldRefusalAnswer(t, route, response, apicode.QueryKeyUnknown)
			refusal := apitest.DecodeBody[core.QueryKeyUnknownBody](t, response)
			if want := testserver.DeclaredQueryKeys(route); response.Code != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" ||
				refusal.Key != "zz_undeclared" || !slices.Equal(refusal.Declared, want) {
				t.Fatalf("answered %d %s, want 400 QUERY_KEY_UNKNOWN naming zz_undeclared and %v", response.Code, response.Body.String(), want)
			}
			if write {
				testserver.AwaitBackgroundWrites(t, tour.Served)
				testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
				after := apitest.DatabaseFingerprint(t, tour.Database)
				apitest.AllowTheUseOf(tour.WriterSession(request), before, after, sessionsBefore, apitest.AgentSessionRows(t, tour.Database))
				for _, problem := range apitest.RefusedWriteProblems(before, after,
					proofsBefore, apitest.DpopProofRows(t, tour.Database), ownersBefore, apitest.SessionOwnerRows(t, tour.Database), proof, carried,
					tour.ExpectedTie(request.As.Token)) {
					t.Errorf("%s with an undeclared key %s", step.NameMethod(), problem)
				}
			}
		})
	}
}

func v2TourUndeclaredMembers(t *testing.T, table []core.ApiRouteForTest, inPart func(core.ApiRouteForTest) bool) {
	tour := witnessedTour(t).Walking(table)
	steps := testserver.TourSteps()
	for _, step := range steps {
		if !inPart(tour.StepRoute(t, step)) {
			continue
		}
		if step.Method == http.MethodGet {
			continue
		}
		if tour.StepRoute(t, step).Body.Kind == requestkit.BodyNoneForTest {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			route := tour.StepRoute(t, step)
			tour, request := step.SetupMethod(t, tour)
			body := request.Body
			if body == nil {
				body = map[string]any{}
			}
			request.Body = withUndeclaredMember(t, body)
			if step.RefusesUndeclared {
				want := cmp.Or(step.UndeclaredCode, apicode.InvalidJSON)
				testserver.AwaitBackgroundWrites(t, tour.Served)
				before := apitest.DatabaseFingerprint(t, tour.Database)
				response := tour.Send(t, route, request, "")
				if code, text := testserver.RefusalOf(t, response); response.Code != want.Status() || code != want.Name() ||
					!strings.Contains(text, "zz_undeclared") {
					t.Fatalf("with a member the route does not declare: answered %d %s, want %d %s naming zz_undeclared",
						response.Code, response.Body.String(), want.Status(), want.Name())
				}
				testserver.AwaitBackgroundWrites(t, tour.Served)
				apitest.AssertUnchanged(t, step.NameMethod()+" with an undeclared member", before, apitest.DatabaseFingerprint(t, tour.Database))
				return
			}
			if response := tour.Send(t, route, request, ""); response.Code != step.Status {
				t.Fatalf("with a member the route does not declare: answered %d %s, want %d as without it",
					response.Code, response.Body.String(), step.Status)
			}
		})
	}
}

func v2TourMissingObjects(t *testing.T, table []core.ApiRouteForTest, inPart func(core.ApiRouteForTest) bool) {
	tour := witnessedTour(t).Walking(table)
	steps := testserver.TourSteps()
	contract := testserver.NewTourContract(t)
	for _, step := range steps {
		if !inPart(tour.StepRoute(t, step)) {
			continue
		}
		for _, missing := range step.Missing {
			t.Run(step.NameMethod()+" "+missing.Param, func(t *testing.T) {
				route := tour.StepRoute(t, step)
				if !slices.Contains(core.PatternWildcards(route.Pattern), missing.Param) {
					t.Fatalf("names {%s}, which is no wildcard of %s", missing.Param, route.Pattern)
				}
				tour, request := step.SetupMethod(t, tour)
				if keepsItsAnswer(route, request, missing.Param) {
					t.Fatalf("names {%s} of %s, which names no object Dispatch stores: it keeps today's answer (ruling A)",
						missing.Param, route.Pattern)
				}
				request = missing.Naming(t, tour, route, request)
				response := tour.Send(t, route, request, "")
				contract.HoldRefusalAnswer(t, route, response, missing.Code)
				if route.ProjectScopedCallers {
					existing := maps.Clone(request.Path)
					existing[missing.Param] = tour.Project(t)
					request.Path = existing
					if problem := projectScopedMissingProblem(t, response, tour.Send(t, route, request, "")); problem != "" {
						t.Fatalf("naming {%s}: %s", missing.Param, problem)
					}
					return
				}
				wantStatus := http.StatusNotFound
				if route.PrivacyStoresReach && route.Method == http.MethodPut {
					wantStatus = missing.Code.Status()
				}
				if code, _ := testserver.RefusalOf(t, response); response.Code != wantStatus || code != missing.Code.Name() {
					t.Fatalf("naming {%s} %q: answered %d %s, want %d %s", missing.Param, missing.Value,
						response.Code, response.Body.String(), wantStatus, missing.Code.Name())
				}
			})
		}
	}
}

// v2TourRefusedWriterOnAKeyOfNoIssue is one part: it holds that it sent every toured write of a
// Legion daemon's rule, so it takes every route.
func v2TourRefusedWriterOnAKeyOfNoIssue(t *testing.T, _ []core.ApiRouteForTest, _ func(core.ApiRouteForTest) bool) {
	tour := witnessedTour(t)
	sent := map[string]bool{}
	for _, step := range testserver.TourSteps() {
		for _, missing := range step.Missing {
			route := tour.StepRoute(t, step)
			if !testserver.JudgesItsWriterByBody(route.Caller.Kind) || missing.Param != "key" {
				continue
			}
			request := step.Setup(t, tour)
			if request.As != testserver.TourBearer("agent-token") {
				continue
			}
			request.Path = maps.Clone(request.Path)
			request.Path[missing.Param] = missing.Value
			answer := tour.Send(t, route, request, "")
			sent[route.Method+" "+route.Pattern] = true
			if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusForbidden || code != core.CallerRuleRefusalCodeForTest(route.Caller).Name() {
				t.Errorf("%s: a writer the rule refuses, on a key of no issue %q: answered %d %s, want 403 %s", step.NameMethod(), missing.Value,
					answer.Code, answer.Body.String(), core.CallerRuleRefusalCodeForTest(route.Caller).Name())
			}
		}
	}
	var daemonWrites []string
	for _, route := range apptest.ReadOnlyTable() {
		if testserver.Toured(route) && testserver.JudgesItsWriterByBody(route.Caller.Kind) && core.PatternNames(route.Pattern, "key") {
			daemonWrites = append(daemonWrites, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(daemonWrites)
	if reached := slices.Sorted(maps.Keys(sent)); !slices.Equal(reached, daemonWrites) {
		t.Errorf("sent a refused writer on a key of no issue to %d writes:\n\t%s\nwant every toured write of a Legion daemon's rule, %d:\n\t%s",
			len(reached), strings.Join(reached, "\n\t"), len(daemonWrites), strings.Join(daemonWrites, "\n\t"))
	}
}

func v2TourUnauthenticated(t *testing.T, table []core.ApiRouteForTest, inPart func(core.ApiRouteForTest) bool) {
	tour := witnessedTour(t).Walking(table)
	steps := testserver.TourSteps()
	contract := testserver.NewTourContract(t)
	for _, step := range steps {
		if !inPart(tour.StepRoute(t, step)) {
			continue
		}
		if tour.StepRoute(t, step).Caller.Kind == core.CallerNoneForTest {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			route := tour.StepRoute(t, step)
			tour, request := step.SetupMethod(t, tour)
			request.As = testserver.TourCaller{}
			response := tour.Send(t, route, request, "")
			want := cmp.Or(step.NoCredential, apicode.NoIdentity)
			contract.HoldRefusalAnswer(t, route, response, want)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusUnauthorized || code != want.Name() {
				t.Fatalf("with no credential: answered %d %s, want 401 %s", response.Code, response.Body.String(), want.Name())
			}
		})
	}
}

func v2TourReplays(t *testing.T, table []core.ApiRouteForTest, inPart func(core.ApiRouteForTest) bool) {
	tour := witnessedTour(t).Walking(table)
	steps := testserver.TourSteps()
	for _, step := range steps {
		if !inPart(tour.StepRoute(t, step)) {
			continue
		}
		route := tour.StepRoute(t, step)
		if !usecases.KeyedMethodForTest(route) {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			tour, request := step.SetupMethod(t, tour)
			key := uuid.NewString()
			first := tour.Send(t, route, request, key)
			if first.Code != step.Status {
				t.Fatalf("the first send answered %d %s, want %d", first.Code, first.Body.String(), step.Status)
			}
			events := tour.EventsBesideReceipts(t)
			again := tour.Send(t, route, request, key)
			sameAnswer := again.Body.String() == first.Body.String()
			if (route.Replay != nil || route.Reread != nil) && first.Body.Len() > 0 && again.Body.Len() > 0 {
				sameAnswer = apitest.JsonEqual(t, apitest.WithoutMembers(t, again.Body.Bytes(), step.ReplayMoves),
					string(apitest.WithoutMembers(t, first.Body.Bytes(), step.ReplayMoves)))
			}
			if route.AnswerHoldsSecret && route.Replay == nil {
				if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != "KEY_COMMITTED" {
					t.Fatalf("a repeat of a write whose answer holds a secret answered %d %s, want 409 KEY_COMMITTED",
						again.Code, again.Body.String())
				}
			} else if again.Code != first.Code || !apitest.Replayed(again) || !sameAnswer {
				t.Fatalf("the repeat answered %d %s (replayed %v), want the first answer %d %s, replayed",
					again.Code, again.Body.String(), apitest.Replayed(again), first.Code, first.Body.String())
			}
			if after := tour.EventsBesideReceipts(t); after != events {
				t.Fatalf("the repeat appended %d events, want none", after-events)
			}
		})
	}
}

func v2TourConditionalReads(t *testing.T, table []core.ApiRouteForTest, inPart func(core.ApiRouteForTest) bool) {
	tour := witnessedTour(t).Walking(table)
	steps := testserver.TourSteps()
	held := 0
	for _, step := range steps {
		if !inPart(tour.StepRoute(t, step)) {
			continue
		}
		if step.Method != http.MethodGet || step.Status != http.StatusOK {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			route := tour.StepRoute(t, step)
			tour, request := step.SetupMethod(t, tour)
			testserver.AwaitBackgroundWrites(t, tour.Served)
			read := func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
				sending := tour.Request(t, route, request, "")
				if gzip {
					sending.Header.Set("Accept-Encoding", "gzip")
				}
				if ifNoneMatch != "" {
					sending.Header.Set("If-None-Match", ifNoneMatch)
				}
				return tour.Serve(sending)
			}
			if requireConditionalReads(t, route, read) {
				held++
			}
		})
	}
	if held == 0 {
		t.Fatal("UNKNOWN: the subtest held no /api/v2 GET route's JSON answer, so it proves nothing")
	}
}

func refusalBody(name string, value any) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		body := maps.Clone(request.Body.(map[string]any))
		body[name] = value
		request.Body = body
		return request
	}
}

func brokerRefuses(method, path, code string, status int) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	body := map[string]string{"code": code, "error": "the secrets broker's refusal"}
	if status < http.StatusInternalServerError {
		body["answer_id"] = "tour-broker-answer"
	}
	return brokerAnswers(method, path, status, body)
}

func brokerAnswers(method, path string, status int, body map[string]string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		called := strings.ReplaceAll(path, "{id}", request.Path["id"])
		secrets, route := tour.Secrets, method+" "+called
		secrets.Mu.Lock()
		before, answered := secrets.Answers[route]
		secrets.Mu.Unlock()
		secrets.Answer(method, called, status, body)
		testcleanup.Add(t, func() {
			secrets.Mu.Lock()
			defer secrets.Mu.Unlock()
			if answered {
				secrets.Answers[route] = before
				return
			}
			delete(secrets.Answers, route)
		})
		return request
	}
}

func refusalDocumentAnchor(name string, value any) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		return refusalBody("anchor", map[string]any{"artifact": request.Path["id"], name: value})(t, tour, request)
	}
}

var (
	refusalStaleIssueUpload = refusalStaleUpload(func(t *testing.T, tour *testserver.RouteTour, key, name string) {
		tour.IssueDocument(t, key, name, "# Findings\n\nWhat the tour found first.\n")
	})
	refusalStaleProjectUpload = refusalStaleUpload(func(t *testing.T, tour *testserver.RouteTour, key, name string) {
		testserver.CreateProjectDocument(t, tour.Handler, key, name, "# Design\n\nThe tour's first design.\n")
	})
)

func refusalStaleUpload(store func(t *testing.T, tour *testserver.RouteTour, key, name string)) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		store(t, tour, request.Path["key"], request.Body.(map[string]any)["name"].(string))
		return refusalBody("precondition", map[string]any{"document": tourStaleDocumentToken})(t, tour, request)
	}
}

func refusalStaleFileUpload(owner string) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		const name, contentType = "tour-replaced.txt", "text/plain"
		target := owner
		for param, value := range request.Path {
			target = strings.ReplaceAll(target, "{"+param+"}", url.PathEscape(value))
		}
		stored := apitest.MultipartRequest(t, tour.Handler, target, map[string]string{"name": name}, name, contentType,
			[]byte("The file the tour replaces.\n"), "alice")
		if stored.Code != http.StatusCreated {
			t.Fatalf("store the file the upload replaces: status=%d body=%s", stored.Code, stored.Body.String())
		}
		stale := apitest.EncodeUploadBase(t, map[string]string{"document": tourStaleDocumentToken})
		request.Body = apitest.TourUpload{
			Fields:      map[string]string{"name": name, "precondition": stale},
			Filename:    name,
			ContentType: contentType,
			Content:     []byte("The tour's replacement of that file.\n"),
		}
		return request
	}
}

// form's {code, error, changed} (refuseStatusChangeKey).
func refusalKeyedStatusChange(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
	request.Body = map[string]any{"status": "in_progress", "dry_run": true}
	request.As = testserver.TourCaller{}
	request.Key = "tour-status-change-no-credential"
	return request
}
