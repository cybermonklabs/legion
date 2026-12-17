package indexupkeep

import (
	"testing"
	"time"
)

// TestATableThatLeavesTheSettingGetsItsOptionReset (cf-rebuild a): once a named table's cycle has
// completed with its option off, an upkeep whose setting no longer names it resets the option to
// its default at its first pass, logs the reset done, and removes the table's rows from the record.
func TestATableThatLeavesTheSettingGetsItsOptionReset(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	first := h.buildWith(Config{Tables: named(t, "public.leaving")})
	h.graphTable("leaving", true, "a")
	h.cycleOf(first, "leaving")
	if option := h.option("leaving"); option != "off" {
		t.Fatalf("after its cycle the named table's option reads %q, want off", option)
	}
	h.upkeep = h.buildWith(Config{})
	h.passAndSettle()
	if option := h.option("leaving"); option != "" {
		t.Errorf("the first pass after the table left the setting left its option %q, want it reset", option)
	}
	changed := h.linesWhere(LineOption, "table", "public.leaving")
	if len(changed) != 1 || h.field(changed[0], "action") != "reset" || h.field(changed[0], "outcome") != "done" {
		t.Errorf("the option lines are %q, want one reset, done", changed)
	}
	if tables, indexes := h.recorded("leaving"); tables != 0 || indexes != 0 {
		t.Errorf("the record holds %d and %d row(s) of the table, want none", tables, indexes)
	}
}

// TestAnOptionChangeThatMissesItsLockIsTriedAgain (cf-rebuild a): with a 200 ms option wait, the
// reset of a table that left the setting, while a session of the test's own holds the table's SHARE
// UPDATE EXCLUSIVE lock, gives up within a few seconds, logs lock_not_taken, keeps the option and the
// table's rows; once the lock is free, the next pass resets it.
func TestAnOptionChangeThatMissesItsLockIsTriedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	first := h.buildWith(Config{Tables: named(t, "public.locked")})
	h.graphTable("locked", true, "a")
	h.cycleOf(first, "locked")
	h.upkeep = h.buildWith(Config{OptionWait: 200 * time.Millisecond})
	release := h.slow("locked")
	began := time.Now()
	h.passAndSettle()
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the pass whose reset missed its lock took %v, want it bounded by the 200 ms wait", took)
	}
	changed := h.linesWhere(LineOption, "table", "public.locked")
	if len(changed) != 1 || h.field(changed[0], "action") != "reset" || h.field(changed[0], "outcome") != "lock_not_taken" {
		t.Fatalf("the option lines are %q, want one reset, lock_not_taken", changed)
	}
	if option := h.option("locked"); option != "off" {
		t.Errorf("after the missed reset the option reads %q, want off still", option)
	}
	if tables, _ := h.recorded("locked"); tables != 1 {
		t.Errorf("after the missed reset the record holds %d row(s) of the table, want it kept", tables)
	}
	release()
	h.passAndSettle()
	changed = h.linesWhere(LineOption, "table", "public.locked")
	if len(changed) != 2 || h.field(changed[1], "outcome") != "done" || h.option("locked") != "" {
		t.Errorf("once the lock was free the option lines are %q and the option reads %q, want a second reset, done, and unset", changed, h.option("locked"))
	}
}
