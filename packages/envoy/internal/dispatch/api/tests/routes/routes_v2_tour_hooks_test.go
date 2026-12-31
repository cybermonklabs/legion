//go:build testhooks

package routes_test

import (
	"cmp"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func witnessedTour(t *testing.T) *testserver.RouteTour {
	t.Helper()
	return witnessed(t, testserver.NewRouteTourServingWithGenericPlans(t, apptest.RegisterModules, nil))
}

func witnessed(t *testing.T, tour *testserver.RouteTour) *testserver.RouteTour {
	t.Helper()
	var mode string
	if err := tour.Database.Pool.QueryRow(t.Context(), `show plan_cache_mode`).Scan(&mode); err != nil || mode != "force_generic_plan" {
		t.Fatalf("tour database plan_cache_mode = %q, want force_generic_plan: %v", mode, err)
	}
	t.Logf("TOUR_PLAN_MODE %s %s", t.Name(), mode)
	apitest.InstallDependencyWitness(t, tour.Database, apitest.WitnessTrees)
	return tour
}

// TestV2RouteTour walks every /api/v2 route the rules of /api/v2 bind, one step at least each,
// and holds each step to what every route answers alike:
//
//   - contract: each step answers with the expected status. The same response must match the
//     committed /api/v2 document for that operation and status: required members, declared
//     members and content type. An access read whose statement answers only yes or no is on the
//     request's open timer (GateReads.UntimedQuestions), so a new route's gate cannot stay out of the
//     auth series unseen. TestEachAccessReadOfARequestIsOnItsOpenTimer judges the other access reads.
//   - unknown-keys: each step sent again with ?zz_undeclared=1 is answered 400 QUERY_KEY_UNKNOWN,
//     naming the key and every key the route declares, and writes nothing (R4).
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
func v2RouteTour(t *testing.T, table []core.ApiRouteForTest) {
	profileRouteTour(t)
	t.Run("contract", func(t *testing.T) {
		t.Parallel()
		pprof.SetGoroutineLabels(pprof.WithLabels(t.Context(), pprof.Labels("phase", "contract")))
		var totals routeTourPathTime
		t.Cleanup(func() { totals.report(t) })
		gates := &testserver.GateReads{Timed: map[string]bool{}, Untimed: map[string]string{}}
		tour := witnessed(t, testserver.NewRouteTourServingWithGenericPlans(t, apptest.RegisterModules, gates)).Walking(table)
		steps := testserver.TourSteps()
		contract := testserver.NewTourContract(t)
		visits := apptest.VisitsOf(t, true, core.ApiRouteV2BoundForTest)
		for _, step := range steps {
			t.Run(step.NameMethod(), func(t *testing.T) {
				route := tour.StepRoute(t, step)
				started := time.Now()
				tour, request := step.SetupMethod(t, tour)
				setupDone := time.Now()
				gates.Taken()
				sending := time.Now()
				response := tour.Send(t, route, request, "")
				replied := time.Now()
				defer totals.add(started, setupDone, sending, replied)
				visits.Add(route)
				for sender, sql := range gates.UntimedQuestions() {
					t.Errorf("%s asks only whether the caller may see something, on no open timer: time it (core.AuthTimeOf(ctx).Span)\n\t%.300s", sender, sql)
				}
				if response.Code != step.Status {
					t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
				}
				contract.Hold(t, route, response)
			})
		}
	})

	t.Run("unknown-keys", func(t *testing.T) {
		t.Parallel()
		pprof.SetGoroutineLabels(pprof.WithLabels(t.Context(), pprof.Labels("phase", "unknown-keys")))
		var totals routeTourPathTime
		t.Cleanup(func() { totals.report(t) })
		tour := witnessedTour(t).Walking(table)
		testserver.EnsureRelayBeside(t, tour.Database)
		steps := testserver.TourSteps()
		for _, step := range steps {
			t.Run(step.NameMethod(), func(t *testing.T) {
				route := tour.StepRoute(t, step)
				started := time.Now()
				tour, request := step.SetupMethod(t, tour)
				setupDone := time.Now()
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
				requestStarted := time.Now()
				response := tour.Serve(sending)
				replied := time.Now()
				defer totals.add(started, setupDone, requestStarted, replied)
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
	})

	t.Run("undeclared-members", func(t *testing.T) {
		t.Parallel()
		tour := witnessedTour(t).Walking(table)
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

	t.Run("missing-objects", func(t *testing.T) {
		t.Parallel()
		tour := witnessedTour(t).Walking(table)
		steps := testserver.TourSteps()
		for _, step := range steps {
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
	})

	t.Run("refused-writer-on-a-key-of-no-issue", func(t *testing.T) {
		t.Parallel()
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

	t.Run("unauthenticated", func(t *testing.T) {
		t.Parallel()
		tour := witnessedTour(t).Walking(table)
		steps := testserver.TourSteps()
		for _, step := range steps {
			if tour.StepRoute(t, step).Caller.Kind == core.CallerNoneForTest {
				continue
			}
			t.Run(step.NameMethod(), func(t *testing.T) {
				route := tour.StepRoute(t, step)
				tour, request := step.SetupMethod(t, tour)
				request.As = testserver.TourCaller{}
				response := tour.Send(t, route, request, "")
				want := cmp.Or(step.NoCredential, apicode.NoIdentity)
				if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusUnauthorized || code != want.Name() {
					t.Fatalf("with no credential: answered %d %s, want 401 %s", response.Code, response.Body.String(), want.Name())
				}
			})
		}
	})

	t.Run("replays", func(t *testing.T) {
		t.Parallel()
		tour := witnessedTour(t).Walking(table)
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
	})

	t.Run("command-sign-in-replays", func(t *testing.T) {
		t.Parallel()
		testCommandSignInReplays(t)
	})
	t.Run("conditional-reads", func(t *testing.T) {
		t.Parallel()
		tour := witnessedTour(t).Walking(table)
		steps := testserver.TourSteps()
		held := 0
		for _, step := range steps {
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
	})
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

// This scratch probe times the existing setup, pre-request, request and post-request boundaries.
type routeTourPathTime struct {
	steps                         int
	setup, before, request, after time.Duration
}

func (m *routeTourPathTime) add(started, setupDone, requestStarted, replied time.Time) {
	m.steps++
	m.setup += setupDone.Sub(started)
	m.before += requestStarted.Sub(setupDone)
	m.request += replied.Sub(requestStarted)
	m.after += time.Since(replied)
}

func (m *routeTourPathTime) report(t *testing.T) {
	t.Helper()
	if m.steps < 402 || m.setup == 0 || m.request == 0 || m.after == 0 {
		t.Errorf("incomplete timing at %s: %+v", t.Name(), m)
	}
	t.Logf("TOUR_CRITICAL_PATH %s steps=%d setup_ns=%d before_ns=%d request_ns=%d after_ns=%d", t.Name(), m.steps, m.setup, m.before, m.request, m.after)
}

func profileRouteTour(t *testing.T) {
	t.Helper()
	output := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if output == "" {
		t.Fatal("the route tour profile requires a Bazel undeclared output directory")
	}
	cpu, err := os.Create(filepath.Join(output, "route-tour-cpu.pb.gz"))
	if err != nil {
		t.Fatalf("open the route tour CPU profile: %v", err)
	}
	if err := pprof.StartCPUProfile(cpu); err != nil {
		cpu.Close()
		t.Fatalf("start the route tour CPU profile: %v", err)
	}
	runtime.SetBlockProfileRate(int(time.Millisecond))
	t.Cleanup(func() {
		pprof.StopCPUProfile()
		if err := cpu.Close(); err != nil {
			t.Errorf("close the route tour CPU profile: %v", err)
		}
		runtime.SetBlockProfileRate(0)
		blocks, err := os.Create(filepath.Join(output, "route-tour-block.pb.gz"))
		if err != nil {
			t.Errorf("open the route tour block profile: %v", err)
			return
		}
		if err := pprof.Lookup("block").WriteTo(blocks, 0); err != nil {
			t.Errorf("write the route tour block profile: %v", err)
		}
		if err := blocks.Close(); err != nil {
			t.Errorf("close the route tour block profile: %v", err)
		}
	})
}
