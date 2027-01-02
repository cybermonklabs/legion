# Worker launch evidence

Run `python3 scripts/e2e/lib/wake_launch_evidence.py --commit COMMIT TRACE.json` with the commit selected for measurement.
The trace records the tested commit in `commit` and the ordered or unordered observations in `events`.
Keep controller observations in a separate trace.

Each observation gives `at` with a UTC offset and the `issue`, `task`, `attempt`, numeric `launch` and `binding` from the task graph.
A `confirmation` records Dispatch accepting the launch and its binding.
A `process-start` records the independently observed `process` and model `provider` identities.
A `registration` records Dispatch binding the `session` to that launch and process.
A `first-work` records `session`, `process`, `provider` and whether the first delivery `reused` the process.
Keep the original confirmation and observed start when measuring a process adopted at boot or reused for a later launch.

The checker counts starts and first work deliveries separately.
It exits 1 when the revision differs, a start lacks prior confirmation, a delivery lacks a prior matching registration or process, or a started launch has no observed first work.
On success it prints the two counts as JSON.
Keep the raw Dispatch, process and model observations beside the trace so a reviewer can verify the join.
