package onesource_test

import (
	"maps"
	"math"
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
		{"another plan that takes three times as much, and little of the whole", with(map[string]sends{"2": {1, 20, 2, 0, 0, "Seq Scan"}}), true, []string{"2: it runs another plan, and its calls of one request take over a tenth more together"}},
		{"the disk and the locks made it longer", with(map[string]sends{"1": {1, 100, 510, 300, 200, "Limit"}}), true, nil},
		{"one statement becomes twenty small ones that take as much", map[string]sends{"2": before["2"], "3": {20, 5, 0.5, 0, 0, "Index Scan"}}, true,
			[]string{"1: only the original build sends it", "3: only the head sends it"}},
		{"one statement becomes twenty small ones that take double", map[string]sends{"2": before["2"], "3": {20, 10, 1, 0, 0, "Index Scan"}}, false,
			[]string{"1: only the original build sends it", "3: only the head sends it"}},
		{"the same statement twenty times in place of once", with(map[string]sends{"2": {20, 10, 1, 0, 0, "Index Scan"}}), false, []string{"2: one request sends it more often"}},
	} {
		got := onesource.JudgeRuns(threeRuns(900, before), threeRuns(900, c.after), nil)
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
		got := onesource.JudgeRuns(c.original, c.head, nil)[0]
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
			hours[i].Numbers = []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: 900, Requests: 100000}}
			hours[i].Every[own] = onesource.Statement{Use: onesource.Use{Calls: 100000, ExecMs: 1000000, Pages: 10000000}}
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
		got := onesource.JudgeRuns(c.original, c.head, nil)[0]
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
		if got := onesource.JudgeRuns(threeRuns(900, before), threeRuns(900, map[string]sends{"1": c.after}), nil)[0]; got.Pass != c.pass {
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

func TestACounterThatBeganAgainGivesNothingAndIsNamed(t *testing.T) {
	t.Parallel()
	of := func(id string, since int64, calls, pages float64) onesource.Entry {
		return onesource.Entry{ID: id, Of: "the server", Since: since, Use: onesource.Use{Calls: calls, Pages: pages}}
	}
	other := onesource.Entry{ID: "went on", Of: "the program", Since: 5, Use: onesource.Use{Calls: 1, Pages: 2}}
	another := onesource.Entry{ID: "fewer since", Of: "the program", Since: 5, Use: onesource.Use{Calls: 3, Pages: 6}}
	got, forgot := onesource.Gained(
		[]onesource.Entry{of("went on", 1, 10, 100), of("fewer since", 1, 10, 1000), of("more since", 1, 10, 1000), of("did not run", 1, 10, 100), of("is gone", 1, 10, 100)},
		[]onesource.Entry{of("went on", 1, 13, 160), other, another, of("fewer since", 2, 4, 40), of("more since", 2, 11, 100), of("did not run", 1, 10, 100), of("is new", 2, 2, 2)})
	if want := map[string]onesource.Use{"went on": {Calls: 4, Pages: 62}, "is new": {Calls: 2, Pages: 2}}; !maps.Equal(got, want) {
		t.Errorf("the statements gained %+v; want %+v", got, want)
	}
	if want := []string{"fewer since", "is gone", "more since"}; !slices.Equal(forgot, want) {
		t.Errorf("the database forgot %q; want %q", forgot, want)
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
		if known := withCost(head, onesource.Cost{Pages: 5, WorkMs: 0.5}); !strings.Contains(name, "more") && !onesource.JudgeRuns(threeRuns(900, before), known, nil)[0].Pass {
			t.Errorf("%s: what the statement takes alone does not count", name)
		}
		if got := onesource.JudgeRuns(threeRuns(900, before), head, nil)[0]; got.Pass || got.Open != c.open || !strings.Contains(string(got.By), c.by) {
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
		{"a route with over a tenth is not sent, and no statement takes more", map[string]int64{"GET /issue": 80, "GET /events": 9, "GET /socket": 11}, before, false, true, []string{"issues, read", "every statement of the database"}},
		{"a route with over a tenth is not sent, and a statement of another family takes more", map[string]int64{"GET /issue": 80, "GET /events": 9, "GET /socket": 11},
			map[string]float64{"issue of GET /issue": 10, "events of GET /events": 100, "another": 50}, false, true, []string{"issues, read", "every statement of the database"}},
		{"no route is sent", map[string]int64{"GET /socket": 11}, before, false, true, []string{"every statement of the database"}},
	} {
		got := onesource.JudgeRuns(familyRuns(c.asked, before), familyRuns(c.asked, c.after), nil)[0]
		var of []string
		for _, r := range got.Requests {
			of = append(of, string(r.Of))
		}
		if got.Pass != c.pass || got.Open != c.open || !slices.Equal(of, c.of) {
			t.Errorf("%s: %+v; want pass %v, open %v, by %q", c.name, got, c.pass, c.open, c.of)
		}
	}
}

func TestARouteThatAPersonHasConfirmedCountsForItsPartOfTheFamily(t *testing.T) {
	t.Parallel()
	const place, other = "dispatch://ACME-1/comment/0197c5a4-1111-7abc-8def-0123456789ab", "the program cannot send nine tenths of its requests alone"
	asked := map[string]int64{"GET /issue": 70, "GET /events": 10, "GET /socket": 12, "GET /tail": 8}
	before := map[string]float64{"issue of GET /issue": 10, "events of GET /events": 100}
	dearer := map[string]float64{"issue of GET /issue": 20, "events of GET /events": 100}
	for _, c := range []struct {
		name      string
		confirmed []string
		after     map[string]float64
		pass      bool
		open      bool
		by        string
		share     float64
		left      []string
	}{
		{"nobody has confirmed one", nil, before, false, true, other, 0.8, []string{"GET /socket", "GET /tail"}},
		{"the one with an eighth is confirmed", []string{"GET /socket"}, before, true, false, "one request take together", 0.92, []string{"GET /tail"}},
		{"the one with an eighth is confirmed, and the others take more", []string{"GET /socket"}, dearer, false, false, "one request take together", 0.92, []string{"GET /tail"}},
		{"the small one is confirmed, which is too little", []string{"GET /tail"}, before, false, true, other, 0.88, []string{"GET /socket"}},
		{"the whole family is confirmed", []string{"issues, read"}, before, true, false, "a person has confirmed", 0.8, []string{"GET /socket", "GET /tail"}},
		{"the whole family is confirmed, and what the program sends of it takes more", []string{"issues, read"}, dearer, false, true, other, 0.8, []string{"GET /socket", "GET /tail"}},
	} {
		confirmed := map[string]string{}
		for _, one := range c.confirmed {
			confirmed[one] = place
		}
		got := onesource.JudgeRuns(familyRuns(asked, before), familyRuns(asked, c.after), confirmed)[0]
		if got.Pass != c.pass || got.Open != c.open || !strings.Contains(string(got.By), c.by) || (got.Confirmed == place) != strings.Contains(c.by, "confirmed") {
			t.Errorf("%s: %+v; want pass %v, a person %v, by %q", c.name, got, c.pass, c.open, c.by)
		}
		if one := got.Requests[0]; math.Abs(one.Share-c.share) > 1e-9 || !slices.Equal(one.LeftOut, c.left) || len(one.LeftOut)+len(one.Confirmed) != 2 {
			t.Errorf("%s: it stands for %v, without %q, and %q are confirmed; want %v without %q", c.name, one.Share, one.LeftOut, one.Confirmed, c.share, c.left)
		}
	}
	loose := func(value float64) []onesource.Hour {
		hours := familyRuns(asked, before)
		for i := range hours {
			hours[i].Numbers, hours[i].Ungated = nil, []onesource.Ungated{{Name: number, Subject: "issues, read", Limit: 300, Value: &value}}
		}
		return hours
	}
	all := map[string]string{"issues, read": place, "GET /socket": place}
	if got := onesource.JudgeRuns(loose(200), loose(400), all)[0]; got.Pass || !got.Open || got.Confirmed != "" || !strings.Contains(string(got.By), "the head is over it where the original build is not") {
		t.Errorf("only the head is over the limit, and a confirmation closes it: %+v", got)
	}
}

func TestWhatAnotherFamilySendsOnlyWithTheHeadIsSharedForBothBuilds(t *testing.T) {
	t.Parallel()
	of := func(another bool) []onesource.Hour {
		hours := familyRuns(map[string]int64{"GET /issue": 1000}, map[string]float64{"issue of GET /issue": 10})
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
		got := onesource.JudgeRuns(c.original, c.head, nil)[0]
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
	got := onesource.JudgeRuns(before, after, nil)[0]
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
	if got := onesource.JudgeRuns(hours, hours, nil)[0]; !got.Pass || len(got.Requests) != 1 || got.Requests[0].PagesHead != 20 || got.Requests[0].Share != 1 {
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
		got := onesource.JudgeRuns(of(10, 5), of(c.own, c.each), nil)[0]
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
		{"a statement of a thousandth of the whole takes double", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 2, 0.2, 0, 0, "Limit"}, "3": {2, 10, 1, 0, 0, "Limit"}}, false, []string{"2"}},
		{"one call takes more, and it comes less often", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "3": {1, 15, 1, 0, 0, "Limit"}}, true, []string{"3"}},
		{"a statement takes as much by another plan", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Seq Scan"}, "3": {2, 10, 1, 0, 0, "Limit"}}, true, []string{"2"}},
		{"only the head sends a small one", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "3": {2, 10, 1, 0, 0, "Limit"}, "4": {1, 1, 0.1, 0, 0, "Limit"}}, false, []string{"4"}},
		{"two new ones take as much as the one that went", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "4": {1, 10, 1, 0, 0, "Limit"}, "5": {1, 10, 1, 0, 0, "Limit"}}, true, []string{"3", "4", "5"}},
		{"two new ones take more than the one that went", 1000, map[string]sends{"1": {1, 1000, 100, 0, 0, "Limit"}, "2": {1, 1, 0.1, 0, 0, "Limit"}, "4": {1, 10, 1, 0, 0, "Limit"}, "5": {1, 14, 1, 0, 0, "Limit"}}, false, []string{"3", "4", "5"}},
	} {
		got := onesource.JudgeRuns(of(1000, before), of(c.sent, c.after), nil)[0]
		var named []string
		for _, pair := range got.Requests[0].Differ {
			named = append(named, pair.ID)
		}
		if got.Pass || !got.Open || got.Requests[0].Pass != c.pass || !slices.Equal(named, c.named) {
			t.Errorf("%s: %+v; want that a person decides, pass %v for the whole database, and the names %q", c.name, got, c.pass, c.named)
		}
	}
}

func TestTheSumsOfEachHourCountAndNotTheMedianOfEachStatement(t *testing.T) {
	t.Parallel()
	before := map[string]sends{"1": {1, 10, 10, 0, 0, "Limit"}, "2": {1, 10, 10, 0, 0, "Limit"}, "3": {1, 10, 10, 0, 0, "Limit"}}
	longer := func(often map[int][]string) []onesource.Hour {
		hours := threeRuns(900, before)
		for i, ids := range often {
			hours[i].Every = maps.Clone(hours[i].Every)
			for _, id := range ids {
				one := hours[i].Every[id]
				one.Use.ExecMs *= 2
				hours[i].Every[id] = one
			}
		}
		return hours
	}
	original, head := longer(map[int][]string{1: {"1", "2", "3"}}), longer(map[int][]string{0: {"1"}, 1: {"2"}, 2: {"3"}})
	got := onesource.JudgeRuns(original, head, nil)[0]
	if request := got.Requests[0]; got.Pass || got.Open || request.WorkOriginalMs != 30 || request.WorkHeadMs != 40 || request.PagesHead != 30 {
		t.Errorf("one hour of the original build takes 60 ms and two take 30, and each hour of the head takes 40, each time by another statement: %+v; want a failure by 30 and 40 ms", got)
	}
}

func TestAStatementThatNotEachHourCountedStandsInWithTheOthersAndIsNamed(t *testing.T) {
	t.Parallel()
	before := map[string]sends{"1": {1, 100, 10, 0, 0, "Limit"}, "2": {1, 100, 10, 0, 0, "Limit"}}
	head := threeRuns(900, before)
	for i := range head {
		head[i].Every = maps.Clone(head[i].Every)
	}
	delete(head[1].Every, "2")
	head[2].Forgot = []string{"2"}
	named := func(got onesource.Verdict) (string, int) {
		if len(got.Requests[0].Differ) != 1 {
			return "", 0
		}
		pair := got.Requests[0].Differ[0]
		return pair.ID + ": " + string(pair.Why), pair.Head.Hours
	}
	got := onesource.JudgeRuns(threeRuns(900, before), head, nil)[0]
	if why, hours := named(got); !got.Pass || got.Requests[0].PagesHead != 200 || why != "2: not each hour counted it" || hours != 1 {
		t.Errorf("one hour of three counted the statement: %+v; want 200 pages and its name with one hour", got)
	}
	delete(head[0].Every, "2")
	alone := withAlone(head, map[string]onesource.Cost{"2": {Pages: 300, WorkMs: 30}})
	if why, hours := named(onesource.JudgeRuns(threeRuns(900, before), alone, nil)[0]); why != "2: one call of it takes over a tenth more" || hours != 0 {
		t.Errorf("no hour counted it, and alone it takes 300 pages: named %q with %d hours", why, hours)
	}
}

func withAlone(hours []onesource.Hour, alone map[string]onesource.Cost) []onesource.Hour {
	hours = slices.Clone(hours)
	for i, hour := range hours {
		taken := hour.Requests[subject]
		taken.Alone = alone
		hours[i].Requests = map[string]onesource.Taken{subject: taken}
	}
	return hours
}

func TestCheapCallsOfAnUnknownSenderHideNoDearOne(t *testing.T) {
	t.Parallel()
	of := func(alone, others float64) []onesource.Hour {
		hour := onesource.Hour{
			Numbers: []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: 900, Requests: 1000}}, Sent: 100000,
			Every:    map[string]onesource.Statement{"1": {Use: onesource.Use{Calls: 1000 + others, ExecMs: 1000 + others, Pages: others*3 + 1000*alone}}},
			Requests: map[string]onesource.Taken{subject: {Calls: map[string]float64{"1": 1}, Alone: map[string]onesource.Cost{"1": {Pages: 2 * alone, WorkMs: 1}}}},
		}
		return []onesource.Hour{hour, hour, hour}
	}
	for _, c := range []struct {
		name          string
		alone, others float64
		pass          bool
		pages         float64
		before        float64
	}{
		{"a background pass sends the same statement 99 times as often, for 3 pages", 40, 99000, false, 80, 99000},
		{"it does so with the later build alone", 40, 99000, false, 80, 0},
		{"it does so with the original build alone", 20, 0, true, 40, 99000},
		{"the same, and the request takes as much as before", 20, 99000, true, 40, 99000},
		{"nobody else sends it, so what it takes under the load counts", 22, 0, true, 22, 0},
		{"a tenth more calls than the known requests explain", 22, 100, true, (100*3 + 22000) / 1100.0, 100},
		{"a tenth fewer calls than the known requests explain", 21, -90, true, (-90*3 + 21000) / 910.0, -90},
		{"over a tenth fewer calls than the known requests explain", 22, -100, true, 44, -100},
	} {
		before := of(20, c.before)
		got := onesource.JudgeRuns(before, of(c.alone, c.others), nil)[0]
		if got.Pass != c.pass || got.Requests[0].PagesHead != c.pages {
			t.Errorf("%s: %+v; want pass %v with %v pages", c.name, got, c.pass, c.pages)
		}
	}
}

func TestAStatementThatTheSumsLeaveOutIsNamedAndADearerOneIsForAPerson(t *testing.T) {
	t.Parallel()
	of := func(aside map[string]onesource.Sends) []onesource.Hour {
		hours := threeRuns(900, map[string]sends{"1": {1, 100, 10, 0, 0, "Limit"}})
		for i := range hours {
			taken := hours[i].Requests[subject]
			taken.Aside = aside
			hours[i].Requests = map[string]onesource.Taken{subject: taken}
		}
		return hours
	}
	before := map[string]onesource.Sends{"7": {Calls: 2, Pages: 50, WorkMs: 5}}
	for _, c := range []struct {
		name  string
		after map[string]onesource.Sends
		pass  bool
		named []string
	}{
		{"it takes as much", before, true, []string{"7: "}},
		{"it comes more often, and each call takes as much", map[string]onesource.Sends{"7": {Calls: 3, Pages: 50, WorkMs: 5}}, false, []string{"7: its calls of one request take over a tenth more together"}},
		{"it takes longer", map[string]onesource.Sends{"7": {Calls: 2, Pages: 50, WorkMs: 6}}, false, []string{"7: its calls of one request take over a tenth more together"}},
		{"only the head sends one more", map[string]onesource.Sends{"7": before["7"], "8": {Calls: 1, Pages: 1, WorkMs: 0.1}}, false, []string{"7: ", "8: only the head sends it"}},
		{"the head no longer sends it", nil, true, []string{"7: only the original build sends it"}},
	} {
		got := onesource.JudgeRuns(of(before), of(c.after), nil)[0]
		var named []string
		for _, pair := range got.Requests[0].Aside {
			named = append(named, pair.ID+": "+string(pair.Why))
		}
		if got.Pass != c.pass || got.Open == c.pass || !slices.Equal(named, c.named) || got.Requests[0].PagesHead != 100 {
			t.Errorf("%s: %+v; want pass %v, or a person, with %q", c.name, got, c.pass, c.named)
		}
	}
}

func ungatedRuns(asked map[string]int64, value *float64, costs map[string]float64) []onesource.Hour {
	why := onesource.Word("the hour held no request of it")
	if value != nil {
		why = "a part of the load that stands in for another service can have made it"
	}
	hours := familyRuns(asked, costs)
	for i := range hours {
		hours[i].Numbers = nil
		hours[i].Ungated = []onesource.Ungated{{Name: number, Subject: "issues, read", Limit: 300, Value: value, Why: why}}
		for name, taken := range hours[i].Requests {
			taken.Alone = map[string]onesource.Cost{name: {Pages: costs[name], WorkMs: costs[name]}}
			for list, cost := range costs {
				if of, _, _ := strings.Cut(list, " of "); of == name {
					taken.Alone[name] = onesource.Cost{Pages: cost, WorkMs: cost}
				}
			}
			hours[i].Requests[name] = taken
		}
	}
	return hours
}

func TestANumberThatNoHourHoldsToItsLimitIsJudgedByTheRequestAlone(t *testing.T) {
	t.Parallel()
	const alone, nobody, over = "take together where it runs alone", "cannot send nine tenths of its requests alone", "the head is over it where the original build is not"
	nobodyAsked, one := map[string]int64{"GET /issue": 0, "GET /events": 0}, map[string]int64{"GET /issue": 0}
	under, above := 200.0, 900.0
	for _, c := range []struct {
		name          string
		asked         map[string]int64
		before, after *float64
		was, is       map[string]float64
		pass, open    bool
		by            string
		left          int
	}{
		{"no request came, and alone it takes as much", one, nil, nil, map[string]float64{"issue of GET /issue": 10}, map[string]float64{"issue of GET /issue": 11}, true, false, alone, 0},
		{"no request came, and alone it takes over a tenth more, but under 5 ms", one, nil, nil, map[string]float64{"issue of GET /issue": 10}, map[string]float64{"issue of GET /issue": 12}, true, false, alone, 0},
		{"no request came, and alone it takes over a tenth and over 5 ms more", one, nil, nil, map[string]float64{"issue of GET /issue": 10}, map[string]float64{"issue of GET /issue": 16}, false, false, alone, 0},
		{"a stand-in can have made it, and alone it takes over a tenth more", map[string]int64{"GET /issue": 9}, &above, &above, map[string]float64{"issue of GET /issue": 10}, map[string]float64{"issue of GET /issue": 12}, false, false, alone, 0},
		{"no request came, and the program sends one of its two routes", nobodyAsked, nil, nil, map[string]float64{"issue of GET /issue": 10}, map[string]float64{"issue of GET /issue": 10}, false, true, nobody, 1},
		{"no request came, and the program sends none", one, nil, nil, nil, nil, false, true, nobody, 0},
		{"a stand-in can have made it, and alone it takes as much", map[string]int64{"GET /issue": 9}, &above, &above, map[string]float64{"issue of GET /issue": 10}, map[string]float64{"issue of GET /issue": 10}, true, false, alone, 0},
		{"the same, and only the head is over the limit", map[string]int64{"GET /issue": 9}, &under, &above, map[string]float64{"issue of GET /issue": 10}, map[string]float64{"issue of GET /issue": 10}, false, true, over, 0},
	} {
		got := onesource.JudgeRuns(ungatedRuns(c.asked, c.before, c.was), ungatedRuns(c.asked, c.after, c.is), nil)
		if len(got) != 1 || got[0].Pass != c.pass || got[0].Open != c.open || !strings.Contains(string(got[0].By), c.by) || got[0].Why == "" {
			t.Errorf("%s: %+v; want pass %v, a person %v, by %q", c.name, got, c.pass, c.open, c.by)
			continue
		}
		if left := 0; len(got[0].Requests) > 0 {
			if left = len(got[0].Requests[0].LeftOut); left != c.left {
				t.Errorf("%s: it names %d routes that it leaves out; want %d", c.name, left, c.left)
			}
		}
	}
	for why, pass := range map[onesource.Word]bool{"the load leaves out every route of it": true, "the judge gives it no limit": false} {
		original, head := ungatedRuns(one, nil, map[string]float64{"issue of GET /issue": 10}), ungatedRuns(one, nil, map[string]float64{"issue of GET /issue": 12})
		for i := range head {
			original[i].Ungated[0].Why, head[i].Ungated[0].Why = why, why
		}
		if got := onesource.JudgeRuns(original, head, nil); len(got) != 1 || got[0].Pass != pass || got[0].Requests[0].Alone != pass {
			t.Errorf("%s, and alone it takes 2 ms more: %+v; want pass %v", why, got, pass)
		}
	}
	for pages, pass := range map[float64]bool{109: true, 111: false, 9: true, 1: true} {
		costs := map[string]float64{"issue of GET /issue": 1}
		original, head := ungatedRuns(one, nil, costs), ungatedRuns(one, nil, costs)
		for i := range head {
			was, is := original[i].Requests["issue"], head[i].Requests["issue"]
			was.Alone, is.Alone = map[string]onesource.Cost{"issue": {Pages: 100, WorkMs: 1}}, map[string]onesource.Cost{"issue": {Pages: pages, WorkMs: 1.2}}
			if pages < 10 {
				was.Alone["issue"] = onesource.Cost{Pages: 1, WorkMs: 1}
			}
			original[i].Requests["issue"], head[i].Requests["issue"] = was, is
		}
		got := onesource.JudgeRuns(original, head, nil)
		more := pages == 111 || pages == 9
		if len(got) != 1 || got[0].Pass != pass || got[0].Open || !got[0].Requests[0].Alone || !got[0].Requests[0].Longer || got[0].Requests[0].MorePages != more {
			t.Errorf("with %v pages: %+v; want pass %v, the mark that it takes over a tenth longer, and the mark of over a tenth more pages %v", pages, got, pass, more)
		}
	}
	original, head := ungatedRuns(one, nil, nil), ungatedRuns(one, nil, nil)
	head[1].Ungated, head[1].Numbers = nil, []onesource.Number{{Name: number, Subject: "issues, read", Limit: 300, Value: 1}}
	if got := onesource.JudgeRuns(original, head, nil); len(got) != 1 || got[0].Pass || !got[0].Open {
		t.Errorf("one hour holds it to its limit and five do not: %+v; want one verdict that a person gives", got)
	}
}

func TestARequestThatSendsTheDatabaseNothingIsForAPerson(t *testing.T) {
	t.Parallel()
	silent := func(value float64) []onesource.Hour {
		hours := familyRuns(map[string]int64{"GET /login": 1000}, map[string]float64{"login of GET /login": 1})
		for i := range hours {
			hours[i].Numbers = []onesource.Number{{Name: number, Subject: "issues, read", Limit: 300, Value: value}}
			hours[i].Requests = maps.Clone(hours[i].Requests)
			hours[i].Requests["login"] = onesource.Taken{Route: hours[i].Requests["login"].Route, Calls: map[string]float64{}}
			hours[i].Every = map[string]onesource.Statement{"9": {Use: onesource.Use{Calls: 1000, ExecMs: value, Pages: value}}}
		}
		return hours
	}
	if got := onesource.JudgeRuns(silent(900), silent(1200), nil)[0]; got.Pass || !got.Open || len(got.Requests) != 1 || got.Requests[0].Of != "every statement of the database" {
		t.Errorf("%+v; want that a person decides by every statement", got)
	}
}

func TestARequestTakesEachStatementAsOftenAsItSendsIt(t *testing.T) {
	t.Parallel()
	pages, work := onesource.TakenTogether(onesource.Taken{Calls: map[string]float64{"1": 3, "2": 1}, Alone: map[string]onesource.Cost{"1": {Pages: 20, WorkMs: 5}, "2": {Pages: 4, WorkMs: 1}}})
	if pages != 64 || work != 16 {
		t.Errorf("three calls of one statement and one of another take %v pages and %v ms; want 64 and 16", pages, work)
	}
}
