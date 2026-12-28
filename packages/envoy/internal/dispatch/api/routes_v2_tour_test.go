package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type tourStep struct {
	Method            string
	Pattern           string
	Name              string
	Setup             func(t *testing.T, tour *routeTour) tourRequest
	SetupIsolated     func(t *testing.T) (*routeTour, tourRequest)
	Status            int
	Missing           []tourMissing
	NoCredential      apicode.Code
	ReplayMoves       []string
	RefusesUndeclared bool
	UndeclaredCode    apicode.Code
}

func (step tourStep) setup(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
	t.Helper()
	if step.SetupIsolated != nil {
		return step.SetupIsolated(t)
	}
	return tour, step.Setup(t, tour)
}

type tourRequest struct {
	Path   map[string]string
	Query  url.Values
	Body   any
	As     tourCaller
	Key    string
	Header http.Header
}

type tourUpload struct {
	Fields      map[string]string
	Filename    string
	ContentType string
	Content     []byte
}

type tourMissing struct {
	Param string
	Value string
	Code  apicode.Code
}

func (missing tourMissing) naming(route apiRoute, request tourRequest) tourRequest {
	request.Path = maps.Clone(request.Path)
	request.Path[missing.Param] = missing.Value
	if body, ok := request.Body.(map[string]any); ok && judgesItsWriterByBody(route.Caller.Kind) && missing.Param == "key" {
		body = maps.Clone(body)
		body["actor"] = map[string]any{"kind": "session", "id": legionDaemonSessionOf(missing.Value)}
		request.Body = body
	}
	return request
}

func judgesItsWriterByBody(kind callerKind) bool {
	switch kind {
	case callerLegionDaemon, callerRoleHolderDaemon, callerStepWriter:
		return true
	}
	return false
}

type tourCaller struct {
	Login  string
	Token  string
	Broker *brokerCaller
	Cookie *http.Cookie
}

func tourPerson(login string) tourCaller { return tourCaller{Login: login} }

func tourBearer(token string) tourCaller { return tourCaller{Token: token} }

var tourGroups = map[string]func() []tourStep{}

func addTourSteps(group string, steps func() []tourStep) {
	if _, added := tourGroups[group]; added {
		panic("the route tour's group " + group + " is added twice")
	}
	tourGroups[group] = steps
}

func (step tourStep) route() string {
	return step.Method + " /api/v2" + step.Pattern
}

func (step tourStep) name() string {
	if step.Name == "" {
		return step.route()
	}
	return step.route() + ": " + step.Name
}

func tourSteps() []tourStep {
	var steps []tourStep
	for _, group := range slices.Sorted(maps.Keys(tourGroups)) {
		steps = append(steps, tourGroups[group]()...)
	}
	slices.SortStableFunc(steps, func(left, right tourStep) int { return strings.Compare(left.name(), right.name()) })
	return steps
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
//     replay, with no second event; a route whose answer holds a secret answers the repeat 409
//     KEY_COMMITTED (R8).
//   - conditional-reads: each GET step that answers 200 is read plain, under gzip, and then again
//     naming each read's ETag in If-None-Match (requireConditionalReads): a JSON answer carries a
//     strong ETag and Cache-Control: private, no-cache, or its route's own, and answers 304 with no
//     body to its own tag, and a row that names NoETag carries no ETag.
func v2RouteTour(t *testing.T, table []apiRoute) {
	t.Run("contract", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t).walking(table)
		steps := tourSteps()
		contract := newTourContract(t)
		for _, step := range steps {
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				tour, request := step.setup(t, tour)
				response := tour.send(t, route, request, "")
				if response.Code != step.Status {
					t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
				}
				contract.hold(t, route, response)
			})
		}
	})

	t.Run("unknown-keys", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t).walking(table)
		steps := tourSteps()
		for _, step := range steps {
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				tour, request := step.setup(t, tour)
				write := route.Method != http.MethodGet
				request.Query = withQueryValue(request.Query, "zz_undeclared", "1")
				sending := tour.request(t, route, request, "")
				proof, carried := dpopProofOf(t, sending)
				var before map[string]string
				var proofsBefore map[dpopProof]bool
				var ownersBefore map[string]bool
				if write {
					awaitBackgroundWrites(t, tour.served)
					awaitRelayAndOutboxIdle(t, tour.database)
					if _, err := tour.database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
						t.Fatalf("stamp the personal tokens' last use: %v", err)
					}
					before, proofsBefore, ownersBefore = databaseFingerprint(t, tour.database), dpopProofRows(t, tour.database), sessionOwnerRows(t, tour.database)
				}
				response := tour.serve(sending)
				refusal := decodeBody[QueryKeyUnknownBody](t, response)
				if want := declaredQueryKeys(route); response.Code != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" ||
					refusal.Key != "zz_undeclared" || !slices.Equal(refusal.Declared, want) {
					t.Fatalf("answered %d %s, want 400 QUERY_KEY_UNKNOWN naming zz_undeclared and %v", response.Code, response.Body.String(), want)
				}
				if write {
					awaitBackgroundWrites(t, tour.served)
					awaitRelayAndOutboxIdle(t, tour.database)
					for _, problem := range refusedWriteProblems(before, databaseFingerprint(t, tour.database),
						proofsBefore, dpopProofRows(t, tour.database), ownersBefore, sessionOwnerRows(t, tour.database), proof, carried,
						tour.expectedTie(request.As.Token)) {
						t.Errorf("%s with an undeclared key %s", step.name(), problem)
					}
				}
			})
		}
	})

	t.Run("undeclared-members", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t).walking(table)
		steps := tourSteps()
		for _, step := range steps {
			if step.Method == http.MethodGet {
				continue
			}
			if tour.stepRoute(t, step).Body.Kind == bodyNone {
				continue
			}
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				tour, request := step.setup(t, tour)
				body := request.Body
				if body == nil {
					body = map[string]any{}
				}
				request.Body = withUndeclaredMember(t, body)
				if step.RefusesUndeclared {
					want := cmp.Or(step.UndeclaredCode, apicode.InvalidJSON)
					awaitBackgroundWrites(t, tour.served)
					before := databaseFingerprint(t, tour.database)
					response := tour.send(t, route, request, "")
					if code, text := refusalOf(t, response); response.Code != want.Status() || code != want.Name() ||
						!strings.Contains(text, "zz_undeclared") {
						t.Fatalf("with a member the route does not declare: answered %d %s, want %d %s naming zz_undeclared",
							response.Code, response.Body.String(), want.Status(), want.Name())
					}
					awaitBackgroundWrites(t, tour.served)
					assertUnchanged(t, step.name()+" with an undeclared member", before, databaseFingerprint(t, tour.database))
					return
				}
				if response := tour.send(t, route, request, ""); response.Code != step.Status {
					t.Fatalf("with a member the route does not declare: answered %d %s, want %d as without it",
						response.Code, response.Body.String(), step.Status)
				}
			})
		}
	})

	t.Run("missing-objects", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t).walking(table)
		steps := tourSteps()
		for _, step := range steps {
			for _, missing := range step.Missing {
				t.Run(step.name()+" "+missing.Param, func(t *testing.T) {
					route := tour.stepRoute(t, step)
					if !slices.Contains(PatternWildcards(route.Pattern), missing.Param) {
						t.Fatalf("names {%s}, which is no wildcard of %s", missing.Param, route.Pattern)
					}
					tour, request := step.setup(t, tour)
					if keepsItsAnswer(route, request, missing.Param) {
						t.Fatalf("names {%s} of %s, which names no object Dispatch stores: it keeps today's answer (ruling A)",
							missing.Param, route.Pattern)
					}
					request = missing.naming(route, request)
					response := tour.send(t, route, request, "")
					if route.ProjectScopedCallers {
						existing := maps.Clone(request.Path)
						existing[missing.Param] = tour.project(t)
						request.Path = existing
						if problem := projectScopedMissingProblem(t, response, tour.send(t, route, request, "")); problem != "" {
							t.Fatalf("naming {%s}: %s", missing.Param, problem)
						}
						return
					}
					wantStatus := http.StatusNotFound
					if route.PrivacyStoresReach && route.Method == http.MethodPut {
						wantStatus = missing.Code.Status()
					}
					if code, _ := refusalOf(t, response); response.Code != wantStatus || code != missing.Code.Name() {
						t.Fatalf("naming {%s} %q: answered %d %s, want %d %s", missing.Param, missing.Value,
							response.Code, response.Body.String(), wantStatus, missing.Code.Name())
					}
				})
			}
		}
	})

	t.Run("refused-writer-on-a-key-of-no-issue", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t)
		sent := map[string]bool{}
		for _, step := range tourSteps() {
			for _, missing := range step.Missing {
				route := tour.stepRoute(t, step)
				if !judgesItsWriterByBody(route.Caller.Kind) || missing.Param != "key" {
					continue
				}
				request := step.Setup(t, tour)
				if request.As != tourBearer("agent-token") {
					continue
				}
				request.Path = maps.Clone(request.Path)
				request.Path[missing.Param] = missing.Value
				answer := tour.send(t, route, request, "")
				sent[route.Method+" "+route.Pattern] = true
				if code, _ := refusalOf(t, answer); answer.Code != http.StatusForbidden || code != route.Caller.refusalCode().Name() {
					t.Errorf("%s: a writer the rule refuses, on a key of no issue %q: answered %d %s, want 403 %s", step.name(), missing.Value,
						answer.Code, answer.Body.String(), route.Caller.refusalCode().Name())
				}
			}
		}
		var daemonWrites []string
		for _, route := range readOnlyTable() {
			if strings.HasPrefix(route.Pattern, "/api/v2/") && judgesItsWriterByBody(route.Caller.Kind) && PatternNames(route.Pattern, "key") {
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
		tour := newRouteTour(t).walking(table)
		steps := tourSteps()
		for _, step := range steps {
			if tour.stepRoute(t, step).Caller.Kind == callerNone {
				continue
			}
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				tour, request := step.setup(t, tour)
				request.As = tourCaller{}
				response := tour.send(t, route, request, "")
				want := cmp.Or(step.NoCredential, apicode.NoIdentity)
				if code, _ := refusalOf(t, response); response.Code != http.StatusUnauthorized || code != want.Name() {
					t.Fatalf("with no credential: answered %d %s, want 401 %s", response.Code, response.Body.String(), want.Name())
				}
			})
		}
	})

	t.Run("replays", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t).walking(table)
		steps := tourSteps()
		for _, step := range steps {
			route := tour.stepRoute(t, step)
			if !keyedMethod(route) {
				continue
			}
			t.Run(step.name(), func(t *testing.T) {
				tour, request := step.setup(t, tour)
				key := uuid.NewString()
				first := tour.send(t, route, request, key)
				if first.Code != step.Status {
					t.Fatalf("the first send answered %d %s, want %d", first.Code, first.Body.String(), step.Status)
				}
				events := tour.eventsBesideReceipts(t)
				again := tour.send(t, route, request, key)
				sameAnswer := again.Body.String() == first.Body.String()
				if route.Replay != nil || route.Reread != nil {
					sameAnswer = jsonEqual(t, withoutMembers(t, again.Body.Bytes(), step.ReplayMoves),
						string(withoutMembers(t, first.Body.Bytes(), step.ReplayMoves)))
				}
				if route.AnswerHoldsSecret {
					if code, _ := refusalOf(t, again); again.Code != http.StatusConflict || code != "KEY_COMMITTED" {
						t.Fatalf("a repeat of a write whose answer holds a secret answered %d %s, want 409 KEY_COMMITTED",
							again.Code, again.Body.String())
					}
				} else if again.Code != first.Code || !replayed(again) || !sameAnswer {
					t.Fatalf("the repeat answered %d %s (replayed %v), want the first answer %d %s, replayed",
						again.Code, again.Body.String(), replayed(again), first.Code, first.Body.String())
				}
				if after := tour.eventsBesideReceipts(t); after != events {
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
		tour := newRouteTour(t).walking(table)
		steps := tourSteps()
		held := 0
		for _, step := range steps {
			if step.Method != http.MethodGet || step.Status != http.StatusOK {
				continue
			}
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				tour, request := step.setup(t, tour)
				awaitBackgroundWrites(t, tour.served)
				read := func(gzip bool, ifNoneMatch string) *httptest.ResponseRecorder {
					sending := tour.request(t, route, request, "")
					if gzip {
						sending.Header.Set("Accept-Encoding", "gzip")
					}
					if ifNoneMatch != "" {
						sending.Header.Set("If-None-Match", ifNoneMatch)
					}
					return tour.serve(sending)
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

func (tour *routeTour) walking(table []apiRoute) *routeTour {
	tour.routes = v2BoundRoutes(table)
	return tour
}

func v2BoundRoutes(table []apiRoute) map[string]apiRoute {
	routes := map[string]apiRoute{}
	for _, route := range table {
		if route.v2Bound() {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	return routes
}

func (tour *routeTour) stepRoute(t *testing.T, step tourStep) apiRoute {
	t.Helper()
	return tour.requireMounted(t, step.Method, step.Pattern)
}

func keepsItsAnswer(route apiRoute, request tourRequest, param string) bool {
	switch {
	case param == "session_id":
		return true
	case param == "id" && route.Pattern == "/api/v2/me/marks/{kind}/{id}":
		return request.Path["kind"] == "agent"
	case param == "owner" || param == "repo":
		return strings.HasSuffix(route.Pattern, "/app-installation") || strings.HasSuffix(route.Pattern, "/forward-merge") ||
			strings.HasSuffix(route.Pattern, "/snippet")
	}
	return false
}

func (tour *routeTour) send(t *testing.T, route apiRoute, request tourRequest, key string) *httptest.ResponseRecorder {
	t.Helper()
	return tour.serve(tour.request(t, route, request, key))
}

func (tour *routeTour) request(t *testing.T, route apiRoute, request tourRequest, key string) *http.Request {
	t.Helper()
	target := route.Pattern
	for _, name := range PatternWildcards(route.Pattern) {
		value, named := request.Path[name]
		if !named {
			t.Fatalf("the request names no {%s} of %s", name, route.Pattern)
		}
		target = strings.Replace(target, "{"+name+"}", url.PathEscape(value), 1)
		target = strings.Replace(target, "{"+name+"...}", value, 1)
	}
	if len(request.Query) > 0 {
		target += "?" + request.Query.Encode()
	}
	var body io.Reader
	contentType := "application/json"
	switch sent := request.Body.(type) {
	case nil:
	case tourUpload:
		upload, uploadType, err := apitest.MultipartUpload(sent.Fields, sent.Filename, sent.ContentType, sent.Content)
		if err != nil {
			t.Fatal(err)
		}
		body, contentType = upload, uploadType
	default:
		encoded, err := json.Marshal(sent)
		if err != nil {
			t.Fatalf("encode the request's body: %v", err)
		}
		body = bytes.NewBuffer(encoded)
	}
	sending := httptest.NewRequest(route.Method, target, body)
	sending.Header.Set("Content-Type", contentType)
	for name, values := range request.Header {
		for _, value := range values {
			sending.Header.Add(name, value)
		}
	}
	if request.As.Login != "" {
		sending.Header.Set("X-Dispatch-User", request.As.Login)
	}
	if request.As.Cookie != nil {
		sending.AddCookie(request.As.Cookie)
	}
	switch {
	case request.As.Token != "" && request.As.Broker != nil:
		signed := request.As.Broker.caller.Signed(t, route.Method, testServerURL+target, request.As.Token)
		sending.Header.Set("Authorization", signed.Header.Get("Authorization"))
		sending.Header.Set("DPoP", signed.Header.Get("DPoP"))
	case request.As.Token != "":
		sending.Header.Set("Authorization", "Bearer "+request.As.Token)
	}
	if key := cmp.Or(key, request.Key); key != "" {
		sending.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return sending
}

func (tour *routeTour) serve(sending *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	tour.handler.ServeHTTP(response, sending)
	return response
}

func withQueryValue(query url.Values, key, value string) url.Values {
	with := url.Values{}
	for name, values := range query {
		with[name] = slices.Clone(values)
	}
	with.Add(key, value)
	return with
}

func refusalBody(name string, value any) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		body := maps.Clone(request.Body.(map[string]any))
		body[name] = value
		request.Body = body
		return request
	}
}

func brokerRefuses(method, path, code string, status int) func(*testing.T, *routeTour, tourRequest) tourRequest {
	body := map[string]string{"code": code, "error": "the secrets broker's refusal"}
	if status < http.StatusInternalServerError {
		body["answer_id"] = "tour-broker-answer"
	}
	return brokerAnswers(method, path, status, body)
}

func brokerAnswers(method, path string, status int, body map[string]string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		called := strings.ReplaceAll(path, "{id}", request.Path["id"])
		secrets, route := tour.secrets, method+" "+called
		secrets.mu.Lock()
		before, answered := secrets.answers[route]
		secrets.mu.Unlock()
		secrets.answer(method, called, status, body)
		testcleanup.Add(t, func() {
			secrets.mu.Lock()
			defer secrets.mu.Unlock()
			if answered {
				secrets.answers[route] = before
				return
			}
			delete(secrets.answers, route)
		})
		return request
	}
}

const (
	tourCICheckBroken   = ":::check{#c1 ci_check=\"go-test\"}\nThe server builds at the head.\n:::\n"
	tourAskBlockBroken  = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n\n```\ncode\n```\n:::\n\nAfter.\n"
	tourMarkdownRefused = "<details>x</details>"
)

func refusalDocumentAnchor(name string, value any) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		return refusalBody("anchor", map[string]any{"artifact": request.Path["id"], name: value})(t, tour, request)
	}
}

var (
	refusalStaleIssueUpload = refusalStaleUpload(func(t *testing.T, tour *routeTour, key, name string) {
		tour.issueDocument(t, key, name, "# Findings\n\nWhat the tour found first.\n")
	})
	refusalStaleProjectUpload = refusalStaleUpload(func(t *testing.T, tour *routeTour, key, name string) {
		createProjectDocument(t, tour.handler, key, name, "# Design\n\nThe tour's first design.\n")
	})
)

var tourStaleDocumentToken = "sha256:" + strings.Repeat("0", 64)

func refusalStaleUpload(store func(t *testing.T, tour *routeTour, key, name string)) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		t.Helper()
		store(t, tour, request.Path["key"], request.Body.(map[string]any)["name"].(string))
		return refusalBody("precondition", map[string]any{"document": tourStaleDocumentToken})(t, tour, request)
	}
}

func refusalStaleFileUpload(owner string) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		t.Helper()
		const name, contentType = "tour-replaced.txt", "text/plain"
		target := owner
		for param, value := range request.Path {
			target = strings.ReplaceAll(target, "{"+param+"}", url.PathEscape(value))
		}
		stored := multipartRequest(t, tour.handler, target, map[string]string{"name": name}, name, contentType,
			[]byte("The file the tour replaces.\n"), "alice")
		if stored.Code != http.StatusCreated {
			t.Fatalf("store the file the upload replaces: status=%d body=%s", stored.Code, stored.Body.String())
		}
		stale := encodeUploadBase(t, map[string]string{"document": tourStaleDocumentToken})
		request.Body = tourUpload{
			Fields:      map[string]string{"name": name, "precondition": stale},
			Filename:    name,
			ContentType: contentType,
			Content:     []byte("The tour's replacement of that file.\n"),
		}
		return request
	}
}

// form's {code, error, changed} (refuseStatusChangeKey).
func refusalKeyedStatusChange(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.Body = map[string]any{"status": "in_progress", "dry_run": true}
	request.As = tourCaller{}
	request.Key = "tour-status-change-no-credential"
	return request
}

func withoutMembers(t *testing.T, body []byte, paths []string) json.RawMessage {
	t.Helper()
	if len(paths) == 0 {
		return body
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	for _, path := range paths {
		value = withoutMember(value, strings.Split(path, "."))
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	return encoded
}

func withoutMember(value any, path []string) any {
	switch node := value.(type) {
	case map[string]any:
		if len(path) == 1 {
			delete(node, path[0])
		} else if child, held := node[path[0]]; held {
			node[path[0]] = withoutMember(child, path[1:])
		}
	case []any:
		if path[0] == "*" && len(path) > 1 {
			for index := range node {
				node[index] = withoutMember(node[index], path[1:])
			}
		}
	}
	return value
}

func withUndeclaredMember(t *testing.T, body any) any {
	t.Helper()
	if upload, ok := body.(tourUpload); ok {
		upload.Fields = maps.Clone(upload.Fields)
		if upload.Fields == nil {
			upload.Fields = map[string]string{}
		}
		upload.Fields["zz_undeclared"] = "1"
		return upload
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request's body: %v", err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("the step's body %s is no JSON object to add a member to", encoded)
	}
	members["zz_undeclared"] = json.RawMessage(`{"deep":[1]}`)
	return members
}

func declaredQueryKeys(route apiRoute) []string {
	var keys []string
	if !route.NoSession {
		keys = append(keys, "session")
	}
	var collect func(typ reflect.Type)
	collect = func(typ reflect.Type) {
		for index := range typ.NumField() {
			field := typ.Field(index)
			tag, tagged := field.Tag.Lookup("query")
			if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
				collect(field.Type)
				continue
			}
			if key, _, _ := strings.Cut(tag, ","); tagged {
				keys = append(keys, key)
			}
		}
	}
	if route.Query != nil {
		collect(reflect.TypeOf(route.Query))
	}
	slices.Sort(keys)
	return keys
}

type tourContract struct {
	location string
	document map[string]any
	mu       sync.Mutex
	compiler *jsonschema.Compiler
	compiled map[string]*jsonschema.Schema
}

func newTourContract(t *testing.T) *tourContract {
	t.Helper()
	contract, err := loadTourContract()
	if err != nil {
		t.Fatal(err)
	}
	return contract
}

func loadTourContract() (*tourContract, error) {
	location, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "..", filepath.FromSlash(OpenAPIV2DocumentPath)))
	if err != nil {
		return nil, err
	}
	documents, err := committedOpenAPIEntries()
	if err != nil {
		return nil, fmt.Errorf("read the committed /api/v2 document: %w", err)
	}
	read, err := jsonschema.UnmarshalJSON(bytes.NewReader(documents[apiV2]))
	if err != nil {
		return nil, fmt.Errorf("read the committed /api/v2 document: %w", err)
	}
	document, isObject := read.(map[string]any)
	if !isObject {
		return nil, errors.New("the committed /api/v2 document is no JSON object")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		return nil, fmt.Errorf("load the committed /api/v2 document: %w", err)
	}
	return &tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}, nil
}

func (contract *tourContract) hold(t *testing.T, route apiRoute, response *httptest.ResponseRecorder) {
	t.Helper()
	if err := contract.answerHeld(route.Method, route.Pattern, response.Code, response.Header(), response.Body.Bytes(), false); err != nil {
		t.Fatal(err)
	}
}

func (contract *tourContract) answerHeld(method, pattern string, status int, header http.Header, body []byte, refusal bool) error {
	operation := openAPIAt(contract.document, "paths", pattern, strings.ToLower(method))
	at := strconv.Itoa(status)
	declared := openAPIAt(operation, "responses", at)
	if declared == nil && refusal {
		at = "default"
		declared = openAPIAt(operation, "responses", at)
	}
	if declared == nil {
		return fmt.Errorf("%s %s answered %d, a status its operation in the document declares no response of", method, pattern, status)
	}
	content, _ := declared["content"].(map[string]any)
	if content == nil {
		if len(body) > 0 {
			return fmt.Errorf("%s %s answered %d with the body %s, and the document declares none at %s", method, pattern, status, body, at)
		}
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil {
		return fmt.Errorf("%s %s answered %d under the content type %q, which is no media type: %w", method, pattern, status, header.Get("Content-Type"), err)
	}
	key := ""
	for _, candidate := range []string{mediaType, strings.SplitN(mediaType, "/", 2)[0] + "/*", "*/*"} {
		if _, declared := content[candidate]; declared {
			key = candidate
			break
		}
	}
	named, held := content[key].(map[string]any)
	if !held {
		return fmt.Errorf("%s %s answered %d as %s, and the document declares %v at %s", method, pattern, status, mediaType, slices.Sorted(maps.Keys(content)), at)
	}
	if _, modelled := named["schema"]; !modelled {
		return nil
	}
	schema, err := contract.compileAt("paths", pattern, strings.ToLower(method), "responses", at, "content", key, "schema")
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s %s answered %d %s, which is no JSON: %w", method, pattern, status, body, err)
	}
	if err := schema.Validate(value); err != nil {
		return fmt.Errorf("the answer of %s %s at %d holds to no schema the document declares at %s:\n%v\nthe answer: %s",
			method, pattern, status, at, err, body)
	}
	return nil
}

func (contract *tourContract) compileAt(path ...string) (*jsonschema.Schema, error) {
	var pointer strings.Builder
	for _, token := range path {
		pointer.WriteString("/" + url.PathEscape(strings.NewReplacer("~", "~0", "/", "~1").Replace(token)))
	}
	location := contract.location + "#" + pointer.String()
	contract.mu.Lock()
	defer contract.mu.Unlock()
	if schema, compiled := contract.compiled[location]; compiled {
		return schema, nil
	}
	schema, err := contract.compiler.Compile(location)
	if err != nil {
		return nil, fmt.Errorf("compile the document's schema at %s: %w", pointer.String(), err)
	}
	contract.compiled[location] = schema
	return schema, nil
}

func awaitRelayAndOutboxIdle(t *testing.T, database *store.Store) {
	t.Helper()
	relayBesideOnce(t, database)
	testwait.Until(t, "every delivery intent of the tour settled and every event the outbox can publish now published (the pending intents, the unpublished events)", func() (string, bool) {
		var intents, events int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from delivery_intents where state = 'pending'),
			       (select count(*) from events
			        where published_at is null
			          and (payload ->> 'pending') is distinct from 'true'
			          and (next_attempt_at is null or next_attempt_at <= now()))
		`).Scan(&intents, &events); err != nil {
			t.Fatalf("count the pending delivery intents and the unpublished events: %v", err)
		}
		return fmt.Sprintf("%d intents, %d events", intents, events), intents == 0 && events == 0
	})
}
