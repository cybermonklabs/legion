# lib/host-records-pi-scenarios.ts

`openPiScenarios(context)` creates the Oh My Pi runner for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
The context supplies the isolated rig, shared scripted model, relay, selection, stack-operation callback and optional `PiAccess` producer.
Local runs install the pinned release and pack candidate/base plugins; pod runs use the verified image's executable and plugin paths.

`PiScenarios extends Scenarios` creates `PiHost` objects and dispatches Pi-owned schedules before falling back to shared runners.
`committed` also requires that the completion says `confirmed`.

Helpers expose journal rows and records, gap-card identity, real person mail and scratch Dispatch outcomes, follows, role tools and running-turn watches.
`restart` kills the real host, clears local controls, runs the supplied between-start action and resumes; pods must receive a new UID.
`again` tests an ordinary republished repeat, while `laterAttempt` directly hands a numbered person attempt to the host when stream rules would hide it.
`told` gives the attempts of a person's message and every answer in its thread, so that a second answer fails a schedule too.
`toldNotKnown` requires a real Dispatch answer without claiming a known command result.
Captures and cleanup use the shared scenario lifecycle; the entrypoint owns model, relay and service lifetimes.
