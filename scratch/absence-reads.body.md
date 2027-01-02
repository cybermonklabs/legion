**Outcome:** Dispatch answers about a running agent at once, also while the record that Envoy's read service keeps of itself gives no answer. A list of agents reads that record once, however many agents it names.

**Chain:** stands on #21931. The pull request for the pages follows it.

**Why:** with `DISPATCH_NATIVE_FOLLOWERS=on`, a missing or old presence says that an agent stopped only while that record shows that the service ran (#21931). Two reads of the record were of no use. Both must be gone before the setting is turned on, which is planned for 4 January (INFRA-9354).

**Change:**
- **The presence first.** `Session`, `SessionPlugin` and `Role`, the read of who holds a role, take the agent's presence, and the record only where the agent is not live. Before, they read the record first. Where it gave no answer, that took the one second that an agent's page has to find its session, so the page of a running agent could not connect. This was an open point of #21931.
- **The presence again after the record.** Where the agent is not live, the presence is read once more. A newer record must not judge an older presence. That costs one more read of a presence, and only for such an agent.
- **The listener skips the record where it does not use it.** Dispatch asks the listener about each registered agent that has no presence. For one on Envoy's native path the listener read the record too, and then did not use it: Dispatch judges the absence itself. The listener now reads the record only to judge the recipient of a message.

With the setting off, Dispatch reads no record, as before.

**Left out: the lists do not send `unknown` as an agent's state.** The pages on `main` take every state but `unresponsive` for running, so a silent agent would look as if it were at work, also in a tab that stays open over the release. Without it, a released `dispatch priorities` can still print `takeable at ...` for a claim while nobody can tell whether its holder runs. The server refuses that claim.

**Proven by:**
- **At this head:** RUNS-AT-HEAD
- **At `64bea8c7e366`, before the join with the change of who holds a role.** `Role` did not read the presence first there yet.
  - `go vet` of the three Go packages that this changes, in five tag sets (`20270102T115333Z-64bea8c7e366-d9cc`).
  - The reads in Dispatch, the listener's test server, and the Gazelle and changelog checks: 5 of 5 (`20270102T120933Z-64bea8c7e366-ff01`).
  - The listener, all 20 shards: 20 of 20 (`20270102T121807Z-64bea8c7e366-2ede`).

**Not proven:** a running stack. None sets `DISPATCH_NATIVE_FOLLOWERS`, and none runs the read service yet.

**Rollout:** the listeners first, then Dispatch, and the setting only once both run this release.
- **An older listener beside a new Dispatch** reads the record again for each agent that it is asked about. That is slower and not wrong, since it does not use what it reads.
- **A new listener beside an older Dispatch** gives the same answers as before.

## Verification

- **A list reads the record once:** `TestAListOfMovedSessionsReadsTheServiceRecordOnce` in `internal/dispatch/envoy` runs the real listener with nine agents on the native path. It counts each read of the record that reaches NATS, from Dispatch and from the listener. Without the change it counts ten reads where it wants one (`20270102T114150Z-16a4b2d824bd-33f8`). The same test sends a message that is for a running agent only, and sees that the listener still reads the record there.
- **A live agent needs no record:** `TestALiveSessionIsAnsweredWithoutTheServiceRecord`, in the same package, for `Session`, `SessionPlugin` and `Role`.
- **A presence that gets new after the record is read** still counts: `TestAnOldPresenceFreesNobodyWhileTheReadServiceIsAway` has that case, unchanged.

Checks: `dispatch results --issue INFRA-9354`, at the head of this pull request.
