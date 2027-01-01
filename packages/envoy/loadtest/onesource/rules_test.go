package onesource_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

const (
	number  = "inbox p95"
	subject = "inbox"
)

type hourCase struct {
	value, pages, exec, read, lock float64
	plan                           string
}

func hourOf(c hourCase) onesource.Hour {
	if c.plan == "" {
		c.plan = "Limit(Index Scan asks asks_open)"
	}
	return onesource.Hour{
		Numbers: []onesource.Number{{Name: number, Subject: subject, Limit: 300, Value: c.value, Requests: 1000}},
		Statements: map[string]map[string]onesource.Statement{subject: {"1": {
			Use: onesource.Use{Calls: 100, ExecMs: 100 * c.exec, ReadMs: 100 * c.read, LockMs: 100 * c.lock, Pages: 100 * c.pages}, Plans: []string{c.plan},
		}}},
	}
}

func hoursOf(values ...float64) []onesource.Hour {
	var out []onesource.Hour
	for _, value := range values {
		out = append(out, hourOf(hourCase{value: value, pages: 100, exec: 10}))
	}
	return out
}

func TestTheShortCourseJudgesOneHourOrTheMedianOfTheThreeAfterIt(t *testing.T) {
	t.Parallel()
	cold := hourOf(hourCase{value: 900, pages: 110, exec: 60, read: 40, lock: 9})
	uncounted := hourOf(hourCase{value: 900})
	uncounted.Statements = map[string]map[string]onesource.Statement{subject: {"1": {Plans: cold.Statements[subject]["1"].Plans}}}
	for _, tc := range []struct {
		name  string
		hours []onesource.Hour
		pass  bool
		by    string
		first string
	}{
		{"one hour at the limit", hoursOf(300), true, "one hour", ""},
		{"one hour over it", hoursOf(300.1), false, "one hour", ""},
		{"a cold first hour", append([]onesource.Hour{cold}, hoursOf(250, 400, 299)...), true, "later hours", "only the reads from disk"},
		{"a cold first hour and a median over the limit", append([]onesource.Hour{cold}, hoursOf(250, 400, 301)...), false, "later hours", "only the reads from disk"},
		{"a good first hour, judged by the later ones all the same", hoursOf(200, 310, 320, 200), false, "later hours", ""},
		{"more pages in the first hour", append([]onesource.Hour{hourOf(hourCase{value: 900, pages: 111, exec: 10})}, hoursOf(1, 1, 1)...), false, "later hours", "more pages"},
		{"more work in the first hour", append([]onesource.Hour{hourOf(hourCase{value: 900, pages: 100, exec: 61, read: 40, lock: 9})}, hoursOf(1, 1, 1)...), false, "later hours", "worked over a tenth longer"},
		{"another plan in the first hour", append([]onesource.Hour{hourOf(hourCase{value: 900, pages: 100, exec: 10, plan: "Seq Scan asks"})}, hoursOf(1, 1, 1)...), false, "later hours", "another plan"},
		{"no statement known for a first hour too long", append([]onesource.Hour{{Numbers: cold.Numbers}}, hoursOf(1, 1, 1)...), false, "later hours", "no statement is known"},
		{"no statement counted in a first hour too long", append([]onesource.Hour{uncounted}, hoursOf(1, 1, 1)...), false, "later hours", "no statement is known"},
		{"a later hour that broke off", append(hoursOf(400), onesource.Hour{Numbers: cold.Numbers, Broken: "the load ended early"}), false, "no value", "another plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := onesource.JudgeShort(onesource.Hour{}, tc.hours)
			if len(got) != 1 {
				t.Fatalf("%d verdicts; want 1", len(got))
			}
			if got[0].Pass != tc.pass || !strings.Contains(string(got[0].By), tc.by) || !strings.Contains(string(got[0].First), tc.first) || (tc.first == "") != (got[0].First == "") {
				t.Errorf("the verdict is %+v; want pass %v by %q, first %q", got[0], tc.pass, tc.by, tc.first)
			}
		})
	}
}

func TestTheLongerCourseHoldsAMissedLimitAgainstTheOriginalBuild(t *testing.T) {
	t.Parallel()
	other := func(value float64) onesource.Hour {
		return hourOf(hourCase{value: value, pages: 100, exec: 10, plan: "Seq Scan asks"})
	}
	for _, tc := range []struct {
		name     string
		original []float64
		head     []onesource.Hour
		pass     bool
		by       string
	}{
		{"kept, and the head's six hours keep it", []float64{200, 210, 220}, hoursOf(200, 400, 290, 290, 310, 290, 290), true, "later hours"},
		{"kept, and the median of the six is over it", []float64{200, 210, 220}, hoursOf(200, 299, 299, 299, 302, 302, 302), false, "later hours"},
		{"missed, and the median of the six within the spread and the tenth", []float64{400, 420, 440}, hoursOf(420, 460, 460, 460, 460, 460, 460), true, "original build misses"},
		{"missed, and the median of the six over the spread", []float64{410, 420, 430}, hoursOf(420, 441, 441, 441, 441, 441, 441), false, "original build misses"},
		{"missed, and the median of the six over the tenth, inside a wide spread", []float64{320, 420, 520}, hoursOf(420, 463, 463, 463, 463, 463, 463), false, "original build misses"},
		{"missed, and the first three are quick, but the median of the six is over the spread", []float64{400, 420, 440}, hoursOf(420, 430, 430, 430, 600, 600, 600), false, "original build misses"},
		{"missed, and two of the six are too long", []float64{400, 420, 440}, hoursOf(420, 430, 600, 430, 430, 600, 430), true, "original build misses"},
		{"missed, and the two hours in the middle have a mean within the spread", []float64{400, 420, 440}, hoursOf(420, 430, 430, 430, 480, 480, 480), true, "original build misses"},
		{"missed, a plan changed, and the last three are too long", []float64{400, 420, 440}, append(hoursOf(420, 430, 430, 430), other(600), other(600), other(600)), false, "last three alone"},
		{"missed, a plan changed, and the last three are not", []float64{400, 420, 440}, append(hoursOf(420, 600, 600, 600), other(430), other(430), other(430)), true, "last three alone"},
		{"kept, a plan changed, and the last three keep it", []float64{200, 200, 200}, append(hoursOf(200, 600, 600, 600), other(299), other(299), other(299)), true, "last three alone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := onesource.JudgeLonger(onesource.Hour{}, hoursOf(tc.original...), tc.head)
			if len(got) != 1 || got[0].Pass != tc.pass || !strings.Contains(string(got[0].By), tc.by) {
				t.Errorf("the verdict is %+v; want pass %v by %q", got, tc.pass, tc.by)
			}
		})
	}
}

func TestAFirstHourTooLongFailsTheLongerCourseUnlessOnlyTheColdDatabaseMadeIt(t *testing.T) {
	t.Parallel()
	originalFirst := onesource.Hour{Fives: map[string][]float64{number: {500, 400, 299, 301, 200}}}
	original := hoursOf(400, 420, 440)
	later := hoursOf(420, 420, 420, 420, 420, 420)
	cold := hourOf(hourCase{value: 900, pages: 109, exec: 100, read: 90})
	got := onesource.JudgeLonger(originalFirst, original, append([]onesource.Hour{cold}, later...))[0]
	if !got.Pass || !strings.Contains(string(got.First), "only the reads from disk") || got.OriginalFirstMinutes != 15 || got.Spread != 40 || got.Original != 420 {
		t.Errorf("a cold first hour is judged %+v; want a pass, 15 minutes over the limit with the original build, a spread of 40 on 420", got)
	}
	slow := hourOf(hourCase{value: 900, pages: 100, exec: 100})
	if got := onesource.JudgeLonger(originalFirst, original, append([]onesource.Hour{slow}, later...))[0]; got.Pass {
		t.Errorf("a first hour that works ten times longer is judged %+v; want a failure", got)
	}
	usual := onesource.JudgeLonger(originalFirst, original, append(hoursOf(455), later...))[0]
	if !usual.Pass || usual.First != "" {
		t.Errorf("a first hour within the margin is judged %+v; want a pass with no word about it", usual)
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
	losses, left, compared := onesource.Compare(before, after)
	var named []string
	for _, loss := range losses {
		named = append(named, loss.Subject)
	}
	if want := []string{"over both", "over both times", "gone", "new"}; !slices.Equal(named, want) || compared != 10 {
		t.Errorf("part 3 names %q of %d items; want %q of 10", named, compared, want)
	}
	if len(left) != 1 || left[0].Subject != "changed" {
		t.Errorf("part 3 leaves out %+v; want the one item whose rows changed", left)
	}
	losses, left, _ = onesource.CompareTimes(before, after)
	if len(left) != 1 || left[0].Subject != "changed" {
		t.Errorf("the comparison at one age leaves out %+v; want the one item whose rows changed", left)
	}
	named = nil
	for _, loss := range losses {
		named = append(named, loss.Subject)
	}
	if want := []string{"over both times", "gone", "new"}; !slices.Equal(named, want) {
		t.Errorf("the comparison at one age names %q; want %q", named, want)
	}
}

func TestAnItemIsComparedOnlyWhereBothBuildsDidTheSame(t *testing.T) {
	t.Parallel()
	same := onesource.Item{Subject: "a list", Item: "#1", Runs: 30, Rows: 7, Pages: 100, Median: 5, Planned: 1}
	for want, change := range map[string]func(*onesource.Item){
		"": func(*onesource.Item) {},
		"the two builds return another number of rows for it":                                    func(i *onesource.Item) { i.Rows = 8 },
		"the two builds ran it another number of times":                                          func(i *onesource.Item) { i.Runs = 29 },
		"one of the two builds writes where the other one reads, and nobody measured that write": func(i *onesource.Item) { i.Planned = 0 },
	} {
		later := same
		change(&later)
		for _, pair := range [][2]onesource.Item{{same, later}, {later, same}} {
			losses, left, compared := onesource.Compare(pair[:1], pair[1:])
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

func TestANumberThatKeepsItsLimitByLessThanATenthIsNarrow(t *testing.T) {
	t.Parallel()
	for value, want := range map[float64]bool{270: false, 270.1: true, 300: true, 300.1: false} {
		if got := (onesource.Number{Limit: 300, Value: value}).Narrow(); got != want {
			t.Errorf("%v of 300 is narrow: %v; want %v", value, got, want)
		}
	}
	for want, values := range map[float64][]float64{2: {3, 1, 2}, 2.5: {4, 1, 2, 3}, 0: nil} {
		if got := onesource.Median(values); got != want {
			t.Errorf("the median of %v is %v; want %v", values, got, want)
		}
	}
}

func TestAFamilyThatNoHourMeasuredFails(t *testing.T) {
	t.Parallel()
	const never, once = "p95 of the routes of shares, read", "p95 of the routes of comments, read"
	hour := func(others ...onesource.Number) onesource.Hour {
		one := hoursOf(200)[0]
		one.Numbers, one.Unread = append(one.Numbers, others...), []string{never}
		return one
	}
	measured := hour(onesource.Number{Name: once, Limit: 300, Value: 1})
	measured.Unread = append(measured.Unread, once)
	for name, got := range map[string][]onesource.Verdict{
		"one hour":                          onesource.JudgeShort(onesource.Hour{}, []onesource.Hour{hour()}),
		"three more hours":                  onesource.JudgeShort(onesource.Hour{}, []onesource.Hour{hour(), hour(), hour(), hour()}),
		"the longer course":                 onesource.JudgeLonger(hour(), []onesource.Hour{hour(), hour(), hour()}, []onesource.Hour{hour(), hour(), hour(), hour()}),
		"the original build alone lacks it": onesource.JudgeLonger(hour(), []onesource.Hour{hour(), hour(), hour()}, []onesource.Hour{hoursOf(200)[0], hoursOf(200)[0], hoursOf(200)[0], hoursOf(200)[0]}),
	} {
		var failed []string
		for _, one := range got {
			if !one.Pass {
				failed = append(failed, one.Number+": "+string(one.By))
			}
		}
		if len(got) != 2 || !slices.Equal(failed, []string{never + ": no hour measured it"}) {
			t.Errorf("%s: %+v; want one failure, by the family that nobody measured", name, got)
		}
	}
	if got := onesource.JudgeShort(onesource.Hour{}, []onesource.Hour{measured}); len(got) != 3 || !got[1].Pass {
		t.Errorf("a family with a number in the same hour: %+v", got)
	}
}

func TestANumberThatAnHourLacksFails(t *testing.T) {
	t.Parallel()
	const more = "family p95"
	with := func(value float64) onesource.Hour {
		hour := hoursOf(200)[0]
		hour.Numbers = append(hour.Numbers, onesource.Number{Name: more, Subject: "family", Limit: 300, Value: value})
		return hour
	}
	without := hoursOf(200)[0]
	originals := []onesource.Hour{with(1), with(1), with(1)}
	for _, c := range []struct {
		name string
		got  []onesource.Verdict
		pass bool
	}{
		{"the one hour of the head lacks it", onesource.JudgeShort(with(1), []onesource.Hour{without}), false},
		{"the head's first hour lacks it", onesource.JudgeShort(onesource.Hour{}, []onesource.Hour{without, with(1), with(1), with(1)}), false},
		{"a later hour of the head lacks it", onesource.JudgeShort(onesource.Hour{}, []onesource.Hour{with(1), with(1), without, with(1)}), false},
		{"every hour has it", onesource.JudgeShort(with(1), []onesource.Hour{with(1), with(1), with(1), with(1)}), true},
		{"longer, the head never has it", onesource.JudgeLonger(with(1), originals, []onesource.Hour{without, without, without, without}), false},
		{"longer, the first hour lacks it", onesource.JudgeLonger(with(1), originals, []onesource.Hour{without, with(1), with(1), with(1)}), false},
		{"longer, the original build lacks it once", onesource.JudgeLonger(with(1), []onesource.Hour{with(1), without, with(1)}, []onesource.Hour{with(1), with(1), with(1), with(1)}), false},
		{"longer, every hour has it", onesource.JudgeLonger(with(1), originals, []onesource.Hour{with(1), with(1), with(1), with(1)}), true},
	} {
		if len(c.got) != 2 {
			t.Errorf("%s: %d verdicts; want one for each of the two numbers", c.name, len(c.got))
			continue
		}
		if !c.got[0].Pass || c.got[1].Number != more || c.got[1].Pass != c.pass || !c.pass && !strings.Contains(string(c.got[1].By), "no value") {
			t.Errorf("%s: %+v", c.name, c.got)
		}
	}
}
