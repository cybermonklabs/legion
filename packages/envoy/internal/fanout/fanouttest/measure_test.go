package fanouttest

import (
	"math"
	"testing"
	"time"
)

func TestBusiestFindsTheEarliestSpanThatHoldsTheMostMessages(t *testing.T) {
	second := int64(time.Second)
	times := []int64{0, 1 * second, 5 * second, 6 * second, 7 * second, 20 * second, 21 * second, 22 * second}
	first, last := Busiest(times, 3*second)
	if first != 2 || last != 4 {
		t.Fatalf("Busiest over 3 s: [%d, %d], want [2, 4], the first of the two spans of three messages", first, last)
	}
	first, last = Busiest(times, 2*second)
	if first != 0 || last != 1 {
		t.Fatalf("Busiest over 2 s: [%d, %d], want [0, 1]", first, last)
	}
}

// loadedDay is a day of six messages a minute apart from noon, the second and third in one minute,
// each to the sessions named, and the log numbers 10 to 15 with a list entry at 9.
func loadedDay() *Loaded {
	noon := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	l := &Loaded{
		Header:   ReplayHeader{From: noon, To: noon.Add(24 * time.Hour), Sessions: []string{"even", "odd"}},
		End:      noon.Add(6 * time.Minute),
		FirstSeq: 9, LastSeq: 15, Messages: 6, Lists: 1,
		ToStart: []int32{0},
	}
	minutes := []float64{0, 1.2, 1.5, 3, 4, 5}
	to := [][]int32{{0}, {0, 1}, {1}, {}, {0, 1}, {1}}
	for i, m := range minutes {
		l.Times = append(l.Times, noon.Add(time.Duration(m*float64(time.Minute))).UnixNano())
		l.Seqs = append(l.Seqs, uint64(10+i))
		l.To = append(l.To, to[i]...)
		l.ToStart = append(l.ToStart, int32(len(l.To)))
	}
	return l
}

func sliceOfTwo(session string) int {
	if session == "odd" {
		return 1
	}
	return 0
}

func TestWindowsCountEachSlicesCopiesOfTheRealDay(t *testing.T) {
	windows := Windows(loadedDay(), sliceOfTwo, 2)
	byName := map[string]Window{}
	for _, w := range windows {
		byName[w.Name] = w
	}
	day := byName[DayWindow]
	if day.PrevSeq != 0 || day.LastSeq != 15 || day.Messages != 6 || day.Seconds != 360 || day.RealCopies != 7 || day.RealCopiesBySlice[0] != 3 || day.RealCopiesBySlice[1] != 4 {
		t.Fatalf("day window %+v: want log 0 to 15, 6 messages over 360 s, 7 copies, 3 to slice 0 and 4 to slice 1", day)
	}
	minute := byName[BusiestMinuteWindow]
	if minute.PrevSeq != 10 || minute.LastSeq != 12 || minute.Messages != 2 || minute.RealCopies != 3 {
		t.Fatalf("busiest minute %+v: want the messages at 11 and 12, after 10, with 3 copies", minute)
	}
}

func TestMeasureJudgesTheMessagesAndCopiesASecondAgainstTheirBars(t *testing.T) {
	w := Window{Name: Busiest2mWindow, Seconds: 120, PrevSeq: 100, LastSeq: 1500, Messages: 1400, RealCopies: 120, RealCopiesBySlice: []int64{120}, MessagesBar: 700}
	pass := func(seconds float64, copies int64) map[uint64]MarkPass {
		return map[uint64]MarkPass{100: {Seq: 100, Seconds: 10, Copies: 50}, 1500: {Seq: 1500, Seconds: 10 + seconds, Copies: 50 + copies}}
	}
	got := Measure(w, w.RealCopiesBySlice[0], pass(1.4, 2000))
	if !got.Pass || math.Abs(got.MessagesPerSecond-1000) > 1e-6 || math.Abs(got.CopiesBar-10) > 1e-9 {
		t.Fatalf("1,400 messages and 2,000 copies in 1.4 s: %+v, want a pass at 1,000 messages a second over a copies bar of 10", got)
	}
	if got := Measure(w, w.RealCopiesBySlice[0], pass(2.1, 2000)); got.Pass {
		t.Fatalf("1,400 messages in 2.1 s passed the bar of 700: %+v", got)
	}
	if got := Measure(w, w.RealCopiesBySlice[0], pass(1.4, 10)); got.Pass {
		t.Fatalf("10 copies in 1.4 s passed ten times 1 copy a second: %+v", got)
	}
	unreached := pass(1, 1)
	delete(unreached, 1500)
	if got := Measure(w, w.RealCopiesBySlice[0], unreached); got.Pass || got.Seconds >= 0 {
		t.Fatalf("a window whose last message never passed: %+v, want a failure with no time", got)
	}
}

func TestJudgeTakesTheReplicaAtItsSlowestSliceWithEverySlicesCopies(t *testing.T) {
	day := Window{Name: DayWindow, Seconds: 100, PrevSeq: 0, LastSeq: 50, Messages: 1000, RealCopies: 20, RealCopiesBySlice: []int64{10, 10}, MessagesBar: 290}
	minute := Window{Name: BusiestMinuteWindow, Seconds: 60, PrevSeq: 10, LastSeq: 20, Messages: 100, RealCopies: 6, RealCopiesBySlice: []int64{3, 3}}
	run := ReplicaRun{Slices: []SliceRun{
		{Slice: 0, Done: true, Marks: []MarkPass{{Seq: 10, Seconds: 0.5, Copies: 5}, {Seq: 20, Seconds: 1, Copies: 10}, {Seq: 50, Seconds: 2, Copies: 40}}},
		{Slice: 1, Done: true, Marks: []MarkPass{{Seq: 10, Seconds: 1, Copies: 1}, {Seq: 20, Seconds: 2, Copies: 2}, {Seq: 50, Seconds: 4, Copies: 4}}},
	}}
	judged := Judge([]Window{day, minute}, run)
	if got := judged.Replica[0]; got.Seconds != 4 || got.Copies != 44 || got.MessagesPerSecond != 250 || got.Pass {
		t.Fatalf("replica's day: %+v, want 4 s, 44 copies, 250 messages a second and a failure", got)
	}
	if got := judged.Replica[1]; got.Seconds != 1 || got.Copies != 6 {
		t.Fatalf("replica's busiest minute: %+v, want 1 s (from 1 to 2) and 6 copies", got)
	}
	if !judged.Slices[0][0].Pass || judged.Slices[1][0].Pass {
		t.Fatalf("slice 0's day passes at 500 a second and slice 1's fails at 250: %+v", judged.Slices)
	}
	want := []string{"slice 1 day", "replica day"}
	if len(judged.Failures) != len(want) || judged.Failures[0][:len(want[0])] != want[0] || judged.Failures[1][:len(want[1])] != want[1] {
		t.Fatalf("failures %q, want ones that start %q", judged.Failures, want)
	}
}
