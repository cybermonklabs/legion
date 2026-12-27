# lib/host-records-pi-follows.ts

Oh My Pi follow, role and access-change schedules selected by the [relay proof](../host-records-relay.md) and, where applicable, the [pod proof](../host-records-pod-kind.md).
Runners take `PiScenarios` and an evidence directory and use real session tools and listener state.

`PiAccess` maps a session ID to a fixture with `before` and `after` phases, readable own and role topics, and `recordedProjects(session)`.
Each phase supplies the listener URL, credential environment and expected projects.
The producer must rotate actual credentials, keep at least one shared readable project, and read recorded projects from the listener rather than return expected fixture values.
The shared access helper supplies this contract, including pod-readable credential files.

Schedules cover session switching, listener-only follows, retained or moved roles, release, missing holders and refused claims.
Owed posts must be shown once after restart; ending a role must remove its exclusive topic without removing the session's own topic.
A read that finds no holder is not itself a successful release.
The local missing-holder and refusal controls mutate only the fixture role claims and hold real listener requests.

Access-change runners require different project lists before and after restart and compare both with the listener's stored registration.
The moved-role variant also transfers the role to a real rival session while the original is stopped.
A missing access producer is a refusal, never a passing schedule.
