package onesource_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestEachItemRunsInRoundsAndANamedOneInThreeMore(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 0)
	if err := onesource.Named(context.Background(), bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	bench.Runs = 30
	bench.Machine = &onesource.Machine{Takes: func(context.Context) float64 { return 7 }}
	three, six := "slow fine slow fine slow fine", "slow fine slow fine slow fine slow slow slow"
	for _, c := range []struct {
		name   string
		took   []float64
		was    float64
		either bool
		order  string
		median float64
		losses int
	}{
		{"nothing to hold it against", []float64{30, 30, 30}, 0, false, three, 30, 0},
		{"as fast as before", []float64{10, 10, 10}, 10, false, three, 10, 0},
		{"two slow rounds of six", []float64{10, 30, 30, 10, 10, 10}, 10, false, six, 10, 0},
		{"four slow rounds of six", []float64{10, 30, 30, 30, 30, 10}, 10, false, six, 30, 1},
		{"faster than before", []float64{10, 10, 10}, 30, false, three, 10, 0},
		{"faster than the same build before", []float64{10, 10, 10, 30, 30, 30}, 30, true, six, 20, 0},
	} {
		var order []string
		turn := func(name string, took []float64) *onesource.Turn {
			return onesource.NewTurn(name, onesource.OfReads, func(runs int) (float64, float64) {
				if runs != 10 {
					t.Errorf("%s: a round holds %d runs of an item; want 10", c.name, runs)
				}
				order = append(order, name)
				one := took[0]
				took = took[1:]
				return one, 100
			})
		}
		var before []onesource.Item
		if c.was > 0 {
			before = []onesource.Item{{Subject: "slow", Item: "#1", Runs: 30, Pages: 100, Median: c.was}, {Subject: "fine", Item: "#1", Runs: 30, Pages: 100, Median: 5}}
		}
		items, err := bench.Measure(context.Background(), []*onesource.Turn{turn("slow", c.took), turn("fine", []float64{5, 5, 5})}, onesource.Pass{Against: before, Either: c.either}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(order, " "); got != c.order {
			t.Errorf("%s: the items ran in the order %q; want %q", c.name, got, c.order)
		}
		slow := items[0]
		if slow.Median != c.median || slow.Runs != 10*len(c.took) || slow.More != slow.Runs-30 || len(slow.Rounds) != len(c.took) || items[1].Runs != 30 || items[1].More != 0 {
			t.Errorf("%s: the item is %+v, and the other one ran %d times", c.name, slow, items[1].Runs)
		}
		for i, round := range slow.Rounds {
			if round.Median != c.took[i] || round.Runs != 10 || round.Pages != 100 || round.Fixed != [2]float64{7, 7} {
				t.Errorf("%s: round %d is %+v", c.name, i+1, round)
			}
		}
		if found := onesource.Compare(before, items); before != nil && (len(found.Losses) != c.losses || len(found.LeftOut) != 0) {
			t.Errorf("%s: part 3 names %+v and leaves out %+v", c.name, found.Losses, found.LeftOut)
		}
	}
}

func TestATurnWaitsForAMachineThatIsAsFastAsAtItsBest(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 0)
	for _, c := range []struct {
		name   string
		group  int
		takes  []float64
		ran    int
		fixed  [2]float64
		again  int
		waited float64
		within time.Duration
		said   int
	}{
		{"a machine as fast as ever", onesource.OfReads, []float64{100, 110}, 1, [2]float64{100, 110}, 0, 0, time.Minute, 0},
		{"it is slow before the turn", onesource.OfReads, []float64{100, 200, 111, 105, 100}, 1, [2]float64{105, 100}, 0, 2, time.Minute, 1},
		{"it is slow after the turn", onesource.OfReads, []float64{100, 150, 150, 100, 100}, 2, [2]float64{100, 100}, 1, 1, time.Minute, 1},
		{"it is slow after each turn", onesource.OfReads, []float64{100, 150, 100, 150, 100, 150}, 3, [2]float64{100, 150}, 2, 0, time.Minute, 0},
		{"the pass has no more time to wait", onesource.OfReads, []float64{100, 150, 150, 100}, 2, [2]float64{150, 100}, 1, 0, 0, 0},
		{"a write has one turn alone", 0, []float64{100, 150}, 1, [2]float64{100, 150}, 0, 0, time.Minute, 0},
		{"nobody knows how fast it is", onesource.OfReads, []float64{0, 0}, 1, [2]float64{}, 0, 0, time.Minute, 0},
	} {
		takes, ran := c.takes, 0
		if c.name == "it is slow before the turn" {
			takes = takes[1:]
		}
		var said bytes.Buffer
		machine := &onesource.Machine{Every: time.Millisecond, Within: c.within, Log: onesource.NewLog(&said, time.Now), Takes: func(context.Context) float64 {
			if len(takes) == 0 {
				t.Errorf("%s: the calculation runs too often", c.name)
				return 0
			}
			one := takes[0]
			takes = takes[1:]
			return one
		}}
		if len(takes) < len(c.takes) {
			onesource.AtBest(machine, c.takes[0])
		}
		bench.Machine, bench.Runs = machine, 1
		turn := onesource.NewTurn("a list", c.group, func(int) (float64, float64) { ran++; return float64(ran), 1 })
		items, err := bench.Measure(context.Background(), []*onesource.Turn{turn}, onesource.Pass{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if round := items[0].Rounds[0]; ran != c.ran || len(items[0].Rounds) != 1 || round.Fixed != c.fixed || len(round.BesideSlow) != c.again || round.WaitedMs != c.waited || round.Median != float64(c.ran) || len(takes) != 0 {
			t.Errorf("%s: it ran %d times, and the round is %+v with %v left; want %d turns, %v and %d more", c.name, ran, round, takes, c.ran, c.fixed, c.again)
		}
		if waits := strings.Count(said.String(), "so a turn waits"); waits != c.said {
			t.Errorf("%s: the log says %d times that a turn waits; want %d", c.name, waits, c.said)
		}
		for i, slow := range items[0].Rounds[0].BesideSlow {
			if slow.Median != float64(i+1) || slow.Fixed[1] != 150 {
				t.Errorf("%s: the turn %d that does not count is %+v", c.name, i+1, slow)
			}
		}
	}
}

func TestTheCalculationAfterATurnIsTheOneBeforeTheNext(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 0)
	for _, c := range []struct {
		name  string
		fresh time.Duration
		want  [][2]float64
	}{
		{"right after it", time.Minute, [][2]float64{{99, 98}, {98, 97}, {97, 96}}},
		{"some time after it", 0, [][2]float64{{99, 98}, {97, 96}, {95, 94}}},
	} {
		ran := 0.0
		bench.Runs, bench.Machine = 1, &onesource.Machine{Fresh: c.fresh, Takes: func(context.Context) float64 { ran++; return 100 - ran }}
		var turns []*onesource.Turn
		for _, name := range []string{"one", "two", "three"} {
			turns = append(turns, onesource.NewTurn(name, onesource.OfReads, func(int) (float64, float64) { return 1, 1 }))
		}
		items, err := bench.Measure(context.Background(), turns, onesource.Pass{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i, item := range items {
			if item.Rounds[0].Fixed != c.want[i] {
				t.Errorf("%s: turn %d stands between %v; want %v", c.name, i+1, item.Rounds[0].Fixed, c.want[i])
			}
		}
	}
}

func TestATrialThatWaitsForNoCalmMachineRunsNoCalculation(t *testing.T) {
	t.Parallel()
	if machine := (&onesource.Station{}).CalmForTest(); machine != nil {
		t.Errorf("without a time to wait the machine is %+v; want none", machine)
	}
	station := &onesource.Station{Calm: time.Minute}
	if machine := station.CalmForTest(); machine == nil || machine.Within != time.Minute || machine != station.CalmForTest() {
		t.Errorf("with a minute to wait the machine is %+v; want one that each pass shares, with that minute", machine)
	}
}

func TestAnItemRunsAgainWhereItsOwnRoundsDifferOrAlreadyInTwelve(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 0)
	if err := onesource.Named(context.Background(), bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	bench.Runs = 24
	for _, c := range []struct {
		name   string
		first  int
		either bool
		pages  []float64
		rounds int
	}{
		{"its rounds read the same", 0, true, []float64{100, 105, 109}, 3},
		{"one round reads over a tenth and over ten pages more", 0, true, []float64{100, 100, 111}, 6},
		{"a pass over the later build alone", 0, false, []float64{100, 100, 111}, 3},
		{"twelve rounds, whatever they read", 12, true, []float64{100, 200}, 12},
	} {
		bench.Rounds = c.first
		var runs []int
		turn := onesource.NewTurn("a list", onesource.OfReads, func(many int) (float64, float64) {
			runs = append(runs, many)
			return 10, c.pages[(len(runs)-1)%len(c.pages)]
		})
		before := []onesource.Item{{Subject: "a list", Item: "#1", Runs: 24, Pages: 100, Median: 10}}
		items, err := bench.Measure(context.Background(), []*onesource.Turn{turn}, onesource.Pass{Against: before, Either: c.either}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := slices.Repeat([]int{24 / max(c.first, 3)}, c.rounds); !slices.Equal(runs, want) || len(items[0].Rounds) != c.rounds {
			t.Errorf("%s: its rounds have %v runs; want %v", c.name, runs, want)
		}
	}
}

func TestMoreRoundsOfAWriteRunItsWholeGroupOnAnotherIssue(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 0)
	if err := onesource.Named(context.Background(), bench.DB); err != nil {
		t.Skip("PostgreSQL counts no statements here: ", err)
	}
	mustExec(t, bench.DB, `create extension if not exists pg_stat_statements`)
	bench.Runs = 3
	var order []string
	group := func(issue string, of int, took float64) []*onesource.Turn {
		var turns []*onesource.Turn
		for i, name := range []string{"comment", "ask"} {
			turns = append(turns, onesource.NewTurn(name, of, func(int) (float64, float64) {
				order = append(order, issue+" "+name)
				return took - float64(20*i), 1
			}))
		}
		return turns
	}
	turns := slices.Concat(group("first", 0, 40), group("second", 1, 25))
	for i, turn := range turns {
		onesource.PutAt(turn, fmt.Sprintf("open issue #%d", i/2+1), onesource.Stand{Issue: fmt.Sprintf("ONE-%d", i/2+1), Comments: 7})
	}
	before := []onesource.Item{
		{Subject: "comment", Item: "open issue #1", Runs: 3, Pages: 1, Median: 20}, {Subject: "ask", Item: "open issue #1", Runs: 3, Pages: 1, Median: 20},
		{Subject: "comment", Item: "open issue #2", Runs: 3, Pages: 1, Median: 25}, {Subject: "ask", Item: "open issue #2", Runs: 3, Pages: 1, Median: 5},
	}
	var groups []int
	items, err := bench.Measure(context.Background(), turns, onesource.Pass{Against: before}, func(_ context.Context, of int) ([]*onesource.Turn, error) {
		groups = append(groups, of)
		more := group("another", of, 21)
		for _, turn := range more {
			onesource.PutAt(turn, "open issue #1", onesource.Stand{Issue: "ONE-3", Comments: 7})
		}
		return more, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	stands := onesource.WrittenOn(items, items[2:])
	want := []onesource.Written{
		{Place: "open issue #1", Before: []onesource.Stand{{Issue: "ONE-1", Comments: 7}, {Issue: "ONE-3", Comments: 7}}},
		{Place: "open issue #2", Before: []onesource.Stand{{Issue: "ONE-2", Comments: 7}}, After: []onesource.Stand{{Issue: "ONE-2", Comments: 7}}},
	}
	if !reflect.DeepEqual(stands, want) {
		t.Errorf("the writes ran on %+v; want %+v", stands, want)
	}
	once := []string{"first comment", "first ask", "second comment", "second ask"}
	if want := slices.Concat(once, once, once, slices.Repeat([]string{"another comment", "another ask"}, 3)); !slices.Equal(order, want) || !slices.Equal(groups, []int{0}) {
		t.Errorf("the writes ran in the order %q, and the groups %v ran again; want %q and the first group", order, groups, want)
	}
	var runs []int
	for _, item := range items {
		runs = append(runs, item.Runs)
	}
	if !slices.Equal(runs, []int{6, 6, 3, 3}) || items[0].Median != 30.5 || items[1].Median != 10.5 {
		t.Errorf("the writes ran %v times, and the first two took %v and %v ms; want every run to count", runs, items[0].Median, items[1].Median)
	}
	one := func(ms float64) []*onesource.Turn {
		return []*onesource.Turn{onesource.AsWrite(onesource.NewTurn("comment", 0, func(int) (float64, float64) { return 10, 1 }), ms)}
	}
	items, err = bench.Measure(context.Background(), one(40), onesource.Pass{Against: []onesource.Item{{Subject: "comment", Item: "#1", Write: true, Runs: 3, Pages: 1, Median: 10, Request: 20}}},
		func(context.Context, int) ([]*onesource.Turn, error) { return one(20), nil })
	if err != nil {
		t.Fatal(err)
	}
	if items[0].Runs != 6 || items[0].Median != 10 || items[0].Request != 30 {
		t.Errorf("a write whose request alone is longer is %+v; want three more rounds of it", items[0])
	}
}

func TestAGuardThatWaitsIsALossAndOneThatNoStatementShowsIsNamed(t *testing.T) {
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
	mustExec(t, bench.DB, `create function waits() returns trigger language plpgsql as $$ begin return null; end $$`)
	mustExec(t, bench.DB, `create constraint trigger waits_at_the_end after insert on light deferrable initially deferred for each row execute function waits()`)
	before := written(t, bench, &onesource.Shop{}, rowFor("light"))
	mustExec(t, bench.DB, `create or replace function waits() returns trigger language plpgsql as $$ begin perform pg_sleep(0.1); return null; end $$`)
	shown := onesource.Compare(before, written(t, bench, &onesource.Shop{}, rowFor("light")))
	if len(shown.Losses) != 1 || len(shown.Longer) != 0 {
		t.Fatalf("a guard that waits for 100 ms in a statement: %+v", shown)
	}
	var text string
	if err := bench.DB.QueryRow(ctx, `select min(query) from pg_stat_statements where queryid = $1`, shown.Losses[0].Most.ID).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if loss := shown.Losses[0]; loss.Why != "its median is over a tenth and over 5 ms longer" || loss.Most.Why != "only the head sends it" || loss.Most.WorkAfter < 90 || !strings.Contains(text, "pg_sleep") {
		t.Errorf("the loss is %+v, by the statement %q", loss, text)
	}
	mustExec(t, bench.DB, `create or replace function waits() returns trigger language plpgsql as $$ declare waited text; begin waited := pg_sleep(0.1); return null; end $$`)
	after := written(t, bench, &onesource.Shop{}, rowFor("light"))
	before[0].Request = min(before[0].Request, 20)
	hidden := onesource.Compare(before, after)
	if len(hidden.Losses) != 0 || len(hidden.Longer) != 1 || !strings.HasPrefix(string(hidden.Longer[0].Why), "its request is over a tenth and over 5 ms longer, and its statements are not") {
		t.Errorf("a guard that waits for 100 ms where no statement shows it: %+v; the request took %v ms before it and %v ms with it, its statements %v and %v ms", hidden, before[0].Request, after[0].Request, before[0].Median, after[0].Median)
	}
}

func TestAMeasurementInWhichAnIndexChangedIsNone(t *testing.T) {
	t.Parallel()
	bench, _ := opened(t, 0)
	bench.Runs = 3
	turn := onesource.NewTurn("a list", onesource.OfReads, func(int) (float64, float64) {
		mustExec(t, bench.DB, `create index if not exists notes_late on public.notes (id)`)
		return 10, 1000
	})
	if _, err := bench.Measure(context.Background(), []*onesource.Turn{turn}, onesource.Pass{}, nil); err == nil || !strings.Contains(err.Error(), "the indexes of a table changed during the measurement: notes") {
		t.Errorf("the measurement ends with %v", err)
	}
}

func TestEachPassReadsTheStreamOfOneAnswer(t *testing.T) {
	t.Parallel()
	var streamed onesource.Streamed
	asked, gone, broken := 0, map[string]bool{}, errors.New("no connection")
	take := func(fails error) (string, error) {
		answers, err := streamed.Take(func(run string) (bool, error) { return !gone[run], fails }, func() ([]onesource.Target, error) {
			asked++
			return []onesource.Target{onesource.AnswerOf(fmt.Sprint("answer ", asked))}, nil
		})
		if err != nil {
			return "", err
		}
		return onesource.RunOf(answers[0]), nil
	}
	for _, c := range []struct {
		name, want string
		before     func()
	}{
		{"the first pass asks for one", "answer 1", func() {}},
		{"the next pass reads the same", "answer 1", func() {}},
		{"it is gone, so the pass asks for another", "answer 2", func() { gone["answer 1"] = true }},
		{"and the pass after it reads that one", "answer 2", func() {}},
	} {
		c.before()
		if got, err := take(nil); err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	if _, err := take(broken); !errors.Is(err, broken) {
		t.Errorf("a pass that cannot look for its answer: %v; want %v", err, broken)
	}
}
