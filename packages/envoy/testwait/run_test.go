package testwait

import (
	"os"
	"strconv"
	"testing"
	"time"
)

func TestAlarmSpanShortensTheTimeoutToWhatIsLeftOfTheOuterDeadline(t *testing.T) {
	for _, tc := range []struct {
		name          string
		current, left time.Duration
		want          time.Duration
		wantShorter   bool
	}{
		{name: "a longer flag", current: 480 * time.Second, left: 445*time.Second + 123456789, want: 445123 * time.Millisecond, wantShorter: true},
		{name: "no alarm", current: 0, left: 30 * time.Second, want: 30 * time.Second, wantShorter: true},
		{name: "a shorter flag", current: 10 * time.Second, left: 30 * time.Second, want: 10 * time.Second},
		{name: "an equal flag", current: 30 * time.Second, left: 30 * time.Second, want: 30 * time.Second},
		{name: "a passed deadline", current: 480 * time.Second, left: -3 * time.Second, want: time.Millisecond, wantShorter: true},
		{name: "under a millisecond left", current: 480 * time.Second, left: 400 * time.Microsecond, want: time.Millisecond, wantShorter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			span, shorter := alarmSpan(tc.current, tc.left)
			if span != tc.want || shorter != tc.wantShorter {
				t.Fatalf("alarmSpan(%s, %s) = %s, %t; want %s, %t", tc.current, tc.left, span, shorter, tc.want, tc.wantShorter)
			}
		})
	}
}

func TestOuterDeadlineIsTheEndOfTheBudget(t *testing.T) {
	t.Setenv(deadlineEndVariable, "1766246400")
	end, set := OuterDeadline()
	if want := time.Unix(1766246400, 0); !set || !end.Equal(want) {
		t.Fatalf("OuterDeadline() = %s, %t; want %s, true", end, set, want)
	}
}

func TestOuterDeadlineIsNoneWithoutTheVariable(t *testing.T) {
	t.Setenv(deadlineEndVariable, "")
	if err := os.Unsetenv(deadlineEndVariable); err != nil {
		t.Fatal(err)
	}
	if end, set := OuterDeadline(); set {
		t.Fatalf("OuterDeadline() = %s, true with %s unset; want none", end, deadlineEndVariable)
	}
}

func TestOuterDeadlinePanicsOnAValueThatIsNotEpochSeconds(t *testing.T) {
	t.Setenv(deadlineEndVariable, "soon")
	defer func() {
		if recovered := recover(); recovered == nil {
			t.Fatal("OuterDeadline() returned for LEGION_DEADLINE_END=soon; want a panic")
		}
	}()
	OuterDeadline()
}

func TestByOuterDeadlineTakesTheSoonerOfTheTwo(t *testing.T) {
	outer := time.Unix(1766246400, 0)
	term := outer.Add(5 * time.Second)
	t.Setenv(deadlineEndVariable, strconv.FormatInt(outer.Unix(), 10))
	for _, tc := range []struct {
		name     string
		deadline time.Time
		bounded  bool
		want     time.Time
	}{
		{name: "a later flag deadline", deadline: term.Add(30 * time.Second), bounded: true, want: outer},
		{name: "an earlier flag deadline", deadline: outer.Add(-time.Minute), bounded: true, want: outer.Add(-time.Minute)},
		{name: "no flag deadline", want: outer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, bounded := ByOuterDeadline(tc.deadline, tc.bounded)
			if !bounded || !got.Equal(tc.want) {
				t.Fatalf("ByOuterDeadline(%s, %t) = %s, %t; want %s, true", tc.deadline, tc.bounded, got, bounded, tc.want)
			}
		})
	}
	if err := os.Unsetenv(deadlineEndVariable); err != nil {
		t.Fatal(err)
	}
	if got, bounded := ByOuterDeadline(term, true); !bounded || !got.Equal(term) {
		t.Fatalf("ByOuterDeadline(%s, true) with no outer deadline = %s, %t; want it unchanged", term, got, bounded)
	}
	if _, bounded := ByOuterDeadline(time.Time{}, false); bounded {
		t.Fatal("ByOuterDeadline with no flag deadline and no outer deadline is bounded; want none")
	}
}

func setOrUnset(t *testing.T, name, value string) {
	t.Helper()
	t.Setenv(name, value)
	if value == "" {
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunTimeoutEndsAtTheEarlierOfTheActionDeadlineAndTheOuterDeadline(t *testing.T) {
	now := time.UnixMilli(1766246400000)
	for _, tc := range []struct {
		name          string
		outer, action string
		current       time.Duration
		want          time.Duration
		wantShorter   bool
	}{
		{name: "an earlier action deadline", outer: "1766246460", action: "1766246445123", current: 300 * time.Second, want: 45123 * time.Millisecond, wantShorter: true},
		{name: "an earlier outer deadline", outer: "1766246460", action: "1766246470000", current: 300 * time.Second, want: 60 * time.Second, wantShorter: true},
		{name: "the action deadline alone", action: "1766246445123", current: 300 * time.Second, want: 45123 * time.Millisecond, wantShorter: true},
		{name: "the action deadline with no alarm", action: "1766246445123", want: 45123 * time.Millisecond, wantShorter: true},
		{name: "a passed action deadline", action: "1766246399000", current: 300 * time.Second, want: time.Millisecond, wantShorter: true},
		{name: "a shorter flag than the action deadline", action: "1766246445123", current: 10 * time.Second, want: 10 * time.Second},
		{name: "an unset action deadline", outer: "1766246460", current: 300 * time.Second, want: 60 * time.Second, wantShorter: true},
		{name: "a malformed action deadline", outer: "1766246460", action: "soon", current: 300 * time.Second, want: 60 * time.Second, wantShorter: true},
		{name: "an action deadline in seconds with a fraction", outer: "1766246460", action: "1766246445.123", current: 300 * time.Second, want: 60 * time.Second, wantShorter: true},
		{name: "a zero action deadline", outer: "1766246460", action: "0", current: 300 * time.Second, want: 60 * time.Second, wantShorter: true},
		{name: "a negative action deadline", outer: "1766246460", action: "-1", current: 300 * time.Second, want: 60 * time.Second, wantShorter: true},
		{name: "a malformed action deadline alone", action: "soon", current: 300 * time.Second, want: 300 * time.Second},
		{name: "no deadline", current: 300 * time.Second, want: 300 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setOrUnset(t, deadlineEndVariable, tc.outer)
			setOrUnset(t, actionDeadlineVariable, tc.action)
			span, shorter := runTimeout(tc.current, now)
			if span != tc.want || shorter != tc.wantShorter {
				t.Fatalf("runTimeout(%s, %s) with %s=%q and %s=%q = %s, %t; want %s, %t", tc.current, now.UTC(), deadlineEndVariable, tc.outer, actionDeadlineVariable, tc.action, span, shorter, tc.want, tc.wantShorter)
			}
		})
	}
}
