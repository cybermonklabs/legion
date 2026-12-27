# Follow attempts, with a named change

This model says how a session's follows stay right at catch-up while requests are sent again, land late or are refused, and while programs restart.
In it each follow and unfollow names the newest change that the library read, as `expects_change` does for a registration. Catch-up refuses it over any other change.
That field is not in the code yet. [`follow-attempts`](../follow-attempts/) is the other set of rules, without it.
Only rules that both session libraries and the hosts are meant to run are in the model. Each old behaviour is a planted fault.

One context, one topic, and one or two programs of the session. At most two attempts of a change are under way, and they land in any order.
The model numbers no change. It keeps whether what a change names is still the newest, which is all that catch-up asks.
The code is `register`, `changeTopicsOn` and `commitChange` in [`contexts.go`](../../../packages/envoy/internal/catchup/contexts.go), the flagged tail check in [`tail.go`](../../../packages/envoy/internal/catchup/tail.go), and `register` and `applyChange` in [`session.ts`](../../../packages/envoy-client/src/native/session.ts).

## The rules

1. A follow or an unfollow names the newest change that the library read. Catch-up commits it only over that change. One that changes nothing commits too.
2. A later change may go out at any time.
3. While something that wants the opposite can still commit, the library sends the wish of the host once more. Its commit ends the other one.
4. A library reads the head again only once its change has an answer. A change without an answer goes again under its id.
5. After a refusal the library reads, and sends what the host still wants as a new change.
6. A start reads the head. If a registration is in force, the program does not register. It sends what differs, or one change that changes nothing. It registers only over a head that is retired, lost or absent.
7. The host keeps its list, and each topic that it dropped until the unfollow has committed. It keeps no record of what was sent.

## Checks

| Check | What it says |
| --- | --- |
| `followsAsWanted` | Once the library has nothing left to do, catch-up follows the topic exactly if the last call asked for it, also while attempts are still under way. With two programs, the list of one can bring back what the other ended, which a person accepted. |
| `nothingLandsLate` | No attempt commits over a change that it does not name. Catch-up's comparison is that very condition, so only a planted fault can break it. |
| `everyChangeEnds` | Temporal. Once the calls and the events stop, every open change ends, and with one program the topic is as the last call wants it. |

`everyChangeEnds` needs weak fairness alone: a step of a library or of catch-up that stays possible is taken at some time. Nothing is assumed about the turns of two programs.

## Planted faults

Each patch applies with `git apply -p1` from the repository root. The scripted run beside it catches it.

| Patch | Run |
| --- | --- |
| `named-field-ignored`, `named-start-sends-nothing` | `aStartWithNothingToChangeTest` |
| `named-compare-on-an-older-read`, `named-no-commit-without-change`, `named-wish-not-sent-again` | `anUnfollowTakenBackTest` |
| `named-refused-change-ends` | `aRefusedFollowGoesAgainTest` |
| `named-restore-without-lost` | `aRestoreTest` |
| `named-read-before-the-answer` | `aReadWaitsForTheAnswerTest` |
| `named-drop-never-ends` | `aDropEndsWithItsCommitTest` |

## Bounds and commands

The budget counts the calls and the events together. An event is a head that is retired, lost or collected, a program restarted, or an answer lost.

| Module | One program | Two programs | For |
| --- | --- | --- | --- |
| `attempts_named_small` | 3 | 3 | The smallest that reaches each scripted run and each fault. TLC checks every state |
| `attempts_named_ends` | 3 | 2 | `everyChangeEnds`, whose states TLC has to hold in memory |
| `attempts_named_ci` | 6 | 5 | Random search |

In this directory, with the Quint that [Tools](../README.md#tools) pins:

```sh
quint typecheck attempts_named_checks.qnt
quint test attempts_named_test.qnt --max-samples 20
quint run attempts_named_checks.qnt --main attempts_named_ci --invariants followsAsWanted nothingLandsLate \
  --max-samples 150000 --max-steps 60
```

The exhaustive and the temporal runs need Java. From the repository root:

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run follow-attempts-named --depth deep
```

## Left out

- A change whose record catch-up's log lost in a restore of ENVOY_NOTIFICATIONS.
- `unavailable` and `transfer_pending`: both count as no answer.
- Mail, positions and the size limit. They do not decide what is followed.
- A second context, and which topics a list holds.
