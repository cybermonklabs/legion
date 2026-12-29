# lib/host-records-pi-follows.ts

Oh My Pi follow, role and access-change schedules selected by the [relay proof](../host-records-relay.md) and, where applicable, the [pod proof](../host-records-pod-kind.md).
Runners take `PiScenarios` and an evidence directory and use real session tools and listener state.

`PiAccess` maps a session ID to a fixture with `before` and `after` phases, readable own and role topics, and `recordedProjects(session)`.
Each phase supplies the listener URL, credential environment and expected projects.
The producer must rotate actual credentials, keep at least one shared readable project, and read recorded projects from the listener rather than return expected fixture values.
The shared access helper supplies this contract, including pod-readable credential files.

Schedules cover session switching, listener-only follows, retained or moved roles, release, missing holders and refused claims.
For the listener-only follow, the stopped session is registered with the listener once more, as a process of an older release does that keeps no records, and with one topic that the session's own records do not name.
Owed posts must be shown once after restart.
The end of a role must close its exclusive topic for the session and leave the session's own topic open, which the role names too.
The release schedule cuts the session's connection first, so that no owed post shows before the session gives the role up.
It then waits until the listener no longer names the session as the holder, because the release follows the tool's answer.
The end of a role's topic is read from the session's records.
A post stored after it, past the plugin's clock allowance, still reaches the session and must not show.
The plugin keeps a role's topics registered with the listener, so that topic must stay in the listener's row for 12 seconds after the post is answered, which is longer than one heartbeat.
A role that nobody holds is not a successful release: its topic stays while the session's claim waits.
The local missing-holder and refusal controls purge the session's own fixture claim and hold the real claim request.
The start sends that claim from the role that its transcript names, and reads no holder first.
These two sessions beat every 10 seconds, not every second, so that no second heartbeat falls into the hold.
A held card is sent again at the second one, which the usual 90 seconds never reach.

Access-change runners require different project lists before and after restart and compare both with the listener's stored registration.
The moved-role variant also transfers the role to a real rival session while the original is stopped.
A missing access producer is a refusal, never a passing schedule.
