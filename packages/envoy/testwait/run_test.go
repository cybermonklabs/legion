package testwait

import (
	"os"
	"strconv"
	"strings"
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

func TestWatchdogEndIsLegionStacksAtWhichMovesNoBound(t *testing.T) {
	stacksAt, outer := time.Unix(1766246400, 0), time.Unix(1766246460, 0)
	for _, tc := range []struct {
		name         string
		stacksAt     string
		deadlineEnd  string
		wantEnd      time.Time
		wantOuter    time.Time
		wantVariable string
	}{
		{
			name:         "stacks time takes precedence",
			stacksAt:     strconv.FormatInt(stacksAt.Unix(), 10),
			deadlineEnd:  strconv.FormatInt(outer.Unix(), 10),
			wantEnd:      stacksAt,
			wantOuter:    outer,
			wantVariable: stacksAtVariable,
		},
		{
			name:         "stacks time alone moves no bound",
			stacksAt:     strconv.FormatInt(stacksAt.Unix(), 10),
			wantEnd:      stacksAt,
			wantVariable: stacksAtVariable,
		},
		{
			name:         "outer deadline alone arms the watchdog",
			deadlineEnd:  strconv.FormatInt(outer.Unix(), 10),
			wantEnd:      outer,
			wantOuter:    outer,
			wantVariable: deadlineEndVariable,
		},
		{name: "neither variable arms a watchdog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for variable, value := range map[string]string{
				stacksAtVariable:    tc.stacksAt,
				deadlineEndVariable: tc.deadlineEnd,
			} {
				t.Setenv(variable, value)
				if value == "" {
					if err := os.Unsetenv(variable); err != nil {
						t.Fatal(err)
					}
				}
			}
			if end, set := watchdogEnd(); set != !tc.wantEnd.IsZero() || !end.Equal(tc.wantEnd) {
				t.Fatalf("watchdogEnd() = %s, %t; want %s", end, set, tc.wantEnd)
			}
			if end, set := OuterDeadline(); set != !tc.wantOuter.IsZero() || !end.Equal(tc.wantOuter) {
				t.Fatalf("OuterDeadline() = %s, %t; want %s", end, set, tc.wantOuter)
			}
			if tc.wantEnd.IsZero() {
				return
			}
			log, err := os.CreateTemp(t.TempDir(), "watchdog")
			if err != nil {
				t.Fatal(err)
			}
			func() {
				original := os.Stderr
				os.Stderr = log
				defer func() { os.Stderr = original }()
				printStacksPastTheBudget()
			}()
			if err := log.Close(); err != nil {
				t.Fatal(err)
			}
			output, err := os.ReadFile(log.Name())
			if err != nil {
				t.Fatal(err)
			}
			header := strings.SplitN(string(output), "\n", 2)[0]
			if !strings.Contains(header, tc.wantVariable) {
				t.Fatalf("watchdog header %q does not name %s", header, tc.wantVariable)
			}
			if tc.wantVariable == stacksAtVariable && strings.Contains(header, deadlineEndVariable) {
				t.Fatalf("watchdog header %q names %s when it was not the arming variable", header, deadlineEndVariable)
			}
			if tc.wantVariable == stacksAtVariable && strings.Contains(header, "outside go test's alarm") {
				t.Fatalf("watchdog-only header %q incorrectly excludes a running m.Run", header)
			}
			if tc.wantVariable == deadlineEndVariable && !strings.Contains(header, "outside go test's alarm") {
				t.Fatalf("outer-deadline header %q lost the setup/teardown explanation", header)
			}
			if !strings.Contains(string(output), "\ngoroutine ") {
				t.Fatalf("watchdog printed no goroutine stack: %s", output)
			}
		})
	}
}
