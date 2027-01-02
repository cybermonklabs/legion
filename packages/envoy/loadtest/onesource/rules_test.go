package onesource_test

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

const (
	number  = "inbox p95"
	subject = "inbox"
)

func hoursOf(values ...float64) []onesource.Hour {
	var out []onesource.Hour
	for _, value := range values {
		out = append(out, onesource.Hour{
			Numbers:  []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: value, Requests: 1000}},
			Every:    map[string]onesource.Statement{"1": {Use: onesource.Use{Calls: 100, ExecMs: 1000, Pages: 10000}, Plans: []string{"Limit"}}},
			Requests: map[string]onesource.Taken{subject: {Calls: map[string]float64{"1": 1}}},
			Fixed:    &[2]float64{100, 100},
		})
	}
	return out
}

func TestTheMedianOfTheThreeRunsIsHeldAgainstTheLimit(t *testing.T) {
	t.Parallel()
	broken := onesource.Hour{Numbers: hoursOf(1)[0].Numbers, Broken: "the load ended early"}
	kept := hoursOf(200, 200, 200)
	for _, c := range []struct {
		name           string
		original, head []onesource.Hour
		pass           bool
		by             string
	}{
		{"the median is the limit", kept, hoursOf(300, 900, 1), true, "the median of the three runs against its limit"},
		{"the median is over it", kept, hoursOf(300.1, 900, 1), false, "the median of the three runs against its limit"},
		{"a run of the head broke off", kept, append(hoursOf(1, 1), broken), false, "not each of the three runs"},
		{"the head ran two times", kept, hoursOf(1, 1), false, "not each of the three runs"},
		{"the head keeps it, and a run of the original build broke off", append(hoursOf(1, 1), broken), hoursOf(1, 1, 1), true, "the median of the three runs against its limit"},
		{"the head misses it, and a run of the original build broke off", append(hoursOf(900, 900), broken), hoursOf(900, 900, 900), false, "not each of the three runs"},
		{"both builds miss it, and a request takes the same", hoursOf(301, 301, 1), hoursOf(900, 900, 900), true, "what the statements of one request take together"},
	} {
		got := onesource.JudgeRuns(c.original, c.head, nil)
		if len(got) != 1 || got[0].Pass != c.pass || got[0].Open || !strings.Contains(string(got[0].By), c.by) {
			t.Errorf("%s: %+v; want pass %v by %q", c.name, got, c.pass, c.by)
		}
	}
}

func TestAShareOfErrorsThatBothBuildsMissIsForAPersonWithTheKindsOfErrors(t *testing.T) {
	t.Parallel()
	of := func(share float64) []onesource.Hour {
		one := onesource.Hour{Failures: map[string]int64{"5xx": int64(share * 10000)}, Errors: []onesource.Number{{Name: "the share of answers 5xx of every route", Limit: 0.001, Value: share}}}
		return []onesource.Hour{one, one, one}
	}
	for _, c := range []struct {
		original, head float64
		pass, open     bool
	}{{0.0005, 0.001, true, false}, {0.0005, 0.0011, false, false}, {0.002, 0.001, true, false}, {0.002, 0.002, false, true}, {0.002, 0.003, false, true}} {
		got := onesource.JudgeErrors(of(c.original), of(c.head))
		if len(got) != 1 || got[0].Pass != c.pass || got[0].Open != c.open {
			t.Errorf("%v with the original build and %v with the head: %+v; want pass %v, a person %v", c.original, c.head, got, c.pass, c.open)
			continue
		}
		if c.open && (got[0].Before["5xx"] != 60 || got[0].Failures["5xx"] != int64(3*c.head*10000)) {
			t.Errorf("the errors of both builds are %v and %v", got[0].Before, got[0].Failures)
		}
	}
	if got := onesource.JudgeErrors(of(0), of(0)[:2]); len(got) != 1 || got[0].Pass {
		t.Errorf("a run without a share of errors: %+v", got)
	}
	broken := of(0)
	broken[1].Broken = "the load ended early"
	if got := onesource.JudgeErrors(of(0), broken); len(got) != 1 || got[0].Pass {
		t.Errorf("a broken run gives its share of errors: %+v", got)
	}
}

func TestStoredHoursAreNoPassWithoutANumberAndKeepTheirOwnLimits(t *testing.T) {
	t.Parallel()
	log := onesource.NewLog(io.Discard, time.Now)
	status := func(original, head []onesource.Hour, noLimits bool) onesource.Status {
		var unmet onesource.Unmet
		if err := onesource.JudgeStored(log, original, head, noLimits); err != nil && !errors.As(err, &unmet) {
			t.Fatal(err)
		}
		return onesource.Status(unmet.Status)
	}
	wrong := hoursOf(200, 200, 200)
	for i := range wrong {
		wrong[i].Errors = []onesource.Number{{Name: "the share of answers 5xx of every route", Limit: 0.001, Value: 0.01}}
	}
	fine, faster := hoursOf(200, 200, 200), hoursOf(200, 200, 200)
	for i := range fine {
		fine[i].Errors = []onesource.Number{{Name: "the share of answers 5xx of every route", Limit: 0.001}}
		faster[i].Errors, faster[i].Fixed = fine[i].Errors, &[2]float64{50, 50}
	}
	for name, c := range map[string]struct {
		original, head []onesource.Hour
		want           onesource.Status
	}{
		"each number keeps its limit":                {fine, fine, 0},
		"the head gives more errors":                 {fine, wrong, onesource.PartFailed},
		"no hour has a number":                       {make([]onesource.Hour, 3), make([]onesource.Hour, 3), onesource.NotJudged},
		"the head has two hours":                     {fine, fine[:2], onesource.NotJudged},
		"the head ran on a faster machine":           {fine, faster, onesource.NotJudged},
		"the original build has two hours":           {fine[:2], fine, onesource.NotJudged},
		"the original has two, and the head is over": {hoursOf(200, 200), hoursOf(900, 900, 900), onesource.NotJudged},
	} {
		if got := status(c.original, c.head, false); got != c.want {
			t.Errorf("%s: the status %d; want %d", name, got, c.want)
		}
	}
	limit := fine[0].Numbers[0].Limit
	if status(fine, fine, true); limit == 0 || fine[0].Numbers[0].Limit != limit {
		t.Errorf("after a judging without limits the stored hour has the limit %v; want %v", fine[0].Numbers[0].Limit, limit)
	}
}

func TestAnotherPlanCountsByWhatItReadsWithOneSetOfStatistics(t *testing.T) {
	t.Parallel()
	item := func(index string, seven, eight float64) []onesource.Item {
		one := onesource.Item{Subject: "a write", Item: "#1", Write: true, Runs: 30, Pages: 400, Median: 10, Takes: &onesource.Taken{}, Sets: map[int]onesource.Item{}}
		of := func(index string) onesource.Plan {
			return onesource.Plan{Node: onesource.Node{Kind: "Index Scan", Index: index}}
		}
		for n := range 3 {
			one.Sets[n+1] = onesource.Item{Runs: 10, Pages: 400, Median: 10, Takes: &onesource.Taken{}}
		}
		set := onesource.Item{Runs: 10, Pages: seven + eight, Median: 10, Plans: map[string]onesource.Plan{"7": of("by_one")},
			Takes: &onesource.Taken{Calls: map[string]float64{"7": 1, "8": 1}, Alone: map[string]onesource.Cost{"7": {Pages: seven}, "8": {Pages: eight}}}}
		if index != "" {
			set.Plans["8"] = of(index)
		}
		one.Sets[2] = set
		return []onesource.Item{one}
	}
	for _, c := range []struct {
		name          string
		before, after []onesource.Item
		why           onesource.Word
	}{
		{"another plan reads two pages more, and the same plan the rest", item("by_one", 380, 20), item("by_other", 460, 22), onesource.OfOneSet},
		{"another plan reads over the limit, and the same plan a little more", item("by_one", 380, 20), item("by_other", 410, 62), onesource.OfOnePlan},
		{"nobody sees the plan that reads two pages more, and the same plan the rest", item("", 380, 20), item("", 460, 22), onesource.OfOneSet},
		{"nobody sees the plan that reads over the limit", item("", 380, 20), item("", 380, 62), onesource.OfUnseen},
	} {
		found := onesource.Compare(c.before, c.after)
		all := map[onesource.Word][]onesource.Loss{onesource.OfOnePlan: found.Losses, onesource.OfUnseen: found.Open, onesource.OfOneSet: found.Once}[c.why]
		if len(all) != 1 || len(found.Losses)+len(found.Open)+len(found.Once) != 1 || all[0].Why != c.why || all[0].Set != 2 {
			t.Errorf("%s: it fails by %+v, is open by %+v and is over the limit once by %+v; want %q with set 2", c.name, found.Losses, found.Open, found.Once, c.why)
		}
	}
}

func TestAnItemThatReadsMoreWithOneSetOfStatisticsIsALoss(t *testing.T) {
	t.Parallel()
	item := func(write bool, pages ...float64) []onesource.Item {
		one := onesource.Item{Subject: "an agent's answers", Item: "#1", Write: write, Runs: 30, Pages: onesource.Median(pages), Median: 10, Sets: map[int]onesource.Item{}}
		for i, each := range pages {
			set := onesource.Item{Runs: 10, Pages: each, Median: 10}
			if write {
				set.Takes = &onesource.Taken{Calls: map[string]float64{"7": 2}, Alone: map[string]onesource.Cost{"7": {Pages: each / 2, WorkMs: 5}},
					Within: map[string]onesource.Inner{"8": {Pages: each / 2, Said: "select notes"}, "9": {Pages: each, Said: "select people"}, "10": {Pages: each / 100}}}
			} else {
				set.Plans = map[string]onesource.Plan{"7": {Node: onesource.Node{Kind: "Index Scan", Index: fmt.Sprintf("by_%d", int(each)), Hit: each}}}
			}
			one.Sets[i+1] = set
		}
		if write {
			one.Takes = &onesource.Taken{Calls: map[string]float64{"7": 2}, Alone: map[string]onesource.Cost{"7": {Pages: one.Pages / 2, WorkMs: 5}}}
		}
		return []onesource.Item{one}
	}
	without := func(items []onesource.Item) []onesource.Item { items[0].Sets = nil; return items }
	by := func(index string, items []onesource.Item) []onesource.Item {
		for n, set := range items[0].Sets {
			set.Plans = map[string]onesource.Plan{"7": {Node: onesource.Node{Kind: "Index Scan", Index: index}}}
			items[0].Sets[n] = set
		}
		return items
	}
	for _, c := range []struct {
		name          string
		before, after []onesource.Item
		set           int
		was, is       float64
		why           onesource.Word
	}{
		{"both builds read the same with each set", item(false, 1000, 3000, 1000), item(false, 1000, 3000, 1000), 0, 0, 0, ""},
		{"one set of three is dearer, and the middle of all is not", item(false, 1000, 1000, 1000), item(false, 1000, 1000, 3000), 3, 1000, 3000, ""},
		{"the middle of all is dearer, and no set is", item(false, 1000, 1000, 3000), item(false, 1000, 1050, 3000), 0, 0, 0, ""},
		{"two sets are dearer, and the larger difference counts", item(false, 1000, 100, 1000), item(false, 1200, 600, 1000), 2, 100, 600, ""},
		{"two sets are dearer, and the first has the larger difference", item(false, 100, 1000, 1000), item(false, 600, 1200, 1000), 1, 100, 600, ""},
		{"a tenth more with a set", item(false, 1000, 1000, 1000), item(false, 1000, 1100, 1000), 0, 0, 0, ""},
		{"ten pages more with a set", item(false, 20, 20, 20), item(false, 20, 30, 20), 0, 0, 0, ""},
		{"a write is dearer with one set, by another plan", by("by_one", item(true, 400, 400, 400)), by("by_other", item(true, 400, 480, 400)), 2, 400, 480, onesource.OfOnePlan},
		{"a write is dearer with one set, by the same plan", by("by_one", item(true, 400, 400, 400)), by("by_one", item(true, 400, 480, 400)), 2, 400, 480, onesource.OfOneSet},
		{"a write is dearer with one set, and nobody sees its plan", item(true, 400, 400, 400), item(true, 400, 480, 400), 2, 400, 480, onesource.OfUnseen},
		{"only the later build has sets", without(item(false, 1000, 1000, 1000)), item(false, 1000, 1000, 3000), 0, 0, 0, ""},
		{"only the later build has sets, and it reads more", without(item(false, 1000, 1000, 1000)), item(false, 3000, 1000, 3000), -1, 1000, 3000, ""},
	} {
		found := onesource.Compare(c.before, c.after)
		if c.set == 0 {
			if len(found.Losses)+len(found.Open)+len(found.Once)+len(found.Longer)+len(found.LeftOut) != 0 || found.Compared != 1 {
				t.Errorf("%s: part 3 names %+v", c.name, found)
			}
			continue
		}
		losses := found.Losses
		switch c.why {
		case onesource.OfOneSet:
			losses = found.Once
		case onesource.OfUnseen:
			losses = found.Open
		}
		if len(losses) != 1 || len(found.Losses)+len(found.Once)+len(found.Open) != 1 || losses[0].Why != cmp.Or(c.why, losses[0].Why) || losses[0].Set != max(0, c.set) || losses[0].Before != c.was || losses[0].After != c.is {
			t.Errorf("%s: it fails by %+v, is open by %+v and is over the limit once by %+v; want set %d with %v and %v pages", c.name, found.Losses, found.Open, found.Once, c.set, c.was, c.is)
			continue
		}
		if most := losses[0].Most; c.set > 0 && (most.ID != "7" || !c.before[0].Write && (most.PlanBefore != fmt.Sprintf("Index Scan by_%d", int(c.was)) || most.PlanAfter != fmt.Sprintf("Index Scan by_%d", int(c.is)))) {
			t.Errorf("%s: the statement that grew the most is %+v", c.name, most)
		}
		var within []onesource.Deeper
		if c.before[0].Write {
			within = []onesource.Deeper{{ID: "9", Said: "select people", Before: c.was, After: c.is}, {ID: "8", Said: "select notes", Before: c.was / 2, After: c.is / 2}}
		}
		if got := losses[0].Within; !slices.Equal(got, within) {
			t.Errorf("%s: within its statements %+v read more; want %+v", c.name, got, within)
		}
	}
}

func TestPartThreeNamesAnItemThatIsClearlyDearer(t *testing.T) {
	t.Parallel()
	item := func(subject, id string, pages, median float64) onesource.Item {
		return onesource.Item{Subject: subject, Item: id, Runs: 30, Pages: pages, Median: median}
	}
	before := []onesource.Item{
		item("a tenth and ten pages", "1", 100, 20), item("over both", "2", 101, 20), item("nine pages of twenty", "3", 20, 20),
		item("a tenth of the time", "4", 10, 100), item("over both times", "5", 10, 60), item("4 ms of 10", "6", 10, 10), item("gone", "7", 10, 10), item("changed", "8", 10, 10),
		item("fifty pages of a thousand", "9", 1000, 20), item("9 ms of 100", "10", 10, 100),
	}
	changed := item("changed", "8", 1000, 1000)
	changed.Rows = 1
	after := []onesource.Item{
		item("a tenth and ten pages", "1", 110, 20), item("over both", "2", 111.2, 20), item("nine pages of twenty", "3", 29, 20),
		item("a tenth of the time", "4", 10, 110), item("over both times", "5", 10, 66.1), item("4 ms of 10", "6", 10, 14), changed,
		item("fifty pages of a thousand", "9", 1050, 20), item("9 ms of 100", "10", 10, 109), item("new", "11", 1, 1),
	}
	found := onesource.Compare(before, after)
	left, compared := found.LeftOut, found.Compared
	var named []string
	for _, loss := range found.Losses {
		named = append(named, loss.Subject)
	}
	if want := []string{"over both", "over both times", "gone", "new"}; !slices.Equal(named, want) || compared != 10 {
		t.Errorf("part 3 names %q of %d items; want %q of 10", named, compared, want)
	}
	if len(left) != 1 || left[0].Subject != "changed" {
		t.Errorf("part 3 leaves out %+v; want the one item whose rows changed", left)
	}
}

func TestAPassOverAnotherNumberOfAnswersIsLeftOutAndALossNamesItsStatement(t *testing.T) {
	t.Parallel()
	plan := func(pages float64) onesource.Plan { return onesource.Plan{Node: onesource.Node{Hit: pages}} }
	takes := func(one, two float64) *onesource.Taken {
		return &onesource.Taken{Calls: map[string]float64{"1": 1, "-2": 3}, Alone: map[string]onesource.Cost{"1": {Pages: one}, "-2": {Pages: two}}}
	}
	before := []onesource.Item{
		{Subject: "a pass", Item: "all", Runs: 30, Rows: 5, Pages: 100}, {Subject: "a write", Item: "#1", Runs: 30, Pages: 130, Takes: takes(100, 10), Plans: map[string]onesource.Plan{"1": plan(1)}},
		{Subject: "a list", Item: "#1", Runs: 30, Pages: 30, Plans: map[string]onesource.Plan{"7": plan(10), "8": plan(20)}},
	}
	after := []onesource.Item{
		{Subject: "a pass", Item: "all", Runs: 30, Rows: 50, Pages: 900}, {Subject: "a write", Item: "#1", Runs: 30, Pages: 200, Takes: takes(110, 30), Plans: map[string]onesource.Plan{"1": plan(900)}},
		{Subject: "a list", Item: "#1", Runs: 30, Pages: 80, Plans: map[string]onesource.Plan{"8": plan(20), "9": plan(60)}},
	}
	found := onesource.Compare(before, after)
	losses := found.Losses
	if found.Compared != 2 || len(found.LeftOut) != 1 || found.LeftOut[0].Subject != "a pass" || len(losses) != 2 {
		t.Fatalf("%+v; want the write and the list, and the pass left out", found)
	}
	if want := (onesource.Grown{ID: "-2", Why: "one call of it takes over a tenth more", Before: 30, After: 90}); losses[0].Most != want {
		t.Errorf("of the write %+v grew the most; want %+v", losses[0].Most, want)
	}
	if want := (onesource.Grown{ID: "9", Why: "only the head sends it", After: 60}); losses[1].Most != want {
		t.Errorf("of the list %+v grew the most; want %+v", losses[1].Most, want)
	}
	if losses = onesource.Compare(before, after[1:]).Losses; len(losses) != 3 {
		t.Errorf("a pass that one build did not measure is no loss: %+v", losses)
	}
}

func TestAStatementThatCountsForAWriteInOnePassCountsInBoth(t *testing.T) {
	t.Parallel()
	item := func(calls map[string]float64, aside map[string]onesource.Sends) []onesource.Item {
		alone := map[string]onesource.Cost{}
		for id := range calls {
			alone[id] = onesource.Cost{Pages: 50, WorkMs: 20}
		}
		return []onesource.Item{{Subject: "a write", Item: "#1", Write: true, Runs: 30, Takes: &onesource.Taken{Calls: calls, Alone: alone, Aside: aside}}}
	}
	planned := func(items []onesource.Item) []onesource.Item {
		items[0].Plans = map[string]onesource.Plan{"search": {}}
		return items
	}
	both, one := map[string]float64{"own": 1, "search": 2}, map[string]float64{"own": 1}
	aside := map[string]onesource.Sends{"search": {Calls: 2, Pages: 50, WorkMs: 20}, "a pass of the server": {Calls: 9, Pages: 900, WorkMs: 900}}
	for _, c := range []struct {
		name          string
		before, after []onesource.Item
		losses        int
		pages, median float64
	}{
		{"both count it", item(both, nil), item(both, nil), 0, 150, 60},
		{"the earlier pass sent it beside its answer", item(one, aside), item(both, nil), 0, 150, 60},
		{"the later pass sent it beside its answer", item(both, nil), item(one, aside), 0, 150, 60},
		{"the earlier pass did not send it", item(one, nil), item(both, nil), 1, 50, 20},
		{"the later pass sends it more often", item(one, map[string]onesource.Sends{"search": {Calls: 1, Pages: 50, WorkMs: 20}}), planned(item(both, nil)), 1, 100, 40},
		{"no pass counts what both send beside it", item(one, aside), item(one, nil), 0, 50, 20},
	} {
		found := onesource.Compare(c.before, c.after)
		if len(found.Losses) != c.losses || len(c.before[0].Takes.Calls) > 2 {
			t.Errorf("%s: part 3 names %+v", c.name, found.Losses)
		}
		for _, loss := range found.Losses {
			because := map[float64]onesource.Word{50: "only the head sends it", 100: "one request sends it more often"}[c.pages]
			if loss.Before != c.pages || loss.MedianBefore != c.median || loss.Most.ID != "search" || loss.Most.Why != because {
				t.Errorf("%s: the loss is %+v; want %v pages and %v ms before", c.name, loss, c.pages, c.median)
			}
		}
	}
	if left := item(one, aside)[0].Takes; len(left.Calls) != 1 {
		t.Errorf("the record of a pass changes with a comparison: %+v", left)
	}
}

func TestAnItemIsComparedOnlyWhereBothBuildsDidTheSame(t *testing.T) {
	t.Parallel()
	same := onesource.Item{Subject: "a list", Item: "#1", Runs: 30, Rows: 7, Pages: 100, Median: 5, Planned: 1}
	for want, change := range map[string]func(*onesource.Item){
		"": func(i *onesource.Item) { i.Runs, i.More = 60, 30 },
		"the two builds return another number of rows for it":                                    func(i *onesource.Item) { i.Rows = 8 },
		"the two builds ran it another number of times":                                          func(i *onesource.Item) { i.Runs, i.More = 59, 30 },
		"one of the two builds writes where the other one reads, and nobody measured that write": func(i *onesource.Item) { i.Planned = 0 },
	} {
		later := same
		change(&later)
		for _, pair := range [][2]onesource.Item{{same, later}, {later, same}} {
			found := onesource.Compare(pair[:1], pair[1:])
			losses, left, compared := found.Losses, found.LeftOut, found.Compared
			if want == "" && (compared != 1 || len(left) != 0) || want != "" && (compared != 0 || len(left) != 1 || string(left[0].Why) != want) || len(losses) != 0 {
				t.Errorf("%+v against %+v: %d compared, left out %+v, losses %+v; want %q", pair[0], pair[1], compared, left, losses, want)
			}
		}
	}
}

func TestAListHasClearlyFewerRowsOverATenthFewerOnTheSameItems(t *testing.T) {
	t.Parallel()
	item := func(subject, id string, rows int64) onesource.Item {
		return onesource.Item{Subject: subject, Item: id, Rows: rows}
	}
	first := []onesource.Item{item("answers", "a", 60), item("answers", "b", 40), item("inbox", "a", 100), item("comments", "a", 100), item("threads", "a", 7)}
	second := []onesource.Item{item("answers", "a", 50), item("answers", "b", 39), item("inbox", "a", 90), item("comments", "a", 100), item("comments", "z", 5), item("threads", "b", 7)}
	if got, want := onesource.Fewer(first, second), []string{"answers", "threads"}; !slices.Equal(got, want) {
		t.Errorf("clearly fewer rows: %q; want %q", got, want)
	}
	if got, want := onesource.Fewer(nil, second), []string{"answers", "comments", "inbox", "threads"}; !slices.Equal(got, want) {
		t.Errorf("with no first half: %q; want every list, %q", got, want)
	}
}

func TestTheMedianIsTheMiddleOfTheValues(t *testing.T) {
	t.Parallel()
	for want, values := range map[float64][]float64{2: {3, 1, 2}, 2.5: {4, 1, 2, 3}, 0: nil} {
		if got := onesource.Median(values); got != want {
			t.Errorf("the median of %v is %v; want %v", values, got, want)
		}
	}
}

func TestAFamilyThatNoHourMeasuredFails(t *testing.T) {
	t.Parallel()
	const never = "p95 of the routes of shares, read"
	lacking := func() []onesource.Hour {
		hours := hoursOf(200, 200, 200)
		for i := range hours {
			hours[i].Unread = []string{never}
		}
		return hours
	}
	for name, got := range map[string][]onesource.Verdict{
		"both builds lack it": onesource.JudgeRuns(lacking(), lacking(), nil), "the original build lacks it": onesource.JudgeRuns(lacking(), hoursOf(1, 1, 1), nil), "the head lacks it": onesource.JudgeRuns(hoursOf(1, 1, 1), lacking(), nil),
	} {
		if len(got) != 2 || got[0].Number != never || got[0].Pass || got[0].By != "no run measured it" || !got[1].Pass {
			t.Errorf("%s: %+v; want one failure, by the family that nobody measured", name, got)
		}
	}
	once := lacking()
	once[1].Numbers = append(once[1].Numbers, onesource.Number{Name: never, Limit: 300, Value: 1})
	if got := onesource.JudgeRuns(lacking(), once, nil); len(got) != 2 || got[1].Number != never || got[1].Pass || got[1].By == "no run measured it" {
		t.Errorf("a family that one of the head's runs measured: %+v; want a failure by the two others", got)
	}
}
