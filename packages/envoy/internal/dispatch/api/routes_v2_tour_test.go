package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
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
	"sync/atomic"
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
//
// contract, unauthenticated, missing-objects, unknown-keys and conditional-reads share their setups
// (tourGroupWalk). The steps fall into one run of consecutive steps for each of the five, and each
// of the five takes its own run first, then any run no other has taken, on a tour of its own, one
// step at a time. A step is set up once, in its contract subtest, for each of the five running
// then: its unauthenticated, missing-objects and unknown-keys subtests send their requests on that
// setup before contract sends its own, and its conditional-reads subtest reads it after. The
// requests before contract are refused: unauthenticated's and missing-objects' may commit no write
// but a DPoP proof, a session's tie or a token's last use (serveWatched), and unknown-keys
// fingerprints the whole database of the step's tour around each write step. A read may write (a
// search's record, a GitHub cache), so conditional-reads comes after contract, whose own request of
// a GET step is the same read. A subtest whose group was not running when its step was set up, as
// under a filtered run or a -test.parallel below five, sets its step up again on its group's own
// tour once every run is walked, and each subtest of a step set up on a tour of its own
// (SetupIsolated) sets its step up itself. No subtest waits for another to start, and each of the
// five fails at its end naming each of its checks that ran other than once. The other
// subtests run beside those walks, each on a tour of its own: replays counts the whole event log,
// and undeclared-members sends its writes, so a write made beside them on a shared tour would read
// as the step's own.
func TestV2RouteTour(t *testing.T) {
	t.Parallel()
	walk := newTourGroupWalk("contract", "unauthenticated", "missing-objects", "unknown-keys", "conditional-reads")
	group := func(name string, body func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body(t)
		})
	}
	for _, name := range walk.names {
		group(name, func(t *testing.T) { walk.run(t, name) })
	}

	group("undeclared-members", func(t *testing.T) {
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

	group("refused-writer-on-a-key-of-no-issue", func(t *testing.T) {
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
			if strings.HasPrefix(route.Pattern, "/api/v2/") && judgesItsWriterByBody(route.Caller.Kind) && patternNames(route.Pattern, "key") {
				daemonWrites = append(daemonWrites, route.Method+" "+route.Pattern)
			}
		}
		slices.Sort(daemonWrites)
		if reached := slices.Sorted(maps.Keys(sent)); !slices.Equal(reached, daemonWrites) {
			t.Errorf("sent a refused writer on a key of no issue to %d writes:\n\t%s\nwant every /api/v2 write of a Legion daemon's rule, %d:\n\t%s",
				len(reached), strings.Join(reached, "\n\t"), len(daemonWrites), strings.Join(daemonWrites, "\n\t"))
		}
	})

	group("replays", func(t *testing.T) {
		tour := newRouteTour(t)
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
				if !plantedReplay.Swap(true) {
					tour.issue(t)
				}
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

	group("command-sign-in-replays", func(t *testing.T) {
		testCommandSignInReplays(t)
	})
}

type tourGroupWalk struct {
	names    []string
	order    []string
	steps    []tourStep
	mu       sync.Mutex
	live     map[string]*tourGroup
	claimed  map[[2]string]bool
	checked  map[[2]string]int
	runs     []bool
	running  sync.WaitGroup
	contract *tourContract
	held     atomic.Int32
}

type tourGroup struct {
	t       *testing.T
	closing bool
	users   sync.WaitGroup
}

type tourCheck struct {
	group, name   string
	afterContract bool
	hold          func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest)
}

func newTourGroupWalk(names ...string) *tourGroupWalk {
	return &tourGroupWalk{
		names:   names,
		order:   names[1:],
		steps:   tourSteps(),
		live:    map[string]*tourGroup{},
		claimed: map[[2]string]bool{},
		checked: map[[2]string]int{},
		runs:    make([]bool, len(names)),
	}
}

func (walk *tourGroupWalk) run(t *testing.T, name string) {
	group := &tourGroup{t: t}
	var contract *tourContract
	if name == "contract" {
		contract = newTourContract(t)
	}
	walk.mu.Lock()
	if contract != nil {
		walk.contract = contract
	}
	walk.live[name] = group
	walk.mu.Unlock()
	var tour *routeTour
	for steps := walk.claimRun(name); steps != nil; steps = walk.claimRun(name) {
		if tour == nil {
			tour = newRouteTour(t)
		}
		for _, step := range steps {
			walk.step(tour, step)
		}
		walk.running.Done()
	}
	walk.running.Wait()
	if tour == nil {
		tour = newRouteTour(t)
	}
	for _, step := range walk.steps {
		route, mounted := tour.routes[step.route()]
		walk.mu.Lock()
		checks := walk.claim(walk.checks(step, route, mounted, map[string]*tourGroup{name: group}))
		walk.mu.Unlock()
		for _, check := range checks {
			t.Run(check.name, func(t *testing.T) {
				walk.note(check)
				route := tour.stepRoute(t, step)
				tour, request := step.setup(t, tour)
				check.hold(t, tour, route, request)
			})
		}
	}
	walk.mu.Lock()
	group.closing = true
	walk.mu.Unlock()
	group.users.Wait()
	walk.cover(t, tour, name, group)
	awaitBackgroundWrites(t, tour.served)
	for _, problem := range tour.commits.untold() {
		t.Errorf("after the walk: %s", problem)
	}
	walk.end(t, name)
}

func (walk *tourGroupWalk) claimRun(name string) []tourStep {
	walk.mu.Lock()
	defer walk.mu.Unlock()
	own := slices.Index(walk.names, name)
	for offset := range walk.runs {
		index := (own + offset) % len(walk.runs)
		if !walk.runs[index] {
			walk.runs[index] = true
			walk.running.Add(1)
			return walk.steps[index*len(walk.steps)/len(walk.runs) : (index+1)*len(walk.steps)/len(walk.runs)]
		}
	}
	return nil
}

func (walk *tourGroupWalk) end(t *testing.T, name string) {
	if name == "conditional-reads" && walk.held.Load() == 0 {
		t.Fatal("UNKNOWN: the subtest held no /api/v2 GET route's JSON answer, so it proves nothing")
	}
}

func (walk *tourGroupWalk) step(tour *routeTour, step tourStep) {
	route, mounted := tour.routes[step.route()]
	groups := map[string]*tourGroup{}
	walk.mu.Lock()
	for name, group := range walk.live {
		if !group.closing {
			group.users.Add(1)
			groups[name] = group
		}
	}
	checks := walk.claim(walk.checks(step, route, mounted, groups))
	walk.mu.Unlock()
	defer func() {
		for _, group := range groups {
			group.users.Done()
		}
	}()
	if len(checks) > 0 && checks[0].group == "contract" && step.SetupIsolated == nil {
		contract, others := checks[0], checks[1:]
		groups["contract"].t.Run(step.name(), func(t *testing.T) {
			walk.note(contract)
			route := tour.stepRoute(t, step)
			tour, request := step.setup(t, tour)
			for _, check := range others {
				if !check.afterContract {
					groups[check.group].t.Run(check.name, func(t *testing.T) {
						walk.note(check)
						check.hold(t, tour, route, request)
					})
				}
			}
			defer func() {
				for _, check := range others {
					if check.afterContract {
						groups[check.group].t.Run(check.name, func(t *testing.T) {
							walk.note(check)
							check.hold(t, tour, route, request)
						})
					}
				}
			}()
			contract.hold(t, tour, route, request)
		})
		return
	}
	for _, check := range checks {
		groups[check.group].t.Run(check.name, func(t *testing.T) {
			walk.note(check)
			route := tour.stepRoute(t, step)
			tour, request := step.setup(t, tour)
			check.hold(t, tour, route, request)
		})
	}
}

func (walk *tourGroupWalk) checks(step tourStep, route apiRoute, mounted bool, groups map[string]*tourGroup) []tourCheck {
	var checks []tourCheck
	if groups["contract"] != nil {
		contract := walk.contract
		checks = append(checks, tourCheck{"contract", step.name(), false, func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
			response := tour.send(t, route, request, "")
			if response.Code != step.Status {
				t.Fatalf("answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
			}
			if step.Method == http.MethodGet && step.Status == http.StatusOK {
				response.Body.Reset()
				response.Body.WriteString("[]")
			}
			contract.hold(t, route, response)
		}})
	}
	for _, group := range walk.order {
		if groups[group] == nil {
			continue
		}
		switch group {
		case "unauthenticated":
			if !mounted || route.Caller.Kind != callerNone {
				checks = append(checks, tourCheck{group, step.name(), false, func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
					holdUnauthenticated(t, tour, step, route, request)
				}})
			}
		case "missing-objects":
			for _, missing := range step.Missing {
				checks = append(checks, tourCheck{group, step.name() + " " + missing.Param, false, func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
					holdMissingObject(t, tour, route, request, missing)
				}})
			}
		case "unknown-keys":
			checks = append(checks, tourCheck{group, step.name(), false, func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
				holdUnknownKeys(t, tour, step, route, request)
			}})
		case "conditional-reads":
			if step.Method == http.MethodGet && step.Status == http.StatusOK {
				checks = append(checks, tourCheck{group, step.name(), true, func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
					if holdConditionalReads(t, tour, route, request) && plantedNone() {
						walk.held.Add(1)
					}
				}})
			}
		}
	}
	return checks
}

func (walk *tourGroupWalk) claim(checks []tourCheck) []tourCheck {
	return slices.DeleteFunc(checks, func(check tourCheck) bool {
		key := [2]string{check.group, check.name}
		if walk.claimed[key] {
			return true
		}
		walk.claimed[key] = true
		return plantedCoverDrop(check.group, check.name)
	})
}

func (walk *tourGroupWalk) note(check tourCheck) {
	walk.mu.Lock()
	defer walk.mu.Unlock()
	walk.checked[[2]string{check.group, check.name}]++
}

func (walk *tourGroupWalk) cover(t *testing.T, tour *routeTour, name string, group *tourGroup) {
	walk.mu.Lock()
	defer walk.mu.Unlock()
	for _, step := range walk.steps {
		route, mounted := tour.routes[step.route()]
		for _, check := range walk.checks(step, route, mounted, map[string]*tourGroup{name: group}) {
			if times := walk.checked[[2]string{check.group, check.name}]; times != 1 {
				t.Errorf("%s %s was checked %d times, want once, on the shared walk or on %s's own walk",
					check.group, check.name, times, check.group)
			}
		}
	}
}

func holdUnauthenticated(t *testing.T, tour *routeTour, step tourStep, route apiRoute, request tourRequest) {
	t.Helper()
	request.As = tourCaller{}
	response := tour.sendWatched(t, route, request)
	want := cmp.Or(step.NoCredential, apicode.NoIdentity)
	if code, _ := refusalOf(t, response); response.Code != http.StatusUnauthorized || code != want.Name() {
		t.Fatalf("with no credential: answered %d %s, want 401 %s", response.Code, response.Body.String(), want.Name())
	}
}

func holdMissingObject(t *testing.T, tour *routeTour, route apiRoute, request tourRequest, missing tourMissing) {
	t.Helper()
	if !slices.Contains(patternWildcards(route.Pattern), missing.Param) {
		t.Fatalf("names {%s}, which is no wildcard of %s", missing.Param, route.Pattern)
	}
	if keepsItsAnswer(route, request, missing.Param) {
		t.Fatalf("names {%s} of %s, which names no object Dispatch stores: it keeps today's answer (ruling A)",
			missing.Param, route.Pattern)
	}
	request = missing.naming(route, request)
	response := tour.sendWatched(t, route, request)
	if route.ProjectScopedCallers {
		existing := maps.Clone(request.Path)
		existing[missing.Param] = tour.project(t)
		request.Path = existing
		if problem := projectScopedMissingProblem(t, response, tour.sendWatched(t, route, request)); problem != "" {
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
}

func holdUnknownKeys(t *testing.T, tour *routeTour, step tourStep, route apiRoute, request tourRequest) {
	t.Helper()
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
		tour.awaitPendingSettlements(t)
		if _, err := tour.database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
			t.Fatalf("stamp the personal tokens' last use: %v", err)
		}
		before, proofsBefore, ownersBefore = databaseFingerprint(t, tour.database), dpopProofRows(t, tour.database), sessionOwnerRows(t, tour.database)
	}
	response := tour.serve(sending)
	if write && plantedWrite.Load() && !plantedEmptyWrite.Swap(true) {
		plantedEmptyTableWrite(t, tour)
	}
	if write && !plantedWrite.Swap(true) {
		if _, err := tour.database.Pool.Exec(t.Context(), `insert into people (email) values ('planted-p1@example.com')`); err != nil {
			t.Fatalf("P1 plant: %v", err)
		}
	}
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
}

func holdConditionalReads(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) bool {
	t.Helper()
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
	return requireConditionalReads(t, route, read)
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

func declaredQueryKeys(query any) []string {
	keys := []string{"session"}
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
	if query != nil {
		collect(reflect.TypeOf(query))
	}
	slices.Sort(keys)
	return keys
}

type tourContract struct {
	mu       sync.Mutex
	location string
	document map[string]any
	compiler *jsonschema.Compiler
	compiled map[string]*jsonschema.Schema
}

func newTourContract(t *testing.T) *tourContract {
	t.Helper()
	location, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "..", filepath.FromSlash(OpenAPIV2DocumentPath)))
	if err != nil {
		t.Fatal(err)
	}
	read, err := jsonschema.UnmarshalJSON(bytes.NewReader(committedOpenAPIOf(t, apiV2)))
	if err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	document, isObject := read.(map[string]any)
	if !isObject {
		t.Fatalf("the committed /api/v2 document is no JSON object")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatalf("load the committed /api/v2 document: %v", err)
	}
	return &tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}
}

func (contract *tourContract) hold(t *testing.T, route apiRoute, response *httptest.ResponseRecorder) {
	t.Helper()
	method, status := strings.ToLower(route.Method), strconv.Itoa(response.Code)
	declared := openAPIAt(contract.document, "paths", route.Pattern, method, "responses", status)
	if declared == nil {
		t.Fatalf("answered %s, a status the document declares no response of %s %s at", status, route.Method, route.Pattern)
	}
	body := response.Body.Bytes()
	content, _ := declared["content"].(map[string]any)
	if content == nil {
		if len(body) > 0 {
			t.Fatalf("answered %s with the body %s, and the document declares none at that status", status, body)
		}
		return
	}
	mediaType, _, err := mime.ParseMediaType(response.Header().Get("Content-Type"))
	if err != nil {
		t.Fatalf("answered %s under the content type %q, which is no media type: %v", status, response.Header().Get("Content-Type"), err)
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
		t.Fatalf("answered %s as %s, and the document declares %v at that status", status, mediaType, slices.Sorted(maps.Keys(content)))
	}
	if _, modelled := named["schema"]; !modelled {
		return
	}
	schema := contract.schemaAt(t, "paths", route.Pattern, method, "responses", status, "content", key, "schema")
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("answered %s %s, which is no JSON: %v", status, body, err)
	}
	if err := schema.Validate(value); err != nil {
		t.Errorf("the answer of %s %s at %s holds to no schema the document declares there:\n%v\nthe answer: %s",
			route.Method, route.Pattern, status, err, body)
	}
}

func (contract *tourContract) schemaAt(t *testing.T, path ...string) *jsonschema.Schema {
	t.Helper()
	var pointer strings.Builder
	for _, token := range path {
		pointer.WriteString("/" + url.PathEscape(strings.NewReplacer("~", "~0", "/", "~1").Replace(token)))
	}
	location := contract.location + "#" + pointer.String()
	contract.mu.Lock()
	defer contract.mu.Unlock()
	if schema, compiled := contract.compiled[location]; compiled {
		return schema
	}
	schema, err := contract.compiler.Compile(location)
	if err != nil {
		t.Fatalf("compile the document's schema at %s: %v", pointer.String(), err)
	}
	contract.compiled[location] = schema
	return schema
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
