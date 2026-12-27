# Follow lists

This model says who holds which topic of a session: the hosts' lists, catch-up, and the topics that a move to the native path brings.
It shows that no restart, no registration and no change of access ends in silence a follow that the session still has, and that a dropped topic does not come back, except in the limits below.
Only rules that both session libraries and the hosts are meant to run are in the model. Each old behaviour is a planted fault.

One session whose access changes between two contexts, one or two programs with a store each, three topics, one move to the native path, one move back and one more move.
Each request to catch-up is one atomic step, and so is the read of two contexts together. A program can stop between its commit and its answer.
[`follow-attempts-named`](../follow-attempts-named/) shows what makes that right: each change names the newest one that its library read, and is refused over any other. So here a library sends only over the head that it read last. The change that a start sends when nothing differs is in that model alone.
The code is `register` and `changeTopicsOn` in [`contexts.go`](../../../packages/envoy/internal/catchup/contexts.go), the transfer gate in [`transfer.go`](../../../packages/envoy/internal/catchup/transfer.go), the flagged tail check in [`tail.go`](../../../packages/envoy/internal/catchup/tail.go), `register` in [`session.ts`](../../../packages/envoy-client/src/native/session.ts) and the change of access in [`scope.ts`](../../../packages/envoy-client/src/native/scope.ts).

## The rules

1. A start, and a change of access, reads the context that the host's record names and the one that the access gives. If a registration is in force in the second, the program does not register. It sends a follow for what its list has and the head lacks, and an unfollow for what it dropped.
2. The host saves the joined list: its own, what the named context follows, registered or retired, and what a registered new one follows, less each topic that it dropped. A lost or collected head gives nothing, and the host reports it. A retired context that the record does not name gives nothing either.
3. A program registers its joined list over a head that is not registered, after the report. The first registration under an open move takes the moved topics alone, and the library then sends a follow for the rest of its list.
4. The record names a context once a registration stands there for this program. Only then does the library retire the old one.
5. A topic that leaves the list is written as dropped in the same step, on the old path too. That ends once catch-up has a list without it, or the session follows it again.
6. The host marks the newest move whose topics its list has taken in, by the id of the move and in one step with the list. When the same move is activated again, the list decides: the library ends each topic of the move that the list lacks.
7. A host whose store is lost sends nothing for this session, and the agent is told why.

Rule 2 needs more than a flagged tail check answers at a6c6d6e5. A registered head gives its follows only if the session was moved, so a session that was created native cannot start by rule 1. It is not in the model, which has a move. A retired head gives the topics of the move, not what it follows.

## Checks

| Check | What it says |
| --- | --- |
| `noFollowEndsInSilence` | No registration for the session's access leaves out a topic that the session follows and its last context held, unless the other program still brings it, or a `context_unknown` report told the agent that catch-up lost its list. |
| `everyFollowStands` | Once each program has nothing left to send, catch-up follows each topic that the session follows. |
| `droppedTopicsStayGone` | With one program, a dropped topic is then gone. |

## Limits

The checks leave these orders out. Each has a run that shows it.

| Limit | What happens | Run |
| --- | --- | --- |
| The access goes back to a context that is not retired yet | A topic that ended in the other context comes back and stays | `aReturnBeforeTheRetirementTest` |
| A restore loses the latch of an open move, and the program stops before the answer of the second activation | A moved topic that ended comes back and stays | `aStopBeforeTheSecondAnswerTest` |
| The same restore, and a second program activates the move that has not taken it in | The same | `aSecondActivationByANewProgramTest` |
| An older store still has to end a topic that the session followed again since | The topic ends, and nobody is told | `anOlderStoreWithAPendingUnfollowTest` |
| An older store names a context that is not the last one, and the access has changed again or the last one is retired | What only the last context followed ends, and nobody is told | `anOlderStoreNamesAnotherContextTest` |
| Two programs, and the second one follows a topic in the old context after the first one has read it | The old context takes the mail of that topic until the first program retires it. Then none does until the second program reads the new context and sends its follow, or registers the old one again. It finds the old one retired, so its host reports `context_retired`, which names no topic | `aFollowWhileTheAccessChangesTest` |
| An older store, or a second program's list, has a topic that ended | It comes back. A person accepted that | `anOlderStoreBringsATopicBackTest` |

A follow that never reached catch-up goes with the conversation that called for it, when an older one is put back.

## Planted faults

Each patch applies with `git apply -p1` from the repository root. The scripted run beside it catches it.

| Patch | Run |
| --- | --- |
| `lists-typescript-today` | `w3RetiredWhileItRunsTest` |
| `lists-go-start` | `aFollowBeforeAStopTest` |
| `lists-keep-the-answer`, `lists-registered-head-only` | `w4RetiredAfterAStopBeforeTheAnswerTest` |
| `lists-start-joins-nothing` | `w2StopBeforeTheAnswerTest` |
| `lists-old-context-not-read` | `anOlderStoreAndAChangeOfAccessTest` |
| `lists-joins-any-retired-head` | `aReturnToARetiredContextTest` |
| `lists-named-before-it-stands` | `aReturnWithAStopTest` |
| `lists-second-activation-adds` | `aSecondActivationTest` |
| `lists-mark-without-id` | `anOlderStoreBeforeASecondMoveTest` |
| `lists-no-dropped` | `anUnfollowBeforeAStopTest` |
| `lists-join-without-dropped` | `aDropBeforeARetirementTest` |
| `lists-old-path-writes-no-dropped` | `nativeBackUnfollowNativeTest` |
| `lists-tail-check-today` | `retiredAfterAnUnfollowTest` |
| `lists-answer-replaces-the-list` | `w15FollowedBeforeTheStartTest` |

## Bounds and commands

The budget counts the calls and the events together. An event is a stop, a change of access, a retirement, a collection, a restore, a lost store, a copy of a store that is put back later, or the move back.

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

- A change whose record catch-up's log lost, which a repeat commits again.
- The size limit, mail and positions. The model has no `context_retired` report, since that names no topic.
- A program that never reads the new context after a change of access.
- The project of a topic. `topicRefusal` refuses a restricted lane or another session's private subject, never a project, so a registration for a lost project commits (`aLostProjectTest`).
