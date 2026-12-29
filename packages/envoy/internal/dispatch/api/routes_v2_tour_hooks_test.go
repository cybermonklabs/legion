//go:build testhooks

package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

var tourParts = [][]string{{"issues"}, {"artifacts", "projects"}, {"asks", "comments", "me"}}

func tourSegment(route string) string {
	_, path, _ := strings.Cut(route, " /api/v2/")
	segment, _, _ := strings.Cut(path, "/")
	return segment
}

func tourPart(route string) int {
	for part, segments := range tourParts {
		if slices.Contains(segments, tourSegment(route)) {
			return part
		}
	}
	return len(tourParts)
}

func tourPartSteps(part int) []tourStep {
	return slices.DeleteFunc(tourSteps(), func(step tourStep) bool { return tourPart(step.route()) != part })
}

func tourPartOf(t *testing.T) int {
	t.Helper()
	name := t.Name()
	at := strings.LastIndex(name, "Part")
	if at < 0 {
		t.Fatalf("%s names no part of the route tour: want a name ending Part1 to Part%d", name, len(tourParts)+1)
	}
	number, err := strconv.Atoi(name[at+len("Part"):])
	if err != nil || number < 1 || number > len(tourParts)+1 {
		t.Fatalf("%s names no part of the route tour: want a name ending Part1 to Part%d", name, len(tourParts)+1)
	}
	requireTourParts(t)
	return number - 1
}

func requireTourParts(t *testing.T) {
	t.Helper()
	steps := tourSteps()
	called := map[string]bool{}
	want := map[string]int{}
	for _, step := range steps {
		called[tourSegment(step.route())] = true
		want[step.name()]++
	}
	named := map[string]bool{}
	for part, segments := range tourParts {
		for _, segment := range segments {
			if named[segment] || !called[segment] {
				t.Errorf("part %d of the route tour names /api/v2/%s, which another part names or no step calls", part+1, segment)
			}
			named[segment] = true
		}
	}
	held := map[string]int{}
	for part := range len(tourParts) + 1 {
		partSteps := tourPartSteps(part)
		if len(partSteps) == 0 {
			t.Errorf("part %d of the route tour holds no step", part+1)
		}
		for _, step := range partSteps {
			held[step.name()]++
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if held[name] != want[name] {
			t.Errorf("the parts of the route tour hold %s %d times, want %d", name, held[name], want[name])
		}
	}
}

// TestV2RouteTourPart1 to TestV2RouteTourPart4 walk every /api/v2 route the rules of /api/v2 bind,
// one step at least each: each part walks the steps whose route's first segment under /api/v2 its
// tourParts row names, and the last part every other step. Each part first holds that the parts
// together hold each step once (requireTourParts). A part holds each of its steps to what every
// route answers alike:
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
//     write of the part is sent.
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
// contract, unauthenticated, missing-objects and unknown-keys share their setups (tourGroupWalk).
// The steps fall into one run of consecutive steps for each of the four. Each of the four, on a
// tour of its own, walks the run in its own place unless another has taken it, then each run no
// other has taken, one step at a time. A step is set up once for each of the four running then, in
// the subtest of the first of them in that order that -test.run selects: its unauthenticated,
// missing-objects and unknown-keys subtests send their requests on that setup before contract sends
// its own. Those requests are refused: unauthenticated's and missing-objects' may commit no write
// but a DPoP proof's record, a session's tie or a token's last use (serveWatched), and unknown-keys
// fingerprints the whole database of the step's tour around each write step. A subtest whose group
// was not running when its step was set up, as under a filtered run or a -test.parallel below four,
// sets its step up again on its group's own tour once every run is walked, and each subtest of a
// step set up on a tour of its own (SetupIsolated) sets its step up itself. No subtest waits for
// another to start, and each of the four fails at its end naming each of its checks that ran other
// than once, or that ran though -test.run left it out. The other subtests run beside those walks,
// each on a tour of its own: conditional-reads holds the first read of each setup, which contract's
// request would warm, replays counts the whole event log, and undeclared-members sends its writes,
// so a write made beside them on a shared tour would read as the step's own.
func v2RouteTour(t *testing.T, table []apiRoute) {
	part := tourPartOf(t)
	steps := tourPartSteps(part)
	walk := newTourGroupWalk(table, steps, "contract", "unauthenticated", "missing-objects", "unknown-keys")
	group := func(name string, body func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body(t)
		})
	}
	for _, name := range walk.names {
		group(name, func(t *testing.T) { walk.run(t, name) })
	}

	group("conditional-reads", func(t *testing.T) {
		tour := newRouteTour(t).walking(table)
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
				if requireConditionalReads(t, route, read) && plantedNone() {
					held++
				}
			})
		}
		if held == 0 {
			t.Fatal("UNKNOWN: the subtest held no /api/v2 GET route's JSON answer, so it proves nothing")
		}
	})

	group("undeclared-members", func(t *testing.T) {
		tour := newRouteTour(t).walking(table)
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
		tour := newRouteTour(t).walking(table)
		sent := map[string]bool{}
		for _, step := range steps {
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
			if strings.HasPrefix(route.Pattern, "/api/v2/") && judgesItsWriterByBody(route.Caller.Kind) && PatternNames(route.Pattern, "key") &&
				tourPart(route.Method+" "+route.Pattern) == part {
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
		tour := newRouteTour(t).walking(table)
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

	if tourPart(http.MethodPost+" /api/v2/going-runs/{id}/plan-review") == part {
		group("command-sign-in-replays", func(t *testing.T) {
			testCommandSignInReplays(t)
		})
	}
}

type tourGroupWalk struct {
	table    []apiRoute
	names    []string
	order    []string
	steps    []tourStep
	mu       sync.Mutex
	live     map[string]*tourGroup
	claimed  map[[2]string]bool
	checked  map[[2]string]int
	skipped  map[[2]string]bool
	runs     []bool
	running  sync.WaitGroup
	contract *tourContract
}

type tourGroup struct {
	t *testing.T
}

type tourCheck struct {
	group, name string
	hold        func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest)
}

func newTourGroupWalk(table []apiRoute, steps []tourStep, names ...string) *tourGroupWalk {
	return &tourGroupWalk{
		table:   table,
		names:   names,
		order:   names[1:],
		steps:   steps,
		live:    map[string]*tourGroup{},
		claimed: map[[2]string]bool{},
		checked: map[[2]string]int{},
		skipped: map[[2]string]bool{},
		runs:    make([]bool, len(names)),
	}
}

func (walk *tourGroupWalk) run(t *testing.T, name string) {
	group := &tourGroup{t: t}
	tour := newRouteTour(t).walking(walk.table)
	ensureRelayBeside(t, tour.database)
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
	for steps := walk.claimRun(name); steps != nil; steps = walk.claimRun(name) {
		for _, step := range steps {
			walk.step(tour, step)
		}
		walk.running.Done()
	}
	walk.running.Wait()
	for _, step := range walk.steps {
		route, mounted := tour.routes[step.route()]
		walk.mu.Lock()
		checks := walk.claim(walk.checks(step, route, mounted, map[string]*tourGroup{name: group}))
		walk.mu.Unlock()
		for _, check := range checks {
			walk.runCheck(group, check, func(t *testing.T) {
				route := tour.stepRoute(t, step)
				tour, request := step.setup(t, tour)
				check.hold(t, tour, route, request)
			})
		}
	}
	walk.cover(t, tour, name, group)
	awaitBackgroundWrites(t, tour.served)
	for _, problem := range tour.commits.untold() {
		t.Errorf("after the walk: %s", problem)
	}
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

func (walk *tourGroupWalk) step(tour *routeTour, step tourStep) {
	route, mounted := tour.routes[step.route()]
	walk.mu.Lock()
	groups := maps.Clone(walk.live)
	checks := walk.claim(walk.checks(step, route, mounted, groups))
	walk.mu.Unlock()
	if step.SetupIsolated != nil {
		for _, check := range checks {
			walk.runCheck(groups[check.group], check, func(t *testing.T) {
				route := tour.stepRoute(t, step)
				tour, request := step.setup(t, tour)
				check.hold(t, tour, route, request)
			})
		}
		return
	}
	for index, first := range checks {
		others := checks[index+1:]
		if walk.runCheck(groups[first.group], first, func(t *testing.T) {
			route := tour.stepRoute(t, step)
			tour, request := step.setup(t, tour)
			for _, check := range others {
				walk.runCheck(groups[check.group], check, func(t *testing.T) { check.hold(t, tour, route, request) })
			}
			first.hold(t, tour, route, request)
		}) {
			return
		}
	}
}

func (walk *tourGroupWalk) checks(step tourStep, route apiRoute, mounted bool, groups map[string]*tourGroup) []tourCheck {
	var checks []tourCheck
	if groups["contract"] != nil {
		contract := walk.contract
		checks = append(checks, tourCheck{"contract", step.name(), func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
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
				checks = append(checks, tourCheck{group, step.name(), func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
					holdUnauthenticated(t, tour, step, route, request)
				}})
			}
		case "missing-objects":
			for _, missing := range step.Missing {
				checks = append(checks, tourCheck{group, step.name() + " " + missing.Param, func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
					holdMissingObject(t, tour, route, request, missing)
				}})
			}
		case "unknown-keys":
			checks = append(checks, tourCheck{group, step.name(), func(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) {
				holdUnknownKeys(t, tour, step, route, request)
			}})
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

func (walk *tourGroupWalk) runCheck(group *tourGroup, check tourCheck, body func(t *testing.T)) bool {
	key := [2]string{check.group, check.name}
	started := false
	group.t.Run(check.name, func(t *testing.T) {
		started = true
		walk.mu.Lock()
		walk.checked[key]++
		walk.mu.Unlock()
		body(t)
	})
	if !started {
		walk.mu.Lock()
		walk.skipped[key] = true
		walk.mu.Unlock()
	}
	return started
}

func (walk *tourGroupWalk) cover(t *testing.T, tour *routeTour, name string, group *tourGroup) {
	walk.mu.Lock()
	defer walk.mu.Unlock()
	declared := map[[2]string]bool{}
	for _, step := range walk.steps {
		route, mounted := tour.routes[step.route()]
		for _, check := range walk.checks(step, route, mounted, map[string]*tourGroup{name: group}) {
			key := [2]string{check.group, check.name}
			if declared[key] {
				t.Errorf("%s %s is declared twice, so its count proves nothing", check.group, check.name)
			}
			declared[key] = true
			if times := walk.checked[key]; walk.skipped[key] && times != 0 || !walk.skipped[key] && times != 1 {
				t.Errorf("%s %s was checked %d times, want once, on the shared walk or on %s's own walk, or never when -test.run leaves it out",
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
	if !slices.Contains(PatternWildcards(route.Pattern), missing.Param) {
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
	refusal := decodeBody[QueryKeyUnknownBody](t, response)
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

func (tour *routeTour) stepRoute(t *testing.T, step tourStep) apiRoute {
	t.Helper()
	return tour.requireMounted(t, step.Method, step.Pattern)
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

type tourUpload struct {
	Fields      map[string]string
	Filename    string
	ContentType string
	Content     []byte
}

func tourPerson(login string) tourCaller { return tourCaller{Login: login} }

func tourBearer(token string) tourCaller { return tourCaller{Token: token} }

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

func withQueryValue(query url.Values, key, value string) url.Values {
	with := url.Values{}
	for name, values := range query {
		with[name] = slices.Clone(values)
	}
	with.Add(key, value)
	return with
}

var tourStaleDocumentToken = "sha256:" + strings.Repeat("0", 64)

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
