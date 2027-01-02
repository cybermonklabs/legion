**Approved at `547af73df01aa86e9bf9e4053930558f809b9702`.** I have no open finding. The known limits below keep a topic longer than `main` does, and lose no message. The next small change repairs them.

## What I read
- The whole change against `main`: the program of the three packages, their tests, the guide and both changelog fragments.
- The join with `main` `f3eeeba1fdcd`. It is the same tree as a plain merge, so nothing in it was solved by hand. #21743 is in it.
- Applied from the base at f3eeeba1fdcd: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/claude-envoy/AGENTS.md, packages/pi-envoy/AGENTS.md, packages/claude-envoy/ARCHITECTURE.md, packages/envoy-client/ARCHITECTURE.md
- The base has no pull request template.
- The two newest commits, after `aff2633e01e4`:
  - `a162d74851eb` joins `main` `369d756e71c3`, with nothing solved by hand (its remerge diff is empty). I read what `main` brought into the same files and the shared host code since the branch point: how a Stop ends messages, the subagents in the live view, and notices that are tried again. None of it reads or writes a follow or its time.
  - `547af73df01a` repairs the format and one lint fault in two files, all of it from `main`. In `envoy.ts` a `return warnOperator(…)` became a call and a `return`, which does the same. `claude-native-mail.test.ts` is formatted whole. I compared both versions of that file after Bun had taken out types, comments and white space: they are the same program, with the same 93 tests.
- Two audits at each of `1d145362f198`, `d455fcea9949` and `aff2633e01e4`: one for security and correctness, one for structure. At `aff2633e01e4` the structure audit approves. The other one asks for changes for four points. I read each in the code and judge them smaller; they are the first four in the last list below.

## My findings at `1d145362f198`, all repaired
1. **Claude Code and Codex lost a message** after a start, because the relay got the time of the last ask as the start of the mail. A start now hands on both times.
2. **Oh My Pi saved the time of the writing** and not of the ask, where a follow waits for the relay's position.
3. **A topic that this process keeps although another one left it** was written back with the time of the writing. It now has the time of the first own ask since that removal.
4. **A damaged saved name** such as `foo.>` made every read of the saved topics fail. It now gives no time.
5. **A stop between two saves lost a topic** (found later, run at `d455fcea9949`): a process brought topics back with one save for each ask time, where `main` has one save for all. All of them are one save now, each topic with its own time.
6. **Two existing tests were red.** One is green again. The other expected a loss that this change closes, and now expects that the topic stays.

**My control, run in the pod at `d455fcea9949`:** `harness-two-processes` (71), `harness-explore` (26), `host-records-unsubscribe` (38), `saved-follows` (28), `removals` (145) and the 4 rows of `harness-rows` on a repeated ask are green. Without each of the repairs 1 to 4, its own row is red.

**And at `aff2633e01e4`,** also in the pod: `harness-two-processes` (72), `claude-native-mail` (144), `host-records-unsubscribe` (42), `harness-explore` (26), `removals` (145), `harness-invariants` (73) and the same 4 rows are green. I took out one part at a time, and each time its own row turned red: the one save for all topics, the limit at each of the three starts, and the time of the relay position in each host.

## Known limits
A request from between the ask and the writing still counts as older after a start, and then the topic stays. On `main` it ends. The person's next request ends it, and no message is lost. The guide names these cases:
- a follow that is made while an earlier follow is being saved
- a name from the native path that is saved once more on the relay
- a repeated ask in Oh My Pi on the relay
- the names that a session hands over to the native path

Two more, with a wrong clock. Both are on `main` too, and the guide names them:
- **Relay:** the clock ran ahead at the follow. Requests are passed over until the clock has caught up.
- **Native path:** the clock is behind at the new start. A request from before the follow ends the topic.

Two are new, also with a clock that ran ahead at the follow:
- **Native path:** a request from before the next start is passed over after that start. The person's next request ends the topic.
- **Oh My Pi, a follow on the relay and then a start on the native path:** requests are passed over until the clock has caught up. Claude Code does the same on `main`. The tester found and ran this one (`20270102T003914Z-aff2633e01e4-84ba`), and I confirmed the cause in the code. The guide should say "after a follow on the relay", since it holds after a start on the native path too.

The architect accepted them: `dispatch://INFRA-9352/comment/e2e8eafa-767a-4ab5-950f-92d6239a8cb8`, `dispatch://INFRA-9352/comment/be6e6217-f1c5-4508-b36d-cb1b788ae99b`, and for Oh My Pi's move `dispatch://INFRA-9352/comment/767a9f17-2ee7-484a-ab69-302d3b4fbeea`.

## The terms of an approval
- **Conflicts:** None with `main` `a593d3fa9a19`. Nothing else on `main` uses the harness test option `isKnown`, which goes here. What came to `main` in these packages since my runs touches Codex's pictures, the `dispatch` command, the Legion modules in `pi-shared`, the turn that Oh My Pi starts for unread cards after a start, and test files. None of it reads or writes the time of a follow. I read this join and did not run it.
- **`ci`:** Green at this head (run 53227705895, second attempt, with `main` of 01:48Z). In the first attempt one of 454 tests failed: `//packages/pi-envoy:bun_test_live_stop_long_session_omp`, where the wait of a Send was 1194 ms at the 90th percentile and may be 1000 ms. This change adds nothing to the way of a Send. `main` alone fails this test too: 3 of 10 rounds in `dispatch://INFRA-8090/comment/13a7f0d4-22f1-4fd8-9984-9d7b3c0be6fb`. I ran it alone at this head, and it passed in 25.1 s (`20270102T013140Z-547af73df01a-9f88`). The merger measured 16 copies with and without this change, with the same times (https://github.com/cybermonklabs/legion/pull/21902#issuecomment-8296102136).
- **The tester:** Pass at this head: `dispatch://INFRA-9352/comment/ec1e55dc-3b46-44a7-86b8-4c2216a088f0`. One order is a race that was there before: in Claude Code, a second older request in Dispatch's list ends the topic in some runs, where Envoy had not confirmed the first one before the new start. `main` ends it each time. The description says it right.
- **The architect** accepted this head: `dispatch://INFRA-9352/comment/a9d3aa2d-5248-4c7b-8db6-df45e72d828e`.

## Smaller, for the next small change
All read, not run.
- **The one save can still be cut in the middle** (Claude Code and Codex). The file then holds the first topic alone. A process that stops does not cut a write of less than 1 KB, so this takes a crash of the machine in that moment. On `main`, a cut before the end of its one line loses all topics, and only a cut after that is better there.
- **Oh My Pi can judge a request before it has restored the time of the follow:** the opening of the native connection takes nearly as long as the registration may, and Dispatch hands over the older request at once. The topic ends, as on `main`. A judge that reads the saved lines repairs it; the next small change brings that.
- **One more order with a wrong clock,** on the relay: a follow, a request, a second follow, and a start with a clock that is behind the request. The topic ends, as on `main`. The description names it. The guide does not, and Oh My Pi's fragment says that the topic stays.
- **`save` of `record-runtime.ts` throws at once for a record that is not valid,** where it returned a rejected promise. I found no caller that can pass such a record. `async` in front of it repairs that.
- `ownAskAt` takes the first fitting ask in the order of insertion. The smallest one is the right one. I played two spellings of one issue in three orders and saw no loss.
- `askOf` and `askTimes` read a missing `leftAt` in opposite ways.
- `topicsNamedBy` catches every `TypeError`, not only the one of a damaged name.
- The guide says that a stop during the one save "leaves none of them out". A stop before that save is done still loses all of them, as on `main`. Better: a stop never leaves out a part of them. The pull request's description says it right.
- The guide's sentence "An ask for a name that the agent has asked for already saves no line on that path" now stands behind a sentence on the relay. It is about the native path, so it should name it. The sentence that a time from before "counts as now" at a start should name the exception for a relay position.
- Both hosts build the record of a saved line in the same way. `append` can take the records, and `createFollowWriter` can build them, as it does for `appendIf`.
- The limit at a start stands three times in the hosts. `Math.max(since, …)` is needed there only because a second `follow` limits the earlier time. One method of `TopicTurns` for a saved ask would hold both rules in one place.
