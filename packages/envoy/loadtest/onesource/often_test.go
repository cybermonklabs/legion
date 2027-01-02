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

// aWriteIn is a write whose statement "1" comes in each request and reads pages in each round, and whose statement
// "2" comes in so many of the ten requests of each round.
func aWriteIn(pages []float64, sets bool, sent []int, each float64, aside bool) []onesource.Item {
	const runs = 10
	one := onesource.Item{Subject: "a write", Item: "#1", Write: true, Runs: runs * len(pages), More: runs * (len(pages) - 3), Pages: onesource.Median(pages), Median: 1}
	often := map[string]onesource.Often{"1": {Runs: one.Runs, Of: one.Runs, Calls: 1, Each: one.Pages, Pages: pages}}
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
		one.Sets[set] = onesource.Item{Runs: runs * len(with), Pages: pages, Takes: &onesource.Taken{Calls: map[string]float64{"1": 1}, Alone: map[string]onesource.Cost{"1": {Pages: pages}}}}
	}
	return []onesource.Item{one}
}

func TestTheRoundsTellAnItemThatReadsMoreFromChance(t *testing.T) {
	t.Parallel()
	item := aWriteIn
	plain := func(pages ...float64) []onesource.Item { return item(pages, true, nil, 0, false) }
	flat := []float64{200, 200, 200, 200, 200, 200}
	seldom := func(aside bool, sent ...int) []onesource.Item { return item(flat, true, sent, 1000, aside) }
	for _, c := range []struct {
		name          string
		before, after []onesource.Item
		losses        int
		why           onesource.Word
		set           int
		chances       int
		unsteady      string
	}{
		{"both read the same", plain(200, 210, 205, 202, 208, 206), plain(204, 201, 209, 205, 207, 203), 0, "", 0, 0, ""},
		{"a reopened comment of two equal builds", plain(256, 282, 239, 265, 285, 285), plain(296, 242, 298, 288, 286, 265), 0, "", 0, 1, ""},
		{"each round reads more", plain(261, 266, 264, 265, 265, 265), plain(325, 325, 327, 318, 318, 320), 1, onesource.MorePages, 3, 0, ""},
		{"each of three first rounds reads less than each of six", plain(5, 5, 5), plain(73, 84, 93, 102, 109, 115), 1, onesource.MorePages, 3, 0, ""},
		{"one plan is dear with one set of statistics alone", plain(100, 100, 100, 100, 100, 100), plain(100, 100, 900, 100, 100, 900), 1, onesource.MorePages, 3, 0, ""},
		{"a dear plan comes in some rounds of both", plain(16000, 500, 6300, 3150, 3300, 19800), plain(3200, 3400, 6100, 3250, 19400, 19100), 0, "", 0, 1, ""},
		{"a dear plan comes in some rounds of both, and by luck in both of one set", plain(900, 100, 900, 100, 100, 100), plain(100, 900, 100, 900, 900, 900), 0, "", 0, 1, ""},
		{"an item that had no more rounds is over the limit by its runs", plain(256, 282, 239), plain(296, 242, 298), 1, onesource.MorePages, 3, 0, ""},
		{"without kept statistics the rounds tell it too", item([]float64{100, 101, 102, 100, 101, 102}, false, nil, 0, false), item([]float64{120, 121, 122, 120, 121, 122}, false, nil, 0, false), 1, onesource.MorePages, 0, 0, ""},
		{"a statement comes in every fourth request of both", seldom(false, 3, 2, 3, 2, 3, 2), seldom(false, 2, 3, 2, 3, 2, 3), 0, "", 0, 0, "2 15/60 15/60 false true"},
		{"a statement comes a little more often", seldom(false, 3, 2, 3, 2, 3, 2), seldom(false, 3, 1, 5, 2, 4, 3), 0, "", 0, 1, "2 15/60 18/60 false true"},
		{"a statement comes twice as often", seldom(false, 3, 2, 3, 2, 3, 2), seldom(false, 5, 5, 5, 5, 5, 5), 1, onesource.OnAverage, 0, 0, "2 15/60 30/60 true true"},
		{"a statement comes half as often", seldom(false, 5, 5, 5, 5, 5, 5), seldom(false, 3, 2, 3, 2, 3, 2), 0, "", 0, 0, "2 30/60 15/60 false true"},
		{"only the later build sends it", plain(flat...), seldom(false, 2, 1, 2, 1, 2, 1), 1, onesource.OnAverage, 0, 0, "2 0/60 9/60 true true"},
		{"what the server sends aside comes twice as often", seldom(true, 3, 2, 3, 2, 3, 2), seldom(true, 5, 5, 5, 5, 5, 5), 0, "", 0, 0, "2 15/60 30/60 true false"},
		{"what one build sends aside counts where the other one needs it", seldom(true, 3, 2, 3, 2, 3, 2), seldom(false, 5, 5, 5, 5, 5, 5), 1, onesource.OnAverage, 0, 0, "2 15/60 30/60 true true"},
	} {
		found := onesource.Compare(c.before, c.after)
		if len(found.Losses) != c.losses || len(found.Chances) != c.chances || found.Compared != 1 {
			t.Errorf("%s: the losses are %+v, the chances %+v", c.name, found.Losses, found.Chances)
			continue
		}
		if c.losses == 1 && (found.Losses[0].Why != c.why || found.Losses[0].Set != c.set || found.Losses[0].After <= found.Losses[0].Before) {
			t.Errorf("%s: %q with set %d, %v and %v pages", c.name, found.Losses[0].Why, found.Losses[0].Set, found.Losses[0].Before, found.Losses[0].After)
		}
		if c.why == onesource.OnAverage && found.Losses[0].Most.ID != "2" {
			t.Errorf("%s: the statement that grew the most is %+v", c.name, found.Losses[0].Most)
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

func TestTheResultNamesWhatPassesByChanceAndEachStatementOfSomeRequests(t *testing.T) {
	t.Parallel()
	w := newWorld()
	flat := []float64{200, 200, 200, 200, 200, 200}
	w.more = aWriteIn(flat, true, []int{3, 2, 3, 2, 3, 2}, 1000, false)
	w.later = map[onesource.Build][]onesource.Item{onesource.Deletes: aWriteIn(flat, true, []int{3, 1, 5, 2, 4, 3}, 1000, false)}
	out := w.passes(t, usual())
	result := w.result()
	if len(result.Losses) != 0 || len(result.Chances) != 1 || len(result.Sometimes) != 1 || !result.PartThreePassed {
		t.Fatalf("part 3 passed: %v, with the losses %+v, the chances %+v and the statements %+v; want a pass that names one of each but of the losses", result.PartThreePassed, result.Losses, result.Chances, result.Sometimes)
	}
	if chance := result.Chances[0]; chance.Subject != "a write" || chance.Before != 450 || chance.After != 500 || len(chance.RoundsAfter) != 6 {
		t.Errorf("the chance is %+v", chance)
	}
	for _, want := range []string{
		`"what":"an item reads more by no more than its rounds differ, which decides nothing","subject":"a write","item":"#1"`,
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
