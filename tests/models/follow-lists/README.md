# Follow lists

This model says who holds which topic of a session: the hosts' lists, catch-up, and the topics that a move to the native path brings.
It shows that no restart and no registration ends in silence a follow that a host holds or that the move brought, and that a dropped topic does not come back, except in the limits below.
Only rules that both session libraries and the hosts are meant to run are in the model. Each old behaviour is a planted fault.

One session with two contexts, one or two programs with a store each, three topics, one move to the native path, one move back and one more move.
Each request to catch-up is one atomic step. A program can stop between its commit and its answer.
[`follow-attempts-named`](../follow-attempts-named/) shows what makes that right: each change names the newest one that its library read, and is refused over any other. So here a library sends only over the head that it read last. The change that a start sends when nothing differs is in that model alone.
The code is `register` and `changeTopicsOn` in [`contexts.go`](../../../packages/envoy/internal/catchup/contexts.go), the transfer gate in [`transfer.go`](../../../packages/envoy/internal/catchup/transfer.go), the flagged tail check in [`tail.go`](../../../packages/envoy/internal/catchup/tail.go), and `register` in [`session.ts`](../../../packages/envoy-client/src/native/session.ts).

## The rules

1. A start reads the head. If a registration is in force, the program does not register. It sends a follow for what its list has and the head lacks, and an unfollow for what it dropped.
2. The host saves the joined list: its own and what the read gave, less each topic that it dropped. A read gives the follows of a registered or a retired head. A lost head gives nothing.
3. Over a new context a read gives the topics of the move that the session activated, if the host has not taken them in. The host writes that mark together with the topics.
4. A program registers its joined list over a head that is retired, lost or absent, after the report. The first registration under an open move takes the moved topics alone, and the library then sends a follow for the rest of its list.
5. A topic that leaves the list is written as dropped in the same step, on the old path too. That ends once catch-up has a list without it, or the session follows it again.

A flagged tail check answers less than these rules need at a6c6d6e5:

- **A registered head of a session that was created native.** It gives the newest change and no follows, since `follows` comes only with a transfer. Such a session cannot start by rule 1. It is not in the model, which has a move.
- **A retired head.** It gives the topics of the move, not what the head follows.
- **A new context.** It gives the digests of the moved topics, and `texts` refuses a context without a head, so the library cannot name a topic that its host's list lacks.

## Checks

| Check | What it says |
| --- | --- |
| `noFollowEndsInSilence` | No registration leaves out a topic that was followed, that the session still follows and that its program could know, unless a `context_unknown` report told the agent that catch-up lost its list. |
| `everyFollowStands` | Once each program has nothing left to send, catch-up follows each topic that the session follows. |
| `droppedTopicsStayGone` | With one program, a dropped topic is then gone. |

## Limits

- **A restore while the move is open.** If a restore of `envoy_context_records` loses the latch before the move tool has ended the move, the next registration activates it again. A moved topic that the agent ended comes back and stays (`aSecondActivationBringsADroppedTopicBackTest`).
- **A lost host store and a change of access together.** A topic that only the left context still holds ends without a word (`aLostStoreAndAChangeOfAccessTest`).
- **A change of access with two programs.** What only the other program's list holds is not followed in the new context until that program reads it (`aChangeOfAccessWithTwoProgramsTest`).
- **Two programs.** The list of one can bring back what the other ended. A person accepted that.

## Planted faults

Each patch applies with `git apply -p1` from the repository root. The scripted run beside it catches it.

| Patch | Run |
| --- | --- |
| `lists-typescript-today` | `w3RetiredWhileItRunsTest` |
| `lists-go-start` | `aFollowBeforeAStopTest` |
| `lists-keep-the-answer`, `lists-registered-head-only` | `w4RetiredAfterAStopBeforeTheAnswerTest` |
| `lists-start-joins-nothing` | `w2StopBeforeTheAnswerTest` |
| `lists-no-dropped` | `anUnfollowBeforeAStopTest` |
| `lists-join-without-dropped` | `aDropBeforeARetirementTest` |
| `lists-old-path-writes-no-dropped` | `nativeBackUnfollowNativeTest` |
| `lists-moved-topics-not-given` | `w11ChangeOfAccessBeforeTheAnswerTest` |
| `lists-no-mark-of-the-move` | `aDropBeforeAChangeOfAccessTest` |
| `lists-tail-check-today` | `retiredAfterAnUnfollowTest` |
| `lists-answer-replaces-the-list` | `w15FollowedBeforeTheStartTest` |

## Bounds and commands

The budget counts the calls and the events together. An event is a stop, a change of access, a retirement, a loss, a collection, a lost host store, or the move back.

| Module | One program | Two programs | For |
| --- | --- | --- | --- |
| `lists_small` | 4 | 3 | Reaches each scripted run and each fault. TLC checks every state |
| `lists_ci` | 6 | 6 | Random search |

In this directory, with the Quint that [Tools](../README.md#tools) pins:

```sh
quint typecheck lists_checks.qnt
quint test lists_test.qnt --max-samples 20
quint run lists_checks.qnt --main lists_ci --max-samples 80000 --max-steps 40 \
  --invariants noFollowEndsInSilence everyFollowStands droppedTopicsStayGone
```

The exhaustive run needs Java. From the repository root:

```sh
MODELS_JAVA=1 go -C tools run ./models/cmd/models run follow-lists --depth deep
```

## Left out

- A change whose record catch-up's log lost, which a repeat commits again, and an older copy of the conversation, which has an older list.
- The size limit, mail and positions.
- The project of a topic. `topicRefusal` refuses a restricted lane or another session's private subject, never a project, so a registration for a lost project commits (`aLostProjectTest`).
