//go:build testhooks

package routes_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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

var besideKeyedWrites = []string{"request_keys", "request_key_steps", "dpop_proofs", "session_owners"}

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
	return slices.DeleteFunc(testserver.RowsAtEachAddress(table.served), func(route core.ApiRouteForTest) bool { return !inClass(route) })
}

func (table keyedTable) oldAddressOf(mount callerfixture.CallerMount) *core.ApiRouteForTest {
	for at := range table.served {
		if old := &table.served[at]; mount.At != nil && !old.HasCases() && old.Method == mount.Route.Method && old.Pattern == mount.Route.Pattern {
			return old
		}
	}
	return nil
}

func (table keyedTable) mountOf(t *testing.T, route core.ApiRouteForTest) callerfixture.CallerMount {
	t.Helper()
	method, pattern := route.CalledAddress()
	for at := range table.served {
		if table.served[at].Method != method || table.served[at].Pattern != pattern {
			continue
		}
		for _, mount := range callerfixture.CallerMountsOf(table.served[at]) {
			if mount.Route.Method == route.Method && mount.Route.Pattern == route.Pattern && mount.Route.CalledCase == route.CalledCase {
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
	visits := apptest.VisitsOfEachAddress(t, false, keyedWrite)
	walkedBy := map[string][]string{}
	for at, part := range dealtKeyedWrites(t, productKeyedTable(t)) {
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
		for _, route := range part.routes {
			walkedBy[apptest.RouteName(route)] = append(walkedBy[apptest.RouteName(route)], part.test)
			visits.Add(route)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(walkedBy)) {
		if tests := walkedBy[name]; len(tests) != 1 {
			t.Errorf("%s is dealt to %s, want one test", name, strings.Join(tests, " and "))
		}
	}
}

// Related searches refresh term statistics, which are no part of their answer.
func TestEveryKeyedComputationLeavesTheRowsAsTheyWere(t *testing.T) {
	t.Parallel()
	table := productKeyedTable(t)
	routes := table.routes(keyedComputation)
	visits := apptest.VisitsOfEachAddress(t, false, keyedComputation)
	servers := &keyedServers{}
	inputs := table.inputs(t, routes, servers)
	for _, route := range routes {
		t.Run(apptest.RouteName(route), func(t *testing.T) {
			held, repeated := false, false
			for _, input := range inputs[apptest.RouteName(route)] {
				call := input.make(t, servers)
				if !call.chosen {
					continue
				}
				if err := call.caseInItsWords(input.name); err != nil {
					t.Fatal(err)
				}
				before := call.stateBefore(t)
				sent := call.request(t)
				answer := call.tour.Serve(sent)
				visits.Add(route)
				if !call.succeeded(answer) {
					t.Fatalf("%s answered %d %s, want %s", input.name, answer.Code, apitest.CutBody(answer.Body.String()), call.Want())
				}
				for _, problem := range call.refusedProblems(t, sent, before, call.State(t), "search_term_totals", "search_term_stats") {
					t.Errorf("%s, sent once under a key, %s", input.name, problem)
				}
				again, err := call.repeatedAtOldAddress(t, input, t.Errorf)
				if err != nil {
					t.Fatal(err)
				}
				held, repeated = true, repeated || again
			}
			if !held {
				t.Fatal(noKeyedInput(route))
			}
			if err := noRepeatAtOldAddress(route, inputs[apptest.RouteName(route)], repeated); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type keyedPart struct {
	test   string
	routes []core.ApiRouteForTest
}

func dealtKeyedWrites(t *testing.T, table keyedTable) []keyedPart {
	t.Helper()
	tests := keyedWriteTests()
	parts := make([]keyedPart, len(tests))
	for at, test := range tests {
		parts[at].test = callerPart{test: test}.Name()
	}
	routes := table.routes(keyedWrite)
	inputs := table.inputs(t, routes)
	requests := func(route core.ApiRouteForTest) int { return len(inputs[apptest.RouteName(route)]) }
	slices.SortStableFunc(routes, func(a, b core.ApiRouteForTest) int { return cmp.Compare(requests(b), requests(a)) })
	dealt := make([]int, len(parts))
	for _, route := range routes {
		at := slices.Index(dealt, slices.Min(dealt))
		parts[at].routes = append(parts[at].routes, route)
		dealt[at] += max(requests(route), 1)
	}
	return parts
}

func walkDealtKeyedWrites(t *testing.T) {
	t.Helper()
	table := productKeyedTable(t)
	parts := dealtKeyedWrites(t, table)
	at := slices.IndexFunc(parts, func(part keyedPart) bool { return part.test == t.Name() })
	if at < 0 {
		t.Fatalf("keyedWriteTests does not list %s, so nothing says which keyed writes it sends", t.Name())
	}
	routes := parts[at].routes
	share := map[string]bool{}
	for _, route := range routes {
		share[apptest.RouteName(route)] = true
	}
	visits := apptest.VisitsOfEachAddress(t, false, func(route core.ApiRouteForTest) bool { return share[apptest.RouteName(route)] })
	plain, twin, failing := &keyedServers{}, &keyedServers{}, &keyedServers{}
	inputs := table.inputs(t, routes, plain, twin, failing)
	for _, route := range routes {
		t.Run(apptest.RouteName(route), func(t *testing.T) {
			sent := inputs[apptest.RouteName(route)]
			if keyedRestore(route) {
				refused := false
				for _, input := range sent {
					calls := []keyedCall{input.make(t, plain), input.make(t, twin), input.make(t, failing)}
					chosen, err := chosenByAll(input.name, calls...)
					if err == nil && chosen {
						err = calls[0].caseInItsWords(input.name)
					}
					if err != nil {
						t.Fatal(err)
					}
					if !chosen {
						continue
					}
					for _, call := range calls {
						requireRestoreRefused(t, input.name, route, call)
					}
					refused = true
				}
				if !refused {
					t.Fatal(noKeyedInput(route))
				}
				if err := noRepeatAtOldAddress(route, sent, false); err != nil {
					t.Fatal(err)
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
	landed, repeated := false, false
	for _, input := range inputs {
		one, same, retried := input.make(t, plain), input.make(t, twin), input.make(t, failing)
		chosen, err := chosenByAll(input.name, one, same, retried)
		if err != nil {
			return nil, err
		}
		if !chosen {
			continue
		}
		once, reached, err := one.sentOnce(t, input.name)
		if err != nil {
			return nil, err
		}
		twice, second, err := same.sentOnce(t, input.name)
		if err != nil {
			return nil, err
		}
		var third string
		if reached == one.lookedUp {
			once.varying = once.variesFrom(twice)
			third, err = retried.requireOneLanding(t, input.name, once, report)
		} else {
			_, third, err = retried.sentOnce(t, input.name)
		}
		if err != nil {
			return nil, err
		}
		if second != reached || third != reached {
			return nil, fmt.Errorf("the request of %s reached %s, %s and %s on the three servers of the walk, want one case", input.name, reached, second, third)
		}
		if reached != one.lookedUp {
			continue
		}
		again, err := retried.repeatedAtOldAddress(t, input, report)
		if err != nil {
			return nil, err
		}
		sent = append(sent, input.name)
		landed, repeated = landed || !once.Empty(), repeated || again
	}
	if len(sent) == 0 {
		return nil, noKeyedInput(route)
	}
	if !landed {
		return nil, fmt.Errorf("no request of %s changes a row or asks the secrets broker or GitHub for a change, so its first try has no commit to fail",
			apptest.RouteName(route))
	}
	return sent, noRepeatAtOldAddress(route, inputs, repeated)
}

func noRepeatAtOldAddress(route core.ApiRouteForTest, inputs []keyedInput, repeated bool) error {
	if repeated || len(inputs) == 0 || inputs[0].old == nil {
		return nil
	}
	if keyedRestore(route) {
		return fmt.Errorf("%s is served at its old address %s too, and the walk holds a restore to its refusal and repeats it nowhere: give the walk a repeat of that refusal there",
			apptest.RouteName(route), apptest.RouteName(*inputs[0].old))
	}
	return fmt.Errorf("no step of the tour sends %s, and its old address %s is served too: give it a step that states its OldPath, since any other request is built from the row and repeats a fault of the row",
		apptest.RouteName(route), apptest.RouteName(*inputs[0].old))
}

func (call keyedCall) repeatedAtOldAddress(t *testing.T, input keyedInput, report func(format string, args ...any)) (bool, error) {
	t.Helper()
	switch {
	case call.atOld == nil || input.old == nil && call.oldPath == nil:
		return false, nil
	case input.old == nil:
		return false, fmt.Errorf("%s states an OldPath, and no old address of its case is served: take it out", input.name)
	case call.oldPath == nil:
		return false, fmt.Errorf("%s states no OldPath, and the old address %s of its case is served too", input.name, apptest.RouteName(*input.old))
	}
	kept := call.tour.Serve(call.request(t))
	before, sent := call.stateBefore(t), call.atOld(t, *input.old)
	answer := call.tour.Serve(sent)
	if !apitest.Replayed(answer) || answer.Code != kept.Code || !bytes.Equal(answer.Body.Bytes(), kept.Body.Bytes()) {
		report("%s, sent again under its key to its old address %s, answered %d %s (replayed %t), want the answer that its own address keeps: %d %s",
			input.name, sent.URL.Path, answer.Code, apitest.CutBody(answer.Body.String()), apitest.Replayed(answer), kept.Code, apitest.CutBody(kept.Body.String()))
	}
	for _, problem := range call.refusedProblems(t, sent, before, call.State(t)) {
		report("%s, sent again under its key to its old address %s, %s", input.name, sent.URL.Path, problem)
	}
	return true, nil
}

func atOldAddress(t *testing.T, at *callerfixture.MountedCase, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	parameters, err := core.V2QuerySchemaFor(reflect.TypeOf(at.Entry.Route.Query))
	if err != nil {
		t.Fatalf("read the query of %s: %v", at.Name(), err)
	}
	members := map[string]struct{}{}
	if body := at.Entry.Route.Body; body.Type != nil {
		maps.Copy(members, core.MembersDeclaredBy(reflect.TypeOf(body.Type)))
	}
	for _, arm := range at.Entry.Route.Body.Arms {
		maps.Copy(members, core.MembersDeclaredBy(arm))
	}
	query, left := maps.Clone(request.Query), []string{}
	for _, field := range slices.AppendSeq(append(slices.Clone(at.Route.By.Fields), "dry_run"), maps.Values(at.Entry.Path)) {
		if _, declared := parameters.Field(field); !declared {
			delete(query, field)
		}
		if _, declared := members[field]; !declared {
			left = append(left, field)
		}
	}
	request.Path, request.Query = request.OldPath, query
	switch request.Body.(type) {
	case nil, apitest.TourUpload, io.Reader:
		return request
	}
	encoded, err := json.Marshal(request.Body)
	if err != nil {
		t.Fatalf("encode the body of a step for %s: %v", at.Name(), err)
	}
	sent, err := core.BodyMembers(encoded)
	if err != nil {
		t.Fatalf("read the body of a step for %s: %v", at.Name(), err)
	}
	request.Body = json.RawMessage(core.WithoutMembers(encoded, sent, left))
	return request
}

func chosenByAll(name string, calls ...keyedCall) (bool, error) {
	for _, call := range calls {
		if call.chosen != calls[0].chosen {
			return false, fmt.Errorf("the words of %s choose the case on one server of the walk and not on another", name)
		}
	}
	return calls[0].chosen, nil
}

func requireRestoreRefused(t *testing.T, name string, route core.ApiRouteForTest, call keyedCall) {
	t.Helper()
	before := call.stateBefore(t)
	sent := call.request(t)
	answer := call.tour.Serve(sent)
	want, status, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(route), apicode.RestoreNotAvailable)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != status || code != want {
		t.Fatalf("%s answered %d %s, want %d %s: once Dispatch restores a document, give the walk a restore that writes and drop its exception",
			name, answer.Code, apitest.CutBody(answer.Body.String()), status, want)
	}
	for _, problem := range call.refusedProblems(t, sent, before, call.State(t)) {
		t.Errorf("%s, refused as unavailable, %s", name, problem)
	}
}

func (call keyedCall) sentOnce(t *testing.T, name string) (change keyedChange, reached string, err error) {
	t.Helper()
	before := call.stateBefore(t)
	answer, reached, err := call.serve(call.request(t), name, nil)
	if err != nil {
		return keyedChange{}, "", err
	}
	if !call.succeeded(answer) {
		t.Fatalf("%s, with no commit failed, answered %d %s, want %s", name, answer.Code, apitest.CutBody(answer.Body.String()), call.Want())
	}
	return before.change(t, call.withoutRewriteLog(t, before, call.State(t))), reached, nil
}

func (call keyedCall) serve(sent *http.Request, name string, step store.BeforeCommit) (answer *httptest.ResponseRecorder, reached string, err error) {
	if call.lookedUp == "" {
		if step != nil {
			sent = sent.WithContext(store.WithStepsObserverForTest(sent.Context(), step))
		}
		return call.tour.Serve(sent), "", nil
	}
	var served atomic.Pointer[core.ApiRouteForTest]
	answer = call.tour.Serve(sent.WithContext(store.WithStepsObserverForTest(sent.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if route, mounted := core.MountedRoute(ctx); mounted && route.Ref.Entry {
			served.CompareAndSwap(nil, route)
		}
		if step == nil {
			return nil
		}
		return step(ctx, tx)
	})))
	entry := served.Load()
	if entry == nil {
		return answer, "", fmt.Errorf("the walk cannot tell which case the request of %s reached: it answered %d %s, and no transaction of a case was seen",
			name, answer.Code, apitest.CutBody(answer.Body.String()))
	}
	return answer, apptest.RouteName(*entry), nil
}

func (call keyedCall) caseInItsWords(name string) error {
	if call.lookedUp == "" {
		return nil
	}
	return fmt.Errorf("%s writes nothing, so no transaction tells the walk which case the server looked up for it: the walk holds no such request to %s", name, call.lookedUp)
}

func (call keyedCall) requireOneLanding(t *testing.T, name string, once keyedChange, report func(format string, args ...any)) (reached string, err error) {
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
	first, reached, err := call.serve(sent, name, failed.step)
	if err != nil || reached != call.lookedUp {
		return reached, err
	}
	rawRefused := call.State(t)
	failedTables, failedProblem := failed.Result()
	if failedProblem != nil {
		report("%s: %v", name, failedProblem)
	}
	refused := call.withoutRewriteLog(t, before, rawRefused)
	for _, problem := range call.refusedProblems(t, sent, before, refused) {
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
		call.requireAskedOfBroker(t, name, before, final, report)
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
	return reached, nil
}

const brokerChanges = "changes at the secrets broker"

func brokerKeepsItsRefusal(request *http.Request) bool {
	action, decides := strings.CutPrefix(request.URL.Path, "/api/v1/credential-requests/")
	return decides && request.Method == http.MethodPost && (strings.HasSuffix(action, "/approve") || strings.HasSuffix(action, "/deny"))
}

func (call keyedCall) requireAskedOfBroker(t *testing.T, name string, before, after keyedState, report func(format string, args ...any)) {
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
			report("%s: the secrets broker holds %+v at %s, want %+v", name, effect, record, want)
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
		order by 1`, besideKeyedWrites)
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
	old  *core.ApiRouteForTest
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
	oldPath  map[string]string
	atOld    func(t *testing.T, old core.ApiRouteForTest) *http.Request
}

func (table keyedTable) inputs(t *testing.T, routes []core.ApiRouteForTest, sides ...*keyedServers) map[string][]keyedInput {
	t.Helper()
	steps := map[string][]testserver.TourStep{}
	for _, step := range table.steps {
		steps[step.Route()] = append(steps[step.Route()], step)
	}
	stepsOf := func(route core.ApiRouteForTest, address string) []testserver.TourStep {
		return slices.DeleteFunc(slices.Clone(steps[address]), func(step testserver.TourStep) bool {
			return !keyedRestore(route) && (step.Status < http.StatusOK || step.Status >= http.StatusMultipleChoices)
		})
	}
	shared := callerfixture.CallerTourWrites(table.steps)
	inputs := map[string][]keyedInput{}
	for _, route := range routes {
		name, mount := apptest.RouteName(route), table.mountOf(t, route)
		method, pattern := route.KeyedAddress()
		if mount.At != nil {
			method, pattern = route.CalledAddress()
		}
		sent := stepsOf(route, method+" "+pattern)
		if write, _, ok := callerfixture.CallerRequestOf(table.written, mount); ok && (len(sent) == 0 || mount.At != nil) {
			inputs[name] = append(inputs[name], keyedCallerInput(mount, write, table.answers))
		} else if step, ok := shared[name]; ok && len(sent) == 0 {
			sent = stepsOf(route, step.Route())
		} else if keyedRestore(route) && len(sent) == 0 && mount.At == nil {
			sent = stepsOf(route, testserver.TourStep{Method: route.Method, Pattern: "/artifacts/{id}/restores"}.Route())
		}
		for _, step := range sent {
			inputs[name] = append(inputs[name], keyedTourInput(mount, step))
		}
		for at := range inputs[name] {
			inputs[name][at].old = table.oldAddressOf(mount)
			for _, servers := range sides {
				inputs[name][at].open(t, servers)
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
			chosen := mount.At == nil
			if !chosen {
				inItsWords, judged := request.Chooses(t, tour, route, mount.At.Entry)
				chosen = inItsWords || !judged
			}
			var log *keyedRewriteLog
			if chosen {
				log = keyedRewriteLogOf(t, tour, mount.Route, keyedStepID(t, mount, request), request.As.Login)
			}
			return keyedCall{
				tour: tour, status: status, tie: tour.ExpectedTie(request.As.Token), writer: tour.WriterSession(request),
				reads:   servers.readsOf(tour.Database),
				log:     log,
				request: func(t *testing.T) *http.Request { return tour.Request(t, route, request, key) },
				chosen:  chosen, lookedUp: lookedUpCase(mount),
				oldPath: request.OldPath,
				atOld: func(t *testing.T, old core.ApiRouteForTest) *http.Request {
					return tour.Request(t, old, atOldAddress(t, mount.At, request), key)
				},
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
			built := write(t, world, mount)(t)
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

type keyedState struct {
	rows     map[string][]string
	tables   map[string]string
	proofs   map[apitest.DpopProof]bool
	owners   map[string]bool
	sessions map[string]string
	counts   map[string]int
	broker   map[string]apitest.TourBrokerEffect
	reads    *keyedReads
	fresh    []string
}

var keyedFreshPattern = regexp.MustCompile(`\b[0-9a-f]{8}\b`)

func (call keyedCall) fresh(t *testing.T) []string {
	t.Helper()
	sent := call.request(t)
	named := sent.URL.Path
	if sent.Body != nil {
		body, err := io.ReadAll(sent.Body)
		if err != nil {
			t.Fatalf("read what the request names: %v", err)
		}
		named += " " + string(body)
	}
	var fresh []string
	for _, word := range keyedFreshPattern.FindAllString(apitest.KeywordUUID.ReplaceAllString(named, ""), -1) {
		if !slices.Contains(fresh, word) {
			fresh = append(fresh, word)
		}
	}
	return fresh
}

func (call keyedCall) stateBefore(t *testing.T) keyedState {
	t.Helper()
	if call.tour.Secrets != nil {
		call.tour.Secrets.UseState()
	}
	fresh := call.fresh(t)
	if _, err := call.tour.Database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
		t.Fatalf("stamp the personal tokens' last use: %v", err)
	}
	state := call.State(t)
	state.fresh = fresh
	return state
}

func (call keyedCall) State(t *testing.T) keyedState {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, call.tour.Served)
	database := call.tour.Database
	testserver.AwaitRelayAndOutboxIdle(t, database)
	testserver.AwaitSettledDocuments(t, database)
	testserver.AwaitRelayAndOutboxIdle(t, database)
	apitest.DrainSearchItems(t, t.Context(), database)
	counts := map[string]int{}
	var broker map[string]apitest.TourBrokerEffect
	if call.tour.Secrets != nil {
		counts[brokerChanges] = call.tour.Secrets.Writes()
		broker = call.tour.Secrets.Changed()
	}
	if call.tour.Github != nil {
		counts["changes asked of GitHub"] = call.tour.Github.Writes()
	}
	call.reads.refresh(t)
	return keyedState{
		rows: maps.Clone(call.reads.rows), tables: maps.Clone(call.reads.digests), proofs: apitest.DpopProofRows(t, database),
		owners: apitest.SessionOwnerRows(t, database), sessions: apitest.AgentSessionRows(t, database), counts: counts,
		broker: broker, reads: call.reads,
	}
}

func (call keyedCall) refusedProblems(t *testing.T, sent *http.Request, before, after keyedState, may ...string) []string {
	t.Helper()
	proof, carried := apitest.DpopProofOf(t, sent)
	may = append(may, "request_keys")
	judged := func(state keyedState) map[string]string {
		tables := maps.Clone(state.tables)
		maps.DeleteFunc(tables, func(table, _ string) bool { return slices.Contains(may, table) })
		return tables
	}
	tablesBefore, tablesAfter := judged(before), judged(after)
	apitest.AllowTheUseOf(call.writer, tablesBefore, tablesAfter, before.sessions, after.sessions)
	return apitest.RefusedWriteProblems(tablesBefore, tablesAfter, before.proofs, after.proofs, before.owners, after.owners, proof, carried, call.tie)
}

type keyedRewriteLog struct {
	route, method, actor, project string
}

func keyedStepID(t *testing.T, mount callerfixture.CallerMount, request testserver.TourRequest) string {
	t.Helper()
	field := "id"
	if mount.At != nil {
		field = mount.At.Entry.Path[field]
	}
	if id := cmp.Or(request.Path[field], request.Query.Get(field)); id != "" || request.Body == nil || mount.At == nil {
		return id
	}
	encoded, err := json.Marshal(request.Body)
	if err != nil {
		t.Fatalf("encode the body of a step of %s: %v", mount.Name(), err)
	}
	var members map[string]any
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("read the body of a step of %s: %v", mount.Name(), err)
	}
	id, _ := members[field].(string)
	return id
}

func keyedPathID(target string) string {
	parts := strings.Split(strings.Trim(target, "/"), "/")
	if len(parts) > 3 {
		return parts[3]
	}
	return ""
}

func keyedRewriteLogOf(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, id, actor string) *keyedRewriteLog {
	t.Helper()
	logged := strings.Replace(route.Pattern, "/api/v1/", "/api/v2/", 1)
	if !slices.Contains([]string{"POST /api/v2/asks/{id}/rewrites", "POST /api/v2/asks/{id}/instructed-rewrites", "PUT /api/v2/asks/{id}/rewrite"}, route.Method+" "+logged) {
		return nil
	}
	var project string
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce(i.project_key, a.project_key) from asks q
		left join issues i on i.key = q.issue_key left join artifacts a on a.id = q.artifact_id
		where q.id = $1::uuid`, id).Scan(&project); err != nil {
		t.Fatalf("read the rewrite request log's project: %v", err)
	}
	return &keyedRewriteLog{route: logged, method: route.Method, actor: actor, project: project}
}

func (log *keyedRewriteLog) permits(row string) bool {
	if log == nil {
		return false
	}
	var event struct {
		Route, Method, Outcome, Reader, Project string
		ActorKind                               string  `json:"actor_kind"`
		ActorID                                 string  `json:"actor_id"`
		ActSession                              *string `json:"act_session"`
		TokenID                                 *string `json:"token_id"`
		WriteID                                 *string `json:"write_id"`
		Detail                                  *string
		Rules, Fields                           []string
	}
	return json.Unmarshal([]byte(row), &event) == nil &&
		event.Route == log.route && event.Method == log.method &&
		event.Outcome == store.WritingCheckRewriteRequested && event.ActorKind == "user" &&
		event.ActorID == log.actor && event.Reader == log.actor && event.Project == log.project &&
		event.ActSession == nil && event.TokenID == nil && event.WriteID == nil && event.Detail == nil &&
		len(event.Rules) == 0 && len(event.Fields) == 0
}

func (call keyedCall) withoutRewriteLog(t *testing.T, before, after keyedState) keyedState {
	t.Helper()
	if call.log == nil {
		return after
	}
	removed, added := keyedRowDifference(before.rows["writing_check_events"], after.rows["writing_check_events"])
	if len(removed) != 0 || len(added) != 1 || !call.log.permits(added[0]) {
		t.Errorf("rewrite request log removed %v and added %v, want exactly its expected request record", removed, added)
		return after
	}
	after.rows = maps.Clone(after.rows)
	after.tables = maps.Clone(after.tables)
	after.rows["writing_check_events"] = before.rows["writing_check_events"]
	after.tables["writing_check_events"] = before.tables["writing_check_events"]
	return after
}

type keyedField struct{ path, value string }

type keyedRow []keyedField

type keyedRowChange struct{ removed, added []keyedRow }

func (rows keyedRowChange) compared(table string, varying map[string]bool) string {
	text := func(side string, changed []keyedRow) string {
		texts := make([]string, len(changed))
		for at, row := range changed {
			var fields []string
			for _, field := range row {
				if !varying[table+" "+side+" "+field.path] {
					fields = append(fields, field.path+"="+field.value)
				}
			}
			texts[at] = "{" + strings.Join(fields, " ") + "}"
		}
		slices.Sort(texts)
		return side + " [" + strings.Join(texts, " ") + "]"
	}
	return text("removed", rows.removed) + " " + text("added", rows.added)
}

func (rows keyedRowChange) Values(table string) map[string][]string {
	values := map[string][]string{}
	collect := func(side string, changed []keyedRow) {
		for _, row := range changed {
			for _, field := range row {
				member := table + " " + side + " " + field.path
				values[member] = append(values[member], field.value)
			}
		}
	}
	collect("removed", rows.removed)
	collect("added", rows.added)
	for _, held := range values {
		slices.Sort(held)
	}
	return values
}

type keyedChange struct {
	tables  map[string]keyedRowChange
	counts  map[string]int
	broker  map[string]string
	varying map[string]bool
}

func (change keyedChange) Empty() bool { return len(change.tables) == 0 && len(change.counts) == 0 }

func (change keyedChange) variesFrom(twin keyedChange) map[string]bool {
	varying := map[string]bool{}
	for table := range merged(change.tables, twin.tables) {
		own, others := change.tables[table].Values(table), twin.tables[table].Values(table)
		for member := range merged(own, others) {
			if !slices.Equal(own[member], others[member]) {
				varying[member] = true
			}
		}
	}
	return varying
}

func (before keyedState) change(t *testing.T, after keyedState) keyedChange {
	t.Helper()
	change := keyedChange{tables: map[string]keyedRowChange{}, counts: map[string]int{}, broker: map[string]string{}}
	events := slices.Concat(before.rows["events"], after.rows["events"])
	names := keyedNames{
		before: before, after: after, objects: map[string]string{}, places: map[keyedColumn]map[string]string{},
		asks: sync.OnceValue(func() keyedAskOrder { return keyedAskOrderOf(t, events) }),
		times: sync.OnceValue(func() map[string]int {
			return keyedVersionTimes(t, slices.Concat(before.rows["artifact_versions"], after.rows["artifact_versions"]), events)
		}),
	}
	for table, rows := range after.rows {
		if slices.Contains(besideKeyedWrites, table) || before.tables[table] == after.tables[table] {
			continue
		}
		if removed, added := keyedRowDifference(before.rows[table], rows); len(removed)+len(added) > 0 {
			change.tables[table] = keyedRowChange{removed: names.Rows(t, table, removed), added: names.Rows(t, table, added)}
		}
	}
	for what, count := range after.counts {
		if count != before.counts[what] {
			change.counts[what] = count - before.counts[what]
		}
	}
	for record, effect := range after.broker {
		if old, now := fmt.Sprintf("%+v", before.broker[record]), fmt.Sprintf("%+v", effect); old != now {
			change.broker[apitest.KeywordUUID.ReplaceAllString(record, "<uuid>")] = now
		}
	}
	return change
}

type keyedColumn struct{ table, name string }

var keyedMeasured = []keyedColumn{
	{"related_checks", "keyword_ms"},
	{"related_checks", "meaning_ms"},
	{"related_checks", "total_ms"},
	{"near_copy_checks", "read_ms"},
	{"ask_rewrites", "queued_ms"},
	{"ask_rewrites", "elapsed_ms"},
	{"definitions", "queued_ms"},
	{"definitions", "elapsed_ms"},
	{"going_runs", "queued_ms"},
	{"search_records", "us"},
	{"search_records", "total_us"},
	{"search_records", "embed_us"},
}

var keyedEventReferences = []string{"event_id", "event_ids", "_event", "source_seq", "event_id_before_creation"}

var keyedCoverageInputs = []string{"created_at", "embedding_id", "embedding_xmin", "version_id", "version_xmin", "content_hash", "title"}

var keyedUnnaming = []keyedColumn{
	{"doc_updates", "update"},
	{"artifact_versions", "doc_update_row"},
	{"search_coverage_issues", "inputs.created_at"},
	{"search_coverage_issues", "inputs.embedding_xmin"},
	{"search_coverage_issues", "inputs.version_xmin"},
	{"search_coverage_issues", "inputs.content_hash"},
	{"document_blocks", "text_sha256"},
	{"embeddings", "content_hash"},
	{"agent_tokens", "prefix"},
	{"agent_tokens", "token_hash"},
	{"workflow_run_report_acceptances", "request_digest"},
	{"workflow_run_report_acceptances", "original_reply"},
}

func keyedColumns(t *testing.T, database *store.Store) (map[keyedColumn]keyedColumn, map[keyedColumn]bool) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with serial as (
			select c.oid, c.relname::text as relname, a.attname::text as attname, a.attnum
			from pg_class c
			join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
			left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
			  and (a.attidentity <> '' or pg_get_expr(d.adbin, d.adrelid) like 'nextval(%')
		)
		select relname, attname, relname, attname, false from serial
		union all
		select c.relname::text, a.attname::text, serial.relname, serial.attname, false
		from serial
		join pg_constraint k on k.contype = 'f' and k.confrelid = serial.oid and k.confkey = array[serial.attnum]
		join pg_class c on c.oid = k.conrelid
		join pg_attribute a on a.attrelid = k.conrelid and a.attnum = k.conkey[1]
		union all
		select c.relname::text, a.attname::text, ''::text, ''::text, true
		from pg_class c
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
		  and a.atttypid = 'xid8'::regtype`)
	if err != nil {
		t.Fatalf("read sequence and transaction columns: %v", err)
	}
	defer rows.Close()
	readSeq := keyedColumn{"ci_check_map_heads", "read_seq"}
	serials := map[keyedColumn]keyedColumn{
		readSeq:                         readSeq,
		{"workflow_step_order", "edge"}: {"workflow_tuples", "seq"},
		{"event_delivery_state", "id"}:  {"events", "id"},
	}
	xids := map[keyedColumn]bool{}
	for rows.Next() {
		var held, of keyedColumn
		var transaction bool
		if err := rows.Scan(&held.table, &held.name, &of.table, &of.name, &transaction); err != nil {
			t.Fatalf("read a sequence or transaction column: %v", err)
		}
		if transaction {
			xids[held] = true
		} else if _, own := serials[held]; !own || held == of {
			serials[held] = of
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read sequence and transaction columns: %v", err)
	}
	return serials, xids
}

const (
	keyedSlots    = "search_upkeep_window_slots"
	keyedSlotRows = `(select to_jsonb(s) as written from search_upkeep_window_slots s where s.touched <> 0
		union all select jsonb_build_object('slots', count(*)) from search_upkeep_window_slots) t`
)

type keyedReads struct {
	database *store.Store
	tables   []string
	marks    map[string]string
	rows     map[string][]string
	digests  map[string]string
	parsed   map[string]map[string]json.RawMessage
	serials  map[keyedColumn]keyedColumn
	xids     map[keyedColumn]bool
}

func (reads *keyedReads) refresh(t *testing.T) {
	t.Helper()
	if reads.tables == nil {
		reads.open(t)
	}
	marks := reads.mark(t)
	var parts []string
	for _, table := range reads.tables {
		if reads.marks[table] == marks[table] {
			continue
		}
		value, from := "to_jsonb(t)", apitest.DatabaseFingerprintRows(table)
		switch table {
		case "event_delivery_state", "message_deliveries", "comment_deliveries", "delivery_intents":
			value = "t.written"
		case keyedSlots:
			value, from = "t.written", keyedSlotRows
		}
		parts = append(parts, "select '"+table+"'::text, coalesce(array_agg(("+value+")::text order by ("+value+")::text), '{}'::text[]) from "+from)
	}
	if len(parts) == 0 {
		return
	}
	rows, err := reads.database.Pool.Query(t.Context(), strings.Join(parts, " union all "))
	if err != nil {
		t.Fatalf("snapshot rows for the keyed comparison: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		var values []string
		if err := rows.Scan(&table, &values); err != nil {
			t.Fatalf("read rows for the keyed comparison: %v", err)
		}
		reads.rows[table] = values
		reads.digests[table] = fmt.Sprintf("%d:%x", len(values), sha256.Sum256([]byte(strings.Join(values, "\n"))))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read rows for the keyed comparison: %v", err)
	}
	reads.marks = marks
}

func (reads *keyedReads) mark(t *testing.T) map[string]string {
	t.Helper()
	rows, err := reads.database.Pool.Query(t.Context(), `
		select relname::text from pg_class where relnamespace = 'public'::regnamespace and relname::text = any($1)
		and (relkind = 'p' or pg_relation_size(oid) > 0) order by 1`, reads.tables)
	if err != nil {
		t.Fatalf("list the tables with pages for the keyed comparison: %v", err)
	}
	paged, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(paged) == 0 {
		t.Fatalf("read the tables with pages for the keyed comparison: %v", err)
	}
	marks := map[string]string{}
	for _, table := range reads.tables {
		marks[table] = "0 0"
	}
	parts := make([]string, len(paged))
	for index, table := range paged {
		read := ""
		if table == keyedSlots {
			read = " filter (where t.touched <> 0)"
		}
		parts[index] = "select '" + table + "'::text, count(*) || ' ' || coalesce(sum(hashtextextended(concat_ws(' ', t.tableoid, t.ctid, t.xmin), 0))" + read + ", 0) from " +
			pgx.Identifier{table}.Sanitize() + " t"
	}
	rows, err = reads.database.Pool.Query(t.Context(), strings.Join(parts, " union all "))
	if err != nil {
		t.Fatalf("mark the tables for the keyed comparison: %v", err)
	}
	var table, mark string
	if _, err := pgx.ForEachRow(rows, []any{&table, &mark}, func() error {
		marks[table] = mark
		return nil
	}); err != nil {
		t.Fatalf("mark the tables for the keyed comparison: %v", err)
	}
	return marks
}

func (reads *keyedReads) open(t *testing.T) {
	t.Helper()
	rows, err := reads.database.Pool.Query(t.Context(), `
		select tablename from pg_tables where schemaname = 'public'
		and tablename not in ('duty_holds', 'duty_lease_generations', 'event_delivery_rollout',
			'event_delivery_queue', 'event_delivery_publications') order by tablename`)
	if err != nil {
		t.Fatalf("list tables for the keyed comparison: %v", err)
	}
	reads.tables, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(reads.tables) == 0 {
		t.Fatalf("read table names for the keyed comparison: %v", err)
	}
	reads.rows, reads.digests, reads.parsed = map[string][]string{}, map[string]string{}, map[string]map[string]json.RawMessage{}
	reads.serials, reads.xids = keyedColumns(t, reads.database)
}

func (reads *keyedReads) members(row string) map[string]json.RawMessage {
	members, read := reads.parsed[row]
	if !read {
		if json.Unmarshal([]byte(row), &members) != nil {
			members = nil
		}
		reads.parsed[row] = members
	}
	return members
}

func keyedRowDifference(before, after []string) (removed, added []string) {
	counts := map[string]int{}
	for _, row := range before {
		counts[row]--
	}
	for _, row := range after {
		counts[row]++
	}
	for _, row := range slices.Sorted(maps.Keys(counts)) {
		for count := counts[row]; count < 0; count++ {
			removed = append(removed, row)
		}
		for count := counts[row]; count > 0; count-- {
			added = append(added, row)
		}
	}
	return removed, added
}

type keyedAskEvent struct {
	id, seq    int64
	ask, issue string
	write      string
}

type keyedAskOrder struct{ issues, writes, seqs map[string]string }

func keyedAskOrderOf(t *testing.T, rows []string) keyedAskOrder {
	t.Helper()
	written, asked := map[int64]keyedAskEvent{}, map[string]int64{}
	for _, row := range rows {
		var event struct {
			ID        int64
			Seq       int64
			Type      string
			Issue     string `json:"issue_key"`
			CreatedAt string `json:"created_at"`
			Payload   json.RawMessage
		}
		if err := json.Unmarshal([]byte(row), &event); err != nil {
			t.Fatalf("read an event for the order of its asks: %v", err)
		}
		if event.Issue == "" || event.Type != "ask.opened" && event.Type != "ask.resolved" {
			continue
		}
		var ask struct{ ID string }
		if err := json.Unmarshal(event.Payload, &ask); err != nil {
			t.Fatalf("read the ask of event %d: %v", event.ID, err)
		}
		written[event.ID] = keyedAskEvent{
			id: event.ID, seq: event.Seq, ask: ask.ID, issue: event.Issue,
			write: strings.Join([]string{event.Issue, event.Type, event.CreatedAt}, " "),
		}
		if first, held := asked[ask.ID]; !held || event.ID < first {
			asked[ask.ID] = event.ID
		}
	}
	together := map[string][]keyedAskEvent{}
	for _, event := range written {
		if event.id != asked[event.ask] {
			together[event.write] = append(together[event.write], event)
		}
	}
	order := keyedAskOrder{issues: map[string]string{}, writes: map[string]string{}, seqs: map[string]string{}}
	for write, events := range together {
		if len(events) == 1 {
			continue
		}
		seqs := make([]int64, len(events))
		for at, event := range events {
			seqs[at] = event.seq
		}
		slices.Sort(seqs)
		for _, event := range events {
			id := strconv.FormatInt(event.id, 10)
			order.issues[event.ask] = event.issue
			order.writes[id] = write
			order.seqs[id] = fmt.Sprintf("<events.seq %d>", seqs)
		}
	}
	return order
}

func (order keyedAskOrder) sharedBy(table string, row map[string]json.RawMessage) string {
	switch table {
	case "events":
		return order.writes[string(row["id"])]
	case "graph_tuples":
		return cmp.Or(order.writes[string(row["source_event"])], keyedGoneBlocks(row))
	case "search_items_queue", "search_term_queue":
		var ask string
		if json.Unmarshal(row["item_id"], &ask) == nil {
			return order.issues[ask]
		}
	case "backlink_pending":
		var kind, key string
		if json.Unmarshal(row["kind"], &kind) == nil && json.Unmarshal(row["key"], &key) == nil {
			mark := "#"
			if strings.HasSuffix(kind, "_block_row") {
				mark = "/"
			}
			if owner, _, block := strings.Cut(key, mark); block {
				return kind + " " + owner
			}
		}
	}
	return ""
}

func keyedGoneBlocks(row map[string]json.RawMessage) string {
	if string(row["from_kind"]) != `"block"` || string(row["kind"]) != `"state"` ||
		string(row["to_kind"]) != `"value"` || string(row["to_id"]) != `"gone"` {
		return ""
	}
	var from string
	if json.Unmarshal(row["from_id"], &from) != nil {
		return ""
	}
	document, block, _ := strings.Cut(from, "#")
	if len(block) != len(uuid.Nil.String()) || !apitest.KeywordUUID.MatchString(block) {
		return ""
	}
	return "gone blocks of " + document + " in " + string(row["source_event"])
}

func keyedVersionTimes(t *testing.T, versions, events []string) map[string]int {
	t.Helper()
	type slot struct {
		artifact string
		number   int
	}
	widths := map[slot]int{}
	for _, row := range versions {
		var version struct {
			Artifact string `json:"artifact_id"`
			Number   int
			Markdown string
		}
		if err := json.Unmarshal([]byte(row), &version); err != nil {
			t.Fatalf("read a version for the times in its text: %v", err)
		}
		widths[slot{version.Artifact, version.Number}] = len(version.Markdown) - len(apitest.KeywordTime.ReplaceAllString(version.Markdown, ""))
	}
	times := map[string]int{}
	for _, row := range events {
		var event struct {
			ID      json.Number
			Type    string
			Payload json.RawMessage
		}
		if err := json.Unmarshal([]byte(row), &event); err != nil {
			t.Fatalf("read an event for the version it names: %v", err)
		}
		if event.Type != "artifact.version" {
			continue
		}
		var written struct {
			Artifact string `json:"artifact_id"`
			Version  struct{ Number int }
		}
		if err := json.Unmarshal(event.Payload, &written); err != nil {
			t.Fatalf("read the version event %s names: %v", event.ID, err)
		}
		times[event.ID.String()] = widths[slot{written.Artifact, written.Version.Number}]
	}
	return times
}

type keyedNames struct {
	before, after keyedState
	objects       map[string]string
	places        map[keyedColumn]map[string]string
	asks          func() keyedAskOrder
	times         func() map[string]int
}

func (names *keyedNames) Rows(t *testing.T, table string, rows []string) []keyedRow {
	t.Helper()
	named := make([]keyedRow, len(rows))
	for at, row := range rows {
		named[at] = names.row(t, table, apitest.KeywordUUID.ReplaceAllStringFunc(row, func(id string) string { return names.object(t, id) }))
	}
	return named
}

func (names *keyedNames) row(t *testing.T, table, text string) keyedRow {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(apitest.KeywordTime.ReplaceAllString(text, "<time>")))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("read a row of %s: %v", table, err)
	}
	for column := range names.after.reads.xids {
		if column.table == table && value[column.name] != nil {
			value[column.name] = "<transaction>"
		}
	}
	if table == "events" {
		id := fmt.Sprint(value["id"])
		if seqs, shared := names.asks().seqs[id]; shared {
			value["seq"] = seqs
		}
		payload, _ := value["payload"].(map[string]any)
		version, _ := payload["version"].(map[string]any)
		if stored, sized := version["size"].(json.Number); sized {
			size, err := strconv.Atoi(stored.String())
			if err != nil {
				t.Fatalf("read the version size of event %s: %v", id, err)
			}
			version["size"] = json.Number(strconv.Itoa(size - names.times()[id]))
		}
	}
	if inputs, held := value["inputs"].(string); held && table == "search_coverage_issues" {
		parts := map[string]any{}
		for at, part := range strings.SplitN(inputs, ":", len(keyedCoverageInputs)) {
			parts[keyedCoverageInputs[at]] = part
		}
		value["inputs"] = parts
	}
	var row keyedRow
	names.fields(table, "", "", value, &row)
	return row
}

func (names *keyedNames) fields(table, path, member string, value any, row *keyedRow) {
	var text string
	switch value := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(value)) {
			names.fields(table, path+"."+name, name, value[name], row)
		}
		if len(value) > 0 {
			return
		}
	case []any:
		for at, item := range value {
			names.fields(table, fmt.Sprintf("%s[%d]", path, at), member, item, row)
		}
		if len(value) > 0 {
			return
		}
	case string:
		text = strconv.Quote(keyedFreshPattern.ReplaceAllStringFunc(value, func(word string) string {
			if at := slices.Index(names.before.fresh, word); at >= 0 {
				return fmt.Sprintf("<fresh %d>", at+1)
			}
			return word
		}))
	case json.Number:
		text = names.number(table, path, member, value.String())
	}
	if text == "" {
		text = fmt.Sprint(value)
	}
	*row = append(*row, keyedField{path: path, value: text})
}

func (names *keyedNames) number(table, path, member, value string) string {
	if slices.Contains(keyedMeasured, keyedColumn{table, member}) {
		return "<measured>"
	}
	column, serial := names.after.reads.serials[keyedColumn{table, strings.TrimPrefix(path, ".")}]
	if !serial && slices.ContainsFunc(keyedEventReferences, func(suffix string) bool { return strings.HasSuffix(member, suffix) }) {
		column, serial = keyedColumn{"events", "id"}, true
	}
	if serial {
		if place, held := names.Place(column)[value]; held {
			return fmt.Sprintf("<%s.%s %s>", column.table, column.name, place)
		}
	}
	return value
}

func (names *keyedNames) Place(column keyedColumn) map[string]string {
	if places, read := names.places[column]; read {
		return places
	}
	shares := map[int64]string{}
	removed, _ := keyedRowDifference(names.before.rows[column.table], names.after.rows[column.table])
	for _, row := range slices.Concat(removed, names.after.rows[column.table]) {
		members := names.after.reads.members(row)
		if value, err := strconv.ParseInt(string(members[column.name]), 10, 64); err == nil && value > 0 {
			shares[value] = cmp.Or(names.asks().sharedBy(column.table, members), strconv.FormatInt(value, 10))
		}
	}
	taken := map[string][]int{}
	for at, value := range slices.Sorted(maps.Keys(shares)) {
		taken[shares[value]] = append(taken[shares[value]], at+1)
	}
	places := map[string]string{}
	for value, share := range shares {
		places[strconv.FormatInt(value, 10)] = strings.Trim(fmt.Sprint(taken[share]), "[]")
	}
	names.places[column] = places
	return places
}

func (names *keyedNames) object(t *testing.T, id string) string {
	if name, named := names.objects[id]; named {
		return name
	}
	var holders []string
	for _, state := range []keyedState{names.after, names.before} {
		for table, rows := range state.rows {
			if slices.Contains(besideKeyedWrites, table) {
				continue
			}
			for _, row := range rows {
				if strings.Contains(row, id) {
					row = apitest.KeywordUUID.ReplaceAllString(strings.ReplaceAll(row, id, "<self>"), "<uuid>")
					naming := slices.DeleteFunc(names.row(t, table, row), func(field keyedField) bool {
						return slices.Contains(keyedUnnaming, keyedColumn{table, strings.TrimPrefix(field.path, ".")})
					})
					for at, field := range naming {
						if strings.HasPrefix(field.value, `"`) {
							naming[at].value = keyedFreshPattern.ReplaceAllString(field.value, "<fresh>")
						}
					}
					holders = append(holders, table+" "+fmt.Sprint(naming))
				}
			}
		}
		if len(holders) > 0 {
			break
		}
	}
	slices.Sort(holders)
	digest := sha256.Sum256([]byte(strings.Join(holders, "\n")))
	name := fmt.Sprintf("<object %x>", digest[:6])
	names.objects[id] = name
	return name
}
