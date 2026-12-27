# Follow attempts

This model says which later follow, unfollow or registration may go out while an earlier one has no answer or was refused.
In it a follow and an unfollow name nothing, as in the code at a6c6d6e5, so the library has to settle one before it sends the next.
[`follow-attempts-named`](../follow-attempts-named/) is the other set of rules, in which each one names the newest change.
Only rules that both session libraries and the hosts are meant to run are in the model. Each old behaviour is a planted fault.

One context, one program and one topic. At most two attempts of a change are under way, and they land in any order.
The library in the model does everything that is safe, so a library that waits longer is covered too.
The code is `register`, `changeTopicsOn` and `commitChange` in [`contexts.go`](../../../packages/envoy/internal/catchup/contexts.go), and `register` and `applyChange` in [`session.ts`](../../../packages/envoy-client/src/native/session.ts).

## The rules

| Later | Earlier, with no answer or refused | May it go out? |
| --- | --- | --- |
| Follow or unfollow | Follow or unfollow | No, not before the earlier one is settled. |
| Registration | Follow or unfollow | Yes. After a loss nothing else can settle the earlier one. |
| Follow or unfollow | Registration | Yes, since the registration names what it read. |
| Registration | Registration | No, not before the earlier one has an answer. Any answer will do. |

A follow or an unfollow is settled when one of these is true. Until then it goes again under its id once the context is registered, also when the agent no longer wants it.

1. Catch-up answered `ok` to one of its attempts.
2. An attempt was refused `unknown`, and the registration under which it went out is still in force. Then catch-up found the id under a registration that no longer resolves.
3. Every attempt was refused, so none is left to land.

The host keeps each change and each registration that has no answer, with its id. A new run sends the registration again first, then the change.

A repeat of an unfollow that the agent took back ends the topic for a moment: from the commit of that repeat to the commit of the follow after it. The scripted run `aLateUnfollowAfterARefusalTest` shows it.

## Checks

| Check | What it says |
| --- | --- |
| `followsAsWanted` | Once the library has nothing left to do, catch-up follows the topic exactly if the last call wanted it, also while attempts are still under way. |
| `nothingLandsLate` | No attempt commits after the library has ended its change. |
| `everyChangeEnds` | Temporal. Once the calls and the events stop, every open change ends, and the topic is as the last call wants it. It needs weak fairness alone: a step of the library or of catch-up that stays possible is taken at some time. |

## Planted faults

Each patch applies with `git apply -p1` from the repository root. The scripted run beside it catches it.

| Patch | Run |
| --- | --- |
| `attempts-no-log` | `aLateFollowAfterAnUnfollowTest` |
| `attempts-no-repeat-after-refusal` | `aLateUnfollowAfterARefusalTest` |
| `attempts-second-unknown-is-proof` | `aSecondLossTest` |
| `attempts-commit-without-pair` | `anAnswerUnderAnOlderRegistrationTest` |
| `attempts-same-id-for-ever` | `anUnknownFromTheLogTest` |
| `attempts-later-change-first` | `aLaterChangeWaitsTest` |
| `attempts-restart-forgets-change` | `aRestartRepeatsTheChangeTest` |
| `attempts-restart-forgets-registration` | `aRestartRepeatsTheRegistrationTest` |
| `attempts-registration-names-nothing` | `aLateEqualRegistrationAfterAnUnfollowTest` |

## Bounds and commands

The budget counts the calls and the events together. An event is a head that is retired, lost or collected, a program restarted, an answer lost, or a registration that stops resolving.

| Module | Budget | For |
| --- | --- | --- |
| `attempts_small` | 4 | The smallest that reaches each scripted run and each fault. TLC checks every state |
| `attempts_ends` | 3 | `everyChangeEnds`, whose states TLC has to hold in memory |
| `attempts_ci` | 6 | Random search |

In this directory, with the Quint that [Tools](../README.md#tools) pins:

```sh
quint typecheck attempts_checks.qnt
quint test attempts_test.qnt --max-samples 20
quint run attempts_checks.qnt --main attempts_ci --invariants followsAsWanted nothingLandsLate \
  --max-samples 150000 --max-steps 60
```

The exhaustive and the temporal runs need Java. From the repository root:

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run follow-attempts --depth deep
```

## Left out

- A change whose record catch-up's log lost in a restore of ENVOY_NOTIFICATIONS.
- `unavailable` and `transfer_pending`: both count as no answer.
- Mail, positions and the size limit. They do not decide what is followed.
- A second context, a second program, and which topics a list holds.
