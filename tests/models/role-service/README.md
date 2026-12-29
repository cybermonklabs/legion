# Role service model

This model states the rules by which Envoy's role service gives a role one holder, keeps the role's messages until the holder confirms them, and tells the sender of each message that ends unread.
It covers ordinary running and the loss of one store, for one role, two sessions, two replicas, two messages and one destination.
The listener's own claims have a model of their own, [role-epoch](../role-epoch/).

## What stands for what

- **An act** reads and decides in one step. Then it does its writes one by one, in the order of the list for its kind, such as `CLAIM_WRITES`. At most two acts are under way, one for each replica. A crash can come before each write. A repeat of the call or the next minute pass then starts a new act.
- **An old read:** the store takes a write of the lease or of the key only over the record that the act read. So an act ends once another act has written that record. A delete of a copy names the number of the copy.
- **The epoch** has no clock in microseconds. The clock counts as higher than each epoch given so far. That the clock of a replica is right is a rule outside this model.
- **Time** is no state, with one exception. Each decision that reads it has a free choice: whether the holder has been silent for a live window, and whether one has passed since a hand-back. So a holder can go silent and come back between any two steps. A copy can be 72 hours old at any time. The exception is the live window after a mark has ended. Its end is a step, since a property holds until then.
- **A suspension** is the mark, then the key, then the look into the mailbox and the answer to the owner. The session runs until its owner hears that none waits. To resume it, the owner starts the session first, and ends the mark once it runs. For one live window after that nobody knows whether a silent session comes back: a soft claim and a daemon's send hear `unavailable`, and neither changes anything.
- **The destination** is no step, since nothing else reads what it has seen. In each state the property tries each pair of holders: an effect of the later one arrives, and then one of the former.
- **A lost store** starts empty. It ends each act under way, because a write goes out only on the connection that made its read.
- **`said`** is the answer or the write of the last step, for a person who reads a trace and for the replay. No rule and no property reads it, and the checker's view leaves it out.

## Properties

| Property | Claim |
| --- | --- |
| `noMessageEndsUntold` | Each copy that was stored is in the mailbox, or has its receipt, or its sender was told. The outcome `stored` stands only for a message that had a copy. A loss of the mailbox is the one exception. |
| `noEffectOfAFormerHolder` | A destination that took an effect of a holder takes no effect of an earlier holder after it. |
| `noActOfAFormerHolder` | A read, a receipt or a refusal that starts after the lease of a new holder was written gives no page and changes nothing. |
| `noSuspendedRoleLost` | An owner heard that none waits, and a lease or a key gave its session the role as the engine had read it. While the mark stands, and for one live window after it, no soft claim that starts later takes the role. That ends once the session has asked for its release, once another session got the role, and at the end of the mark if the session has handed the role back. |
| `noAgentShutOut` | A running session that holds the role by its last answer may act, or hears "claim again" and then wins its soft claim. A role that nobody holds by the answers goes to the first soft claim. |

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

**`ci`** visits every state of three settings, each with one lost store:

| Messages | Sends | New holders | Suspensions |
| --- | --- | --- | --- |
| One from a session, one from a daemon | 2 | 2 | 0 |
| One from a session | 1 | 2 | 1 |
| None | 0 | 3 | 1 |

So `ci` leaves out a third holder beside a message, and a second send or a daemon's message beside a suspension.

**`deep`** takes samples of one setting that holds them all, with up to 5 new holders, 4 sends, 2 suspensions and 2 lost stores. A role whose lease and key were both lost is an accepted loss there.

## Planted faults

Each patch in `faults/` breaks the property that the [manifest](../manifest.json) names for it.
The simulator finds a counterexample for seven of them. The other nine need an order that it does not meet by chance.
`role_service_test.qnt` holds such an order for each as a scripted run. The run passes on the model, and on the patched model it ends with the broken property.

## The rules follow the model

`TestTheRulesFollowTheModel` in [`modelreplay/roleservice`](../../../packages/envoy/modelreplay/roleservice/) takes traces of `role_service_replay`.
For each step it gives the state before the step to the function of [`rolelease`](../../../packages/envoy/rolelease/) that decides such a step, and compares the decision with what the model did. No engine runs.
The traces are short and start in any mix of a lease, a key, marks and messages. Random traces from an empty store hardly ever reach a role that only a key holds, so a wrong rule for it would pass.
Where a time does not matter to the model, such as the presence of a suspended session, the replay asks the function for both times and expects the same decision.

| Step | Function |
| --- | --- |
| A claim | `Claim` |
| A read, a receipt or a refusal | `MayAct` |
| A release or a hand-back | `MayAct` and `Release` |
| A send | `Send`, and `NudgeFor` for a message that is stored |
| The pass writes a key or deletes one | `TidyKey` |
| The outcome of a message that ended | `EndOutcome` |
| The answer to the owner of a mark | `AnswerMark` |

The replay compares the answer to a mark only where the session has no answer yet. The model leaves out why an answer can wait: a group on another side, a role that names no owner, a loss of the leases a moment ago. The tables of `rolelease` cover these.

The replay leaves two functions to the tables of `rolelease`, because the model has no step for them:

- `TidyLease`: no lease of the model ends by its age.
- `NudgeFor`, except for one thing: a message that the model calls `delivered` gives one push to the holder and nothing else, and no other message does. Just after a mark has ended a silent holder gets a push too, which the replay passes over. The model has no wakes.

The test is a target of its own, `//packages/envoy/modelreplay/roleservice:roleservice_test`, so that each target of the model stays within a minute.

## What the model leaves out

- Texts, projects, principals, links, pages, sizes, pushes, wakes and the key of a group. None of them can break one of these properties.
- A second process of one session. It counts as another session, but a new process of a suspended agent has its role at once. The tables of `rolelease` cover that.
- The answer `unavailable` for a presence, a mark or a store that cannot be read. It decides nothing.
- The promise that no mail stands still. The runs of the engine check it.
