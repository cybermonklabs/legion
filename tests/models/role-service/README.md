# Role service model

This model states the rules by which Envoy's role service gives a role one holder, keeps the role's messages until the holder confirms them, and tells the sender of each message that ends unread.
It covers ordinary running and the loss of one store, for one role, two sessions, two replicas, two messages and one destination.
The listener's own claims have a model of their own, [role-epoch](../role-epoch/).

## What stands for what

- **An act** reads and decides in one step. Then it does its writes one by one, in the order of the list for its kind, such as `CLAIM_WRITES`. At most two acts are under way, one for each replica. A crash can come before each write. A repeat of the call or the next minute pass then starts a new act.
- **A message** has at most one copy in the mailbox, and `stored` counts its copies, so it numbers the newest one.
  The outcome holds the answer of the send and at most one end, with the number of the copy that the end was decided for.
  A copy that is stored where no end stands starts a generation of the message, and its sender waits for one end of it.
  `received` and `told` say how the current generation ended.
  `readBy` is the session whose receipt confirmed the newest copy, and `readAt` the epoch under which it read. `readers` are the sessions whose receipts confirmed the copies that a repeat replaced, and `anewFor` is the session that held the role when the newest new copy was decided.
- **The end of a copy** is decided once, in the write `DECIDE`, which reads the outcome again and does what `Outcome.EndFor` says.
  Where no end stands, the act writes its own end for its copy, but only while that copy is stored at its number.
  Where the end stands for this copy, the act takes that end and finishes it.
  Where the end stands for an earlier copy, a send stored this copy again after that end, and the act only deletes it.
  Where the end stands for a later copy, the act does nothing more.
  Then the act tells the sender, notes the gap in the lease and deletes the copy, as far as the end needs each of these writes, with a crash possible before each.
- **Who decides an end:** a receipt decides in a step of its own, so that it can come late.
  A refusal and the pass decide as they read the copy, since `DECIDE` reads the outcome again.
  So a receipt, a refusal and the pass each take an end that an act before them decided and left undone.
  A send that finds an end recorded answers from it, and finishes that end for a copy that is still stored.
  A send that finds a copy but no outcome stores its copy after its read, so the copy can be stored again after an end.
- **A repeat after a receipt** is decided anew while the role is held by nobody or by a session that confirmed no copy of the message, under any epoch, as `rolelease.Send` does.
  The write `RENEW` names a new copy in place of the confirmed one, as the engine writes the new copy's name and the readers into the outcome of the first copy. Then the act stores the new copy and records its outcome, as a send does.
  A refusal of that decision writes nothing, so a later repeat is decided anew again.
  A repeat that finds a named new copy with no outcome, because the act that named it stopped, answers from the first copy while one of the `readers` holds the role. The model keeps no answer of the first copy apart, so the step says `first stored`. Else the repeat decides the new copy as a send with no outcome, and records no refusal.
  The model finishes the replaced copy when `RENEW` names the new one, since a message has one copy in the model. The engine finishes it after the new outcome, and until then its read of the mailbox hands out no copy whose end stands (`Box` in `rolemailbox.go`). An act that still had to store or record the replaced copy ends at `RENEW`, as its write of the old outcome would find another write first.
- **An act that takes an end** finishes it just as the act that decided it would, as `Box.finish` does: it reads only the end that stands and its own copy number.
  So two replicas can have the same act under way, and `twin` marks the second of them, since a set holds each act once.
- **An old read:** the store takes a write of the lease or of the key only over the record that the act read. So an act ends once another act has written that record. A delete of a copy names the number of the copy.
- **The epoch** has no clock in microseconds. The clock counts as higher than each epoch given so far. That the clock of a replica is right is a rule outside this model.
- **Time** is no state. Each decision that reads it has a free choice: whether the holder has been silent for a live window, and whether one has passed since a hand-back or since a mark ended. So a holder can go silent and come back between any two steps. A copy can be 72 hours old at any time.
  So the pass can end any copy at any time, and it finishes each end that stands.
- **The age of an outcome:** the step `age` forgets the outcome of a message, its answer and its end, as 72 hours after its last write.
  The pass finishes each end an hour before that, so `age` comes only while no copy of the message is stored.
  Unlike a lost store, it ends no act under way.
- **A suspension** is the mark, then the key, then the look into the mailbox and the answer to the owner. The session runs until its owner hears that none waits. To resume it, the owner starts the session first, and ends the mark once it runs.
- **The destination** is no step, since nothing else reads what it has seen. In each state the property tries each pair of holders: an effect of the later one arrives, and then one of the former.
- **A lost store** starts empty. It ends each act under way, because a write goes out only on the connection that made its read.
- **`said`** is the answer or the write of the last step, for a person who reads a trace and for the replay. No rule and no property reads it, and the checker's view leaves it out.

## Properties

| Property | Claim |
| --- | --- |
| `noMessageEndsUntold` | Each generation of a message that had a copy stored has a copy in the mailbox, was received, or its sender was told. The outcome `stored` stands only for a message that had a copy. A loss of the mailbox is the one exception. |
| `theFirstEndDecides` | No generation is both received and told. A told sender heard the end that stands, and a received generation has the end `confirmed` of the copy that was received. |
| `noEffectOfAFormerHolder` | A destination that took an effect of a holder takes no effect of an earlier holder after it. |
| `noActOfAFormerHolder` | A read, a receipt or a refusal that starts after the lease of a new holder was written gives no page and changes nothing. |
| `noSuspendedRoleLost` | An owner heard that none waits, and a lease or a key gave its session the role as the engine had read it. While the mark stands, no soft claim that starts later takes the role, unless the session has asked for its release or another session got the role in between. |
| `noSecondCopyForAReader` | A session that confirmed a copy of a message confirms no new copy of it that was decided while that session held the role, also after it gave the role back and claimed it again under a new epoch. |
| `noAgentShutOut` | A running session that holds the role by its last answer may act, or hears "claim again" and then wins its soft claim. A role that nobody holds by the answers goes to the first soft claim. |

**`theFirstEndDecides` accepts one case.**
A loss of the outcomes forgets the end that was decided, while a copy can still be stored.
The next act then decides the end of that copy again, and its sender can hear of a second end.
The model counts a copy that outlives its outcome as a new generation, so the property does not compare the two ends.

**`noSecondCopyForAReader` accepts two cases.**
The role has one mailbox, and a copy in it goes to whoever holds the role when it is read.
A repeat of a session's message while nobody holds the role stores a new copy for nobody, and a session that confirmed a copy before can claim the role and read it.
A new copy that its holder left unread can also reach a session that confirmed a copy before and claims the role next.
The property leaves out both, since `anewFor` is not the session that reads such a copy.

**`noAgentShutOut` accepts one case.**
It needs a key written from an old read of the lease, or a lease written from an old read of the key, and a loss of the leases before the next minute pass.
For example, the pass reads that a marked session holds the role and that its key is missing. A hard claim of the other session wins and is answered, and then the pass writes the key.
The next pass deletes that key. If the leases are lost before it, the key keeps the role for the marked session, and the other one hears who holds it.
The case ends with a hard claim, or one live window after the mark has ended. `crossed` marks exactly such a key.

**`noSuspendedRoleLost` leaves out one case.**
The owner's answer covers the epoch that the engine had read, and no later one. The case needs a session that runs while its mark stands, and a loss of the leases before the next minute pass.
For example, the owner starts a suspended session, which releases its role and claims it again before the mark ends. Its new epoch has no key yet. If the leases are lost now, a soft claim of the other session takes the role.
The same happens if a hard claim took the role and the session won it back.
The case ends with the next pass, which writes the key for the new epoch. After such a loss the other session holds the role, and the first one hears so at its next call.

**The model rests on one rule for the clients:** a session has one call for its role under way at a time.
If its release has no answer, it repeats the release and does not claim. It does not ask for a release while its claim is under way.
Otherwise an owner can hear that none waits for a role whose key a half-done release has deleted.

## Bounds

`BUDGETS` bounds the messages, the sends, the new holders, the suspensions and the lost stores of one behaviour. Calls, passes and crashes have no bound.
Only a send stores a copy, so the sends also bound the copy numbers, the generations and the steps `age`. A repeat that is decided anew stores a copy, so it counts as a send.

**`ci`** visits every state of three settings, the instance in `role_service_ci.qnt`:

| Messages | Sends | New holders | Suspensions | Lost stores |
| --- | --- | --- | --- | --- |
| One from a daemon | 2 | 2 | 0 | 1 |
| One from a session | 1 | 2 | 1 | 0 |
| None | 0 | 3 | 1 | 1 |

So `ci` leaves out a third holder beside a message, and a second send or a daemon's message beside a suspension.
It also leaves out two messages at once, a second send of a session's message, and a lost store beside a message and a suspension at once, which `deep` covers.
So at `ci` only the daemon's message is decided anew, after its first copy was confirmed.
A lost store meets a message in the first setting and a suspension in the third. In the second setting, a lost store makes 2.5 times the states, and nearly doubles those of `ci`.
Each message has its own copies, outcome and end, so two messages meet only in the two acts that the replicas can have under way.

`role_service_ci.qnt` holds no other instance, because each check at `ci` loads the whole file, and the planted faults run one after another.
`role_service_checks.qnt` holds the instances of `deep` and of the replay.

The simulator meets `keptThroughALoss` in about one run in 2,000 of the third setting, since it needs the one suspension and the one lost store in the right order. So at `ci`, TLC decides that witness.

**`deep`** takes samples of one setting that holds them all, with up to 5 new holders, 4 sends, 2 suspensions and 2 lost stores. A role whose lease and key were both lost is an accepted loss there.

## Planted faults

Each patch in `faults/` breaks the property that the [manifest](../manifest.json) names for it.
The simulator finds a counterexample for 7 of the 21.
The other 14 need an order that it does not meet by chance.
`role_service_test.qnt` holds such an order for each as a scripted run.
The run passes on the model, and on the patched model the broken property fails in an `expect` of its own.

Eight of these runs play the order of an engine test, five in [`pass_test.go`](../../../packages/envoy/internal/roleservice/pass_test.go) and three in [`renew_test.go`](../../../packages/envoy/internal/roleservice/renew_test.go):

| Run | Engine test | Order | Fault |
| --- | --- | --- | --- |
| `storedAgainAfterItsReceiptTest` | `TestARepeatThatStoresItsCopyAgainAfterTheReceiptLeavesNoCopyToHandOut` | A send stores its copy again after the receipt of the copy. | `end-of-an-earlier-copy-is-ignored` |
| `receiptLeftUndoneTest` | `TestAReceiptWhoseServiceStopsBeforeTheDeleteIsFinishedBeforeItsOutcomeGoes` | A receipt decides and stops, and the pass finishes its end. | `standing-end-is-not-finished` |
| `refusalLeftUndoneTest` | `TestAnEngineThatStartsFinishesARefusalThatAnotherLeftUndone` | A refusal decides and stops, and the pass finishes its end. | `standing-end-is-not-finished` |
| `lateReceiptOfAnOldCopyTest` | `TestAReceiptOfAnOldCopyDecidesNothingForTheNextOne` | A receipt decides late, after the outcome went by its age and the next copy was stored. | `end-without-the-copy-check` |
| `receiptWhileThePassEndsItsCopyTest` | `TestAReceiptThatLandsWhileThePassEndsItsCopyDecidesHowTheCopyEnds` | A receipt decides while the pass ends its copy. | `notice-before-the-end-is-decided` |
| `renewedForItsReaderTest` | `TestARepeatAfterItsReaderClaimedTheRoleAgainStoresNothing` | A session confirms the copy, hands the role back and claims it again under a new epoch, and the repeat stores nothing. | `repeat-renews-by-the-epoch` |
| `renewedForAnEarlierReaderTest` | `TestARepeatStoresNothingForAnEarlierReaderThatHoldsTheRoleAgain` | The next holder gets one new copy and confirms it, and the first reader claims the role again: the repeat stores nothing. | `repeat-forgets-the-earlier-readers` |
| `firstAnswerWhileItsReaderHoldsTheRoleTest` | `TestANewCopyWhoseStoreWasLostWaitsWhileItsReaderHoldsTheRole` | A repeat names a new copy and stops, and the first reader claims the role again: the repeat hears the first answer. The next session then gets the new copy. | `new-copy-stored-for-a-reader` |

`repeat-renews-by-the-epoch` is the rule before the session was recorded: a repeat was decided anew whenever the holder's epoch was not the epoch of the receipt.

## The rules follow the model

`TestTheRulesFollowTheModel` in [`modelreplay/roleservice`](../../../packages/envoy/modelreplay/roleservice/) takes traces of `role_service_replay`.
For each step it gives the state before the step to the function of [`rolelease`](../../../packages/envoy/rolelease/) that decides such a step, and compares the decision with what the model did. No engine runs.
The traces are short and start in any mix of a lease, a key, marks and messages, with ends of each kind for either copy number.
A receipt, a refusal or the pass may start with an end under way, whose `DECIDE` comes next, so that each end is decided often.
Half the starts aim at a repeat that is decided anew: a session that runs holds the role, and each message has a confirmed copy that only the other session read. The test fails if any comparison in its list is made fewer than 10 times.
Random traces from an empty store hardly ever reach a role that only a key holds, so a wrong rule for it would pass.
Where a time does not matter to the model, such as the presence of a suspended session, the replay asks the function for both times and expects the same decision.

| Step | Function |
| --- | --- |
| A claim | `Claim` |
| A read, a receipt or a refusal | `MayAct` |
| A release or a hand-back | `MayAct` and `Release` |
| A send | `Send`, and `NudgeFor` for a message that is stored |
| A repeat decided anew | `Send` with the outcome that the model recorded and the first copy's outcome that names the readers, and `Send` again for the new copy |
| The pass writes a key or deletes one | `TidyKey` |
| The `DECIDE` of a receipt, a refusal or the pass | `Outcome.EndFor` |
| An end that `DECIDE` writes | `EndOutcome`, and `Send` again with that outcome |

The model's look into the mailbox and its answer to the owner have no code yet. They come with the store of the suspend marks, so the replay passes over those steps.

The replay leaves two functions to the tables of `rolelease`, because the model has no step for them:

- `TidyLease`: no lease of the model ends by its age.
- `NudgeFor`, except for one thing: a message that the model calls `delivered` gives one push to the holder and nothing else, and no other message does. The model has no wakes.

The test is a target of its own, `//packages/envoy/modelreplay/roleservice:roleservice_test`, so that each target of the model stays within a minute.

## What the model leaves out

- Texts, projects, principals, links, pages, sizes, pushes, wakes and the key of a group. None of them can break one of these properties.
- A second process of one session. It counts as another session.
- The answer `unavailable`, for a presence, a mark or a store that cannot be read. It decides nothing.
- The promise that no mail stands still. The runs of the engine check it.
- The ids of the copies. A new copy takes its id from the message and the epoch of the receipt before it (`RenewedCopyID`), and the model counts it as the next copy of the message.
