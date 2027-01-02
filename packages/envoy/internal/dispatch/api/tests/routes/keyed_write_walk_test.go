//go:build testhooks

package routes_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var besideKeyedWrites = map[string]string{
	"request_keys":      "the record of the key that the walk sends",
	"request_key_steps": "the record of the steps under that key",
	"dpop_proofs":       "each request spends a proof of its own",
	"session_owners":    "the first request of a session ties it to its person, before the write",
}

func keyedRestore(route core.ApiRouteForTest) bool {
	return route.Method == http.MethodPost &&
		(route.Pattern == "/api/v1/artifacts/{id}/restores" || route.Pattern == "/api/v2/artifacts/{id}/restores")
}

func keyedWrite(route core.ApiRouteForTest) bool {
	method, pattern := route.KeyedAddress()
	return usecases.KeyedMethodForTest(route) && (!core.ApiRouteStoresNothingForTest(&route) ||
		method == http.MethodPost && pattern == "/api/v2/projects/{key}/legion-outages")
}

func keyedComputation(route core.ApiRouteForTest) bool {
	return usecases.KeyedMethodForTest(route) && !keyedWrite(route)
}

type keyedTable struct {
	served  []core.ApiRouteForTest
	steps   []testserver.TourStep
	written map[string]callerfixture.CallerRequest
	answers map[callerRow]callerAnswer
}

func productKeyedTable(t *testing.T) keyedTable {
	t.Helper()
	return keyedTable{served: apptest.Table(false), steps: testserver.TourSteps(), written: callerfixture.CallerWrites(), answers: readCallerAnswers(t).byRow(t)}
}

func (table keyedTable) routes(inClass func(core.ApiRouteForTest) bool) []core.ApiRouteForTest {
	return slices.DeleteFunc(core.RoutesAndEntries(table.served), func(route core.ApiRouteForTest) bool { return !inClass(route) })
}

func (table keyedTable) mountOf(t *testing.T, route core.ApiRouteForTest) callerfixture.CallerMount {
	t.Helper()
	method, pattern := route.CalledAddress()
	for at := range table.served {
		if table.served[at].Method != method || table.served[at].Pattern != pattern {
			continue
		}
		for _, mount := range callerfixture.CallerMountsOf(table.served[at]) {
			if apptest.RouteName(mount.Route) == apptest.RouteName(route) {
				return mount
			}
		}
	}
	t.Fatalf("the table serves no %s at %s %s", apptest.RouteName(route), method, pattern)
	return callerfixture.CallerMount{}
}

func keyedWriteTests() []func(*testing.T) {
	return []func(*testing.T){
		TestEveryKeyedWriteLandsOnceThroughARetry1,
		TestEveryKeyedWriteLandsOnceThroughARetry2,
		TestEveryKeyedWriteLandsOnceThroughARetry3,
		TestEveryKeyedWriteLandsOnceThroughARetry4,
		TestEveryKeyedWriteLandsOnceThroughARetry5,
		TestEveryKeyedWriteLandsOnceThroughARetry6,
		TestEveryKeyedWriteLandsOnceThroughARetry7,
		TestEveryKeyedWriteLandsOnceThroughARetry8,
		TestEveryKeyedWriteLandsOnceThroughARetry9,
		TestEveryKeyedWriteLandsOnceThroughARetry10,
		TestEveryKeyedWriteLandsOnceThroughARetry11,
		TestEveryKeyedWriteLandsOnceThroughARetry12,
		TestEveryKeyedWriteLandsOnceThroughARetry13,
		TestEveryKeyedWriteLandsOnceThroughARetry14,
		TestEveryKeyedWriteLandsOnceThroughARetry15,
		TestEveryKeyedWriteLandsOnceThroughARetry16,
		TestEveryKeyedWriteLandsOnceThroughARetry17,
		TestEveryKeyedWriteLandsOnceThroughARetry18,
		TestEveryKeyedWriteLandsOnceThroughARetry19,
		TestEveryKeyedWriteLandsOnceThroughARetry20,
		TestEveryKeyedWriteLandsOnceThroughARetry21,
		TestEveryKeyedWriteLandsOnceThroughARetry22,
		TestEveryKeyedWriteLandsOnceThroughARetry23,
		TestEveryKeyedWriteLandsOnceThroughARetry24,
		TestEveryKeyedWriteLandsOnceThroughARetry25,
		TestEveryKeyedWriteLandsOnceThroughARetry26,
		TestEveryKeyedWriteLandsOnceThroughARetry27,
		TestEveryKeyedWriteLandsOnceThroughARetry28,
		TestEveryKeyedWriteLandsOnceThroughARetry29,
		TestEveryKeyedWriteLandsOnceThroughARetry30,
		TestEveryKeyedWriteLandsOnceThroughARetry31,
		TestEveryKeyedWriteLandsOnceThroughARetry32,
		TestEveryKeyedWriteLandsOnceThroughARetry33,
		TestEveryKeyedWriteLandsOnceThroughARetry34,
		TestEveryKeyedWriteLandsOnceThroughARetry35,
		TestEveryKeyedWriteLandsOnceThroughARetry36,
		TestEveryKeyedWriteLandsOnceThroughARetry37,
		TestEveryKeyedWriteLandsOnceThroughARetry38,
		TestEveryKeyedWriteLandsOnceThroughARetry39,
		TestEveryKeyedWriteLandsOnceThroughARetry40,
		TestEveryKeyedWriteLandsOnceThroughARetry41,
		TestEveryKeyedWriteLandsOnceThroughARetry42,
		TestEveryKeyedWriteLandsOnceThroughARetry43,
		TestEveryKeyedWriteLandsOnceThroughARetry44,
		TestEveryKeyedWriteLandsOnceThroughARetry45,
		TestEveryKeyedWriteLandsOnceThroughARetry46,
		TestEveryKeyedWriteLandsOnceThroughARetry47,
		TestEveryKeyedWriteLandsOnceThroughARetry48,
	}
}

func TestEveryKeyedWriteLandsOnceThroughARetry1(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry2(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry3(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry4(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry5(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry6(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry7(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry8(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry9(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry10(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry11(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry12(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry13(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry14(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry15(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry16(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry17(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry18(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry19(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry20(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry21(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry22(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry23(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry24(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry25(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry26(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry27(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry28(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry29(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry30(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry31(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry32(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry33(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry34(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry35(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry36(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry37(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry38(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry39(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry40(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry41(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry42(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry43(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry44(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry45(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry46(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry47(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEveryKeyedWriteLandsOnceThroughARetry48(t *testing.T) {
	t.Parallel()
	walkDealtKeyedWrites(t)
}

func TestEachKeyedWriteIsDealtToOneNumberedTest(t *testing.T) {
	t.Parallel()
	visits := apptest.VisitsOfEntries(t, false, keyedWrite)
	parts, inputs := dealtKeyedWrites(t, productKeyedTable(t))
	walkedBy := map[string]map[int][]string{}
	for at, part := range parts {
		if want := fmt.Sprintf("TestEveryKeyedWriteLandsOnceThroughARetry%d", at+1); part.test != want {
			t.Errorf("keyedWriteTests lists %s at place %d, want %s", part.test, at+1, want)
		}
		groups, err := filepath.Glob("test_membership/keyed_writes_*/" + part.test)
		if err != nil {
			t.Fatalf("list the groups of %s: %v", part.test, err)
		}
		if len(groups) != 1 {
			t.Errorf("%s is in the groups %v, want one of keyed_writes_*: outside them it runs in the package's shards, under the race detector", part.test, groups)
		}
		for _, share := range part.shares {
			name := apptest.RouteName(share.route)
			if walkedBy[name] == nil {
				walkedBy[name] = map[int][]string{}
			}
			for _, request := range share.requests {
				walkedBy[name][request] = append(walkedBy[name][request], part.test)
			}
			visits.Add(share.route)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		for request, input := range inputs[name] {
			if tests := walkedBy[name][request]; len(tests) != 1 {
				t.Errorf("%s, request %d of %s, is dealt to %v, want one test", input.name, request+1, name, tests)
			}
		}
	}
}

// Related searches refresh term statistics, which are no part of their answer.
func TestEveryKeyedComputationLeavesTheRowsAsTheyWere(t *testing.T) {
	t.Parallel()
	table := productKeyedTable(t)
	routes := table.routes(keyedComputation)
	visits := apptest.VisitsOfEntries(t, false, keyedComputation)
	servers := &keyedServers{}
	inputs := table.inputs(t, routes, servers)
	for _, route := range routes {
		t.Run(apptest.RouteName(route), func(t *testing.T) {
			held := false
			for _, input := range inputs[apptest.RouteName(route)] {
				call := input.make(t, servers)
				if !call.chosen {
					continue
				}
				before := call.stateBefore(t)
				sent := call.request(t)
				answer, reached := call.serve(t, sent, input.name)
				if !reached {
					continue
				}
				visits.Add(route)
				if !call.succeeded(answer) {
					t.Fatalf("%s answered %d %s, want %s", input.name, answer.Code, apitest.CutBody(answer.Body.String()), call.Want())
				}
				for _, problem := range call.refusedProblems(t, sent, before, call.State(t), "search_term_totals", "search_term_stats") {
					t.Errorf("%s, sent once under a key, %s", input.name, problem)
				}
				held = true
			}
			if !held {
				t.Fatal(noKeyedInput(route))
			}
		})
	}
}

const mostKeyedRequestsOfAShare = 4

type keyedShare struct {
	route    core.ApiRouteForTest
	requests []int
}

type keyedPart struct {
	test   string
	shares []keyedShare
}

func dealtKeyedWrites(t *testing.T, table keyedTable) ([]keyedPart, map[string][]keyedInput) {
	t.Helper()
	tests := keyedWriteTests()
	parts := make([]keyedPart, len(tests))
	for at, test := range tests {
		parts[at].test = callerPart{test: test}.Name()
	}
	routes := table.routes(keyedWrite)
	inputs := table.inputs(t, routes)
	var shares []keyedShare
	for _, route := range routes {
		sent, step := max(len(inputs[apptest.RouteName(route)]), 1), 1
		if whichRequestsAreForItIsKnown := !route.Ref.Entry; whichRequestsAreForItIsKnown {
			step = (sent + mostKeyedRequestsOfAShare - 1) / mostKeyedRequestsOfAShare
		}
		for first := range step {
			share := keyedShare{route: route}
			for request := first; request < sent; request += step {
				share.requests = append(share.requests, request)
			}
			shares = append(shares, share)
		}
	}
	slices.SortStableFunc(shares, func(a, b keyedShare) int { return cmp.Compare(len(b.requests), len(a.requests)) })
	dealt := make([]int, len(parts))
	for _, share := range shares {
		at := slices.Index(dealt, slices.Min(dealt))
		parts[at].shares = append(parts[at].shares, share)
		dealt[at] += len(share.requests)
	}
	return parts, inputs
}

func walkDealtKeyedWrites(t *testing.T) {
	t.Helper()
	table := productKeyedTable(t)
	parts, _ := dealtKeyedWrites(t, table)
	at := slices.IndexFunc(parts, func(part keyedPart) bool { return part.test == t.Name() })
	if at < 0 {
		t.Fatalf("keyedWriteTests does not list %s, so nothing says which keyed writes it sends", t.Name())
	}
	var routes []core.ApiRouteForTest
	dealt := map[string]bool{}
	for _, share := range parts[at].shares {
		if name := apptest.RouteName(share.route); !dealt[name] {
			routes = append(routes, share.route)
			dealt[name] = true
		}
	}
	visits := apptest.VisitsOfEntries(t, false, func(route core.ApiRouteForTest) bool { return dealt[apptest.RouteName(route)] })
	plain, twin, failing := &keyedServers{}, &keyedServers{}, &keyedServers{}
	inputs := table.inputs(t, routes, plain, twin, failing)
	for _, share := range parts[at].shares {
		route := share.route
		t.Run(apptest.RouteName(route), func(t *testing.T) {
			var sent []keyedInput
			if offered := inputs[apptest.RouteName(route)]; len(offered) > 0 {
				for _, request := range share.requests {
					sent = append(sent, offered[request])
				}
			}
			if keyedRestore(route) {
				refused := false
				for _, input := range sent {
					for _, servers := range []*keyedServers{plain, twin, failing} {
						refused = requireRestoreRefused(t, route, input, servers) || refused
					}
				}
				if !refused {
					t.Fatal(noKeyedInput(route))
				}
				visits.Add(route)
				return
			}
			if _, err := holdToOneLanding(t, route, sent, plain, twin, failing, t.Errorf); err != nil {
				t.Fatal(err)
			}
			visits.Add(route)
		})
	}
}

func holdToOneLanding(t *testing.T, route core.ApiRouteForTest, inputs []keyedInput, plain, twin, failing *keyedServers, report func(format string, args ...any)) ([]string, error) {
	t.Helper()
	var sent []string
	landed := false
	for _, input := range inputs {
		one, same, retried := input.make(t, plain), input.make(t, twin), input.make(t, failing)
		if !one.chosen {
			continue
		}
		once, reached := one.sentOnce(t, input.name)
		twice, _ := same.sentOnce(t, input.name)
		if !reached {
			retried.sentOnce(t, input.name)
			continue
		}
		once.varying = once.variesFrom(twice)
		retried.requireOneLanding(t, input.name, once, report)
		sent = append(sent, input.name)
		landed = landed || !once.Empty()
	}
	if len(sent) == 0 {
		return nil, noKeyedInput(route)
	}
	if !landed {
		t.Fatalf("no request of %s changes a row or asks the secrets broker or GitHub for a change, so its first try has no commit to fail",
			apptest.RouteName(route))
	}
	return sent, nil
}

func requireRestoreRefused(t *testing.T, route core.ApiRouteForTest, input keyedInput, servers *keyedServers) bool {
	t.Helper()
	call := input.make(t, servers)
	if !call.chosen {
		return false
	}
	before := call.stateBefore(t)
	sent := call.request(t)
	answer, reached := call.serve(t, sent, input.name)
	if !reached {
		return false
	}
	want, status, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), apicode.RestoreNotAvailable)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != status || code != want {
		t.Fatalf("%s answered %d %s, want %d %s: once Dispatch restores a document, give the walk a restore that writes and drop its exception",
			input.name, answer.Code, apitest.CutBody(answer.Body.String()), status, want)
	}
	for _, problem := range call.refusedProblems(t, sent, before, call.State(t)) {
		t.Errorf("%s, refused as unavailable, %s", input.name, problem)
	}
	return true
}

func (call keyedCall) sentOnce(t *testing.T, name string) (keyedChange, bool) {
	t.Helper()
	before := call.stateBefore(t)
	answer, reached := call.serve(t, call.request(t), name)
	if !call.succeeded(answer) {
		t.Fatalf("%s, with no commit failed, answered %d %s, want %s", name, answer.Code, apitest.CutBody(answer.Body.String()), call.Want())
	}
	return before.change(t, call.withoutRewriteLog(t, before, call.State(t))), reached
}

func (call keyedCall) serve(t *testing.T, sent *http.Request, name string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	if call.lookedUp == "" {
		return call.tour.Serve(sent), true
	}
	answer, reached, err := call.serveLookedUp(sent, name)
	if err != nil {
		t.Fatal(err)
	}
	return answer, reached == call.lookedUp
}

func (call keyedCall) serveLookedUp(sent *http.Request, name string) (answer *httptest.ResponseRecorder, reached string, err error) {
	var served atomic.Pointer[core.ApiRouteForTest]
	answer = call.tour.Serve(sent.WithContext(store.WithStepsObserverForTest(sent.Context(), func(ctx context.Context, _ pgx.Tx) error {
		if route, mounted := core.MountedRoute(ctx); mounted && route.Ref.Entry {
			served.CompareAndSwap(nil, route)
		}
		return nil
	})))
	entry := served.Load()
	if entry == nil {
		return answer, "", fmt.Errorf("the walk cannot tell which case the request of %s reached: it answered %d %s, and no transaction of a case was seen",
			name, answer.Code, apitest.CutBody(answer.Body.String()))
	}
	return answer, apptest.RouteName(*entry), nil
}

func (call keyedCall) requireOneLanding(t *testing.T, name string, once keyedChange, report func(format string, args ...any)) {
	t.Helper()
	before := call.stateBefore(t)
	failed := &failedCommit{}
	sent := call.request(t)
	external := len(once.tables) == 0 && once.counts[brokerChanges] > 0
	if len(once.tables) == 0 && !external && !once.Empty() {
		t.Fatalf("%s changes only %v, and the walk has no failure for such a request", name, once.counts)
	}
	if external {
		call.tour.Secrets.FailAfterChange()
	}
	first := call.tour.Serve(sent.WithContext(store.WithStepsObserverForTest(sent.Context(), failed.step)))
	rawRefused := call.State(t)
	failedTables, failedProblem := failed.Result()
	if failedProblem != nil {
		report("%s: %v", name, failedProblem)
	}
	refused := call.withoutRewriteLog(t, before, rawRefused)
	judged := refused
	if external {
		judged.counts = maps.Clone(refused.counts)
		delete(judged.counts, brokerChanges)
	}
	for _, problem := range call.refusedProblems(t, sent, before, judged) {
		report("the first try of %s, whose write must not commit, %s", name, problem)
	}
	interrupted := before.change(t, refused)
	switch {
	case external && (call.tour.Secrets.InterruptedRoute() == "" || first.Code < http.StatusInternalServerError):
		report("the first try of %s answered %d %s with broker interruption %q, want failure after one broker change",
			name, first.Code, apitest.CutBody(first.Body.String()), call.tour.Secrets.InterruptedRoute())
	case external && (interrupted.counts[brokerChanges] != 1 || len(interrupted.broker) != 1):
		report("the first try of %s left %d changes %v at the secrets broker, want the one whose answer was lost",
			name, interrupted.counts[brokerChanges], interrupted.broker)
	case len(failedTables) == 0 && len(once.tables) > 0:
		t.Fatalf("no transaction of the first try of %s that wrote a row reached the walk's failed commit: it answered %d %s, and one write changes %v",
			name, first.Code, apitest.CutBody(first.Body.String()), slices.Sorted(maps.Keys(once.tables)))
	case len(failedTables) > 0 && first.Code < http.StatusInternalServerError:
		report("the first try of %s answered %d %s, and its commit failed", name, first.Code, apitest.CutBody(first.Body.String()))
	}
	again := call.tour.Serve(call.request(t))
	if external && brokerKeepsItsRefusal(sent) {
		if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusConflict || code != "RECORD_TERMINAL" {
			report("%s, sent again once its decision was recorded, answered %d %s, want the broker's 409 RECORD_TERMINAL",
				name, again.Code, apitest.CutBody(again.Body.String()))
		}
	} else if !call.succeeded(again) {
		report("%s, sent again under its key once its first try failed (tables %v), answered %d %s (replayed %t), want %s",
			name, failedTables, again.Code, apitest.CutBody(again.Body.String()), apitest.Replayed(again), call.Want())
	}
	if call.succeeded(first) && !apitest.Replayed(again) {
		report("%s answered %d, and its retry under the same key ran again in place of a replay", name, first.Code)
	}
	final := call.withoutRewriteLog(t, rawRefused, call.State(t))
	if call.log != nil {
		final.rows["writing_check_events"] = before.rows["writing_check_events"]
		final.tables["writing_check_events"] = before.tables["writing_check_events"]
	}
	if external {
		call.requireAskedOfBroker(t, name, before, final)
	}
	landed := before.change(t, final)
	for _, table := range slices.Sorted(maps.Keys(merged(once.tables, landed.tables))) {
		want, got := once.tables[table].compared(table, once.varying), landed.tables[table].compared(table, once.varying)
		if want != got {
			report("%s: in the table %s one write leaves\n%s\nthe failed first try\n%s\nand that try with its retry\n%s",
				name, table, want, interrupted.tables[table].compared(table, once.varying), got)
		}
	}
	for _, what := range slices.Sorted(maps.Keys(merged(once.counts, landed.counts))) {
		if once.counts[what] != landed.counts[what] {
			report("%s: one write makes %d %s, the failed first try %d, and that try with its retry %d",
				name, once.counts[what], what, interrupted.counts[what], landed.counts[what])
		}
	}
	for _, record := range slices.Sorted(maps.Keys(merged(once.broker, landed.broker))) {
		if once.broker[record] != landed.broker[record] {
			report("%s: one write leaves %s at the secrets broker's %s, and the interrupted try with its retry %s",
				name, once.broker[record], record, landed.broker[record])
		}
	}
	t.Logf("%s: the first try answered %d with the commit of %v failed, and the second %d (replayed %t); both tries changed %v, %v and %v; two ordinary writes differ in %v",
		name, first.Code, failedTables, again.Code, apitest.Replayed(again), slices.Sorted(maps.Keys(landed.tables)), landed.counts, landed.broker,
		slices.Sorted(maps.Keys(once.varying)))
}

const brokerChanges = "changes at the secrets broker"

func brokerKeepsItsRefusal(request *http.Request) bool {
	action, decides := strings.CutPrefix(request.URL.Path, "/api/v1/credential-requests/")
	return decides && request.Method == http.MethodPost && (strings.HasSuffix(action, "/approve") || strings.HasSuffix(action, "/deny"))
}

func (call keyedCall) requireAskedOfBroker(t *testing.T, name string, before, after keyedState) {
	t.Helper()
	want := apitest.TourBrokerEffect{State: "revoked", Approver: cmp.Or(call.approver, "alice"), Events: 1}
	asked := call.request(t)
	switch path := asked.URL.Path; {
	case strings.HasSuffix(path, "/approve"):
		want.State = "approved"
	case strings.HasSuffix(path, "/deny"):
		want.State = "denied"
	case strings.HasSuffix(path, "/dismiss"):
		want.State = "dismissed"
	case asked.Method == http.MethodPut:
		var body struct {
			State string `json:"state"`
		}
		if err := json.NewDecoder(asked.Body).Decode(&body); err != nil {
			t.Fatalf("read the state %s asks for: %v", name, err)
		}
		want.State = body.State
	}
	if want.State == "approved" {
		want.Credentials = 1
	}
	for record, effect := range after.broker {
		if _, held := before.broker[record]; held {
			continue
		}
		if effect.State != want.State || effect.Approver != want.Approver || len(effect.Scopes) != 0 ||
			effect.Credentials != want.Credentials || effect.Events != want.Events {
			t.Errorf("%s: the secrets broker holds %+v at %s, want %+v", name, effect, record, want)
		}
	}
}

func merged[V any](one, other map[string]V) map[string]V {
	all := maps.Clone(one)
	maps.Copy(all, other)
	return all
}

var errKeyedCommitFailed = errors.New("the walk over the keyed writes fails this commit")

type failedCommit struct {
	mu      sync.Mutex
	tables  []string
	problem error
}

func (failed *failedCommit) Result() ([]string, error) {
	failed.mu.Lock()
	defer failed.mu.Unlock()
	return slices.Clone(failed.tables), failed.problem
}

func (failed *failedCommit) step(ctx context.Context, tx pgx.Tx) error {
	failed.mu.Lock()
	defer failed.mu.Unlock()
	if len(failed.tables) > 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `
		select c.relname::text from pg_locks l join pg_class c on c.oid = l.relation
		where txid_current_if_assigned() is not null and l.pid = pg_backend_pid() and l.locktype = 'relation'
		  and l.mode = 'RowExclusiveLock' and c.relkind in ('r', 'p')
		  and c.relname <> all($1)
		order by 1`, slices.Collect(maps.Keys(besideKeyedWrites)))
	if err != nil {
		return fmt.Errorf("read the tables a transaction wrote: %w", err)
	}
	failed.tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the tables a transaction wrote: %w", err)
	}
	if len(failed.tables) == 0 {
		return nil
	}
	claim, ok := ctx.Value(core.RequestKeyClaimKeyForTest{}).(core.RequestKeyClaimForTest)
	if !ok {
		failed.problem = fmt.Errorf("business transaction of %v carries no matching request-key claim", failed.tables)
		return failed.problem
	}
	var markedHere bool
	if err := tx.QueryRow(ctx, `
		select committed_at is not null
		  and txid_status(((txid_current() >> 32) << 32) + xmin::text::bigint) is not distinct from 'in progress'
		from request_keys
		where login = $1 and idempotency_key = $2 and attempt = $3 and created_at = $4
	`, core.RequestKeyClaimLoginForTest(&claim), core.RequestKeyClaimKeyForTest2(&claim), core.RequestKeyClaimAttemptForTest(&claim), (*core.RequestKeyClaimCreatedAtForTest(&claim))).Scan(&markedHere); err != nil {
		failed.problem = fmt.Errorf("observe the matching request-key marker for %v: %w", failed.tables, err)
	} else if !markedHere {
		failed.problem = fmt.Errorf("business transaction of %v did not mark its matching request key in the same transaction", failed.tables)
	}
	if failed.problem != nil {
		return failed.problem
	}
	return errKeyedCommitFailed
}

type keyedServers struct {
	tour    *testserver.RouteTour
	callers *callerfixture.CallerWorld
	reads   map[*store.Store]*keyedReads
	beside  []func(*core.Server) core.RouteRow
}

func (servers *keyedServers) serveBeside(tour *testserver.RouteTour) {
	for _, row := range servers.beside {
		tour.ServeBeside(row(tour.Served.Server))
	}
}

func (servers *keyedServers) readsOf(database *store.Store) *keyedReads {
	if servers.reads == nil {
		servers.reads = map[*store.Store]*keyedReads{}
	}
	if servers.reads[database] == nil {
		servers.reads[database] = &keyedReads{database: database}
	}
	return servers.reads[database]
}

type keyedInput struct {
	name string
	open func(t *testing.T, servers *keyedServers)
	make func(t *testing.T, servers *keyedServers) keyedCall
}

type keyedCall struct {
	tour     *testserver.RouteTour
	reads    *keyedReads
	status   int
	tie      string
	writer   string
	approver string
	request  func(t *testing.T) *http.Request
	log      *keyedRewriteLog
	chosen   bool
	lookedUp string
}

func (table keyedTable) inputs(t *testing.T, routes []core.ApiRouteForTest, sides ...*keyedServers) map[string][]keyedInput {
	t.Helper()
	steps := map[string][]testserver.TourStep{}
	for _, step := range table.steps {
		if step.NeverKept {
			continue
		}
		if step.Status >= http.StatusOK && step.Status < http.StatusMultipleChoices || step.Method == http.MethodPost && step.Pattern == "/artifacts/{id}/restores" {
			steps[step.Route()] = append(steps[step.Route()], step)
		}
	}
	shared := callerfixture.CallerTourWrites(table.steps)
	inputs := map[string][]keyedInput{}
	for _, route := range routes {
		name, mount := apptest.RouteName(route), table.mountOf(t, route)
		method, pattern := route.KeyedAddress()
		if mount.At != nil {
			method, pattern = route.CalledAddress()
		}
		sent := steps[method+" "+pattern]
		write, ok := table.written[mount.Name()]
		if !ok {
			write, ok = table.written[name]
		}
		if ok && (len(sent) == 0 || mount.At != nil) {
			inputs[name] = append(inputs[name], keyedCallerInput(mount, write, table.answers))
		} else if step, ok := shared[name]; ok && len(sent) == 0 {
			sent = steps[step.Route()]
		} else if keyedRestore(route) {
			sent = steps[testserver.TourStep{Method: route.Method, Pattern: "/artifacts/{id}/restores"}.Route()]
		}
		for _, step := range sent {
			inputs[name] = append(inputs[name], keyedTourInput(mount, step))
		}
		for _, input := range inputs[name] {
			for _, servers := range sides {
				input.open(t, servers)
			}
		}
	}
	return inputs
}

func noKeyedInput(route core.ApiRouteForTest) error {
	return fmt.Errorf("no step of the tour that succeeds and no request of callerWrites sends %s, so nothing holds it to a retry", apptest.RouteName(route))
}

func lookedUpCase(mount callerfixture.CallerMount) string {
	if mount.At == nil || !mount.At.Route.By.LooksUp() {
		return ""
	}
	return apptest.RouteName(mount.Route)
}

func keyedTourInput(mount callerfixture.CallerMount, step testserver.TourStep) keyedInput {
	route := mount.Route
	if mount.At != nil {
		route = mount.At.Route
	}
	return keyedInput{
		name: "the tour's " + step.NameMethod(),
		open: func(t *testing.T, servers *keyedServers) {
			if servers.tour == nil && step.SetupIsolated == nil {
				servers.tour = testserver.NewRouteTourServing(t, apptest.RegisterModules)
				servers.serveBeside(servers.tour)
			}
		},
		make: func(t *testing.T, servers *keyedServers) keyedCall {
			t.Helper()
			tour := servers.tour
			var request testserver.TourRequest
			if step.SetupIsolated != nil {
				tour, request = step.SetupIsolated(t, apptest.RegisterModules)
			} else {
				request = step.Setup(t, tour)
			}
			key, status := uuid.NewString(), step.Status
			if route.Version == core.ApiV1ForTest {
				status = 0
			}
			return keyedCall{
				tour: tour, status: status, tie: tour.ExpectedTie(request.As.Token), writer: tour.WriterSession(request),
				reads:   servers.readsOf(tour.Database),
				log:     keyedRewriteLogOf(t, tour, mount.Route, request.Path["id"], request.As.Login),
				request: func(t *testing.T) *http.Request { return tour.Request(t, route, request, key) },
				chosen:  mount.At == nil || request.Chooses(t, tour, route, mount.At.Entry), lookedUp: lookedUpCase(mount),
			}
		},
	}
}

func keyedCallerInput(mount callerfixture.CallerMount, write callerfixture.CallerRequest, answers map[callerRow]callerAnswer) keyedInput {
	server := callerfixture.CallerServer{Public: true}
	callers := callerfixture.CapturedCallers()
	caller := callers[slices.IndexFunc(callers, func(kind callerfixture.CapturedCaller) bool { return kind.Id == "cookie" })]
	for _, kind := range callers {
		if callerReplySucceeded(answers[callerMountAnswer(mount, server, kind.Id).row()].Reply()) {
			caller = kind
			break
		}
	}
	return keyedInput{
		name: "the callerWrites request as " + caller.Id,
		open: func(t *testing.T, servers *keyedServers) {
			if servers.callers == nil {
				servers.callers = callerfixture.NewCallerWrites(t, server, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
				servers.serveBeside(servers.callers.Tour)
			}
		},
		make: func(t *testing.T, servers *keyedServers) keyedCall {
			t.Helper()
			world := servers.callers
			built := write.ToItsCase()(t, world, mount)(t)
			tie, writer, person := "", "", "alice"
			switch caller.Id {
			case "session-own":
				writer = cmp.Or(built.Target.Session, world.Session)
				tie = writer + " alice"
			case "shared":
				writer = world.Tour.WriterSession(testserver.TourRequest{Body: built.Send.WithBearerActor(world.Session).Body})
			case "session-other":
				writer = callerfixture.CallerOtherSession
				tie = writer + " alice"
			case "service-only":
				writer = callerfixture.CallerMachineSession
			case "job":
				writer = callerfixture.CallerJobSession
			case "account-entry":
				writer = callerfixture.CallerAccountSession
			case "results":
				writer = callerfixture.CallerResultsSession
			case "restricted":
				person = callerfixture.CallerRestricted
			case "outsider":
				person = callerfixture.CallerOutsider
			case "session-none":
			default:
				if caller.Credential == core.AuthBrokerTokenForTest {
					t.Fatalf("the walk sends %s as the caller %s: name that caller's session here", mount.Name(), caller.Id)
				}
			}
			return keyedCall{
				tour: world.Tour, tie: tie, writer: writer, approver: person,
				reads:   servers.readsOf(world.Tour.Database),
				log:     keyedRewriteLogOf(t, world.Tour, mount.Route, keyedPathID(built.Send.Target), person),
				request: func(t *testing.T) *http.Request { return caller.Present(t, world, built.Send, built.Target) },
				chosen:  true, lookedUp: lookedUpCase(mount),
			}
		},
	}
}

func (call keyedCall) succeeded(answer *httptest.ResponseRecorder) bool {
	if call.status != 0 {
		return answer.Code == call.status
	}
	return callerReplySucceeded(callerfixture.CallerReply{Status: answer.Code})
}

func (call keyedCall) Want() string {
	if call.status != 0 {
		return fmt.Sprint(call.status)
	}
	return "a 2xx"
}
