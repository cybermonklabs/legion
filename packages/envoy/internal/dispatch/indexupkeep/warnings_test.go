package indexupkeep

import (
	"testing"
	"time"
)

// TestTheWarningsMeasureFromTheRecordedTimes holds Overdue and Failing to R11's ages, each measured
// from a time the record keeps across restarts and never from anything a process knows of itself,
// which neither function is given: a cycle is overdue once it has been due for longer than its
// deadline, from the time it became due, and not at the deadline itself; a gauge is failing once it
// has had no good reading for longer than the failing age, from its last good reading, or, for a
// gauge that has never answered, from the first pass that read it with that configuration. A good
// reading after the first pass is what the age runs from, so a gauge whose first pass is old but
// which answered lately is not failing. With no cycle due, or no first pass recorded, neither warns.
func TestTheWarningsMeasureFromTheRecordedTimes(t *testing.T) {
	t.Parallel()
	due := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	deadline := DefaultCycleDeadline
	for _, row := range []struct {
		name    string
		dueAt   time.Time
		now     time.Time
		overdue bool
	}{
		{"due for exactly the deadline", due, due.Add(deadline), false},
		{"due one second past the deadline", due, due.Add(deadline + time.Second), true},
		{"due for two days, across restarts", due, due.Add(48 * time.Hour), true},
		{"no cycle due", time.Time{}, due.Add(48 * time.Hour), false},
	} {
		if got := Overdue(row.dueAt, row.now, deadline); got != row.overdue {
			t.Errorf("%s: Overdue = %t, want %t", row.name, got, row.overdue)
		}
	}

	firstPass := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	age := DefaultFailingAge
	goodAt := func(at time.Time) *time.Time { return &at }
	for _, row := range []struct {
		name    string
		goodAt  *time.Time
		first   time.Time
		now     time.Time
		failing bool
	}{
		{"never answered, exactly the age after the first pass", nil, firstPass, firstPass.Add(age), false},
		{"never answered, one second past the age", nil, firstPass, firstPass.Add(age + time.Second), true},
		{"answered 30 minutes after the first pass, one second past the age from the first pass", goodAt(firstPass.Add(30 * time.Minute)),
			firstPass, firstPass.Add(age + time.Second), false},
		{"answered 30 minutes after the first pass, one second past the age from that answer", goodAt(firstPass.Add(30 * time.Minute)),
			firstPass, firstPass.Add(30*time.Minute + age + time.Second), true},
		{"no first pass recorded", nil, time.Time{}, firstPass, false},
	} {
		if got := Failing(row.goodAt, row.first, row.now, age); got != row.failing {
			t.Errorf("%s: Failing = %t, want %t", row.name, got, row.failing)
		}
	}
}

// TestTheSecondOverrunInARowSaysTheCycleNoLongerFitsADay holds the count of consecutive cycles
// that passed their deadline, which the record keeps: each overrun counts once, at the first pass
// past its deadline (NextStatement), and its warning is the plain one at the first and says the
// cycle no longer fits a day from the second in a row; a cycle that completes on time resets the
// count (OverrunsAtCompletion), so an overrun after it is plain again.
func TestTheSecondOverrunInARowSaysTheCycleNoLongerFitsADay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		cycles   []bool // each cycle in order: true where it passed its deadline
		warnings []string
	}{
		{"one overrun", []bool{true}, []string{WarningPassedDeadline}},
		{"two in a row", []bool{true, true}, []string{WarningPassedDeadline, WarningNoLongerFitsADay}},
		{"overrun, on time, overrun", []bool{true, false, true}, []string{WarningPassedDeadline, WarningPassedDeadline}},
		{"three in a row", []bool{true, true, true}, []string{WarningPassedDeadline, WarningNoLongerFitsADay, WarningNoLongerFitsADay}},
		{"two in a row, on time, overrun", []bool{true, true, false, true},
			[]string{WarningPassedDeadline, WarningNoLongerFitsADay, WarningPassedDeadline}},
	} {
		var warnings []string
		overruns := 0
		for _, overran := range row.cycles {
			table := TableState{Name: "public.t", DueAt: cycleDue, Overruns: overruns}
			now := cycleDue.Add(DefaultCycleDeadline - time.Minute)
			if overran {
				now = cycleDue.Add(DefaultCycleDeadline + time.Minute)
			}
			step := NextStatement(table, graphs(), now, DefaultCycleDeadline)
			if step.Failed != overran {
				t.Fatalf("%s: a cycle that overran=%t failed=%t", row.name, overran, step.Failed)
			}
			if step.Warning != "" {
				warnings = append(warnings, step.Warning)
			}
			overruns = OverrunsAtCompletion(step.Overruns, overran)
		}
		if len(warnings) != len(row.warnings) {
			t.Errorf("%s: warned %q, want %q", row.name, warnings, row.warnings)
			continue
		}
		for i := range warnings {
			if warnings[i] != row.warnings[i] {
				t.Errorf("%s: warned %q, want %q", row.name, warnings, row.warnings)
				break
			}
		}
	}
	if WarningPassedDeadline != "passed its deadline" || WarningNoLongerFitsADay != "no longer fits a day" {
		t.Errorf("the warnings read %q and %q, want \"passed its deadline\" and \"no longer fits a day\"",
			WarningPassedDeadline, WarningNoLongerFitsADay)
	}
}
