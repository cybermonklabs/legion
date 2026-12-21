package indexupkeep

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Overdue reports the maintenance warning: a cycle that has been due for longer than age, the
// cycle deadline, measured from the time it became due, which the record keeps across restarts.
// The pass logs the overdue line at each pass while it holds, and the cycle runs on. With no cycle
// due it is not.
func Overdue(dueAt, now time.Time, age time.Duration) bool {
	return !dueAt.IsZero() && now.Sub(dueAt) > age
}

// Failing reports the telemetry warning: a gauge with no good reading for longer than age,
// measured from its last good reading, or, for a gauge that has never answered (goodAt nil), from
// the first pass that read it with its configuration; the record keeps both across restarts. With
// no first pass recorded it is not.
func Failing(goodAt *time.Time, firstPassAt, now time.Time, age time.Duration) bool {
	from := firstPassAt
	if goodAt != nil {
		from = *goodAt
	}
	return !from.IsZero() && now.Sub(from) > age
}

// warn logs the two warnings the deployment alerts on, at each pass while each holds: the overdue
// warning of each named table whose cycle has been due longer than the cycle deadline, with its due
// time and what last held it, which the record keeps across restarts; and, where a gauge is
// configured, the telemetry warning of a gauge with no good reading for longer than the failing
// age, measured from its last good reading or, for one that never answered, from the first pass with
// its configuration.
func (u *Upkeep) warn(ctx context.Context) error {
	var now time.Time
	if err := u.store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return fmt.Errorf("read the database's clock: %w", err)
	}
	tables, err := u.readTables(ctx)
	if err != nil {
		return err
	}
	deadline := u.config.CycleDeadline
	for _, name := range sortedKeys(tables) {
		row := tables[name]
		if row.cycleDueAt == nil || !u.namedQualified(name) || !Overdue(*row.cycleDueAt, now, deadline) {
			continue
		}
		held, heldAt, heldReading := heldFields(row.held)
		u.log().Warn(LineOverdue, "table", name, "due_at", row.cycleDueAt.UTC().Format(time.RFC3339Nano), "deadline", deadline,
			"held", held, "held_at", heldAt, "held_reading", heldReading)
	}
	if u.gauge == nil {
		return nil
	}
	state, err := u.readState(ctx)
	if err != nil {
		return err
	}
	var first time.Time
	if state.firstPassAt != nil {
		first = *state.firstPassAt
	}
	if !Failing(state.goodAt, first, now, u.config.FailingAge) {
		return nil
	}
	fields := []any{"gauge", state.gauge, "last_error", ""}
	if state.gaugeError != nil {
		fields[3] = *state.gaugeError
	}
	if state.goodAt != nil {
		fields = append(fields, "last_good_at", state.goodAt.UTC().Format(time.RFC3339Nano))
	} else {
		fields = append(fields, "never_answered", true)
	}
	fields = append(fields, "first_pass_at", first.UTC().Format(time.RFC3339Nano), "failing_after", u.config.FailingAge)
	u.log().Warn(LineGaugeFailing, fields...)
	return nil
}

// heldFields is what a table's held names for the overdue line: its reason, when it was written,
// and the whole record; "none" where nothing held the cycle.
func heldFields(raw []byte) (reason, at, reading string) {
	if raw == nil {
		return "none", "", ""
	}
	var held struct {
		Reason string `json:"reason"`
		At     string `json:"at"`
	}
	_ = json.Unmarshal(raw, &held)
	return held.Reason, held.At, string(raw)
}
