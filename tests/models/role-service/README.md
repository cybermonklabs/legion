# Role service model

This model states the rules by which Envoy's role service gives a role one holder, keeps the role's messages until the holder confirms them, and tells the sender of each message that ends unread.
It covers ordinary running and the loss of one store, for one role, two sessions, two replicas, two messages and one destination.
The listener's own claims have a model of their own, [role-epoch](../role-epoch/).

## What stands for what

- **An act** reads and decides in one step. Then it does its writes one by one, in the order of the list for its kind, such as `CLAIM_WRITES`. At most two acts are under way, one for each replica. A crash can come before each write. A repeat of the call or the next minute pass then starts a new act.
- **An old read:** the store takes a write of the lease only over the record that the act read. So a claim ends once another act has written the lease. A hand-back and a release are one step each. A delete of a copy names the number of the copy.
- **The epoch** has no clock in microseconds. The clock counts as higher than each epoch given so far. That the clock of a replica is right is a rule outside this model.
- **Time** is no state. Each decision that reads it has a free choice: whether the holder has been silent for a live window, and whether one has passed since a hand-back. So a holder can go silent and come back between any two steps. A copy can be 72 hours old at any time.
- **The destination** is no step, since nothing else reads what it has seen. In each state the property tries each pair of holders: an effect of the later one arrives, and then one of the former.
- **A lost store** starts empty. It ends each act under way, because a write goes out only on the connection that made its read.
- **`said`** is the answer or the write of the last step, for a person who reads a trace and for the replay. No rule and no property reads it, and the checker's view leaves it out.

## Properties

| Property | Claim |
| --- | --- |
| `noMessageEndsUntold` | Each copy that was stored is in the mailbox, or has its receipt, or its sender was told. The outcome `stored` stands only for a message that had a copy. A loss of the mailbox is the one exception. |
| `noEffectOfAFormerHolder` | A destination that took an effect of a holder takes no effect of an earlier holder after it. |
| `noActOfAFormerHolder` | A read, a receipt or a refusal that starts after the lease of a new holder was written gives no page and changes nothing. |
| `noAgentShutOut` | A session that holds the role by its last answer may act, or hears "claim again" and then wins its soft claim. A role that nobody holds by the answers goes to the first soft claim. |

## Bounds

`BUDGETS` bounds the messages, the sends, the new holders and the lost stores of one behaviour. Calls, passes and crashes have no bound.

**`ci`** visits every state of two settings, each with one lost store:

| Messages | Sends | New holders |
| --- | --- | --- |
| One from a session, one from a daemon | 2 | 2 |
| One from a session | 1 | 3 |

**`deep`** takes samples of one setting that holds them all, with up to 5 new holders, 4 sends and 2 lost stores.

## Planted faults

Each patch in `faults/` breaks the property that the [manifest](../manifest.json) names for it.
The simulator finds a counterexample for each of them but `delete-of-a-newer-copy`, which needs an order that it does not meet by chance.
`role_service_test.qnt` holds that order as a scripted run. The run passes on the model, and on the patched model it ends with the broken property.

## The rules follow the model

`TestTheRulesFollowTheModel` in [`modelreplay/roleservice`](../../../packages/envoy/modelreplay/roleservice/) takes traces of `role_service_replay`.
For each step it gives the state before the step to the function of [`rolelease`](../../../packages/envoy/rolelease/) that decides such a step, and compares the decision with what the model did. No engine runs.
The traces are short and start in any mix of a lease and messages, so that they reach the rare states too.

| Step | Function |
| --- | --- |
| A claim | `Claim` |
| A read, a receipt or a refusal | `MayAct` |
| A release or a hand-back | `MayAct` and `Release` |
| A send | `Send`, and `NudgeFor` for a message that is stored |
| The outcome of a message that ended | `EndOutcome` |

The replay leaves two functions to the tables of `rolelease`, because the model has no step for them:

- `TidyLease`: no lease of the model ends by its age.
- `NudgeFor`, except for one thing: a message that the model calls `delivered` gives one push to the holder and nothing else, and no other message does. The model has no wakes.

The test is a target of its own, `//packages/envoy/modelreplay/roleservice:roleservice_test`, so that each target of the model stays within a minute.

## What the model leaves out

- Texts, projects, principals, links, pages, sizes, pushes, wakes and the key of a group. None of them can break one of these properties.
- A role that a listener serves. Its old messages end in the same order, but no lease notes the gap, since the role has none.
- A second process of one session. It counts as another session.
- The answer `unavailable`, for a presence or a store that cannot be read. It decides nothing.
- The promise that no mail stands still. The runs of the engine check it.
