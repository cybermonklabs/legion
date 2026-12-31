//go:build testhooks

package routes_test

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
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
	started := time.Now()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules)
	apitest.InstallDependencyWitness(t, tour.Database, apitest.WitnessTrees)
	setupCatalogOnce.Do(func() {
		rows, err := tour.Database.Pool.Query(t.Context(), `select tablename from pg_catalog.pg_tables where schemaname = 'public'`)
		if err != nil {
			t.Fatalf("read SQL profile's public tables: %v", err)
		}
		defer rows.Close()
		setupCatalog = map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatalf("read SQL profile table name: %v", err)
			}
			setupCatalog[name] = true
		}
		if err := rows.Err(); err != nil || len(setupCatalog) == 0 {
			t.Fatalf("read complete SQL profile table inventory: %d tables, %v", len(setupCatalog), err)
		}
	})
	t.Logf("TOUR_PROFILE_PHASE name=%q setup_ns=%d", t.Name(), time.Since(started).Nanoseconds())
	return tour
}

// TestV2RouteTour walks every /api/v2 route the rules of /api/v2 bind, one step at least each,
// and holds each step to what every route answers alike:
//
//   - contract: each step answers with the expected status. The same response must match the
//     committed /api/v2 document for that operation and status: required members, declared
//     members and content type.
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
	t.Run("contract", func(t *testing.T) {
		t.Parallel()
		tour := witnessedTour(t).Walking(table)
		steps := testserver.TourSteps()
		contract := testserver.NewTourContract(t)
		visits := apptest.VisitsOf(t, true, core.ApiRouteV2BoundForTest)
		for _, step := range steps {
			t.Run(step.NameMethod(), func(t *testing.T) {
				measure := startTourStep(step.NameMethod())
				defer measure.report(t)
				route := tour.StepRoute(t, step)
				tour, request := measure.setup(t, step, tour)
				response := measure.send(t, tour, route, request, "")
				visits.Add(route)
				if response.Code != step.Status {
					t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
				}
				contract.Hold(t, route, response)
			})
		}
	})

	t.Run("unknown-keys", func(t *testing.T) {
		t.Parallel()
		tour := witnessedTour(t).Walking(table)
		testserver.EnsureRelayBeside(t, tour.Database)
		steps := testserver.TourSteps()
		for _, step := range steps {
			t.Run(step.NameMethod(), func(t *testing.T) {
				measure := startTourStep(step.NameMethod())
				defer measure.report(t)
				route := tour.StepRoute(t, step)
				tour, request := measure.setup(t, step, tour)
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
				response := measure.serve(tour, sending)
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
				measure := startTourStep(step.NameMethod())
				defer measure.report(t)
				route := tour.StepRoute(t, step)
				tour, request := measure.setup(t, step, tour)
				body := request.Body
				if body == nil {
					body = map[string]any{}
				}
				request.Body = withUndeclaredMember(t, body)
				if step.RefusesUndeclared {
					want := cmp.Or(step.UndeclaredCode, apicode.InvalidJSON)
					testserver.AwaitBackgroundWrites(t, tour.Served)
					before := apitest.DatabaseFingerprint(t, tour.Database)
					response := measure.send(t, tour, route, request, "")
					if code, text := testserver.RefusalOf(t, response); response.Code != want.Status() || code != want.Name() ||
						!strings.Contains(text, "zz_undeclared") {
						t.Fatalf("with a member the route does not declare: answered %d %s, want %d %s naming zz_undeclared",
							response.Code, response.Body.String(), want.Status(), want.Name())
					}
					testserver.AwaitBackgroundWrites(t, tour.Served)
					apitest.AssertUnchanged(t, step.NameMethod()+" with an undeclared member", before, apitest.DatabaseFingerprint(t, tour.Database))
					return
				}
				if response := measure.send(t, tour, route, request, ""); response.Code != step.Status {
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
					measure := startTourStep(step.NameMethod())
					defer measure.report(t)
					route := tour.StepRoute(t, step)
					if !slices.Contains(core.PatternWildcards(route.Pattern), missing.Param) {
						t.Fatalf("names {%s}, which is no wildcard of %s", missing.Param, route.Pattern)
					}
					tour, request := measure.setup(t, step, tour)
					if keepsItsAnswer(route, request, missing.Param) {
						t.Fatalf("names {%s} of %s, which names no object Dispatch stores: it keeps today's answer (ruling A)",
							missing.Param, route.Pattern)
					}
					request = missing.Naming(t, tour, route, request)
					response := measure.send(t, tour, route, request, "")
					if route.ProjectScopedCallers {
						existing := maps.Clone(request.Path)
						existing[missing.Param] = tour.Project(t)
						request.Path = existing
						if problem := projectScopedMissingProblem(t, response, measure.send(t, tour, route, request, "")); problem != "" {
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
				measure := startTourStep(step.NameMethod())
				mark := tour.Statements.Mark()
				setupStarted := time.Now()
				request := step.Setup(t, tour)
				measure.setupTime += time.Since(setupStarted)
				measure.readSetupStatements(tour.Statements, mark)
				if request.As != testserver.TourBearer("agent-token") {
					measure.report(t)
					continue
				}
				request.Path = maps.Clone(request.Path)
				request.Path[missing.Param] = missing.Value
				answer := measure.send(t, tour, route, request, "")
				sent[route.Method+" "+route.Pattern] = true
				if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusForbidden || code != core.CallerRuleRefusalCodeForTest(route.Caller).Name() {
					t.Errorf("%s: a writer the rule refuses, on a key of no issue %q: answered %d %s, want 403 %s", step.NameMethod(), missing.Value,
						answer.Code, answer.Body.String(), core.CallerRuleRefusalCodeForTest(route.Caller).Name())
				}
				measure.report(t)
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
				measure := startTourStep(step.NameMethod())
				defer measure.report(t)
				route := tour.StepRoute(t, step)
				tour, request := measure.setup(t, step, tour)
				request.As = testserver.TourCaller{}
				response := measure.send(t, tour, route, request, "")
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
				measure := startTourStep(step.NameMethod())
				defer measure.report(t)
				tour, request := measure.setup(t, step, tour)
				key := uuid.NewString()
				first := measure.send(t, tour, route, request, key)
				if first.Code != step.Status {
					t.Fatalf("the first send answered %d %s, want %d", first.Code, first.Body.String(), step.Status)
				}
				events := tour.EventsBesideReceipts(t)
				again := measure.send(t, tour, route, request, key)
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
				measure := startTourStep(step.NameMethod())
				defer measure.report(t)
				route := tour.StepRoute(t, step)
				tour, request := measure.setup(t, step, tour)
				testserver.AwaitBackgroundWrites(t, tour.Served)
				read := func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
					sending := tour.Request(t, route, request, "")
					if gzip {
						sending.Header.Set("Accept-Encoding", "gzip")
					}
					if ifNoneMatch != "" {
						sending.Header.Set("If-None-Match", ifNoneMatch)
					}
					return measure.serve(tour, sending)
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

type routeTourStepTiming struct {
	name            string
	started         time.Time
	setupTime       time.Duration
	requestTime     time.Duration
	requests        int
	setupStatements []apitest.SentStatement
}

func startTourStep(name string) *routeTourStepTiming {
	return &routeTourStepTiming{name: name, started: time.Now()}
}

func (measure *routeTourStepTiming) setup(t *testing.T, step testserver.TourStep, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
	t.Helper()
	mark := tour.Statements.Mark()
	started := time.Now()
	next, request := step.SetupMethod(t, tour)
	measure.setupTime += time.Since(started)
	if next != tour {
		mark = 0
	}
	measure.readSetupStatements(next.Statements, mark)
	return next, request
}

func (measure *routeTourStepTiming) send(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, request testserver.TourRequest, key string) *httptest.ResponseRecorder {
	t.Helper()
	started := time.Now()
	defer func() { measure.requestTime += time.Since(started) }()
	measure.requests++
	return tour.Send(t, route, request, key)
}

func (measure *routeTourStepTiming) serve(tour *testserver.RouteTour, sending *http.Request) *httptest.ResponseRecorder {
	started := time.Now()
	defer func() { measure.requestTime += time.Since(started) }()
	measure.requests++
	return tour.Serve(sending)
}

func (measure *routeTourStepTiming) report(t *testing.T) {
	t.Helper()
	total := time.Since(measure.started)
	t.Logf("TOUR_PROFILE test=%q step=%q setup_ns=%d request_ns=%d requests=%d check_other_ns=%d total_ns=%d",
		t.Name(), measure.name, measure.setupTime.Nanoseconds(), measure.requestTime.Nanoseconds(), measure.requests,
		(total - measure.setupTime - measure.requestTime).Nanoseconds(), total.Nanoseconds())
	measure.reportSetupSQL(t)
}

var setupRelation = regexp.MustCompile(`(?i)\b(?:from|join|into|update)\s+(?:(?:"?public"?)\.)?"?([a-z_][a-z_0-9]*)"?`)
var setupWrite = regexp.MustCompile(`(?i)^\s*(?:insert\s+into|delete\s+from|update)\s+(?:(?:"?public"?)\.)?"?([a-z_][a-z_0-9]*)"?`)
var setupCatalogOnce sync.Once
var setupCatalog map[string]bool

func (measure *routeTourStepTiming) readSetupStatements(counter *apitest.StatementCounter, mark int) {
	counter.Mu.Lock()
	defer counter.Mu.Unlock()
	measure.setupStatements = append(measure.setupStatements, counter.Sent[mark:]...)
}

func (measure *routeTourStepTiming) reportSetupSQL(t *testing.T) {
	t.Helper()
	mentions, writeCounts, rowsByCommand := map[string]int{}, map[string]int64{}, map[string]int64{}
	var incomplete, unassignedWriteRows int64
	for _, statement := range measure.setupStatements {
		for _, match := range setupRelation.FindAllStringSubmatch(statement.Sql, -1) {
			table := strings.ToLower(match[1])
			if setupCatalog[table] {
				mentions[table]++
			}
		}
		words := strings.Fields(statement.SetupProfileTag)
		if len(words) == 0 {
			incomplete++
			continue
		}
		rowsByCommand[words[0]] += statement.SetupProfileRows
		switch words[0] {
		case "INSERT", "UPDATE", "DELETE", "MERGE":
			if match := setupWrite.FindStringSubmatch(statement.Sql); len(match) != 0 && setupCatalog[strings.ToLower(match[1])] {
				writeCounts[strings.ToLower(match[1])] += statement.SetupProfileRows
			} else {
				unassignedWriteRows += statement.SetupProfileRows
			}
		}
	}
	record, err := json.Marshal(map[string]any{
		"test": t.Name(), "step": measure.name, "statements": len(measure.setupStatements),
		"incomplete_tags": incomplete, "public_table_mentions": mentions, "rows_by_command": rowsByCommand,
		"simple_write_rows_by_table": writeCounts, "unassigned_write_rows": unassignedWriteRows,
	})
	if err != nil {
		t.Fatalf("encode setup SQL profile: %v", err)
	}
	t.Logf("TOUR_SETUP_SQL %s", record)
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
