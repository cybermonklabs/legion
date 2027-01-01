-- 20270101051006_drop_unused_event_tables.up.sql
--
-- The runner events of the merge bot, which no release ever stored, and the place of the earlier search for lost CI
-- events.
--
-- No .down.sql: no release at or above the rollback floor uses the tables.
lock table public.merge_bot_runner_event_failures, public.merge_bot_runner_events_parked, public.merge_bot_runner_events,
  public.merge_bot_runner_event_positions, public.ci_loss_interior_scan in access exclusive mode nowait;
-- legion-envoy-v73.0.0 stopped using merge_bot_runner_event_failures.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_runner_event_failures;
-- legion-envoy-v73.0.0 stopped using merge_bot_runner_events_parked.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_runner_events_parked;
-- legion-envoy-v73.0.0 stopped using merge_bot_runner_events.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_runner_events;
-- legion-envoy-v73.0.0 stopped using merge_bot_runner_event_positions.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_runner_event_positions;
-- legion-envoy-v79.0.0 stopped using ci_loss_interior_scan.
-- squawk-ignore ban-drop-table
drop table public.ci_loss_interior_scan;
