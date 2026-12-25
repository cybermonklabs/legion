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

type boundedTimeout struct {
	flag.Value
	end time.Time
}

func (b boundedTimeout) Get() any { return b.Value.(flag.Getter).Get() }

func (b boundedTimeout) Set(value string) error {
	if err := b.Value.Set(value); err != nil {
		return err
	}
	if left := time.Until(b.end).Truncate(time.Millisecond); b.Get().(time.Duration) > left {
		return b.Value.Set(left.String())
	}
	return nil
}

func TestSetAlarmSetsTheTimeoutAgainSoTheFlagsOwnBoundHolds(t *testing.T) {
	saved := alarm
	t.Cleanup(func() { alarm = saved })
	for _, tc := range []struct {
		name         string
		outer, bound time.Duration
		least, most  time.Duration
	}{
		{name: "the flag's bound alone", bound: 45 * time.Second, least: 30 * time.Second, most: 45 * time.Second},
		{name: "an earlier outer deadline", outer: 20 * time.Second, bound: 45 * time.Second, least: 10 * time.Second, most: 20 * time.Second},
		{name: "a later outer deadline", outer: 2 * time.Minute, bound: 45 * time.Second, least: 30 * time.Second, most: 45 * time.Second},
		{name: "no bound and no outer deadline", least: time.Hour, most: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outer := ""
			if tc.outer > 0 {
				outer = strconv.FormatInt(time.Now().Add(tc.outer).Unix(), 10)
			}
			setOrUnset(t, deadlineEndVariable, outer)
			flags := flag.NewFlagSet(tc.name, flag.PanicOnError)
			flags.Duration("test.timeout", time.Hour, "")
			timeout := flags.Lookup("test.timeout").Value
			if tc.bound > 0 {
				timeout = boundedTimeout{timeout, time.Now().Add(tc.bound)}
			}
			before := time.Now()
			setAlarm(timeout)
			got := timeout.(flag.Getter).Get().(time.Duration)
			if got < tc.least || got > tc.most {
				t.Fatalf("setAlarm left -test.timeout %s with %s=%q; want from %s to %s", got, deadlineEndVariable, outer, tc.least, tc.most)
			}
			if at, set := AlarmDeadline(); !set || at.Before(before.Add(got)) || at.After(time.Now().Add(got)) {
				t.Fatalf("AlarmDeadline() = %s, %t after setAlarm left -test.timeout %s; want that timeout from when it was set", at, set, got)
			}
		})
	}
}
