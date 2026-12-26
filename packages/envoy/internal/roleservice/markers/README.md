# Role delete-marker collection

Create one `Collector` for each role bucket after the generation driver grants a serving attempt.
Pass that attempt's context to `New` and discard the collector when the attempt ends.
A reconnect, writer hold or recovery must end the attempt even if generation, stream identity and creation time remain unchanged.
The collector cannot identify a byte-identical restored snapshot by polling stream information.

`Run` performs an immediate pass and then starts a pass every 60 seconds.
Each pass has a 30-second deadline.
`Pass` can also be called by an existing attempt scheduler; do not run both schedulers for the same collector.

Each pass uses the canonical pass-start decision to validate the leader's stream bounds and compare-and-set rewrite the checkpoint.
An absent checkpoint, another generation or history, or a frontier beyond the observed tail starts at the stream's first sequence.
The returned stream sequence becomes age evidence only when the write is acknowledged.
The newest retained acknowledgment between 100 and 220 seconds old bounds the headers-only scan.
Age evidence uses the clock's monotonic elapsed time, never a record's stored time.
Evidence occupies a fixed-size array and belongs to this collector alone.

Only canonical marker keys from the collector's own bucket can be purged.
The adapter performs an exact-subject purge ending at the marker's sequence plus one, so a later write survives.
Active values, CONTROL heads and every protected key kind remain untouched.
Each acknowledged purge is followed by a monotone shared-checkpoint commit.
A partial pass retains its acknowledged local prefix but does not count as complete.

Bind the constructor's `counted` callback to `envoy_role_marker_collection_passes_total{bucket}`.
The callback runs only after a complete scan, purge acknowledgments and checkpoint progress within the deadline while the attempt remains active.
Readiness does not call it.
An uncertain or refused checkpoint write adds no age evidence and raises no counter; `Run` retries at its next period without discarding earlier acknowledged evidence.

The canonical `rolelease` package owns checkpoint encoding, validation and normal advancement.
The `jsstore` adapter owns stream inspection, leader reads, named ephemeral headers-only consumers and bounded purges.
This package owns only attempt-local scheduling, age evidence and progress.
