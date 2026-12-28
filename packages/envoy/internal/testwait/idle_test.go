package testwait

import (
	"flag"
	"os"
	"strconv"
	"testing"
	"time"
)

//nolint:paralleltest // it sets environment variables (t.Setenv, in setOrUnset) and the -test.timeout flag, both of the whole process.
func TestABubblesWaitsEndAtTheTargetsWholeBudgetHoweverMuchOfItIsSpent(t *testing.T) {
	for _, row := range []struct {
		name        string
		budget      string
		testTimeout string
		flag        time.Duration
		deadline    time.Duration
		giveUp      time.Duration
	}{
		{name: "setup spent none of deadline.sh's 265 s", budget: "265", testTimeout: "265", flag: 265 * time.Second, deadline: 265 * time.Second, giveUp: 235 * time.Second},
		{name: "setup spent all but 40 s of them", budget: "265", testTimeout: "200", flag: 40 * time.Second, deadline: 265 * time.Second, giveUp: 235 * time.Second},
		{name: "setup spent all but 20 s of deadline.sh's 55 s", budget: "55", testTimeout: "30", flag: 20 * time.Second, deadline: 55 * time.Second, giveUp: 41250 * time.Millisecond},
		{name: "Bazel's 60 s bound the run alone", testTimeout: "60", flag: 20 * time.Second, deadline: 60 * time.Second, giveUp: 45 * time.Second},
		{name: "a plain go test", flag: 20 * time.Second, deadline: 20 * time.Second, giveUp: 15 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			end := ""
			if row.budget != "" {
				end = strconv.FormatInt(time.Now().Add(row.flag).Unix(), 10)
			}
			setOrUnset(t, "LEGION_DEADLINE_END", end)
			setOrUnset(t, "LEGION_DEADLINE_BUDGET", row.budget)
			setOrUnset(t, "TEST_TIMEOUT", row.testTimeout)
			setTimeoutFlag(t, row.flag)
			Bubble(t, func(t testing.TB) {
				start := time.Now()
				deadline, bounded := deadlineOf(t)
				if got := deadline.Sub(start); !bounded || got != row.deadline {
					t.Errorf("the bubble's deadline is %s after it starts (bounded %t), want %s", got, bounded, row.deadline)
				}
				giveUp, bounded := GiveUpAt(t)
				if got := giveUp.Sub(start); !bounded || got != row.giveUp {
					t.Errorf("a wait in the bubble gives up %s after the bubble starts (bounded %t), want %s", got, bounded, row.giveUp)
				}
			})
		})
	}
}

//nolint:paralleltest // it sets environment variables (t.Setenv, in setOrUnset) and the -test.timeout flag, both of the whole process.
func TestWithNoTimeoutContextReportsADeadlineAndGiveUpContextReportsNone(t *testing.T) {
	for _, variable := range []string{"LEGION_DEADLINE_END", "LEGION_DEADLINE_BUDGET", "TEST_TIMEOUT"} {
		setOrUnset(t, variable, "")
	}
	setTimeoutFlag(t, 0)
	Bubble(t, func(t testing.TB) {
		if _, reported := Context(t).Deadline(); !reported {
			t.Error("Context reports no deadline under -timeout 0, want one")
		}
		if end, reported := GiveUpContext(t).Deadline(); reported {
			t.Errorf("GiveUpContext reports the deadline %s under -timeout 0, want none", end)
		}
	})
}

func setOrUnset(t *testing.T, variable, value string) {
	t.Helper()
	t.Setenv(variable, value)
	if value == "" {
		if err := os.Unsetenv(variable); err != nil {
			t.Fatal(err)
		}
	}
}

func setTimeoutFlag(t *testing.T, timeout time.Duration) {
	t.Helper()
	given := flag.Lookup("test.timeout").Value.String()
	t.Cleanup(func() {
		if err := flag.Set("test.timeout", given); err != nil {
			t.Error(err)
		}
	})
	if err := flag.Set("test.timeout", timeout.String()); err != nil {
		t.Fatal(err)
	}
}
