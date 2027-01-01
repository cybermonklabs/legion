package onesource_test

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

type sends struct {
	often, pages, exec, read, lock float64
	plan                           string
}

func threeRuns(value float64, statements map[string]sends) []onesource.Hour {
	hour := onesource.Hour{
		Numbers: []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: value}}, Every: map[string]onesource.Statement{},
		Requests: map[string]onesource.Taken{subject: {Calls: map[string]float64{}}},
	}
	for id, one := range statements {
		hour.Every[id] = onesource.Statement{Use: onesource.Use{Calls: 1000, ExecMs: 1000 * one.exec, ReadMs: 1000 * one.read, LockMs: 1000 * one.lock, Pages: 1000 * one.pages}, Plans: []string{one.plan}}
		hour.Requests[subject].Calls[id] = one.often
	}
	return []onesource.Hour{hour, hour, hour}
}

func TestTheStatementsOfOneRequestAreJudgedTogether(t *testing.T) {
	t.Parallel()
	before := map[string]sends{"1": {1, 100, 10, 0, 0, "Limit"}, "2": {1, 10, 1, 0, 0, "Index Scan"}}
	with := func(changes map[string]sends) map[string]sends {
		after := maps.Clone(before)
		maps.Copy(after, changes)
		return after
	}
	for _, c := range []struct {
		name  string
		after map[string]sends
		pass  bool
		named []string
	}{
		{"nothing changed", before, true, nil},
		{"a tenth more pages and time in all", with(map[string]sends{"1": {1, 111, 11.1, 0, 0, "Limit"}}), true, []string{"1: one call of it takes over a tenth more"}},
		{"more than a tenth more pages", with(map[string]sends{"1": {1, 111.1, 10, 0, 0, "Limit"}}), false, []string{"1: one call of it takes over a tenth more"}},
		{"more than a tenth more time", with(map[string]sends{"1": {1, 100, 11.2, 0, 0, "Limit"}}), false, []string{"1: one call of it takes over a tenth more"}},
		{"one statement three times as dear, and little of the whole", with(map[string]sends{"2": {1, 20, 2, 0, 0, "Index Scan"}}), true, []string{"2: one call of it takes over a tenth more"}},
		{"another plan that takes as much", with(map[string]sends{"1": {1, 100, 10, 0, 0, "Seq Scan"}}), true, []string{"1: it runs another plan"}},
		{"the disk and the locks made it longer", with(map[string]sends{"1": {1, 100, 510, 300, 200, "Limit"}}), true, nil},
		{"one statement becomes twenty small ones that take as much", map[string]sends{"2": before["2"], "3": {20, 5, 0.5, 0, 0, "Index Scan"}}, true,
			[]string{"1: only the original build sends it", "3: only the head sends it"}},
		{"one statement becomes twenty small ones that take double", map[string]sends{"2": before["2"], "3": {20, 10, 1, 0, 0, "Index Scan"}}, false,
			[]string{"1: only the original build sends it", "3: only the head sends it"}},
		{"the same statement twenty times in place of once", with(map[string]sends{"2": {20, 10, 1, 0, 0, "Index Scan"}}), false, []string{"2: one request sends it more often"}},
	} {
		got := onesource.JudgeRuns(threeRuns(900, before), threeRuns(900, c.after))
		if len(got) != 1 || len(got[0].Requests) != 1 || got[0].Pass != c.pass || got[0].Open {
			t.Errorf("%s: %+v; want pass %v", c.name, got, c.pass)
			continue
		}
		var named []string
		for _, pair := range got[0].Requests[0].Differ {
			named = append(named, pair.ID+": "+string(pair.Why))
		}
		if !slices.Equal(named, c.named) {
			t.Errorf("%s: it names %q; want %q", c.name, named, c.named)
		}
	}
}

func TestAStatementThatCountsForARequestOfOneBuildCountsForBoth(t *testing.T) {
	t.Parallel()
	const own, search = "the write's own", "the search beside it"
	of := func(counts bool, aside map[string]onesource.Sends) []onesource.Hour {
		hours := threeRuns(900, map[string]sends{own: {1, 100, 10, 0, 0, "Insert"}})
		for i := range hours {
			taken := onesource.Taken{Calls: map[string]float64{own: 1}, Alone: map[string]onesource.Cost{own: {Pages: 100, WorkMs: 10}}, Aside: aside}
			if counts {
				taken.Calls[search], taken.Alone[search] = 1, onesource.Cost{Pages: 50, WorkMs: 5}
			}
			hours[i].Requests = map[string]onesource.Taken{subject: taken}
		}
		return hours
	}
	beside := map[string]onesource.Sends{search: {Calls: 1, Pages: 50, WorkMs: 5}}
	for _, c := range []struct {
		name           string
		original, head []onesource.Hour
		pass           bool
		before, after  float64
	}{
		{"the original sends it beside its answer", of(false, beside), of(true, nil), true, 150, 150},
		{"the head sends it beside its answer", of(true, nil), of(false, beside), true, 150, 150},
		{"the original does not send it", of(false, nil), of(true, nil), false, 100, 150},
	} {
		got := onesource.JudgeRuns(c.original, c.head)[0]
		if got.Pass != c.pass || got.Requests[0].PagesOriginal != c.before || got.Requests[0].PagesHead != c.after {
			t.Errorf("%s: %+v; want pass %v with %v and %v pages", c.name, got, c.pass, c.before, c.after)
		}
		if len(c.original[2].Requests[subject].Calls)+len(c.head[2].Requests[subject].Calls) != 3 {
			t.Errorf("%s: the stored hours change with the judging", c.name)
		}
	}
}

func TestAStatementThatOthersSendTooCountsWithWhatItTakesAlone(t *testing.T) {
	t.Parallel()
	const own, shared = "the write's own", "the guard's"
	of := func(cost float64, taken onesource.Taken) []onesource.Hour {
		hours := threeRuns(900, map[string]sends{own: {1, 100, 10, 0, 0, "Insert"}})
		for i := range hours {
			hours[i].Every[shared] = onesource.Statement{Use: onesource.Use{Calls: 100000, ExecMs: 100000, Pages: 1000000}}
			taken.Calls = map[string]float64{own: 1, shared: 1}
			taken.Alone = map[string]onesource.Cost{own: {Pages: 5000, WorkMs: 500}, shared: {Pages: 10 * cost, WorkMs: cost}}
			hours[i].Requests = map[string]onesource.Taken{
				subject: taken, "a write of another family": {Route: onesource.Route{Family: "others"}, Calls: map[string]float64{"cheap": 1}},
			}
		}
		return hours
	}
	both := func(hours []onesource.Hour) []onesource.Hour {
		for i := range hours {
			hours[i].Requests["a write of another family"].Calls[shared] = 1
		}
		return hours
	}
	for _, c := range []struct {
		name           string
		original, head []onesource.Hour
		pass, alone    bool
		pages          float64
	}{
		{"one family sends it, so the cheap calls of the hour count", of(10, onesource.Taken{}), of(100, onesource.Taken{}), true, false, 110},
		{"two families send it, and it takes as much", both(of(10, onesource.Taken{})), both(of(10, onesource.Taken{})), true, true, 200},
		{"two families send it, and it takes more", both(of(10, onesource.Taken{})), both(of(13, onesource.Taken{})), false, true, 230},
		{"only with the head a second family sends it, and both builds count alike", of(10, onesource.Taken{}), both(of(10, onesource.Taken{})), true, true, 200},
		{"it is a commit", of(10, onesource.Taken{Commits: []string{shared}}), of(13, onesource.Taken{Commits: []string{shared}}), false, true, 230},
	} {
		got := onesource.JudgeRuns(c.original, c.head)[0]
		if got.Pass != c.pass || got.Requests[0].PagesHead != c.pages {
			t.Errorf("%s: %+v; want pass %v with %v pages", c.name, got, c.pass, c.pages)
		}
		for _, pair := range got.Requests[0].Differ {
			if pair.ID == shared && pair.Head.Alone != c.alone {
				t.Errorf("%s: the result says alone %v; want %v", c.name, pair.Head.Alone, c.alone)
			}
		}
	}
}

func TestTheReadsOfParallelWorkersDoNotHideWhatAStatementTakes(t *testing.T) {
	t.Parallel()
	before := map[string]sends{"1": {1, 100, 10, 0, 0, "Gather"}}
	for name, c := range map[string]struct {
		after sends
		pass  bool
	}{
		"each of two workers read for most of the time":       {sends{1, 100, 20, 30, 0, "Gather"}, false},
		"they read, and the statement is as short as before":  {sends{1, 100, 10, 30, 0, "Gather"}, true},
		"they read, and it waited for a lock for the rest":    {sends{1, 100, 20, 30, 10, "Gather"}, true},
		"one process read for most of the time":               {sends{1, 100, 20, 15, 0, "Gather"}, true},
		"the rounding makes a read longer than its statement": {sends{1, 100, 20, 20.1, 0, "Gather"}, true},
	} {
		if got := onesource.JudgeRuns(threeRuns(900, before), threeRuns(900, map[string]sends{"1": c.after}))[0]; got.Pass != c.pass {
			t.Errorf("%s: %+v; want pass %v", name, got, c.pass)
		}
	}
}

func TestSeveralItemsOfAListGiveOneRequest(t *testing.T) {
	t.Parallel()
	got := onesource.Together([]onesource.Taken{
		{RequestMs: 30, Calls: map[string]float64{"1": 1, "2": 3}, Alone: map[string]onesource.Cost{"1": {Pages: 10, WorkMs: 1}, "2": {Pages: 8, WorkMs: 2}}, Commits: []string{"c"}},
		{RequestMs: 10, Calls: map[string]float64{"2": 1}, Alone: map[string]onesource.Cost{"2": {Pages: 4, WorkMs: 6}}, Commits: []string{"c", "d"}},
	}, []float64{0.5, 0.5})
	want := onesource.Taken{RequestMs: 20, Calls: map[string]float64{"1": 0.5, "2": 2}, Alone: map[string]onesource.Cost{"1": {Pages: 10, WorkMs: 1}, "2": {Pages: 7, WorkMs: 3}}, Commits: []string{"c", "d"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the request is %+v; want %+v", got, want)
	}
	half := onesource.Together([]onesource.Taken{{Calls: map[string]float64{"1": 1}, Alone: map[string]onesource.Cost{"1": {Pages: 10, WorkMs: 1}}}, {Calls: map[string]float64{"1": 3}}}, []float64{1, 1})
	if cost := half.Alone["1"]; half.Calls["1"] != 4 || cost != (onesource.Cost{Pages: 10, WorkMs: 1}) {
		t.Errorf("calls of which nobody knows the cost count as free: one of %v costs %+v", half.Calls["1"], cost)
	}
}

func TestACounterThatBeganAgainCountsFromZero(t *testing.T) {
	t.Parallel()
	use := func(calls, pages float64) onesource.Use { return onesource.Use{Calls: calls, Pages: pages} }
	got := onesource.Gained(
		map[string]onesource.Use{"went on": use(10, 100), "began again": use(10, 100), "did not run": use(10, 100), "is gone": use(10, 100)},
		map[string]onesource.Use{"went on": use(13, 160), "began again": use(4, 40), "did not run": use(10, 100), "is new": use(2, 2)})
	if want := map[string]onesource.Use{"went on": use(3, 60), "began again": use(4, 40), "is new": use(2, 2)}; !maps.Equal(got, want) {
		t.Errorf("the statements gained %+v; want %+v", got, want)
	}
}

func TestAStatementThatNoHourCountedIsNotFree(t *testing.T) {
	t.Parallel()
	before := map[string]sends{"1": {1, 100, 10, 0, 0, "Limit"}}
	for name, c := range map[string]struct {
		pages float64
		open  bool
		by    string
	}{
		"the rest takes as much": {100, true, "nobody knows what each statement of the head's request takes"},
		"the rest takes more":    {200, false, "what the statements of one request take together"},
	} {
		head := threeRuns(900, map[string]sends{"1": {1, c.pages, 10, 0, 0, "Limit"}})
		for _, hour := range head {
			hour.Requests[subject].Calls["lost"] = 1
		}
		if known := withCost(head, onesource.Cost{Pages: 5, WorkMs: 0.5}); !strings.Contains(name, "more") && !onesource.JudgeRuns(threeRuns(900, before), known)[0].Pass {
			t.Errorf("%s: what the statement takes alone does not count", name)
		}
		if got := onesource.JudgeRuns(threeRuns(900, before), head)[0]; got.Pass || got.Open != c.open || !strings.Contains(string(got.By), c.by) {
			t.Errorf("%s: %+v; want no pass, for a person to decide: %v", name, got, c.open)
		}
	}
}

func withCost(hours []onesource.Hour, cost onesource.Cost) []onesource.Hour {
	hours = slices.Clone(hours)
	for i, hour := range hours {
		taken := hour.Requests[subject]
		taken.Alone = map[string]onesource.Cost{"lost": cost}
		hours[i].Requests = map[string]onesource.Taken{subject: taken}
	}
	return hours
}

func familyRuns(asked map[string]int64, costs map[string]float64) []onesource.Hour {
	hour := onesource.Hour{
		Numbers: []onesource.Number{{Name: number, Subject: "issues, read", Limit: 300, Value: 900}}, Every: map[string]onesource.Statement{}, Sent: 1000,
		Requests: map[string]onesource.Taken{"another list": {Route: onesource.Route{Name: "GET /other", Family: "asks, read"}, Calls: map[string]float64{"9": 1}}},
		Families: map[string]string{}, Asked: asked,
	}
	for route := range asked {
		hour.Families[route] = "issues, read"
	}
	for list, cost := range costs {
		name, route, _ := strings.Cut(list, " of ")
		if route != "" {
			hour.Requests[name] = onesource.Taken{Route: onesource.Route{Name: route, Family: "issues, read"}, Calls: map[string]float64{name: 1}}
		}
		hour.Every[name] = onesource.Statement{Use: onesource.Use{Calls: 1000, ExecMs: 1000 * cost, Pages: 1000 * cost}}
	}
	return []onesource.Hour{hour, hour, hour}
}

func TestAFamilyIsJudgedByTheRequestThatItsRoutesMakeTogether(t *testing.T) {
	t.Parallel()
	known := map[string]int64{"GET /issue": 90, "GET /events": 10}
	before := map[string]float64{"issue of GET /issue": 10, "events of GET /events": 100}
	for _, c := range []struct {
		name  string
		asked map[string]int64
		after map[string]float64
		pass  bool
		open  bool
		of    []string
	}{
		{"nothing changed", known, before, true, false, []string{"issues, read"}},
		{"the route with nine tenths of the requests takes a fifth more, which is a tenth of all", known, map[string]float64{"issue of GET /issue": 12, "events of GET /events": 100}, true, false, []string{"issues, read"}},
		{"the route with a tenth of the requests takes a fifth and some more", known, map[string]float64{"issue of GET /issue": 10, "events of GET /events": 125}, false, false, []string{"issues, read"}},
		{"a route with over a tenth is not sent, and no statement takes more", map[string]int64{"GET /issue": 80, "GET /events": 9, "GET /socket": 11}, before, true, false, []string{"issues, read", "every statement of the database"}},
		{"a route with over a tenth is not sent, and a statement of another family takes more", map[string]int64{"GET /issue": 80, "GET /events": 9, "GET /socket": 11},
			map[string]float64{"issue of GET /issue": 10, "events of GET /events": 100, "another": 50}, false, true, []string{"issues, read", "every statement of the database"}},
		{"no route is sent", map[string]int64{"GET /socket": 11}, before, true, false, []string{"every statement of the database"}},
	} {
		got := onesource.JudgeRuns(familyRuns(c.asked, before), familyRuns(c.asked, c.after))[0]
		var of []string
		for _, r := range got.Requests {
			of = append(of, string(r.Of))
		}
		if got.Pass != c.pass || got.Open != c.open || !slices.Equal(of, c.of) {
			t.Errorf("%s: %+v; want pass %v, open %v, by %q", c.name, got, c.pass, c.open, c.of)
		}
	}
}

func TestWhatAnotherFamilySendsOnlyWithTheHeadIsSharedForBothBuilds(t *testing.T) {
	t.Parallel()
	of := func(another bool) []onesource.Hour {
		hours := familyRuns(map[string]int64{"GET /issue": 100}, map[string]float64{"issue of GET /issue": 10})
		for i := range hours {
			list := hours[i].Requests["issue"]
			list.Alone = map[string]onesource.Cost{"issue": {Pages: 70, WorkMs: 70}}
			hours[i].Requests["issue"] = list
			if another {
				hours[i].Requests["another list"].Calls["issue"] = 1
			}
		}
		return hours
	}
	for name, c := range map[string]struct {
		original, head []onesource.Hour
		pages          float64
	}{
		"one family sends it":         {of(false), of(false), 10},
		"with the head a second does": {of(false), of(true), 70},
		"only before a second did":    {of(true), of(false), 70},
	} {
		got := onesource.JudgeRuns(c.original, c.head)[0]
		if !got.Pass || len(got.Requests) != 1 || got.Requests[0].PagesOriginal != c.pages || got.Requests[0].PagesHead != c.pages {
			t.Errorf("%s: %+v; want %v pages with both builds", name, got, c.pages)
		}
	}
}

func TestAListThatOnlyTheHeadHasSpeaksForNoPartOfItsFamily(t *testing.T) {
	t.Parallel()
	asked := map[string]int64{"GET /issue": 80, "GET /events": 20}
	before := familyRuns(asked, map[string]float64{"issue of GET /issue": 10})
	after := familyRuns(asked, map[string]float64{"issue of GET /issue": 10, "events of GET /events": 10})
	got := onesource.JudgeRuns(before, after)[0]
	if len(got.Requests) != 2 || got.Requests[0].Share != 0.8 || got.Requests[0].PagesHead != 8 || got.Requests[1].Of != "every statement of the database" {
		t.Errorf("%+v; want one request for 80 of 100 and then every statement", got)
	}
}

func TestListsOfOneRouteShareItsPartOfTheFamily(t *testing.T) {
	t.Parallel()
	hours := familyRuns(map[string]int64{"GET /issue": 100, "GET /other": 300}, map[string]float64{"small of GET /issue": 10, "large of GET /issue": 30})
	for i := range hours {
		hours[i].Families["GET /other"] = "asks, read"
	}
	if got := onesource.JudgeRuns(hours, hours)[0]; !got.Pass || len(got.Requests) != 1 || got.Requests[0].PagesHead != 20 || got.Requests[0].Share != 1 {
		t.Errorf("two lists of one route: %+v; want one request of 20 pages for the whole family", got)
	}
}

func TestARouteIsJudgedByItsOwnLists(t *testing.T) {
	t.Parallel()
	const route, mine, shared = "GET /issue", "the route's own", "the one that every route sends"
	of := func(own, each float64) []onesource.Hour {
		hour := onesource.Hour{
			Numbers: []onesource.Number{{Name: number, Subject: route, Limit: 300, Value: 900}}, Sent: 1000,
			Every: map[string]onesource.Statement{
				mine: {Use: onesource.Use{Calls: 1000, ExecMs: 1000 * own, Pages: 1000 * own}}, shared: {Use: onesource.Use{Calls: 9000, ExecMs: 9000, Pages: 9000}},
			},
			Families: map[string]string{route: "issues, read", "GET /events": "issues, read"}, Asked: map[string]int64{route: 10, "GET /events": 990},
			Requests: map[string]onesource.Taken{
				"small":  {Route: onesource.Route{Name: route, Family: "issues, read"}, Calls: map[string]float64{mine: 1, shared: 1}, Alone: map[string]onesource.Cost{shared: {Pages: each, WorkMs: each}}, RequestMs: 30},
				"large":  {Route: onesource.Route{Name: route, Family: "issues, read"}, Calls: map[string]float64{mine: 3, shared: 1}, Alone: map[string]onesource.Cost{shared: {Pages: each, WorkMs: each}}, RequestMs: 50},
				"events": {Route: onesource.Route{Name: "GET /events", Family: "issues, read"}, Calls: map[string]float64{shared: 1}},
			},
		}
		return []onesource.Hour{hour, hour, hour}
	}
	for _, c := range []struct {
		name      string
		own, each float64
		pass      bool
		pages     float64
	}{
		{"nothing changed", 10, 5, true, 25},
		{"its own statement takes more", 12, 5, false, 29},
		{"what every route sends takes more here, and the cheap calls of the others hide it in the hour", 10, 9, false, 29},
	} {
		got := onesource.JudgeRuns(of(10, 5), of(c.own, c.each))[0]
		if got.Pass != c.pass || got.Open || len(got.Requests) != 1 || got.Requests[0].PagesHead != c.pages || got.Requests[0].RequestHeadMs != 40 || got.Requests[0].RequestOriginalMs != 40 {
			t.Errorf("%s: %+v; want pass %v by one request of %v pages that takes 40 ms", c.name, got, c.pass, c.pages)
		}
	}
}

func TestEachStatementOfTheDatabaseSpeaksForARequestThatNobodyCanSend(t *testing.T) {
	t.Parallel()
	of := func(sent int64, statements map[string]sends) []onesource.Hour {
		hours := threeRuns(900, statements)
		for i := range hours {
			hours[i].Requests, hours[i].Sent = nil, sent
			for id, one := range statements {
				use := hours[i].Every[id]
				use.Use = onesource.Use{Calls: one.often * 1000, ExecMs: one.often * 1000 * one.exec, Pages: one.often * 1000 * one.pages}
				hours[i].Every[id] = use
			}
		}
		return hours
	}
	before := map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "3": {2, 10, 1, 0, 0, "Limit"}}
	for _, c := range []struct {
		name  string
		sent  int64
		after map[string]sends
		pass  bool
		named []string
	}{
		{"nothing changed", 1000, before, true, nil},
		{"the load sent twice as much", 2000, map[string]sends{"1": {2, 1000, 100, 0, 0, "Limit"}, "2": {2, 1, 0.1, 0, 0, "Limit"}, "3": {4, 10, 1, 0, 0, "Limit"}}, true, nil},
		{"a statement takes over a tenth more", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "3": {2, 13, 1, 0, 0, "Limit"}}, false, []string{"3"}},
		{"a statement comes over a tenth more often", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "3": {2.6, 10, 1, 0, 0, "Limit"}}, false, []string{"3"}},
		{"it comes a little more often, and each call takes a little more", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "3": {2.18, 10.9, 1, 0, 0, "Limit"}}, false, []string{"3"}},
		{"a trace takes double", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 2, 0.2, 0, 0, "Limit"}, "3": {2, 10, 1, 0, 0, "Limit"}}, true, nil},
		{"two new ones take as much as the one that went", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "4": {1, 10, 1, 0, 0, "Limit"}, "5": {1, 10, 1, 0, 0, "Limit"}}, true, []string{"3", "4", "5"}},
		{"two new ones take more than the one that went", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "4": {1, 10, 1, 0, 0, "Limit"}, "5": {1, 14, 1, 0, 0, "Limit"}}, false, []string{"3", "4", "5"}},
	} {
		got := onesource.JudgeRuns(of(1000, before), of(c.sent, c.after))[0]
		var named []string
		for _, pair := range got.Requests[0].Differ {
			named = append(named, pair.ID)
		}
		if got.Pass != c.pass || got.Open == c.pass || !slices.Equal(named, c.named) {
			t.Errorf("%s: %+v; want pass %v and the names %q", c.name, got, c.pass, c.named)
		}
	}
}
