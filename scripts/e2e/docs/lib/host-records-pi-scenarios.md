# lib/host-records-pi-scenarios.ts

`openPiScenarios(context)` creates the Oh My Pi runner for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
The context supplies the isolated rig, shared scripted model, relay, selection, stack-operation callback and optional `PiAccess` producer.
Local runs install the pinned release and pack candidate/base plugins; pod runs use the verified image's executable and plugin paths.

`PiScenarios extends Scenarios` creates `PiHost` objects and dispatches Pi-owned schedules before falling back to shared runners.
Its model door checks that each marked conversation message sent to the provider already exists in an active host's durable journal, and fails the schedule where the running release has the confirmed calls.
`committed` also requires a `confirmed` completion; a pin without the confirmed-entry API is refused rather than counted as passing.
With `HOST_RECORDS_PI_UNCONFIRMED=1` it requires an `unconfirmed-host` completion instead, so that a run on such a pin says so.
The `expiry` schedules then read the [loss notices](host-records-pi-losses.md), because such a release records no loss.

Helpers expose journal rows and records, gap-card identity, real person mail and scratch Dispatch outcomes, follows, role tools and running-turn watches.
`restart` kills the real host, clears local controls, runs the supplied between-start action and resumes; pods must receive a new UID.
`again` tests an ordinary republished repeat, while `laterAttempt` directly hands a numbered person attempt to the host when stream rules would hide it.
`toldNotKnown` requires a real Dispatch answer without claiming a known command result.
Captures and cleanup use the shared scenario lifecycle; the entrypoint owns model, relay and service lifetimes.
