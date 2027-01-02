# lib/host-records-pi-schedules.ts

The Oh My Pi applicability and runner table used by the [relay proof](../host-records-relay.md).
Each row names a case and schedule, with an optional Pi-specific runner.
A row without that runner uses the shared schedule on `PiHost`, not a skipped case.

`piSchedules` exports selection rows with host `pi` and no runner functions.
`ownPiSchedules` maps `<case>/<schedule>` to the Pi runner when one is needed.
The runner uses the same names to dispatch execution.

The table includes Pi message kinds, side questions, shell commands, role/access transitions, journal stalls and receipt measurements, alongside reusable shared schedules.
Lost-record reconstruction is not selected because Pi records live in the conversation journal.
Claude keeper-specific schedules are not selected either.
The two main proof guides list exact applicable schedules and their required inputs; table membership alone is not a pass result.
