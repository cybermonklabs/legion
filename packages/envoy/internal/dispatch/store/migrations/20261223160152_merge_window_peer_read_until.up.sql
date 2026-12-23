-- Keep the deadline across evaluator restarts and unrelated changes to the window input.
alter table merge_window_decisions add column peer_read_until timestamptz;
alter table merge_window_events add column peer_read_until timestamptz;
