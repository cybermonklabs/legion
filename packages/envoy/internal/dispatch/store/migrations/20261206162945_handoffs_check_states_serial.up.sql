-- 20261206162945_handoffs_check_states_serial.up.sql
--
-- Gives each handoff the serial of its issue's check states (check_state_serials,
-- 20261206090012_check_states) that a `test` handoff was written after: the route first waits
-- until every mark of the issue that was due when it began is settled (api/check_states_fence.go,
-- awaitCheckStatesSettled), then reads the serial under the issue's owner lock in the transaction
-- that writes the handoff and appends its handoff.recorded (api/handoffs.go, recordHandoff), so
-- each check.state_changed event the tester's results caused has a serial at or below it. Null for
-- every other phase, and for a handoff written before this column or by the release before it,
-- which a reader reads as no serial.
--
-- A nullable column with no default, so the alter writes no row and the release before this one,
-- which neither reads nor writes it, keeps inserting handoffs beside this one unchanged
-- (cmd/dispatch/README.md, "Database migrations"). The column and its check are two statements:
-- an inline check is validated at once, which reads every row of the table under the alter's
-- ACCESS EXCLUSIVE lock, while a check added `not valid` writes the catalog alone and still
-- refuses every row written or updated after it. No stored row breaks it, since every one holds
-- null. The census answers 0: the migration refuses no row.
alter table handoffs add column check_states_serial bigint;
alter table handoffs add constraint handoffs_check_states_serial_check check (check_states_serial >= 0) not valid;
