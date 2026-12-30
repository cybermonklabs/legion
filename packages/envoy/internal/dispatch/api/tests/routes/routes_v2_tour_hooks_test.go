//go:build testhooks

package routes_test

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestV2RouteTour walks every /api/v2 route the rules of /api/v2 bind, one step at least each,
// and holds each step to what every route answers alike:
//
//   - contract-1 and contract-2: each step is first refused, and then answered, in one of two worlds
//     that share the steps, since one world for all of them takes about a minute. Each refusal must
//     be one that the committed /api/v2 document lists on the operation (HoldRefusal). With
//     ?zz_undeclared=1 the step is answered 400 QUERY_KEY_UNKNOWN, naming the key and every key the
//     route declares, and writes nothing (R4). Naming in its path a stored object that does not
//     exist, it is answered 404 with that object's code (decision 11, R7). With no credential, where
//     its route is not public, it is answered 401 with the identity layer's code. As it stands, it
//     answers with the expected status, and the response must match the document for that operation
//     and status: required members, declared members and content type. A GET step that answers 200
//     is then read plain, under gzip, and again naming each read's ETag in If-None-Match
//     (requireConditionalReads): a JSON answer carries a strong ETag and Cache-Control: private,
//     no-cache, or its route's own, and answers 304 with no body to its own tag, and a row that
//     names NoETag carries no ETag.
//   - undeclared-members: each write step sent with a body member, or an upload's field, the
//     route does not declare is answered the status the step names, as it is without it (R4).
//   - refused-writer-on-a-key-of-no-issue: each step of a Legion daemon's write, sent by its own
//     writer naming an issue key no issue has, is answered the rule's 403, and every /api/v2 such
//     write is sent.
//   - replays: each write step sent twice under one Idempotency-Key is answered the same body the
//     second time (the same JSON value, for a route whose Replay or Reread answers the resource
//     afresh, but the members its step names as answered as they stand, ReplayMoves), marked a
//     replay, with no second event; a route whose answer holds a secret and declares no recovery
//     answers the repeat 409 KEY_COMMITTED (R8).
func v2RouteTour(t *testing.T, table []core.ApiRouteForTest) {
	for world := range 2 {
		t.Run(fmt.Sprintf("contract-%d", world+1), func(t *testing.T) {
			t.Parallel()
			tour := testserver.NewRouteTour(t).Walking(table)
			testserver.EnsureRelayBeside(t, tour.Database)
			contract := testserver.NewTourContract(t)
			reads, revalidated := 0, 0
			for index, step := range testserver.TourSteps() {
				if index%2 != world {
					continue
				}
				t.Run(step.NameMethod(), func(t *testing.T) {
					route := tour.StepRoute(t, step)
					tour, request := step.SetupMethod(t, tour)
					t.Run("an undeclared query key", func(t *testing.T) {
						requireUndeclaredKeyRefused(t, tour, contract, route, request)
					})
					for _, missing := range step.Missing {
						t.Run("{"+missing.Param+"} naming no stored object", func(t *testing.T) {
							requireMissingObjectRefused(t, tour, contract, route, request, missing)
						})
					}
					if route.Caller.Kind != core.CallerNoneForTest {
						t.Run("no credential", func(t *testing.T) {
							anonymous := request
							anonymous.As = testserver.TourCaller{}
							want := cmp.Or(step.NoCredential, apicode.NoIdentity)
							if want.Status() != http.StatusUnauthorized {
								t.Fatalf("the step names %s, whose status is %d, want a code of 401", want.Name(), want.Status())
							}
							contract.HoldRefusal(t, route, tour.Send(t, route, anonymous, ""), want)
						})
					}
					response := tour.Send(t, route, request, "")
					if response.Code != step.Status {
						t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
					}
					contract.Hold(t, route, response)
					if step.Method != http.MethodGet || step.Status != http.StatusOK {
						return
					}
					reads++
					awaitTourQuiet(t, tour)
					if requireConditionalReads(t, route, func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
						sending := tour.Request(t, route, request, "")
						if gzip {
							sending.Header.Set("Accept-Encoding", "gzip")
						}
						if ifNoneMatch != "" {
							sending.Header.Set("If-None-Match", ifNoneMatch)
						}
						return tour.Serve(sending)
					}) {
						revalidated++
					}
				})
			}
			if reads != 0 && revalidated == 0 {
				t.Fatal("UNKNOWN: the subtest read no /api/v2 GET route's JSON answer again by its ETag, so it proves nothing of one")
			}
		})
	}

	t.Run("undeclared-members", func(t *testing.T) {
		t.Parallel()
		tour := testserver.NewRouteTour(t).Walking(table)
		steps := testserver.TourSteps()
		for _, step := range steps {
			if step.Method == http.MethodGet {
				continue
			}
			if tour.StepRoute(t, step).Body.Kind == api.BodyNoneForTest {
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
	})

	t.Run("refused-writer-on-a-key-of-no-issue", func(t *testing.T) {
		t.Parallel()
		tour := testserver.NewRouteTour(t)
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
		for _, route := range testserver.ReadOnlyTable() {
			if strings.HasPrefix(route.Pattern, "/api/v2/") && testserver.JudgesItsWriterByBody(route.Caller.Kind) && core.PatternNames(route.Pattern, "key") {
				daemonWrites = append(daemonWrites, route.Method+" "+route.Pattern)
			}
		}
		slices.Sort(daemonWrites)
		if reached := slices.Sorted(maps.Keys(sent)); !slices.Equal(reached, daemonWrites) {
			t.Errorf("sent a refused writer on a key of no issue to %d writes:\n\t%s\nwant every /api/v2 write of a Legion daemon's rule, %d:\n\t%s",
				len(reached), strings.Join(reached, "\n\t"), len(daemonWrites), strings.Join(daemonWrites, "\n\t"))
		}
	})

	t.Run("replays", func(t *testing.T) {
		t.Parallel()
		tour := testserver.NewRouteTour(t).Walking(table)
		steps := testserver.TourSteps()
		for _, step := range steps {
			route := tour.StepRoute(t, step)
			if !core.KeyedMethodForTest(route) {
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
				if route.Replay != nil || route.Reread != nil {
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
	})

	t.Run("command-sign-in-replays", func(t *testing.T) {
		t.Parallel()
		testCommandSignInReplays(t)
	})
}

// awaitTourQuiet waits for what the steps before left running. A step's document settles after its
// answer, so a settlement can write beside the next request.
func awaitTourQuiet(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	testserver.AwaitQuietDatabase(t, tour.Database, false)
	testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
}

// requireUndeclaredKeyRefused sends the step with ?zz_undeclared=1: the refusal names the key and
// every key the route declares, and a write so refused writes nothing.
func requireUndeclaredKeyRefused(t *testing.T, tour *testserver.RouteTour, contract *testserver.TourContract, route core.ApiRouteForTest, request testserver.TourRequest) {
	t.Helper()
	write := route.Method != http.MethodGet
	request.Query = apitest.WithQueryValue(request.Query, "zz_undeclared", "1")
	sending := tour.Request(t, route, request, "")
	proof, carried := apitest.DpopProofOf(t, sending)
	var before map[string]string
	var proofsBefore map[apitest.DpopProof]bool
	var ownersBefore map[string]bool
	if write {
		awaitTourQuiet(t, tour)
		if _, err := tour.Database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
			t.Fatalf("stamp the personal tokens' last use: %v", err)
		}
		before, proofsBefore, ownersBefore = apitest.DatabaseFingerprint(t, tour.Database), apitest.DpopProofRows(t, tour.Database), apitest.SessionOwnerRows(t, tour.Database)
	}
	response := tour.Serve(sending)
	contract.HoldRefusal(t, route, response, apicode.QueryKeyUnknown)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("answered %d %s, want 400", response.Code, response.Body.String())
	}
	refusal := apitest.DecodeBody[core.QueryKeyUnknownBody](t, response)
	if want := testserver.DeclaredQueryKeys(route); refusal.Key != "zz_undeclared" || !slices.Equal(refusal.Declared, want) {
		t.Fatalf("answered %s, want a refusal naming zz_undeclared and %v", response.Body.String(), want)
	}
	if !write {
		return
	}
	awaitTourQuiet(t, tour)
	for _, problem := range apitest.RefusedWriteProblems(before, apitest.DatabaseFingerprint(t, tour.Database),
		proofsBefore, apitest.DpopProofRows(t, tour.Database), ownersBefore, apitest.SessionOwnerRows(t, tour.Database), proof, carried,
		tour.ExpectedTie(request.As.Token)) {
		t.Errorf("%s %s with an undeclared key %s", route.Method, route.Pattern, problem)
	}
}

// requireMissingObjectRefused sends the step naming an object that does not exist. Where a caller of
// another project is refused, the same refusal answers for a project that does exist, so the answer
// does not tell which keys exist.
func requireMissingObjectRefused(t *testing.T, tour *testserver.RouteTour, contract *testserver.TourContract, route core.ApiRouteForTest,
	request testserver.TourRequest, missing testserver.TourMissing) {
	t.Helper()
	if !slices.Contains(core.PatternWildcards(route.Pattern), missing.Param) {
		t.Fatalf("names {%s}, which is no wildcard of %s", missing.Param, route.Pattern)
	}
	if keepsItsAnswer(route, request, missing.Param) {
		t.Fatalf("names {%s} of %s, which names no object Dispatch stores: it keeps today's answer (ruling A)",
			missing.Param, route.Pattern)
	}
	request = missing.Naming(t, tour, route, request)
	response := tour.Send(t, route, request, "")
	contract.HoldRefusal(t, route, response, missing.Code)
	switch {
	case route.ProjectScopedCallers:
		existing := maps.Clone(request.Path)
		existing[missing.Param] = tour.Project(t)
		request.Path = existing
		if problem := projectScopedMissingProblem(t, response, tour.Send(t, route, request, "")); problem != "" {
			t.Fatalf("naming {%s}: %s", missing.Param, problem)
		}
	case response.Code != http.StatusNotFound && !(route.PrivacyStoresReach && route.Method == http.MethodPut):
		t.Fatalf("naming {%s} %q: answered %d %s, want 404", missing.Param, missing.Value, response.Code, response.Body.String())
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
