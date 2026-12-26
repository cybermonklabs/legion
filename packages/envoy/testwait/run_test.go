package testwait

import (
	"flag"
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
	}{
		{name: "a longer flag", current: 480 * time.Second, left: 445*time.Second + 123456789, want: 445123 * time.Millisecond},
		{name: "no alarm", current: 0, left: 30 * time.Second, want: 30 * time.Second},
		{name: "a shorter flag", current: 10 * time.Second, left: 30 * time.Second, want: 10 * time.Second},
		{name: "an equal flag", current: 30 * time.Second, left: 30 * time.Second, want: 30 * time.Second},
		{name: "a passed deadline", current: 480 * time.Second, left: -3 * time.Second, want: time.Millisecond},
		{name: "under a millisecond left", current: 480 * time.Second, left: 400 * time.Microsecond, want: time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if span := alarmSpan(tc.current, tc.left); span != tc.want {
				t.Fatalf("alarmSpan(%s, %s) = %s; want %s", tc.current, tc.left, span, tc.want)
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

func TestOuterBudgetIsTheWholeTimeOfWhateverBoundsTheRun(t *testing.T) {
	t.Setenv(deadlineEndVariable, "1766246400")
	t.Setenv(deadlineBudgetVariable, "265")
	t.Setenv("TEST_TIMEOUT", "40")
	if budget, set := OuterBudget(); !set || budget != 265*time.Second {
		t.Fatalf("OuterBudget() = %s, %t under deadline.sh; want its 265 s, true", budget, set)
	}
	if err := os.Unsetenv(deadlineEndVariable); err != nil {
		t.Fatal(err)
	}
	if budget, set := OuterBudget(); !set || budget != 40*time.Second {
		t.Fatalf("OuterBudget() = %s, %t with no deadline.sh; want TEST_TIMEOUT's 40 s, true", budget, set)
	}
	if err := os.Unsetenv("TEST_TIMEOUT"); err != nil {
		t.Fatal(err)
	}
	if budget, set := OuterBudget(); set {
		t.Fatalf("OuterBudget() = %s, true in a plain go test; want none", budget)
	}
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

type cappedTimeout struct {
	flag.Value
	most time.Duration
}

func (c cappedTimeout) Get() any { return c.Value.(flag.Getter).Get() }

func (c cappedTimeout) Set(value string) error {
	if err := c.Value.Set(value); err != nil {
		return err
	}
	if c.Get().(time.Duration) > c.most {
		return c.Value.Set(c.most.String())
	}
	return nil
}

func TestSetAlarmSetsTheTimeoutAgainSoTheFlagsOwnBoundHolds(t *testing.T) {
	saved := alarm
	t.Cleanup(func() { alarm = saved })
	for _, tc := range []struct {
		name        string
		outer, most time.Duration
		want        time.Duration
	}{
		{name: "the flag's bound alone", most: 45 * time.Second, want: 45 * time.Second},
		{name: "a later outer deadline", outer: 2 * time.Minute, most: 45 * time.Second, want: 45 * time.Second},
		{name: "a passed outer deadline", outer: -time.Minute, most: 45 * time.Second, want: time.Millisecond},
		{name: "no bound and no outer deadline", want: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outer := ""
			if tc.outer != 0 {
				outer = strconv.FormatInt(time.Now().Add(tc.outer).Unix(), 10)
			}
			setOrUnset(t, deadlineEndVariable, outer)
			flags := flag.NewFlagSet(tc.name, flag.PanicOnError)
			flags.Duration("test.timeout", time.Hour, "")
			timeout := flags.Lookup("test.timeout").Value
			if tc.most > 0 {
				timeout = cappedTimeout{timeout, tc.most}
			}
			before := time.Now()
			setAlarm(timeout)
			got := timeout.(flag.Getter).Get().(time.Duration)
			if got != tc.want {
				t.Fatalf("setAlarm left -test.timeout %s with %s=%q and the flag's own cap on each value set at %s (0s for none); want %s", got, deadlineEndVariable, outer, tc.most, tc.want)
			}
			if at, set := AlarmDeadline(); !set || at.Before(before.Add(got)) || at.After(time.Now().Add(got)) {
				t.Fatalf("AlarmDeadline() = %s, %t after setAlarm left -test.timeout %s; want that timeout from when it was set", at, set, got)
			}
		})
	}
}
