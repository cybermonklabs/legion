# Tester's #12513 runs at c9e37145

Head `c9e37145a597fc6f4617bc6a03ade553a1c636a8`, one commit on `5018ff4c`.
The rules are the architect's [ea208ec1](dispatch://INFRA-9352/comment/ea208ec1-fd64-4244-9d13-d9f70bd3cb73) and [aae758d1](dispatch://INFRA-9352/comment/aae758d1-58e6-408f-951e-1a4dbbb5fc21).

Every run is in the pod with `go test -race -count=1 -v`.
The attacks and runners are on `scratch/INFRA-9352-tester`: `send/tester_c9e3_attack_test.go` (listener), `send/tester_c9e3_session_attack_test.go` and `send/tester_damaged_key_attack_test.go` (store), `send/main-only/` (main `a1e28d8b` variants), and the runners `send/run-c9e3.sh`, `run-c9e3b.sh`, `run-c9e3c.sh`, `run-c9e3d.sh`, `run-12513-next.sh`.
Logs: `send/rc9e37145/` (guards), `send/rc9e37145-extra/`, `send/rc9e37145-b/`, `send/rc9e37145-c/`, `send/rc9e37145-d/`.
The first run's `rc9e37145-extra/listener-5018ff4c.log` waited on the handover row's unread message, which `5018ff4c` never hands over, and I stopped it; the handover rows ran again with no wait for that message in `rc9e37145-c/`. Some log line numbers are a few lines off the current test files, which gained rows and imports after those runs.

## Findings

Each of the reviewer's and the architect's orders that the change fixes passes here and fails at `5018ff4c`: the damaged keyed record (store and handover through the listener), the omitted-capabilities skip, the lagging-copy skip and the newer build's field.

No finding at this head.

For the architect, three results the change states or shares with main, not findings:

- **The head's empty-topics skip is reachable through the routes** (section 4): the session's DELETE during a held registration leaves its record at `"topics":[]` and refuses that registration; the registration's retry, held, meets a second DELETE; the head answers it 200 while the row is gone (404), and the record holds T. `5018ff4c` gives the same. This order shows no departure from main [INFERENCE from main's code, not run]: main's first DELETE stores the record's topics as `null` (its control row in the store test reads `[]string(nil)`), and main's skip compares `null` with the gone row's `nil` as equal, so its held registration would also answer 200. The store departure needs a record at `"topics":[]` with no row, which this order does not give main.
- After one interest change has written the entry's capabilities, a held same registration with omitted capabilities lands an unsubscribed T: the same-registration skip the architect accepted as main's (aae758d1); I did not run it on main.
- A listener whose copy lags the leader rewrites a damaged record without the newer build's fields, as the change states.

## (1) A damaged keyed record

**In the store** (`TestTesterObserveAnInterestWriteOverADamagedKeyedRecord`): a keyed record (key, proof hash, principal `ada@example.com` recorded, scope `PUB`) in chunks; a chunk deleted; an interest write under an entry with projects `ACME, PUB`, admission `the-entrys-admission`, title and capabilities of its own; then an admission of the same principal presenting another key and no proof.

- At the head the rewrite keeps the head's key, proof hash and principal (recorded), and the leader's record holds scope `{projects: [ACME, PUB], principal: ada@example.com, registration: the-entrys-admission}` with the entry's title and capabilities. The other key with no proof gets the stored key and hash and no fresh proof (`rc9e37145-b/key-c9e37145.log`).
- At `5018ff4c` the rewrite stores no key, no hash and no principal, the scope has no principal, and the other key gets a fresh proof (`rc9e37145-b/key-5018ff4c.log`): red.
- Control, the record whole: the stored key and no proof at both heads.
- Main `a1e28d8b` (the main-adapted copy in `send/main-only/`) also keeps the key, hash and principal (`rc9e37145-extra/session-main.log`).
- My first run of this probe failed only on the scope's `registration`, because it read a fresh store's copy. The listener's cache drops a scope's admission token (`sharedScopeExtra` builds the scope from projects and principal alone), on main as here; the bucket holds it. The probe now reads the leader's record.

**Through the listener** (`TestTesterAttackAHandoverOfASessionWhoseDamagedRecordAnUnsubscribeRewroteStands`, the gate rig on a server with a 64 KiB max payload): a replaced session registers as a person with 24 long topics, so its record is chunked; a chunk is deleted; the session unsubscribes one topic through the route; the session then holds a role, gets an unread direct message and an unread role message, and stops; a claimant of the same person claims a role naming it.

- At the head, after the unsubscribe a fresh store reads the record with principal `person:ada@example.com` recorded. The claim warns only of the old role form, the claimant receives the unread direct message and not the one the session read, and the role's kept lane holds the role message once (`rc9e37145-c/handover-c9e37145.log`).
- At `5018ff4c` the rewrite leaves no principal, and the claim warns "no message of ses_gate_replaced is handed over to this session: the record of ses_gate_replaced names no principal that a registration through a listener of this build recorded"; the claimant receives nothing and the kept lane holds no copy (`rc9e37145-c/handover-5018ff4c.log`): red.
- Control, no chunk deleted: the handover stands at both heads.

## (2) The two skip orders

**Omitted capabilities, through the routes** (`TestTesterAttackAnOmittedCapabilitiesRegistrationDoesNotSkipTheUnsubscribeBeforeAHeldOne`): a registration with no `capabilities` field and topic `keep`; a second registration of the same title, also with none, adding T, held after its row and entry are written; the session's unsubscribe of T.

- At the head the unsubscribe answers 200, the held registration answers 503, and the record ends with the agent subject and `keep`, without T, and capabilities `[]` (`listener-c9e37145.log:244`).
- At `5018ff4c` the held registration answers 200 and the record ends with T (`listener-5018ff4c.log:126`): red.
- Control, no unsubscribe: T lands at both heads.
- Reported, not asserted: once one interest change has written the entry's `[]` over the record's `nil` (an unsubscribe of a topic never followed), the same order lands T at the head (`listener-c9e37145.log`, `observe_capabilities_written_once_then_unsubscribe_T`). That is the same-registration skip the architect accepted as main's (aae758d1), as in my `same_title_unsubscribe_T` row. I did not run it on main: main has no `newSnapshotRig`. Main's `writeWithin` skips its write where the cached record encodes equal to the new one, which it does here once the record holds the entry's `[]` [INFERENCE from the code].

**A lagging copy, in the store, with a real lag** (`TestTesterAttackALaggingCopyDoesNotSkipTheInterestWriteBeforeAHeldRegistration`): the store's watcher receives the leader's newer revision but its apply is held (the package's `holdingCache`), so the copy holds the earlier revision. A same-registration admission adding T at the newer revision, the interest change for the unsubscribe of T, then the held registration's write.

- At the head the interest change writes (revision 2 to 3), the held registration answers `ErrRecordWrittenSince`, and T does not land (`session-c9e37145.log:41-42`).
- At `5018ff4c` the interest change skips (revision stays 2) and T lands (`session-5018ff4c.log:51-52`): red.
- Control, the copy current: the change skips and T lands at both heads, so the lag alone makes the difference.

The guard rows' `no_record` and cached-count failures are the architect's decisions (aae758d1); I ran neither on main in this pass.

## (3) A cached chunked record with a newer build's field

Across two stores on one server, as two listeners hold (`TestTesterAttackASecondListenersRewriteOverADamagedRecordKeepsANewerBuildField`; each store has its own watcher and copy, on one NATS connection): a newer build's record holding a field this build does not know; a registration through store A stores it in chunks with that field; a chunk is deleted; then the interest change runs through store B, which learned the field only from its watch.

- The test first checks that A's registration stored the field before the chunk is deleted; that check passes at both heads (`rc9e37145-d/second-*.log`).
- At the head the rewrite through B keeps the field and the principal (`rc9e37145-c/second-c9e37145.log`, `rc9e37145-d/second-c9e37145.log`).
- At `5018ff4c` it keeps neither (`rc9e37145-c/second-5018ff4c.log`, `rc9e37145-d/second-5018ff4c.log`): red.
- Reported, not asserted: where B's copy has not applied the registration's revision (its apply held), the rewrite at `c9e37145` keeps the principal from the record's head chunk and drops the field. That is what the change states: it keeps only the fields the copy holds of the revision the leader holds.

## (4) The PR's second "not proven" item: an empty record and no row

**In the store** (`TestTesterObserveAnInterestChangeWithNoRowOverAnEmptyRecordBeforeAHeldRegistration`): a registration whose record holds `"topics":[]`, a second admission of the same registration, the interest change with no topics (the row gone), then the held registration's write adding T.

| Row | Head `c9e37145` | `5018ff4c` | Main `a1e28d8b` |
| --- | --- | --- | --- |
| Row gone (`nil` topics) | no write; T lands | no write; T lands | writes (revision 2); the registration answers `ErrRecordWrittenSince`; T does not land |
| Row emptied (`[]` topics) | no write; T lands | no write; T lands | no write; T lands |
| Control: the record holds a topic, row gone | writes; T does not land | writes; T does not land | writes; T does not land |

So the departure the PR body names is real in the store: with the row gone, main fences the held registration and the head lets T land.

**Through the routes** (`TestTesterObserveADeleteDuringAHeldSameRegistrationOverAnEmptyRecord`): a first registration with no topics, a held same registration adding T, and `DELETE /v1/interests/<session>` during the hold (a variant makes the row undecodable first).

- In every delete row, at both heads, the delete answers 204, the held registration answers 503 and T does not land, with `self_subscribed` true or false and with the row undecodable or not; in the two rows with no delete the held registration answers 200 and T lands (`rc9e37145-b/empty-*.log`).
- These rows never meet an empty record: every registration's row and record hold the session's own agent subject (`api.go:3232` adds it to the requested topics), `self_subscribed` false included.

**Through the routes, the order a fresh reader proposed** (`TestTesterObserveARegistrationAfterADeleteLeftTheRecordEmptyThenADeleteDuringItsHold`, `rc9e37145-d/again-*.log`): a first registration; a held registration adding T with a DELETE during its hold, which leaves the record at `"topics":[]` and answers the registration 503; then the same registration again, held, with a second DELETE during its hold.

- At the head the second DELETE answers 204, the held registration answers **200**, the row reads 404, and the record holds the agent subject and T.
- `5018ff4c` gives the same.
- Control, no second DELETE: the registration answers 200 and row and record hold T, at both heads.
- Main: I could not run this route test there (no `newSnapshotRig`). Its first DELETE stores `null` topics, not `[]` (`rc9e37145-extra/session-main.log`, the control row), and its skip compares encodings, so it would skip the second write too and answer 200 [INFERENCE from the code].

## (5) A damaged head of another principal than the entry's registration

In the store (`TestTesterObserveADamagedHeadOfAnotherPrincipalThanTheEntrysRegistration`): a keyed record of `grace` (recorded, scope `PRIV`, a PRIV title and capability) in chunks, a chunk deleted, then an interest change under an entry of another registration (projects `PUB`, admission `the-other-admission`), as a registration through a listener whose bucket was not open leaves. I could not build this order through the routes: a registration through a listener with the bucket open clears the other principal first.

- At the head the rewrite stores principal `grace` recorded, scope `{projects: [PUB], principal: grace, registration: the-other-admission}`, the entry's title and capabilities, and grace's key and hash (`rc9e37145-extra/session-c9e37145.log`, `a_chunk_deleted`). The test asserts only that grace's PRIV title and capability are not left beside the PUB scope; her key, hash and principal stay, as the change states for any damaged head.
- Admissions as `grace` and as `ada` presenting another key and no proof each get grace's key and hash and no fresh proof; the control over the whole record gives the same answers, so the deleted chunk changes no key outcome.
- At `5018ff4c` the rewrite stores no principal and no key, and both admissions get a fresh proof for the other key.

## Guards

Every earlier attack and PR row ran again (`send/rc9e37145/`, `run-12513-next.sh c9e37145 5018ff4c`):

- My 23 listener attacks: 20 pass at the head. The three that fail fail at `5018ff4c` too, and each is a case the architect decided or the PR body names: `no_record` (the interest change over no record writes the entry's registration, aae758d1), the cached damaged record's count (main's cache), and `same_title_unsubscribe_T` (the same-registration skip main shares).
- The touch attack (4 subtests) passes at both heads.
- The 19 earlier listener rows and the changed listener row pass at the head (104 subtests); the 4 changed `internal/session` tests pass (14 subtests); the 2 bus probe rows pass.
- The PRIV-reading attacks pass at the head: no route showed a PRIV field to a token without PRIV.

## The PR's rows against `5018ff4c`'s code

`5018ff4c`'s code with this head's four changed test files (`rc9e37145-c/prrows-*.log`):

- `TestAnInterestChangeOverADamagedRecordKeepsItsRegistrationKeyAndPrincipalUnderTheEntrysScope`: the damaged row's three subtests fail; the control passes.
- `TestAnInterestChangeOverADamagedRecordKeepsTheNewerBuildsKeysTheStoreHoldsForIt`: the damaged row fails; the control passes.
- `TestAnInterestChangeInsideTheRefreshAgeSkipsItsWriteOnlyForTheEntrysOwnRegistrationAndTopics`: the omitted-capabilities and earlier-revision rows fail; the other rows and the control pass.
- `TestTheHandoverGateJudgesASessionWhoseDamagedRecordAnInterestChangeRewroteByItsPrincipal`: the damaged row fails; both controls pass.
- `TestARewriteOfAKnownSessionRecordKeepsANewerBuildsKeys` passes, as before this push.

## Not run at this head

- The mutation controls: the PR's rows above, run against `5018ff4c`'s code, serve in their place.
- CI: I did not read it.
