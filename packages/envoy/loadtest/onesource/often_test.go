package onesource_test

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func aWriteIn(pages []float64, sets bool, sent []int, each float64, aside bool) []onesource.Item {
	const runs = 10
	one := onesource.Item{Subject: "a write", Item: "#1", Write: true, Runs: runs * len(pages), More: runs * (len(pages) - 3), Pages: onesource.Median(pages), Median: 1}
	sum := 0.0
	for _, each := range pages {
		sum += each
	}
	often := map[string]onesource.Often{"1": {Runs: one.Runs, Of: one.Runs, Calls: 1, Each: sum / float64(len(pages)), Pages: pages}}
	all := 0
	var seldom []float64
	for _, n := range sent {
		all += n
		seldom = append(seldom, each*float64(n)/runs)
	}
	if all > 0 {
		often["2"] = onesource.Often{Runs: all, Of: one.Runs, Calls: float64(all) / float64(one.Runs), Each: each, Pages: seldom, Aside: aside}
	}
	one.Takes = &onesource.Taken{Calls: map[string]float64{"1": 1}, Alone: map[string]onesource.Cost{"1": {Pages: one.Pages}}, Often: often}
	for i, each := range pages {
		set := i%3 + 1
		one.Rounds = append(one.Rounds, onesource.Round{Runs: runs, Pages: each, Set: set})
		if !sets {
			one.Rounds[i].Set = 0
			continue
		}
		if one.Sets == nil {
			one.Sets = map[int]onesource.Item{}
		}
		var with []float64
		for n := i % 3; n < len(pages); n += 3 {
			with = append(with, pages[n])
		}
		pages := onesource.Median(with)
		one.Sets[set] = onesource.Item{Runs: runs * len(with), Pages: pages, Plans: map[string]onesource.Plan{"1": {Node: onesource.Node{Kind: "Index Scan", Index: "by_id"}}}, Takes: &onesource.Taken{Calls: map[string]float64{"1": 1}, Alone: map[string]onesource.Cost{"1": {Pages: pages}}}}
	}
	return []onesource.Item{one}
}

func TestNoItemPassesWhileItReadsOverTheLimit(t *testing.T) {
	t.Parallel()
	item := aWriteIn
	plain := func(pages ...float64) []onesource.Item { return item(pages, true, nil, 0, false) }
	flat := []float64{200, 200, 200, 200, 200, 200}
	seldom := func(aside bool, sent ...int) []onesource.Item { return item(flat, true, sent, 1000, aside) }
	for _, c := range []struct {
		name          string
		before, after []onesource.Item
		found         string
		why           onesource.Word
		set           int
		unsteady      string
	}{
		{"both read the same", plain(200, 210, 205, 202, 208, 206), plain(204, 201, 209, 205, 207, 203), "", "", 0, ""},
		{"a reopened comment of two equal builds", plain(256, 282, 239, 265, 285, 285), plain(296, 242, 298, 288, 286, 265), "once", onesource.OfOneSet, 1, ""},
		{"a stopped run of two equal builds, whose one round is dear", plain(52, 53, 56, 67, 55, 56), plain(61, 61, 240, 66, 68, 64), "open", onesource.NotTold, 3, ""},
		{"each round reads one page more than the limit allows", plain(100, 100, 100, 100, 100, 100), plain(111, 111, 111, 111, 111, 111), "fails", onesource.MorePages, 1, ""},
		{"each round reads more", plain(261, 266, 264, 265, 265, 265), plain(325, 325, 327, 318, 318, 320), "fails", onesource.MorePages, 3, ""},
		{"each of three first rounds reads less than each of six", plain(5, 5, 5), plain(73, 84, 93, 102, 109, 115), "fails", onesource.MorePages, 3, ""},
		{"five of six rounds are dear, and one is not", plain(100, 100, 100), plain(900, 900, 900, 900, 900, 100), "open", onesource.NotTold, 1, ""},
		{"four of six rounds are dear, with each set once", plain(100, 100, 100, 100, 100, 100), plain(900, 900, 900, 900, 100, 100), "open", onesource.NotTold, 1, ""},
		{"a dear plan comes in four of six later rounds and in two of six earlier ones", plain(900, 100, 900, 100, 100, 100), plain(100, 900, 100, 900, 900, 900), "open", onesource.NotTold, 2, ""},
		{"two of six rounds are dear, with two sets", plain(100, 100, 100, 100, 100, 100), plain(900, 900, 100, 100, 100, 100), "open", onesource.NotTold, 1, ""},
		{"one plan is dear with one set of statistics alone", plain(100, 100, 100, 100, 100, 100), plain(100, 100, 900, 100, 100, 900), "fails", onesource.OnAverage, 3, ""},
		{"a dear plan comes in some rounds of both", plain(16000, 500, 6300, 3150, 3300, 19800), plain(3200, 3400, 6100, 3250, 19400, 19100), "open", onesource.NotTold, 2, ""},
		{"an item that had no more rounds is over the limit by its runs", plain(256, 282, 239), plain(296, 242, 298), "fails", onesource.MorePages, 3, ""},
		{"twelve rounds of each build decide, and the middle of all is over the limit", plain(900, 100, 900, 100, 100, 100, 900, 100, 900, 100, 100, 100), plain(100, 900, 100, 900, 900, 900, 100, 900, 100, 900, 900, 900), "fails", onesource.MorePages, 2, ""},
		{"twelve rounds of each build decide, and all are within the limit", plain(256, 282, 239, 265, 285, 285, 256, 282, 239, 265, 285, 285), plain(296, 242, 298, 288, 286, 265, 256, 282, 268, 265, 285, 285), "", "", 0, ""},
		{"without kept statistics the rounds tell it too", item([]float64{100, 101, 102, 100, 101, 102}, false, nil, 0, false), item([]float64{120, 121, 122, 120, 121, 122}, false, nil, 0, false), "fails", onesource.MorePages, 0, ""},
		{"a statement comes in every fourth request of both", seldom(false, 3, 2, 3, 2, 3, 2), seldom(false, 2, 3, 2, 3, 2, 3), "", "", 0, "2 15/60 15/60 false true"},
		{"a statement comes a little more often", seldom(false, 3, 2, 3, 2, 3, 2), seldom(false, 3, 1, 5, 2, 4, 3), "open", onesource.NotTold, 0, "2 15/60 18/60 false true"},
		{"a statement comes twice as often", seldom(false, 3, 2, 3, 2, 3, 2), seldom(false, 5, 5, 5, 5, 5, 5), "fails", onesource.OnAverage, 0, "2 15/60 30/60 true true"},
		{"a statement comes half as often", seldom(false, 5, 5, 5, 5, 5, 5), seldom(false, 3, 2, 3, 2, 3, 2), "", "", 0, "2 30/60 15/60 false true"},
		{"only the later build sends it", plain(flat...), seldom(false, 2, 1, 2, 1, 2, 1), "fails", onesource.OnAverage, 0, "2 0/60 9/60 true true"},
		{"what the server sends aside comes twice as often", seldom(true, 3, 2, 3, 2, 3, 2), seldom(true, 5, 5, 5, 5, 5, 5), "", "", 0, "2 15/60 30/60 true false"},
		{"what the server sends aside comes twice as often beside an item that nobody judges", item([]float64{100, 100, 100, 100, 100, 100}, true, []int{3, 2, 3, 2, 3, 2}, 1000, true), item([]float64{900, 900, 100, 100, 100, 100}, true, []int{5, 5, 5, 5, 5, 5}, 1000, true), "open", onesource.NotTold, 1, "2 15/60 30/60 true false"},
		{"what one build sends aside is as frequent where the other one needs it", seldom(true, 5, 5, 5, 5, 5, 5), seldom(false, 5, 5, 5, 5, 5, 5), "", "", 0, "2 30/60 30/60 false true"},
		{"a statement comes twice as often, and only in every other round", seldom(false, 3, 2, 3, 2, 3, 2), seldom(false, 10, 0, 10, 0, 10, 0), "fails", onesource.OnAverage, 0, "2 15/60 30/60 true true"},
		{"what one build sends aside counts where the other one needs it", seldom(true, 3, 2, 3, 2, 3, 2), seldom(false, 5, 5, 5, 5, 5, 5), "fails", onesource.OnAverage, 0, "2 15/60 30/60 true true"},
	} {
		found := onesource.Compare(c.before, c.after)
		all := map[string][]onesource.Loss{"fails": found.Losses, "open": found.Open, "once": found.Once}
		if len(found.Losses)+len(found.Open)+len(found.Once) != len(all[c.found]) || (c.found != "") != (len(all[c.found]) == 1) || found.Compared != 1 {
			t.Errorf("%s: it fails by %+v, is open by %+v and is over the limit once by %+v; want %q", c.name, found.Losses, found.Open, found.Once, c.found)
			continue
		}
		if c.found != "" {
			if one := all[c.found][0]; one.Why != c.why || one.Set != c.set || one.After <= one.Before {
				t.Errorf("%s: %q with set %d, %v and %v pages", c.name, one.Why, one.Set, one.Before, one.After)
			} else if c.why == onesource.OnAverage && c.unsteady != "" && one.Most.ID != "2" {
				t.Errorf("%s: the statement that grew the most is %+v", c.name, one.Most)
			}
		}
		var unsteady []string
		for _, one := range found.Sometimes {
			unsteady = append(unsteady, fmt.Sprintf("%s %d/%d %d/%d %v %v", one.ID, one.Before.Runs, one.Before.Of, one.After.Runs, one.After.Of, one.More, one.Counts))
		}
		if want := slices.DeleteFunc([]string{c.unsteady}, func(one string) bool { return one == "" }); !slices.Equal(unsteady, want) {
			t.Errorf("%s: the statements of some requests are %q; want %q", c.name, unsteady, want)
		}
	}
}

func TestAQuestionAloneFindsOnlyThoseOfItsOwnPass(t *testing.T) {
	t.Parallel()
	shop := shopOn(t, &board{})
	all := onesource.Writes()
	question := all[slices.IndexFunc(all, func(write onesource.Write) bool { return write.Name == "a question by an agent" })]
	words := func(shop *onesource.Shop) map[string]int {
		calls, err := question.Make(t.Context(), shop, 4)
		if err != nil {
			t.Fatal(err)
		}
		asked := map[string]int{}
		for _, call := range calls {
			body, ok := call.Body.(map[string]any)
			if !ok {
				t.Fatalf("the question is %+v", call)
			}
			asked[fmt.Sprint(body["question"])]++
		}
		return asked
	}
	seen := map[string]int{}
	for range 3 {
		asked := words(shop.Newcomer())
		if len(asked) != 1 {
			t.Errorf("one pass asks with the words %v; want the same words each time", asked)
		}
		for text := range asked {
			for _, word := range strings.Fields(text) {
				seen[word]++
			}
		}
	}
	if len(seen) < 6 {
		t.Errorf("three passes share words: %v", seen)
	}
}

func TestAnItemThatTheRoundsDoNotJudgeIsNoPass(t *testing.T) {
	t.Parallel()
	w := newWorld()
	flat := []float64{200, 200, 200, 200, 200, 200}
	w.more = aWriteIn(flat, true, []int{3, 2, 3, 2, 3, 2}, 1000, false)
	w.later = map[onesource.Build][]onesource.Item{onesource.Deletes: aWriteIn(flat, true, []int{3, 1, 5, 2, 4, 3}, 1000, false)}
	out := w.passes(t, usual())
	result := w.result()
	if len(result.Losses) != 0 || len(result.Open) != 1 || len(result.Sometimes) != 1 || result.PartThreePassed || result.Exit != onesource.NotJudged {
		t.Fatalf("part 3 passed: %v with status %d, with the losses %+v, the open items %+v and the statements %+v; want status %d that names one of each but of the losses", result.PartThreePassed, result.Exit, result.Losses, result.Open, result.Sometimes, onesource.NotJudged)
	}
	if open := result.Open[0]; open.Subject != "a write" || open.Before != 450 || open.After != 500 || len(open.RoundsAfter) != 6 {
		t.Errorf("the open item is %+v", open)
	}
	for _, want := range []string{
		`"what":"part 3 does not judge an item, which has to run alone in at least 12 rounds of each build","subject":"a write","item":"#1"`,
		`"what":"a statement that not every request sends","subject":"a write","item":"#1","statement":"2","in_requests_before":15,"of_before":60,"in_requests_after":18,"of_after":60,"calls_before":0.25,"calls_after":0.3,"pages_each_before":1000,"pages_each_after":1000,"more_than_chance":false,"counts":true`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the log lacks %s", want)
		}
	}
}

func TestAStatementOfSomeRequestsCountsAsOftenAsTheServerSendsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bench, server := opened(t, 0)
	if err := onesource.Named(ctx, bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	if err := onesource.ListenWhile(bench, func() error { return server.tick(ctx) }); err != nil {
		t.Fatal(err)
	}
	bench.Runs = 12
	mustExec(t, bench.DB, `create sequence rows_of_light`)
	mustExec(t, bench.DB, `create constraint trigger reads_sometimes after insert on light deferrable initially deferred for each row execute function read_all()`)
	every := func(n int) []onesource.Item {
		mustExec(t, bench.DB, `drop trigger reads_sometimes on light`)
		mustExec(t, bench.DB, fmt.Sprintf(`create constraint trigger reads_sometimes after insert on light deferrable initially deferred for each row when (nextval('rows_of_light') %% %d = 0) execute function read_all()`, n))
		return written(t, bench, &onesource.Shop{}, rowFor("light"))
	}
	before, after := every(6), every(3)
	found := onesource.Compare(before, after)
	if len(found.Losses) != 1 || found.Losses[0].Why != onesource.OnAverage || len(found.Sometimes) != 1 {
		t.Fatalf("the losses are %+v and the statements of some requests %+v", found.Losses, found.Sometimes)
	}
	one := found.Sometimes[0]
	var text string
	if err := bench.DB.QueryRow(ctx, `select min(query) from pg_stat_statements where queryid = $1`, one.ID).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if one.Before.Runs != 2 || one.Before.Of != 12 || one.After.Runs != 4 || one.After.Of != 12 || one.Before.Calls != 2.0/12 || one.After.Calls != 4.0/12 || !one.Counts || !strings.Contains(text, "from notes") {
		t.Errorf("the statement %q is %+v", text, one)
	}
	if loss := found.Losses[0]; loss.Most.ID != one.ID || loss.After-loss.Before < 50 {
		t.Errorf("the loss is %+v", loss)
	}
	sum := 0.0
	for _, pages := range one.After.Pages {
		sum += pages
	}
	if each := one.After.Each; len(one.After.Pages) != 3 || each < 300 || math.Abs(sum*4-each*4) > 1 {
		t.Errorf("the rounds read %v pages for one request, and one call %v", one.After.Pages, each)
	}
}
