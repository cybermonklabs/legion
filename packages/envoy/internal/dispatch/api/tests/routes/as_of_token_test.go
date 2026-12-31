//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T, routes []core.ApiRouteForTest) {
	rig := testserver.NewAsOfRig(t)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	rig.Settle(t)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	later := rig.Cut(t)
	earlier := asof.CutAt(cut.Time().Add(-time.Hour))

	callers := rig.Callers(t)
	token := rig.CutCaller(t, cut)
	held := slices.IndexFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Login == token.Login })
	if held < 0 {
		t.Fatalf("no caller of the harness names %s, the person the cut token names", token.Login)
	}
	reference := callers[held]
	t.Logf("the cut is %s; the token's as_of is none, %s, %s and %q", cut, earlier, later, apitest.MalformedAsOf)

	rows := map[string]testserver.AsOfRow{}
	for _, row := range testserver.AsOfEqualityRows {
		rows[row.Route] = row
	}
	answers := 0
	reads := testserver.DeclaredReads(declarationsOf(routes))
	for _, name := range slices.Sorted(maps.Keys(reads)) {
		if reads[name].AsOf != core.AsOfAnswersForTest {
			continue
		}
		answers++
		row, held := rows[name]
		if !held {
			t.Errorf("%s answers as_of, and the harness holds no read of it", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			for _, read := range row.Reads(world) {
				want := rig.Read(t, reference, testserver.WithAsOf(t, read.Target, cut), false)
				if problem := answeredAsOfTheCut(read, want, cut); problem != "" {
					t.Fatalf("%s as %s, %s with as_of at the cut: %s", name, reference.Name, read.Target, problem)
				}
				for _, sent := range []struct{ name, target string }{
					{"no as_of", read.Target},
					{"an as_of before the cut", testserver.WithAsOf(t, read.Target, earlier)},
					{"an as_of after the cut", testserver.WithAsOf(t, read.Target, later)},
					{"an as_of that is no time", testserver.WithAsOfValue(t, read.Target, apitest.MalformedAsOf)},
					{"an as_of sent twice", withRawPair(read.Target, "as_of=now&as%5Fof=then")},
					{"an as_of that does not decode", withRawPair(read.Target, "as_of=%zz")},
					{"an as_of that holds a semicolon", withRawPair(read.Target, "as_of="+later.String()+";x")},
				} {
					got := rig.Read(t, token, sent.target, false)
					if difference := routestest.CutTokenAnswerDifference(want, got); difference != "" {
						t.Errorf("%s as %s with %s (%s): %s", name, token.Name, sent.name, sent.target, difference)
					}
				}
			}
		})
	}
	if answers == 0 {
		t.Fatal("no route's declaration states kind asOfAnswers, so the token was sent to none")
	}
}

func withRawPair(target, pair string) string {
	if strings.Contains(target, "?") {
		return target + "&" + pair
	}
	return target + "?" + pair
}

func answeredAsOfTheCut(read apitest.AsOfRead, want apitest.AsOfAnswer, cut asof.Cut) string {
	switch {
	case read.Removed || read.Missing:
		if want.Status != http.StatusNotFound {
			return fmt.Sprintf("answered %d %s, want 404", want.Status, apitest.AbbreviateAnswer(want.Body))
		}
	case want.Status != http.StatusOK:
		return fmt.Sprintf("answered %d %s, want 200", want.Status, apitest.AbbreviateAnswer(want.Body))
	case want.Header.Get(contracts.DispatchAsOfHeader) != cut.String():
		return fmt.Sprintf("its %s header is %q, want the cut %s", contracts.DispatchAsOfHeader, want.Header.Get(contracts.DispatchAsOfHeader), cut)
	}
	return ""
}
