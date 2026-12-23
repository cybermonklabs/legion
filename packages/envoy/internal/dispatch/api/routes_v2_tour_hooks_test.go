//go:build testhooks

package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// tourStep is one call of one /api/v2 route the tour makes: the route, what the call needs made
// first, the request, and the status it is answered with.
type tourStep struct {
	// Method and Pattern name the route as its row writes it: its method and its version-free
	// pattern, "/issues/{key}", and "" for the route index at /api/v2 itself.
	Method  string
	Pattern string
	// Name tells apart two steps of one route; empty for a route's only step.
	Name string
	// Setup makes what the request names on the tour's database - an issue, a document, an ask -
	// tells the tour's fakes what to answer, and answers the request. The tour runs it once for
	// each subtest that sends the step, so each send has objects of its own to change;
	// TestV2RouteTourRefusalsAreListedOnTheirOperations runs it once a step, since its refusals
	// change nothing.
	Setup func(t *testing.T, tour *routeTour) tourRequest
	// Status is the status the request is answered with.
	Status int
	// Missing are the path values that name an object Dispatch stores (decision 11), each with a
	// value no stored object has and the 404 code the route answers it with; empty for a route
	// whose path names none. Never a {session_id}, the {id} of an agent mark or the
	// app-installation and forward-merge reads' {owner}/{repo}, which keep today's answer
	// (ruling A), nor the snippet read's {owner}/{repo}, whose answer tells no reader which
	// repositories projects name.
	Missing []tourMissing
	// NoCredential is the 401 code the route answers a request with no credential, where it is
	// not the identity layer's NO_IDENTITY; empty where it is.
	NoCredential apicode.Code
	// ReplayMoves are the members a route whose Replay answers the resource afresh answers as they
	// stand at the repeat rather than as its first answer gave them, which the replays subtest
	// leaves out of its comparison: each a path of member names from the top, joined by dots, `*`
	// standing for every element of a list (`recipients.*.message.deliveries`, a broadcast's
	// attempts, which run behind its first answer and which the route describes as they stand).
	// Empty for every other step, whose repeat answers its first answer whole.
	ReplayMoves []string
}

// tourGroups are the tour's steps by group, each group's added by its own file (addTourSteps).
var tourGroups = map[string]func() []tourStep{}

// addTourSteps adds a group's steps to the tour. A group added twice is a mistake in the files
// that name it, and panics naming it.
func addTourSteps(group string, steps func() []tourStep) {
	if _, added := tourGroups[group]; added {
		panic("the route tour's group " + group + " is added twice")
	}
	tourGroups[group] = steps
}

// route is the "<method> <pattern>" of the /api/v2 route the step calls.
func (step tourStep) route() string {
	return step.Method + " /api/v2" + step.Pattern
}

// name is the step's subtest name: its route, and its own name where it has one.
func (step tourStep) name() string {
	if step.Name == "" {
		return step.route()
	}
	return step.route() + ": " + step.Name
}

// tourSteps is every group's steps, sorted by route and name.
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
//   - every-route-has-a-step: a mounted route with no step fails, so the tour covers the table.
//   - contract: each step answers with the expected status. The same response must match the
//     committed /api/v2 document for that operation and status: required members, declared
//     members and content type. A route with no recorded answer fails (R6).
//   - unknown-keys: each step sent again with ?zz_undeclared=1 is answered 400 QUERY_KEY_UNKNOWN,
//     naming the key and every key the route declares, and writes nothing (R4).
//   - undeclared-members: each write step sent with a body member, or an upload's field, the
//     route does not declare is answered the status the step names, as it is without it (R4).
//   - missing-objects: each step whose path names a stored object, sent naming one that does not
//     exist, is answered 404 with that object's code (decision 11, R7).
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
//
// Each subtest runs beside the others, on a tour of its own (newRouteTour) with steps of its own
// (tourSteps): unknown-keys fingerprints the whole database around each write step and replays
// counts the whole event log, so a write a subtest beside them made on a shared tour would read
// as the step's own.
func TestV2RouteTour(t *testing.T) {
	t.Parallel()

	t.Run("every-route-has-a-step", func(t *testing.T) {
		t.Parallel()
		// The route table the tour's server mounts: routes() of a server with its test hooks in, which
		// needs no store or tour, as the package's other tests of the table read it.
		routes := map[string]bool{}
		for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
			if route.v2Bound() {
				routes[route.Method+" "+route.Pattern] = true
			}
		}
		steps := tourSteps()
		stepped := map[string]bool{}
		for _, step := range steps {
			stepped[step.route()] = true
		}
		var missing []string
		for _, route := range slices.Sorted(maps.Keys(routes)) {
			if !stepped[route] {
				missing = append(missing, route)
			}
		}
		if len(missing) > 0 {
			t.Errorf("%d of the %d /api/v2 routes have no step of the route tour:\n\t%s\n"+
				"Add each its step in its group's routes_v2_tour_<group>_test.go (addTourSteps).",
				len(missing), len(routes), strings.Join(missing, "\n\t"))
		}
	})

	t.Run("contract", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t)
		steps := tourSteps()
		contract := newTourContract(t)
		recorded := map[string]bool{}
		for _, step := range steps {
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				request := step.Setup(t, tour)
				response := tour.send(t, route, request, "")
				if response.Code != step.Status {
					t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
				}
				recorded[step.route()] = true
				contract.hold(t, route, response)
			})
		}
		var unrecorded []string
		for _, route := range slices.Sorted(maps.Keys(tour.routes)) {
			if !recorded[route] {
				unrecorded = append(unrecorded, route)
			}
		}
		if len(unrecorded) > 0 {
			t.Errorf("%d of the %d /api/v2 routes recorded no answer to hold to %s:\n\t%s", len(unrecorded),
				len(tour.routes), OpenAPIV2DocumentPath, strings.Join(unrecorded, "\n\t"))
		}
	})

	t.Run("unknown-keys", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t)
		steps := tourSteps()
		for _, step := range steps {
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				request := step.Setup(t, tour)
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
					before, proofsBefore, ownersBefore = databaseFingerprint(t, tour.database), dpopProofRows(t, tour.database), sessionOwnerRows(t, tour.database)
				}
				response := tour.serve(sending)
				refusal := decodeBody[queryKeyUnknownBody](t, response)
				if want := declaredQueryKeys(route.Query); response.Code != http.StatusBadRequest || refusal.Code != "QUERY_KEY_UNKNOWN" ||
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

	// A step whose route takes no body has no body to add a member to, and a public route answers a
	// caller with no credential, so neither makes a subtest below: a skipped subtest reads as a pass
	// and fails the skip counter (scripts/database-skips.sh).
	t.Run("undeclared-members", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t)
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
				request := step.Setup(t, tour)
				// A route whose body is optional may have a step that sends none; the member then
				// goes in an object of its own.
				body := request.Body
				if body == nil {
					body = map[string]any{}
				}
				request.Body = withUndeclaredMember(t, body)
				if response := tour.send(t, route, request, ""); response.Code != step.Status {
					t.Fatalf("with a member the route does not declare: answered %d %s, want %d as without it",
						response.Code, response.Body.String(), step.Status)
				}
			})
		}
	})

	t.Run("missing-objects", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t)
		steps := tourSteps()
		for _, step := range steps {
			for _, missing := range step.Missing {
				t.Run(step.name()+" "+missing.Param, func(t *testing.T) {
					route := tour.stepRoute(t, step)
					if !slices.Contains(patternWildcards(route.Pattern), missing.Param) {
						t.Fatalf("names {%s}, which is no wildcard of %s", missing.Param, route.Pattern)
					}
					request := step.Setup(t, tour)
					if keepsItsAnswer(route, request, missing.Param) {
						t.Fatalf("names {%s} of %s, which names no object Dispatch stores: it keeps today's answer (ruling A)",
							missing.Param, route.Pattern)
					}
					request.Path = maps.Clone(request.Path)
					request.Path[missing.Param] = missing.Value
					response := tour.send(t, route, request, "")
					if route.ProjectScopedCallers {
						// Every caller of the route is project-scoped, so the project check answers a
						// key outside the caller's project first: held to one 403 for a key of no
						// project and an existing key of another, the answer says nothing of which
						// keys exist.
						existing := maps.Clone(request.Path)
						existing[missing.Param] = tour.project(t)
						request.Path = existing
						if problem := projectScopedMissingProblem(t, response, tour.send(t, route, request, "")); problem != "" {
							t.Fatalf("naming {%s}: %s", missing.Param, problem)
						}
						return
					}
					if code, _ := refusalOf(t, response); response.Code != http.StatusNotFound || code != missing.Code.Name() {
						t.Fatalf("naming {%s} %q: answered %d %s, want 404 %s", missing.Param, missing.Value,
							response.Code, response.Body.String(), missing.Code.Name())
					}
				})
			}
		}
	})

	t.Run("unauthenticated", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t)
		steps := tourSteps()
		for _, step := range steps {
			if tour.stepRoute(t, step).Auth == authPublic {
				continue
			}
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				request := step.Setup(t, tour)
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
		tour := newRouteTour(t)
		steps := tourSteps()
		for _, step := range steps {
			route := tour.stepRoute(t, step)
			// A route that does not accept an Idempotency-Key has no replay to check.
			if !keyedMethod(route) {
				continue
			}
			t.Run(step.name(), func(t *testing.T) {
				request := step.Setup(t, tour)
				key := uuid.NewString()
				first := tour.send(t, route, request, key)
				if first.Code != step.Status {
					t.Fatalf("the first send answered %d %s, want %d", first.Code, first.Body.String(), step.Status)
				}
				events := tour.eventsBesideReceipts(t)
				again := tour.send(t, route, request, key)
				sameAnswer := again.Body.String() == first.Body.String()
				if route.Replay != nil || route.Reread != nil {
					// A route with a Replay or a Reread answers a repeat with the resource as it
					// stands now (writeRefreshed), re-encoded, so its members may come back in
					// another order, and those the step names as moving since may hold what they
					// hold now.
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

	// A step whose answer is no JSON gets its line and no assertion, since the layer tags only
	// JSON; it never skips, which the skip counter would fail (scripts/database-skips.sh).
	t.Run("conditional-reads", func(t *testing.T) {
		t.Parallel()
		tour := newRouteTour(t)
		steps := tourSteps()
		held := 0
		for _, step := range steps {
			if step.Method != http.MethodGet || step.Status != http.StatusOK {
				continue
			}
			t.Run(step.name(), func(t *testing.T) {
				route := tour.stepRoute(t, step)
				request := step.Setup(t, tour)
				// A write the setup left running would land between two reads and move the answer
				// as a write does, which is no fault of the layer's.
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

// stepRoute is the mounted route step calls, looked up as the tests of the tour look one up
// (requireMounted).
func (tour *routeTour) stepRoute(t *testing.T, step tourStep) apiRoute {
	t.Helper()
	return tour.requireMounted(t, step.Method, step.Pattern)
}

// send carries request to route through the tour's server, under the Idempotency-Key key where
// one is given, and else under the request's own Key.
func (tour *routeTour) send(t *testing.T, route apiRoute, request tourRequest, key string) *httptest.ResponseRecorder {
	t.Helper()
	return tour.serve(tour.request(t, route, request, key))
}

// request is the HTTP request send carries: request to route, under the Idempotency-Key key where
// one is given, and else under the request's own Key. It fails t for a request it cannot build,
// so a test that sends on a goroutine of its own builds the request here, on the test's
// goroutine, and serves it there (serve).
func (tour *routeTour) request(t *testing.T, route apiRoute, request tourRequest, key string) *http.Request {
	t.Helper()
	target := route.Pattern
	for _, name := range patternWildcards(route.Pattern) {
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
	var body *bytes.Buffer
	contentType := "application/json"
	switch sent := request.Body.(type) {
	case nil:
		body = &bytes.Buffer{}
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
	switch {
	case request.As.Token != "" && request.As.Broker != nil:
		// A fresh proof for this method and target, as the token's holder signs each request.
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

// serve carries sending through the tour's server. It fails no test, so it may run on any
// goroutine.
func (tour *routeTour) serve(sending *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	tour.handler.ServeHTTP(response, sending)
	return response
}

// refusalBody is a tourRefusal's change that sets the member name of its step's JSON body to
// value, the step's own body left as it was.
func refusalBody(name string, value any) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
		body := maps.Clone(request.Body.(map[string]any))
		body[name] = value
		request.Body = body
		return request
	}
}

// brokerRefuses makes the tour's secrets broker refuse method and path with code at status, as the
// broker writes a refusal: {code, error}, and the answer_id its answer middleware adds to a 4xx
// one (internal/cipher/answer). brokerAnswers says where and for how long.
func brokerRefuses(method, path, code string, status int) func(*testing.T, *routeTour, tourRequest) tourRequest {
	body := map[string]string{"code": code, "error": "the secrets broker's refusal"}
	if status < http.StatusInternalServerError {
		body["answer_id"] = "tour-broker-answer"
	}
	return brokerAnswers(method, path, status, body)
}

// brokerAnswers makes the tour's secrets broker answer method and path, its {id} the request's own
// id, with status and body, for the length of the subtest: what it answered there before is put
// back after, as withoutDeliverySettings puts the delivery settings back.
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

// refusalDocumentAnchor is a tourRefusal's change that anchors its step's comment or ask on the
// document the path's {id} names, the anchor's member name set to value: a quote or a mark_id.
func refusalDocumentAnchor(name string, value any) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		return refusalBody("anchor", map[string]any{"artifact": request.Path["id"], name: value})(t, tour, request)
	}
}

// refusalStaleIssueUpload and refusalStaleProjectUpload are a tourRefusal's change that first
// stores the document its step's JSON upload names, under the issue or the project the path's
// {key} names, and then names as the upload's precondition a token that document never had, so
// the upload replaces a document whose token it does not hold.
var (
	refusalStaleIssueUpload = refusalStaleUpload(func(t *testing.T, tour *routeTour, key, name string) {
		tour.issueDocument(t, key, name, "# Findings\n\nWhat the tour found first.\n")
	})
	refusalStaleProjectUpload = refusalStaleUpload(func(t *testing.T, tour *routeTour, key, name string) {
		createProjectDocument(t, tour.handler, key, name, "# Design\n\nThe tour's first design.\n")
	})
)

// refusalStaleUpload is the change of refusalStaleIssueUpload and refusalStaleProjectUpload, the
// document stored through store.
func refusalStaleUpload(store func(t *testing.T, tour *routeTour, key, name string)) func(*testing.T, *routeTour, tourRequest) tourRequest {
	return func(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
		t.Helper()
		store(t, tour, request.Path["key"], request.Body.(map[string]any)["name"].(string))
		return refusalBody("precondition", map[string]any{"document": tourStaleDocumentToken})(t, tour, request)
	}
}

// refusalStaleFileUpload is a tourRefusal's change that first stores a file at owner, the path of
// its step's upload route with each wildcard filled from the step's path, and then sends its step's
// upload as that file's replacement, naming as its precondition a token no version of the file
// has: the token that stands is the one the versions list answers (listArtifactVersionsV2).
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

// refusalKeyedStatusChange is a tourRefusal's change that sends its step's PATCH of an issue as the
// status-change form, a preview, with no credential and under an Idempotency-Key: the keyed layer
// resolves the caller before the handler runs, and refuses one that resolves to nobody 401 in the
// form's {code, error, changed} (refuseStatusChangeKey).
func refusalKeyedStatusChange(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	request.Body = map[string]any{"status": "in_progress", "dry_run": true}
	request.As = tourCaller{}
	request.Key = "tour-status-change-no-credential"
	return request
}
