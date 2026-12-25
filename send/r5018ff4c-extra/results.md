# Tester's #12513 runs at 5018ff4c

Head `5018ff4c3175d00cc8fb43699b901bb477246167`, one commit on `691a4c3c`.
The rules are the architect's [aae758d1](dispatch://INFRA-9352/comment/aae758d1-58e6-408f-951e-1a4dbbb5fc21).

Every run is in the pod with `go test -race -count=1 -v`:

- `send/run-12513-next.sh 5018ff4c 691a4c3c`: every earlier attack, the PR's earlier listener rows, the push's changed `internal/session` rows and the bus rows (logs in `send/r5018ff4c/`);
- the reviewer's items as new attacks at both heads (`send/run-5018-extra.sh`, logs in `send/r5018ff4c-extra/`), and a store-level probe at both heads and main;
- the push's changed `internal/session` rows over `691a4c3c`'s code, a one-off run whose command heads `prrows-prev.log`;
- the two held-write tests again at both heads after a fix to one check (`send/run-5018-held.sh`, `held2-*.log`).

The attacks and runners are on `scratch/INFRA-9352-tester`.

## The reviewer's items

| Item | Test | At `5018ff4c` | At `691a4c3c` |
| --- | --- | --- | --- |
| 1: a first registration held after its row and entry, then the session's own delete of its interests | Mine: `TestTesterAttackAnInterestDeleteDuringAHeldFirstRegistrationLandsNoDeletedTopic` | pass: the delete answers 204 during the hold; the held registration answers 503 (the test fails only on a 200); the record holds no topic | **fail**: the held registration answers 200 and the record holds the deleted topics, the agent subject among them |
| 2: a registration under the record's scope with a changed title and a new topic T, held after its entry, then an unsubscribe of T | Mine: `TestTesterAttackAnUnsubscribeDuringAHeldChangedRegistrationFencesItsWrite`, changed-title case | pass: the unsubscribe answers 200 during the hold; the held registration answers 503 (logged; the test asserts only that T does not land); the record does not end with T | **fail**: 200, and the record ends with T |
| 2, the same with the title unchanged | the same test, same-title case | **fail**: 200, and the record ends with T | **fail**: the same |
| 3: a damaged chunked record rewritten by an interest change | Mine: `TestTesterAttackAnInterestChangeRewritesADamagedChunkedRecordFromTheEntry` | pass: a fresh store reads the record rewritten whole (the row's 28 remaining topics, no removed topic; the entry and the record share the title here, so the run does not show which one the title came from); with the row gone a publish counts 1 on a topic the change left and 0 on the one it took off | **fail**: a fresh store reads no record; the publish counts 0 on both |
| 3, the cached damaged record with no rewrite | Mine: `TestTesterAttackADeletedChunkOfACachedRecordEndsItsCount` | **fail**: the copy still answers the record's 28 topics and the publish counts 1 | pass: the copy answers no record, the publish counts 0 |
| 4: a keyed record (key, proof hash, recorded principal and scope) damaged, an interest write over it, then the same principal presenting another key and no proof | Mine, store level (the chunk deleted by hand, `RegistrationKey` called directly): `TestTesterObserveAnInterestWriteOverADamagedKeyedRecord`; its damaged case only logs | the rewritten record has no key, no hash, no recorded principal and no recorded scope; **another key with no proof is issued a fresh proof** | a fresh store reads no record (by the code, the interest write over a damaged record writes nothing there); the admission keeps the stored key and issues no proof |

My first runs of item 1 (`new-*.log`, and the runner's `attacks-*.log`) could not fail on the refusal: the check wanted the delete answered 200, and the delete answers 204, so at `691a4c3c` only the topic check fired. I fixed that check to any 2xx and ran both new held-write tests again at both heads (`held2-*.log`): the check fails on a 200 answer; the head answers 503 and passes, and `691a4c3c` fails it ("the first registration whose write was held behind a delete answered 204 answered 200; want its refusal"); the other outcomes are as in the table.

Each case's control passes at both heads: the delete-less registration lands with its topics; the changed-title registration with no unsubscribe lands with T; the whole record's rewrite and count; the cached record whole; the keyed record whole keeps its key, and another key with no proof gets the stored key and no proof.

With main `a1e28d8b`'s `internal/session` (the probe written for main's `RecordWithin(ctx, record, sent)`, and seeded through main's registration write), the interest write over the damaged keyed record keeps its key, hash, recorded principal and scope, and another key with no proof gets the stored key and no proof (`key-main.log`).

## Findings

1. **An interest write over a damaged keyed record drops its key and proof hash (item 4, store level: the chunk deleted by hand, the entry built in the test, `RegistrationKey` called directly; no listener registration was driven).** At the head the write rewrites the record from the entry, with no key thumbprint, no proof hash, no recorded principal and no recorded scope. The next admission of the same principal then issues a fresh proof to another key presented with no proof, so the key's continuity is lost. With main's code the same write keeps the key, the hash, the recorded principal and the scope, and the other key gets the stored key and no proof. aae758d1 says the write over a damaged record writes the entry's registration "as main did"; main's write kept these fields. The unrecorded principal is a path the head documents as intended: `role_handover.go:88-89` names "an interest change that wrote the session entry's registration where the bucket held no record or one whose chunks were gone" among the records the handover gate refuses as `principalUnrecorded`. That comment says nothing of the key or the proof hash, so the gap is those two. By the code (`AdmitRegistration` in `known_principal.go`) an admission as any principal takes the unrecorded-principal branch over such a record, so another principal's key would get a fresh proof too [inference]. Main's record in this probe has an empty title because the probe's interest write passes none; main's listener passes the entry's title.
2. **For the architect: with the title unchanged, an unsubscribed T still lands (item 2, my second case).** A second registration with the record's own title, capabilities and scope adds T and is held; the session unsubscribes T (200) during the hold; the held registration then answers 200 and the record ends with T, at both heads. By my reading of the code: aae758d1's skip applies where the record is the standing entry's own registration and the write removes nothing, and here, after the unsubscribe, the row and the record both lack T, so the interest write is skipped and nothing fences the held write; the only difference from the changed-title case, which is fenced, is the title. I infer main's byte comparison skips the same way; I did not run main. The PR body's "Not proven" section already discloses this case and says main skips the same write.
3. **For the architect: without a rewrite, a listener keeps counting a cached record whose chunk was deleted (item 3).** With the watcher's drop removed, the copy still answers all 28 topics and a publish counts the session 1. In the separate rewrite test (the chunk deleted, then an unsubscribe, then the row deleted) the interest change rewrites the record and the count follows the row. aae758d1 removed the drop knowingly; its "no cache can count a damaged record" holds once a write rewrites the record (an interest change, as run here; by the code also a registration) or the listener reads the bucket again [inference].

## Guards

- **My attacks:** the runner ran 23 attack tests at each head (`attacks-*.log`): the 20 of earlier rounds and this round's 3 (the two held-write tests, whose file the extras script had copied into both trees, and the rewrite test, which the runner's chunk-attack file now holds). Of the 20 earlier ones, 18 pass at the head; one fails as finding 3 says, and the other is `TestTesterAttackAnInterestChangeCreatesNoRecordAndOnlyRemovesTopicsOfAnUnscopedRecord`'s no-record case, whose expectation aae758d1 reversed: over no record the head now writes the entry's registration (the entry's title, capabilities and the row's topics, scope `PRIV`, principal not recorded). At `691a4c3c` all 20 pass, and this round's cases of items 1-3 fail.
  - Every attack that reads a record or a list with a token without PRIV passes at the head: in these attacks no PRIV field reaches such a token.
  - Checks that only log and cannot fail: `TestTesterObserveAMachineEntryWithNoHeartbeat`, the PRIV-token controls of the reaper and clean-stop attacks, the overlap attack's PRIV read of the live entry, and item 4's damaged case.
- **The PR's rows:** the runner's 19 earlier listener rows pass at the head (96 subtests, 101 subtest lines with the group lines), and the push's 11 changed `internal/session` rows pass (36 subtests).
  - Over `691a4c3c`'s code those 11 rows fail in 5 tests: the admin delete (no record, missing chunk), the refresh skip (changed title; the same registration with a row topic the record lacks), both damaged-record rewrites (forged manifest, missing chunk), the cached-damaged count, and the no-record write (`prrows-prev.log`).
- **`internal/bus`:** the runner's 2 probe rows pass at the head; my touch attack passes at both heads.

## Not run at this head

- The mutation controls.
- CI: I did not read it.
