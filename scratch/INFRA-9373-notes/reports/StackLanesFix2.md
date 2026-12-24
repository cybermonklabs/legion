# StackLanesFix2: release 1's stack lanes (continuing StackLanesFix)

Status: **DONE_WITH_CONCERNS (stopped at the request budget).** Run `lanes3` passed 7 of 13 lanes, each under 45 s. Five lanes failed on rows that report their own cause inside the lane. One lane timed out because its Dispatch stack took 32.9 s to start. Items 1 and 3 have answers. Items 4 (host-broker control) and 6 (control runs) were written but not run.

Run `lanes3`: `gs://<build-bucket>/out/legion/20261224T034038Z-4084d831ce4e-495e` (`bash merge2/run-stack.sh lanes3 mentions mentions_reviewer mentions_frames direct direct_takes direct_lists direct_holds direct_acts message_acts claude browser base_first base_first_rollout`; build exit 0, stack exit 3). Logs: `merge2/jobs-stack/lanes3.art/out/stack/<lane>.test.log`.

## 1. `mentions_reviewer`: who wrote B's direct post (answer for the architect)

It is the first case: **an agent's token acting for the person. It is not a defect.**

- The row sent the post with `dispatch comment --session B` under `personsToken()`. That token is a personal token minted at `POST /api/v1/me/agent-tokens` with the `person` scope.
- `createDirectPost` records the author through `actingPerson` (`packages/envoy/internal/dispatch/api/direct_posts.go:114-119`). For a credential with a token id, `actingPersonWithCredential` stores the person with the token's act (`api/server.go:3146-3173`). The stored author is `{kind: "user", id: "alice", act: {token_id, token_name: "release-one-stack", scopes: ["person"], …}}`, not session DESK.
- B's take of such a post is refused with 409 `ACCEPT_WRITTEN_BY_AGENT` (`api/direct_post_take.go:126` reads `author ? 'act'`, `:177-179` refuses). pi-envoy then shows the post as a card (`packages/pi-envoy/extensions/envoy.ts:1966-1969`, `:2853-2861`). An idle Oh My Pi session in RPC mode shows such a card with no turn (`packages/pi-envoy/src/card-wake.ts:139-154`), so the stand-in model is never asked and no answer comes.
- This matches spec v37's route table (`POST /agents/{session_id}/comments`: "a post that an agent's token writes is a card, never a turn") and the Go test `TestAPostThroughAnAgentsTokenIsNeverATurn` (`api/direct_post_writes_test.go:115-147`).
- These facts come from reading the code. lanes2 did not record the stored author: the row failed before it printed the proxy's requests. The control `merge2/controls/stack_c_reply_root_through_agent_token.patch` puts the CLI send back and prints the stored author and the requests naming the post. It is written and `git apply --check` passes, but it has **not been run**.

**Change:** the row's root is now the person's own post (`directPost`, the stack's dev sign-in cookie). In `lanes3`, B answered it and the row **passed** (914 ms).

The same cause stopped `mentions`' "a person's direct post to B is answered by B and read back whole". That row moved to `mentions-reviewer`, where B is live. It now sends as the person through the recording proxy (`asPersonThroughProxy`), so its `wrote(... /agents/B/comments) == 1` assertion still holds. It **passed** (982 ms).

## 2. Why no Oh My Pi session ever answered a Send (found in this round)

The stand-in answers a turn with a shell step `dispatch comment --reply-to …`. Inside an Oh My Pi session, `dispatch` resolved to pi-envoy's own `bin/dispatch`: pi-envoy puts `PLUGIN_BIN` first on its process's PATH (`packages/pi-envoy/extensions/envoy.ts:757-767`). That wrapper runs `../dist/dispatch.js` (`packages/pi-envoy/bin/dispatch`), which a test's runfiles do not hold, so it exits 2. Every Oh My Pi row that waited for an answer to a Send or Aside hung: `direct_acts` row 1, the aside row, the forged-frame row, the take-list row, the browser row and the reviewer row.

**Fix** (`stack-harness.ts`, `answerDirectPosts`): the step runs the stack's own command by its absolute path (`<sessionStack.bin>/dispatch`).

**Evidence:** in `lanes3`, the Oh My Pi answer rows pass: both `direct_acts` rows, four `message_acts` rows with answers, the two reviewer rows, and the browser lane's second row.

## 3. The aside row (item 3)

Finding, also written as a comment above the row in `direct-takes.live.test.ts`:
- pi-envoy hands an accepted Aside to Oh My Pi as the person's input with `deliverAs: "aside"` (`extensions/envoy.ts:1839-1843`, or `:2910-2913` on a host without `sendUserInput`).
- That is the same path a direct message's Aside takes (`isUserTurnCandidate`, `pi-shared/src/accept-user-turn.ts:39-53`).
- Oh My Pi starts a turn for a person's input to an idle session whatever its `deliverAs`. The source of this is Oh My Pi's extension docs (`sendUserInput`: "an idle session starts a turn either way"), read in this harness, whose Oh My Pi version may differ from the pinned 18.18.6.

So the row keeps its answer. It now also waits for "the request of S that takes" the aside before the answer, so a failure says which step is missing.

**Not yet observed on a Job:** in `lanes3`, `direct_takes` timed out in setup (see 5).

## 4. Lane deadline: each row reports its own result inside the lane's 45 s

These changes are in `stack-harness.ts`:
- **When the attempt began:** `bazel/sh/deadline.sh` exports `LEGION_DEADLINE_END` and `TEST_TIMEOUT`, and their difference is the attempt's start; outside Bazel, the harness uses the process start. The setup's waits end at start + 45 s − 3 s (`LANE_STOP_MS`, kept for the stop).
- **Each row's share:** in `beforeEach`, each row gets a share of the time left: its weight against the weights of the rows still to run. `row(title, body, weight = 1)` registers the row. A `-t` pattern on the command line limits which rows count.
- **`limitRow(ms)`:** caps a row's wait at the plan's limit, or at the row's share where that ends first. `base-first` uses it for its 30 s answer limit; `base-first-rollout` no longer sets its own 45 s guard.
- **Failure messages:** `answerOfAttempt` and `takingTurn` failures now add the session's last 4 requests to the stand-in, and any requests at the host's broker stand-in.
- **Phase logs:** the harness logs when setup ended in the attempt, the stop's time, and when the lane stopped.
- **Seen working in `lanes3`:** in `mentions`, the claimant row failed after 8.6 s (guard 9.6 s), and the two rows after it passed. In `browser`, row 1 failed after 22.6 s on its share, and row 2 passed.

## 5. Lanes: measured attempt times (`lanes3`, 4 CPU / 16Gi)

Lane files: `mentions` (A, B; B claims), `mentions-reviewer` (B, C; C holds the role; now with the direct post row), `direct-lists` (S: take list and command outcomes), **new** `direct-holds` (S: model-list hold/drop row), `direct-acts` (S, T: rows 1-2; no issue), **new** `message-acts` (T: urgency, command, retry, edit/delete, issue comment). No BUILD change is needed: the glob picks up the new files, and none of them needs Claude data.

| Lane | Status | Attempt ms | Setup ended (ms of attempt) | Cause of failure |
|---|---|---|---|---|
| mentions_reviewer | PASSED | 33472 | 27796 (B took 12.1 s to start) | |
| claude | PASSED | 15911 | 9112 | |
| direct_acts | PASSED | 20736 | 17988 | |
| base_first | PASSED | 7476 | 1000 (S3 row 5.5 s) | |
| message_acts | PASSED | 12934 | 10317 | |
| direct | PASSED | 15076 | 5183 | |
| mentions_frames | PASSED | 15161 | 13888 | |
| mentions | FAILED | 26803 | 15772 | claimant row: no frame on B's subject within 8.6 s, even for the person's own comment (other 3 rows pass) |
| direct_lists | FAILED | 14250 | 11969 | command-outcome row: S's next list lacks `Command history <id>, on no issue · outcome: ran` (take-list row passes) |
| direct_holds | FAILED | 44382 | 14967 | no request of S whose newest message holds the Send taken during the held turn; the trail shows S's last 4 newest messages as only `user` |
| browser | FAILED | 36976 | 11897 | the Playwright step had not exited after 22.6 s (its share); row 2 passes |
| base_first_rollout | FAILED | 45339 | 1794 (S5 started in 6.6 s) | no request of S5 whose newest message holds the base twin post; trail `user` ×3 |
| direct_takes | TIMEOUT | 60082 | — | the cookie Dispatch stack took 32922.8 ms to start (3.7-7.5 s in every other lane); `startDispatchStack` (test/dispatch-stack.ts, not my file) is not bounded by the harness's guard |

Open causes, not yet fixed:
- **`mentions` claimant row:** the CLI under the person's token records session DESK as the author (`bearerSessionActor`, `api/server.go:2556-2572`), and only a person's event takes the claimant route (`outbox/recipients.go:75-78`). The row now posts as the person, yet no copy reached B's subject. The next place to read is the claim the outbox reads (`threadreach.IssueSessionClaimantSQL`, used at `outbox/batch_read.go:106`) against what `dispatch claim` writes.
- **`direct_holds` and `base_first_rollout`:** both wait in `takingTurn`, which reads only the newest message. Several inputs folded in at one step reach the model as separate messages, so a body that is not the newest is never found, and the trail shows only `user`. pi-envoy's own Oh My Pi tests read "new input" as every message after the last assistant reply (`carriesAsNewInput`, `packages/pi-envoy/test/answers-list-stages.ts:431-445`). `takingTurn` and the rollout row's own `findIndex` should do the same. [INFERENCE] I did not make this change.
- **browser:** the step needs more than its 3/4 share (22.6 s); the time inside Playwright is not printed yet. The report-duration lines print only once the step exits.
- **direct_takes:** rerun it. If the stack start's outlier repeats, the setup cost sits in `test/dispatch-stack.ts`, outside my files.

## 6. Controls

- New, written, `git apply --check` clean, **not run**: `merge2/controls/stack_c_reply_root_through_agent_token.patch` (item 1 evidence) and `merge2/controls/stack_s2_host_broker.patch` (item 4: `...process.env` first in `startClaudeSession`'s env). Under the second patch, S2's CLI and plugin see `DISPATCH_TOKEN_BROKER=1` and trade at the stand-in broker (`dispatch-config.ts:367-428`). The `answerOfAttempt` failure then lists "requests at the host's secrets broker". Run it with the `claude` lane alone, since `direct` and `base_first` also start Claude sessions.
- `stack_s3_base_message_frame.patch` **no longer applies**: biome re-indented `base-first.live.test.ts`. It must be made again from the current file. The other six patches from StackLanesFix apply.

## Files changed (all uncommitted, in my writable paths)

- `packages/envoy-client/src/__tests__/release-one-stack/stack-harness.ts`: lane deadline and row shares (`row`, `limitRow`), failure trails, `asPersonThroughProxy`, absolute `dispatch` path, phase/stop logs, LANES (`direct-holds`, `message-acts`; `direct-acts` drops `issue`), `BASE_FIRST_LIMIT_MS` removed.
- `mentions.live.test.ts`: 4 rows; the claimant row posts as the person; the direct post row moved out.
- `mentions-reviewer.live.test.ts`: + the direct post row (as the person, through the proxy); C's reply row's root posted as the person.
- `direct-takes.live.test.ts`: aside finding comment, wait for the taking request.
- `direct-lists.live.test.ts` (2 rows), new `direct-holds.live.test.ts`, `direct-acts.live.test.ts` (2 rows), new `message-acts.live.test.ts`.
- `browser.live.test.ts`: the Playwright exit is bounded by the row's share, and the step time and report durations are logged; the row has weight 3.
- `base-first.live.test.ts` (`limitRow`), `base-first-rollout.live.test.ts` (no own guard), `mentions-frames`, `direct`, `claude` (`row`).
- `packages/envoy-client/test/release-one-stack.ts`: no change in this round.

## Checks

- `/legion/scratch/tmp/impl/slot.sh bunx tsc --noEmit -p .` (packages/envoy-client): exit 0. This ran before the last three edits (the `withTrail` broker lines, the `mentions` import order and the setup log text); I did not run it again.
- `bunx biome check --diagnostic-level=warn packages/envoy-client/src/__tests__/release-one-stack/ packages/envoy-client/test/release-one-stack.ts`: 1 error (import order in `mentions.live.test.ts`), fixed. I did not run it again.
- Leak check: `jj diff … | grep '^+' | legion leak-check text diff`: exit 0. This ran before the `withTrail` edit.

## What remains

1. Rerun tsc and biome on the final files.
2. Fix the open causes above. Rerun `mentions direct_lists direct_holds browser base_first_rollout direct_takes` with run-stack.sh.
3. Run the two new controls on a Job, and remake `stack_s3_base_message_frame.patch`.
4. Lanes ready to commit (they passed in `lanes3`): `mentions_reviewer`, `claude`, `direct_acts`, `base_first`, `message_acts`, `direct`, `mentions_frames`. They share `stack-harness.ts` with the failing lanes, so commit the whole release-one-stack directory together.

---

# Round 2 (after Main's message: the architect's decision, envoy 9f7096ea)

Status: **DONE_WITH_CONCERNS (stopped at the request budget, about 290 of 300).** Run `lanes4`: `gs://<build-bucket>/out/legion/20261224T044012Z-4084d831ce4e-ea59`, logs in `merge2/jobs-stack/lanes4.art/out/stack/`. The build passed (exit 0). Four Oh My Pi lanes passed with the shipped plugin's `dispatch`. The host-broker control failed as it should. Six lanes failed, each row with its own message.

## 0. The workaround is reverted; Oh My Pi lanes load the built pi-envoy

- `stack-harness.ts` runs the stand-in's step as `dispatch comment --reply-to …` again, with no absolute path.
- `packages/envoy-client/BUILD.bazel` gains the `bun_output` `:release_one_pi_envoy_plugin`. It runs `bun pm pack` on `packages/pi-envoy` the way `packages/pi-envoy/scripts/pack-check.sh` does, then unpacks the package into the output.
  - Every stack lane takes it in `data`, and its runfile path in `BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_PI_ENVOY_PLUGIN`.
  - No pi-envoy BUILD change was needed. `scripts/e2e/lib/pack-plugin.sh` is not visible to envoy-client, so the target does not use it.
- `test/release-one-stack.ts`:
  - `SessionStack.extension` names the bundle Oh My Pi loads (`builtPiEnvoy` reads `package/package.json` `omp.extensions`), and `PI_ENVOY_ENTRY` is removed.
  - `ownPluginCopy(plugin, copy)` now takes the copy's path, and the harness copies the pi-envoy build as it copies the Claude plugin.
  - `dispatchCommandBin` also writes `bun`, because the shipped `bin/dispatch` runs `exec bun dist/dispatch.js`.
- Evidence: a local `bash scripts/e2e/lib/pack-plugin.sh pi-envoy <tmp>` gave `package/{bin/dispatch, dist/envoy.js, dist/dispatch.js, dist/skills}`.
- Evidence on the Job (`lanes4`):
  - `mentions_reviewer` PASSED, 36709 ms. Its two B-answer rows pass, and the proxy shows B's `direct-replies` from the session's own command.
  - `direct_acts` PASSED, 28162 ms. `message_acts` PASSED, 27999 ms. `mentions_frames` PASSED, 21700 ms.
  - The aside and forged-frame rows of `direct_takes` passed.

## Item 3: the aside row passes

`direct_takes` row "an aside post reaches S as an aside and S takes it" passed in 1405 ms. S took the aside, a request of S took it as new input, and S answered.

## Item 4: the host-broker control, run on the `claude` lane alone

The control `merge2/controls/stack_s2_host_broker.patch` (`...process.env` first in `startClaudeSession`) was applied for the snapshot only and reverted after it. Both S2 rows failed. Each failure ends with `requests at the host's secrets broker: POST /v1/oauth/token` ×7, so the guard catches a session that trades at the host's broker. The lane took 46658 ms. Without the control, `claude` passed in `lanes3` (15911 ms).

## Item 2: no claimant copy reached B (`mentions`)

- `dispatch claim` writes `issues.claimed_by` = the session (`api/issue_claim.go:248`, the actor from `requireActor` at `:443`).
- The outbox reads it as the claimant (`outbox/threadreach/threadreach.go:132`, used at `outbox/batch_read.go:106`).
- The diagnostic this round adds to the row printed the comment's event: `notify: true`, actor `{"kind":"user","id":"alice"}`, and `published_destinations` that include `notifications.agent.01a2a66f-410d-7399-9807-827a3ce7c657`. So Dispatch did publish a session copy.
- [INFERENCE, not checked] The capture did not match that frame to the post. `framesOf` matches only frames that parse as `{event, delivery}` (`DispatchFrame` in `test/release-one-stack.ts`); a plain session copy's payload may not have that shape. The line was cut before `claimed_by`, so I did not confirm that the subject is B's.
- So far nothing points at production code. Next: print the raw payload of the frames on B's subject, and compare that subject with `claimed_by`.

## Item 1: the 32.9 s Dispatch stack start in `direct_takes` did not repeat

In `lanes4`, `direct_takes`' setup ended at 16979 ms. The lane failed only on its Stop row: `withdrawn` was `[]`, not the queued post. That row passed in `lanes2` with the source-loaded pi-envoy. [INFERENCE] The shipped build may take the second Send differently. Not looked into.

## Item 3 (rest): the reading of the request that takes a post, the command-outcome item, and the browser

- **`takingTurn`** now reads new input (`newInputText`: every message after the model's last reply, lists excluded). The old reading used only the newest message, and in `lanes3` that message held no text (the trail read `user`). With this change, `direct_holds` and `base_first_rollout` get past the taking requests. Both now fail on the row's own index assertion: "S's requests before the issue post's card, the first of which S sent before the posts" is not greater than 1. The card is taken in the first or second request. That assertion comes from the E2 design and needs the architect's reading; I did not change it.
- **`direct_lists` command-outcome row** fails again: S's next list (`currentAnswers`) lacks `Command history <id>, on no issue · outcome: ran`. Both outcomes were recorded within about 0.5 s. Harness or production is **not determined**. Next: compare the answers route's items for those ids with the list pi-envoy placed.
- **browser:** in `lanes4`, setup ended at 40872 ms. The attempt began 5270 ms before the test process, and the pi-envoy copy took 2.0 s, so both rows had about 1-2 s left and failed on their shares. The time spent inside Playwright is still not measured. In `lanes3` the step had not exited after 22.6 s; its output shows Playwright started the stack row and nothing after that. The row's weight is now 8.

## Controls

- `stack_s3_base_message_frame.patch` was remade against the current `base-first.live.test.ts`; `git apply --check` passes. Not run.
- `stack_c_reply_root_through_agent_token.patch` applies; not run (budget).
- `stack_s2_host_broker.patch`: run on a Job; see item 4.

## Checks (final files, before `lanes4`)

- `/legion/scratch/tmp/impl/slot.sh bunx tsc --noEmit -p .` (packages/envoy-client): `tsc=0`.
- `bunx biome check --diagnostic-level=warn packages/envoy-client/src/__tests__/release-one-stack/ packages/envoy-client/test/release-one-stack.ts`: "Checked 15 files in 115s. No fixes applied.", exit 0.
- Leak check of the added lines of the lane files, the helpers and `packages/envoy-client/BUILD.bazel`: exit 0.

## Lanes that passed with the final files (`lanes4`), ready to commit

`mentions_reviewer`, `direct_acts`, `message_acts`, `mentions_frames`. `direct` and `base_first` start only Claude sessions, so `lanes4` did not include them; they passed in `lanes3`, whose Claude sessions also ran the stack's `dispatch` (by its absolute path, not by PATH). `claude` passed in `lanes3`. Files: `packages/envoy-client/BUILD.bazel`, `packages/envoy-client/test/release-one-stack.ts`, and `packages/envoy-client/src/__tests__/release-one-stack/*` (all lanes share `stack-harness.ts`).

## What remains

1. `mentions` claimant row: check how the capture parses the published copy (see item 2).
2. `direct_takes` Stop row with the shipped build.
3. The index assertion in `direct_holds` and `base_first_rollout` (architect).
4. `direct_lists` command-outcome item: harness or production.
5. The browser lane: time inside Playwright, and the setup cost on a slow node.
6. Run the reviewer control and the S3 control.

---

# Round 3 (after Main's message: commit 8a8774da)

Status: **BLOCKED on the run tool.** The fixes below are in the workspace, uncommitted, and pass tsc (exit 0), biome ("Checked 15 files … No fixes applied.", exit 0) and the leak check (exit 0). None has run on a Job yet.
- `run-stack.sh` applies `jj diff -r @` onto its fixed head `H=4084d831`. Since 8a8774da, that diff is relative to 8a8774da, so on 4084d831 it would not apply: `direct-holds.live.test.ts` does not exist there.
- I killed run `lanes5` right after its snapshot and asked Main to move `H`.

## 1. Claimant row (`mentions`): Dispatch publishes the copy to B; the harness did not read it

- **Evidence** (lanes4, `mentions.test.log`, uncut):
  - The comment's event: `"notify":true,"actor":{"id":"alice","kind":"user","proven":true}`, `"published_destinations":[…,"notifications.agent.01a2a66f-410d-7399-9807-827a3ce7c657"]`.
  - The issue's claim: `"claimed_by":{"id":"01a2a66f-410d-7399-9807-827a3ce7c657","kind":"session",…}`.
  - In the same lane, B's sid is `01a2a66f-410d-7399-9807-827a3ce7c657` (`403 POST /api/v1/agents/01a2a66f-…/comments`).
  - So Dispatch published the claimant copy to B's subject. This is not a production defect.
- **Cause (harness):**
  - The outbox's own copy carries the event alone as the envelope's payload (`envelope`, `packages/envoy/internal/dispatch/outbox/publisher.go:2189-2192`, `Payload: string(payload)` at `:2223`).
  - `captureFrames` parsed only the `{event, delivery}` shape that a delivery's frame carries (`DispatchFrame` in `test/release-one-stack.ts`). It kept the copy with no event, so `framesOf` never matched it.
- **Fix:** `captureFrames` now reads both shapes: `{event, delivery}`, or the event alone.
- **Effect on other rows (not yet run):** rows that list frames on a session's subject now see the outbox's own copies too. The `mentions_frames` row also checks that no non-`comment.*` event frame reached a session in its span, so that check now covers those copies as well.

## 2. `direct_lists` command-outcome item: not settled yet

The row's failure message now holds the answers route's items for the two command posts (`GET /api/v1/agents/<S>/answers?command_outcomes=true&targeted_comments=true`, items whose id is either post) beside the list pi-envoy placed. It has not run yet.

## 3. `direct_takes` Stop row: `withdrawn` was `[]`

- **Evidence** (lanes4): `"outcome": "nothing_to_stop"`, no `withdrawn`. The row lasted 120 ms. The aside row before it passed in 1405 ms; it ends as soon as S's answer is stored.
- **Cause [INFERENCE]:** this is a harness cause, not the shipped build. S's answer turn on the aside row was still running when the Stop row began. The row reads the turn to stop from S's live view (`view.runningTurn()`) without first waiting for S to settle, so it named the aside's turn. That turn ended before the interrupt landed (`nothing_to_stop`). The Stop row passed in lanes2, when the aside row before it had failed and ended long before.
- **Fix:** the row calls `await s.settled()` before it opens the live view, as `withHeldTurn` does in `stack-harness.ts`.

## 4. E2 assertion `indexOf(takesCard) > 1` (`direct-holds.live.test.ts:69-72`) and the rollout row's twin

- **Plan** (`f-rollout`, plan-latest.md:426): "in the list pi-envoy gives S's model, a person's direct post to S that arrives while S runs a turn is held out before it is taken or withdrawn, the post S takes as its turn is not listed again beside that turn, the post Stop withdrew is dropped, and a person's issue post whose attempt reached S is held and dropped the same way".
- **Verification v55** (`verif55.md:11`, step 18, the rollout row): "each is held out of S's model list while its delivery is untaken, is not listed again beside the turn that takes it, and is dropped once a stop withdrew it". `c-direct-post` names "the take rows and the model-list rows of release-one-stack" as its tests (`verif55.md:47-54`).
- Neither text requires the card's taking request to be S's third request. That number comes from the E2 design (v267-E2-StackRows.md:38): "so an intermediate request is checked while the card is received but untaken".
- **Trail:** each assertion message now carries `requestsTrail`, which lists, per request of the phase, whether it follows a tool's result, which posts it brings as new input, and which its lists hold. The assertion is unchanged. The trail will show which request takes the card once the run goes.
- **Proposal (pending the architect):** assert what the words say. First, that every request from the card's arrival at S (its frame on S's subject) up to and including the request that takes it leaves it out of the lists; the current `expectNotListed` already checks this. Second, that at least one such request comes before the taking request, so the hold is seen in effect. Measure that from the request count at `deliveredTo`, not from the start of the phase.

## 5. Browser lane

- **lanes4 phases:**
  - Postgres took 4.3 s before the test process (the attempt began 5270 ms before it).
  - pi-envoy plugin copy 2004 ms; cookie Dispatch stack 16104 ms; Oh My Pi S 15679 ms; setup ended at 40872 ms.
  - In the same run, other lanes started the stack in about 4-5 s and S in about 4-8 s, so this node was slow while the lane ran.
  - The rows got about 1-2 s each.
- **Time inside Playwright:** still not measured.
  - lanes3: the step had not exited after 22.6 s. Its output shows the stack row started and nothing after.
  - Now Playwright runs with `--global-timeout` set to the row's time left less 4 s, and with `--reporter=line,json`, so it ends its own run first and names the step. The row logs the JSON report's run and test durations before it asserts the exit code.

## 6. Controls

`stack_c_reply_root_through_agent_token.patch` (on `mentions_reviewer`) and the remade `stack_s3_base_message_frame.patch` (on `base_first`) were in the killed `lanes5` snapshot. Both applied cleanly and both are reverted in the workspace. Neither has run.

## Files changed since 8a8774da

- `packages/envoy-client/test/release-one-stack.ts` (`captureFrames`)
- `packages/envoy-client/src/__tests__/release-one-stack/stack-harness.ts` (`requestsTrail`)
- `mentions.live.test.ts` is unchanged since 8a8774da: its claimant diagnostic was already part of that commit.
- `direct-takes.live.test.ts` (settle before the Stop row)
- `direct-lists.live.test.ts` (route evidence in the failure message)
- `direct-holds.live.test.ts` and `base-first-rollout.live.test.ts` (trail in the assertion messages only)
- `browser.live.test.ts` (Playwright bound and report timing)

### Item 2 evidence so far (lanes4, `direct_lists.test.log`, the list S's next request held)

- The newest whole list holds the issue post. The update after it holds the direct post S took ("Direct message 3f48688f-…, Is the rollout done …"). A further update holds `Command history 4e874b37-dae5-461e-a8d5-e34703b2d70d, on no issue · outcome: refused` with its command line.
- No list or update holds the `!echo` post `0351d407-d73b-4b40-9407-bf388a3076d8` ("outcome: ran"). Its attempt had already recorded `command_outcome = ran`, because the row waits for that before the prompted turn.
- So the refused `/model` command is listed and the shell command that ran is not. Two places can drop it:
  - the answers route does not serve it, which would be production, in Dispatch;
  - pi-envoy holds it out as taken, which would be production, in pi-envoy;
  - unless the row's expectation is wrong.
- Not settled yet. The next run prints the route's own items for both ids beside the list.
- [INFERENCE, to be checked by the next run] The ran shell command's report goes to S as a message for the next turn (`deliverAs: "nextTurn"`, `packages/pi-envoy/extensions/envoy.ts:1784-1795`, tagged with the post's id). The prompted turn's request then carries the post as new input. pi-envoy holds an item that a request takes as new input out of that request's list (`sessionAnswerHeld`, `packages/envoy-client/src/session-answers.ts:487-492`), which is the plan's "not listed again beside the turn that takes it". If this holds, pi-envoy follows its own rule, and the row expects the item in the wrong request. The refused `/model` command posts no such report, so it is listed. The failure message now also prints the new input of S's next request.

## Round 3 results so far

### lanes5: `gs://<build-bucket>/out/legion/20261224T053834Z-8a8774da62f4-27d3` (H 8a8774da)

Two controls rode in this snapshot: the reviewer control on `mentions_reviewer` and the S3 control on `base_first`.

| Lane | Result | Attempt ms | Note |
|---|---|---|---|
| mentions | PASSED | 13178 | the claimant row passes after the capture fix |
| direct_takes | PASSED | 12202 | all 4 rows; the Stop row passes after the settle |
| mentions_frames | PASSED | 12934 | |
| direct_acts | PASSED | 11051 | |
| message_acts | PASSED | 10240 | |
| mentions_reviewer (control) | PASSED | 13638 | see below |
| base_first (S3 control) | FAILED | 40761 | as the control should: "no answer came within 30000 ms" |
| direct_lists | FAILED | 10857 | command row (see the item 2 evidence) |
| direct_holds | FAILED | 42936 | the window assertions pass; the prompted turn after Stop never reached the stand-in |
| base_first_rollout | FAILED | 10946 | the window assertions pass; the twin is listed after Stop (requests 3, 4, 5) |
| browser | FAILED | 37958 | Playwright run 25.5 s: "Timed out waiting 25.51s for the test suite to run" after the stack row started |

**Reviewer control.**
- It printed `the root's stored author: {"id":"alice","act":{"scopes":["person"],"token_id":"3f0898b5-…","token_name":"release-one-stack"},"kind":"user","proven":true}`. That confirms item 1's code reading of the author.
- The row still passed: B answered the agent token's post through a card wake turn. So in lanes2 the missing answer came from the missing `dist/dispatch.js` in B's shell, not from the card.
- The architect then asked for the take assertion below; under it, this control must fail on "taken".

**Command item.** The answers route serves `{"text":"!echo ran-…","command_outcome":"ran","targeted":true}`. S's next list lacks it.

### lanes6: `gs://<build-bucket>/out/legion/20261224T060241Z-8a8774da62f4-1724`, the E2 row control (`controls/stack_s_model_list_holds.patch`, pi-envoy included in the snapshot)

- `base_first_rollout` FAILED (9629 ms) at the new window: "the moved issue post's comment twin, from S5's receipt of it through the request that takes it: the places, among 3 requests, whose lists hold it: [0]". The first request after S5's receipt lists the untaken twin, so the control bites on the window.
- `direct_holds` FAILED (11539 ms), but not at the window: it failed at the Stop part, with the issue post listed in requests 2, 3 and 4. Under the control the card was not listed in the window request.
  - [INFERENCE] The list in that request was not read again after the card arrived, so the control does not bite on `direct_holds`' window.
  - The window assertion there is therefore not yet shown to fail under its control.

## Changes since 73716c98 (in lanes7)

- **Take assertion (the architect's decision, envoy 9fe909b0):** `expectTaken(post, label, attempt = 1)` in `stack-harness.ts`.
  - It asserts one `comment_acceptances` row for the post, and one `comment.accepted` event whose `payload.attempt` is the attempt.
  - It asserts that a request of the session brings the stored body as a user message whose text is the body itself (`bringsAsOwnTurn` in `test/release-one-stack.ts`).
  - Called in: the reviewer direct-post row and C's-reply root; the direct_takes aside and forged-frame rows; direct_acts row 1; message_acts edit/delete of a taken post; the direct_lists take-list row; the direct_holds queued Send; both browser rows; both S2 rows.
  - Not called in rows that claim no take: T's refused answers, the command and retry rows, the btw mention, side questions.
  - The reviewer control was remade on this file and applies.
- **Command row (`direct_lists`):** per Main's agreement, conditional on lanes7's evidence.
  - The stand-in answers the prompted request with a tool step.
  - The row asserts that the request that brings the `!echo` report has it in its new input and holds the post out of its list.
  - It asserts that the next request lists the post with `outcome: ran`, and the refused one with `outcome: refused`.
  - Its messages print the route's items, both lists and the new input.
- **Prompt readers:** `promptedTurn`, `withHeldTurn` and `claimRole` now find their request by new input (`newInputText`), not the newest message. The newest message can be one with no text, as the lanes3 trails showed (`user`). [INFERENCE] This is the likely cause of direct_holds' missing prompted turn after Stop.
- **Stop parts:** their listing failures print `requestsTrail` for every request since the Stop's phase began.
- **Browser:**
  - `packages/dispatch/e2e/agents-direct-post.e2e.ts` names the stack row's steps with `test.step` (the agents list, the conversation opened, the Send stored, after a reload, the session's answer). The live row logs each step's duration from the JSON report.
  - The row's weight is now 30, and Playwright's global timeout is the row's time left less 2.5 s.

## Round 4 (after lanes7)

### lanes7: `gs://<build-bucket>/out/legion/20261224T062205Z-73716c980e11-10e4` (H 73716c98)

Passed, attempt in ms: mentions 13707, mentions_reviewer 28472, mentions_frames 14975, direct 22501, direct_takes 13792, direct_acts 16581, base_first 6963. Each of these asserts the take (`expectTaken`) wherever it claims one.

Failed: message_acts 13483, claude 12097, direct_lists 11303, direct_holds 16807, base_first_rollout 21228, browser 43024.

- In message_acts, claude, direct_lists and direct_holds, the take's own-turn check failed. The acceptance row and the `comment.accepted` event were found. Only the request check failed: it wanted a user message equal to the body and nothing else. Each host injects a taken post in its own form:
  - Oh My Pi puts `<system-notice>User interjection during work…</system-notice>` in front of the body when a turn is already running (message_acts.test.log:67-118, direct_lists.test.log:45-70, direct_holds.test.log:43-60).
  - claude-envoy quotes it as `[fence] Dispatch message <id>, the person's own words:\n<body>` (`quotedUnread`, packages/claude-envoy/hooks/mod-protocol.ts:312-316). An Envoy card in the same quote reads "…which nobody here typed".
  - Fix: `bringsAsOwnTurn(turn, post, body)` (test/release-one-stack.ts) accepts exactly these two forms. A card is neither form.
- The command row (direct_lists) passed in its new form: the request that brings the `!echo` report holds the post out, and the request after it lists both outcomes.

### Stop and cards behind a stopped turn (the architect's items 1 and 2)

**(1) What Stop withdraws.** The plugin's Stop withdraws only the Dispatch inputs it holds as a person's turn. It withdraws no card. Line numbers are the same code at a8f01faa and at the head:

- `withdrawForStop`, at a8f01faa envoy.ts:4231-4267 and at the head envoy.ts:4270-4306, takes:
  - the relay's `pendingInputs` in state `accepted`, or `handed` and typed;
  - `unwritten.typedTurns`, which holds the typed turns only (unwritten-frames.ts:180-185).
- It withdraws them from Oh My Pi's queue by their tag: `context.withdrawQueued(tags, { forInterrupt: true })` (a8f01faa :4247, head :4286).
- Its keys become the Stop answer's `withdrawn` (a8f01faa :4379, head :4418). Dispatch records `comment.withdrawn` only for the ids in that answer (`recordWithdrawals`, api/agent_interrupts.go:276-399).
- Only a person's direct turn is a pending input. That is a message with no issue, from a user, in mode aside or steer (`isUserTurnCandidate`: a8f01faa accept-user-turn.ts, messages only; head pi-shared/src/accept-user-turn.ts:39-54, which also admits direct comments).
- Every other delivery is a card, and cards carry no tag:
  - issue posts, mentions, and a late btw shown as an inert card with `LATE_BTW_NOTE` (head envoy.ts:2770-2785);
  - `handCard` (a8f01faa envoy.ts:1340-1372, head :1345-1377) sends them with `pi.sendMessage(…)`. An inert card goes as `deliverAs: "steer", triggerTurn: false`; any other card goes as `cardWake.deliveryFor` gives it, which is `aside` with a turn, or `followUp` during startup (card-wake.ts:136-155, unchanged since a8f01faa).
- So at both commits no card is withdrawn, from a message or from a comment, btw included. Oh My Pi keeps a queued card through the abort, and the next request brings it.
- An on-the-stack sign of this: the direct_holds Stop row asserts that the Stop answer is `{ outcome: "stopped", withdrawn: [<the queued direct post>] }`, which leaves the issue post out. That assertion passed in lanes5.

**(2) The same Stop sequence with messages.** The control is `merge2/controls/stack_stop_message_cards.patch` (base_first_rollout).

- After the comment round it runs a second Stop round with three base messages to S5 on the issue: `POST /api/v1/issues/{key}/messages` at the base, steer.
- For each round it logs the Stop's answer, each post's frames (event type and delivery) and the request trail.
- In lanes7 the comment round's own twin is already a base message, and it arrived as new input after the Stop beside the release-1 comment (base_first_rollout.test.log:45-50, request #2). So I expect the message round to show the same: the message cards are also taken as new input after Stop. Result: see lanes8.

### direct_holds' window (Main's item 2): why the E2 control did not fail there

- The window was checked only on the issue post whose body is `longBody(cardHead)`. That body is more than `DISPATCH_EVENT_BODY_MAX` (32000) characters (stack-harness.ts:96-100).
- The server keeps the item that crosses `max_chars` with its whole text (api/session_answers.go:246-255). The client then stops at any item whose block reaches `SESSION_ANSWERS_MAX_CHARS` = 8000 and leaves that item and every older one out (envoy-client/src/session-answers.ts:18, :238-243).
- So no list ever shows that post, whether it is held or not, and the window check could not fail. The same is true of the long post in base_first_rollout ("the release-1 issue post that mentions S5"). That row's other two posts are short and carry the check: lanes6 failed on the twin.
- Change (direct-holds.live.test.ts): S's read of the long post's whole body is still held at the proxy. A second, short issue post mentioning S is sent behind it, and its card waits behind the held one. The window is checked on the short post, and the window's request trail is now in both failure messages.
- Not run yet. The E2 control (`controls/stack_s_model_list_holds.patch`) on `direct_holds` should now fail at the window.

### Browser (Main's item 3): where the time goes; cause not yet found

- lanes7: setup ended at 20.7 s (cookie Dispatch stack 12.9 s, Oh My Pi S 5.8 s). Playwright's run was 18.1 s. "the session in the agents list" (API) took 21 ms. "the session's conversation opened" had not ended when Playwright's global timeout ended the run. A global timeout prints no call log, so the step's own wait was not named.
- The Agents page opens every group by default (`everyGroupOpen`, web/src/features/agents/agent-groups.ts:63-65; AgentsPage.tsx:1624). So a folded group does not explain a hidden row.
- Changes, not run yet:
  - e2e/agents-direct-post.e2e.ts: `openConversation` names its steps ("the Agents page", "the session's row", "the session's comment box"). The stack row sets its own timeout from `DISPATCH_E2E_RELEASE_ONE_DEADLINE_MS`, so it ends 1.5 s before Playwright's global timeout. Playwright then reports the pending step with its call log and writes `error-context.md` (the page's snapshot).
  - browser.live.test.ts: passes that deadline. It logs nested step times and when the test began within Playwright's run. On failure it appends every `error-context.md` under the output directory to the message.

### Where this round stopped (request budget)

- Not run on a Job since lanes7: the new matcher, the direct_holds window change, the browser instrumentation, the reviewer control, the Stop message control and the E2 control on the new window.
- Next run, lanes8: apply `stack_c_reply_root_through_agent_token.patch` and `stack_stop_message_cards.patch` for the snapshot only, run `run-stack.sh lanes8 message_acts claude direct_lists direct_holds browser mentions_reviewer base_first_rollout`, then revert both patches.
- Then lanes9: apply `stack_s_model_list_holds.patch` and run `run-stack.sh lanes9 direct_holds` (the E2 control at the new window).
- base_first_rollout's and direct_holds' Stop parts (a card behind a stopped turn is shown and listed afterwards) wait for the architect's word on (1) and (2). I made no production change.

## Round 5

### lanes8: `gs://<build-bucket>/out/legion/20261224T070529Z-73716c980e11-af24` (H 73716c98)

The snapshot held the reviewer control and the Stop-message control; both were reverted after the snapshot was taken.

| Lane | Result | Attempt (ms) | Notes |
|---|---|---|---|
| message_acts | passed | 12454 | the new matcher |
| direct_lists | passed | 14653 | the new matcher |
| mentions_reviewer | failed (control) | 15001 | see "Reviewer control" below |
| base_first_rollout | failed (control) | 17040 | see "Stop and message cards" below |
| direct_holds | failed | 18807 | the window passed; the old Stop part failed, as lanes6 did |
| claude | failed | 42409 | see "claude row 2" below |
| browser | failed | 41882 | see "Browser" below |

**Reviewer control** (`stack_c_reply_root_through_agent_token.patch`), mentions_reviewer.test.log:64-87:
- The root's stored author is `{"id":"alice","act":{"scopes":["person"],"token_id":…,"token_name":"release-one-stack"},"kind":"user"}`.
- S's take was refused: `409 PUT /api/v1/comments/<root>/deliveries/1/state`.
- B still answered, through a card.
- The row fails at the take assertion: acceptance row 0, `comment.accepted` events 0. The control fails as wanted.

**Stop and message cards** (`stack_stop_message_cards.patch`), base_first_rollout.test.log:38-55:
- Comment round:
  - The Stop's answer is `{"outcome":"stopped","withdrawn":[]}`.
  - Frames: the twin came as `message.created` steer; the release-1 posts came as `comment.created` steer.
  - Requests since the Stop: #1 brings all three as new input and lists none of them; #3 lists all three.
- Message round (three base messages, `message.created` steer):
  - The Stop's answer is `{"outcome":"stopped","withdrawn":[]}`.
  - #1 brings all three as new input and lists none; #3 lists all three.
- Message cards and comment cards behind a stopped turn behave the same, so per the architect this is no defect.

**Browser** (browser.test.log:41-120):
- Step times: the Agents page 916 ms, the session's row 5 ms, the session's comment box 14842 ms. The row's own timeout ended it there.
- The wait was for `getByRole('button', { name: '', exact: true })` in S's row.
- Cause, in the e2e row: S has no title in the agents list, and `openConversation` clicked the button by `listed.title`, which is "". The page labels an untitled session with `sessionLabel(id, title)`, the short id (`button "session:01a2a6f2…"` in the page snapshot; contracts/src/actor-label.ts:24-31, web/src/features/refs/SessionName.tsx:61).
- Fix: `openConversation` clicks `sessionLabel(session, title)`.

**claude row 2** (S2's session-start list):
- Row 1 passed (1.6 s), take assertion included.
- Row 2's direct post was never taken within 26 s. S2's last requests are row 1's broadcast copy (the card was raised again between turns) and the btw mention; no request of S2 brings the new post.
- Cause not found yet. `answerOfAttempt`'s failure now also lists every proxied request that names the post: whether S2 took it (PUT …/state) and what it read.

### Stop parts rewritten per the architect (envoy 096395f0)

**direct_holds:**
- The Stop answer must be `{ outcome: "stopped", withdrawn: [the queued direct post] }`.
- `expectWithdrawn` checks that post: `withdrawn_at` is set and there is one `comment.withdrawn` event for attempt 1. That post is absent from every later list.
- The issue post's card behind the stopped turn is held out of every request from the Stop through the request of the next turn that takes it.
- A later prompted turn makes sure a list built after the take exists.

**base_first_rollout:** two Stop rounds with the same checks.
- First round: the release-1 comments and the base twin, plus a direct post from release 1 that S5 accepts as a pending turn. It is withdrawn: Stop answer, `withdrawn_at`, `comment.withdrawn`, absent from every later list.
- Second round: three base messages. The row asserts their frames are `message.created`, which keeps the message comparison in the row for good.
- In both rounds each card is held out through the request that takes it in the next turn.

**Harness:** `expectWithdrawn(post, at = the lane's stack, attempt = 1)` in stack-harness.ts. `at` takes any stack with `readDatabase`; the rollout passes its base.

### lanes9: `gs://<build-bucket>/out/legion/20261224T073035Z-73716c980e11-3a2c` (E2 control on direct_holds)

- With `stack_s_model_list_holds.patch` applied (pi-envoy records no receipt hold, and the read carries no `targeted` marks), direct_holds now fails at the window (direct_holds.test.log:43-51). The failure: "the issue post whose attempt reached S, from S's receipt of it through the request that takes it".
  - #0: the direct post is new input, and the issue post is listed.
  - #1: the issue post is new input, and it is listed again.
  - Places [0, 1]; attempt 9386 ms.
- Without the control, lanes8 passed the same window. So the window check now proves the hold in direct_holds too.

### lanes10: `gs://<build-bucket>/out/legion/20261224T074739Z-73716c980e11-b4ad` (all 13 lanes, final harness)

Passed, attempt in ms: mentions 11233, mentions_reviewer 12433, mentions_frames 10966, direct 14939, direct_takes 16134, direct_lists 9816, direct_holds 16885 (new Stop part), direct_acts 11481, message_acts 14428, claude 9098 (both rows), base_first 6715.

Failed:
- **browser, 20553 ms.** Playwright's row passed in 7.2 s:
  - Agents page 1246 ms, the row 3 ms, comment box 74 ms, Send 110 ms, reload 294 ms, S's answer 1830 ms.
  - The live row then counted 2 new posts in S's direct conversation: the Send's root, and S's reply, which the e2e row waits for. The cause is that `directPosts` lists replies too.
  - Fix (browser.live.test.ts): count the roots, `reply_to` null.
- **base_first_rollout, 42990 ms.** It failed inside the lane at "S5's take of the direct post into its queue".
  - The base holds the publisher, and at a8f01faa it has no `/agents/{session_id}/comments` route and its outbox knows no `direct_session_id` (`git grep` in a8f01faa's api/ and outbox/ finds none). So a release-1 direct post written while the base publishes never reaches S5. This is sent to the architect as a question.
  - The rollout's withdrawn leg now runs on a base direct message: `POST /api/v1/agents/{sid}/messages` steer, which S5 takes as a pending turn today. The row waits for S5's 200 PUT `…/{id}/deliveries/1/state` at the S5 proxy.

### After the architect's conditions (envoy 2f14690c)

- **base_first_rollout leg (b):** it runs on a base direct message. The row's comment gives the reason: the base holds the publisher, so a release-1 direct post reaches no session yet. That is a cost release 1 accepts while the base serves (Main: spec v37 "Costs while the base serves").
  - Release 1's side is checked as a person sees it: `expectWithdrawn` (the `comment.withdrawn` event and `withdrawn_at`), and the post absent from every later request's list of S5.
- **Negative control** for both rows: `merge2/controls/stack_stop_withdraws_nothing.patch`.
  - It inverts the guard in `withdrawForStop` (pi-envoy extensions/envoy.ts:4276), so Stop withdraws nothing.
  - Expected: both rows fail at the Stop answer (`withdrawn` is `[]`, not the pending post).
- **Browser row:** it counts the Send's roots. It also asserts that S's answer is the conversation's one reply: `{ id: answer.id, reply_to: post }`.

### lanes11: `gs://<build-bucket>/out/legion/20261224T081947Z-73716c980e11-5f33` (browser, base_first_rollout, claude); the node was overloaded

| Lane | Result | Attempt (ms) | Slow setup on this node | Same phase in lanes10 |
|---|---|---|---|---|
| claude | TIMEOUT | 60941 | "Claude Code plugin copy" 16.8 s | about 0.01 s |
| browser | FAILED | 54858 | the attempt began 40.8 s before the test process; natsd was not healthy within the 1 s left | n/a |
| base_first_rollout | FAILED | 48841 | base stack 9.7 s, Oh My Pi S5 14.3 s | a few seconds each |

- claude and browser give no evidence about the code in this run.
- base_first_rollout: S5's take of the base direct message was not seen (no 200 PUT `…/deliveries/1/state` at the S5 proxy) before the row's guard. The cause is not known yet.
  - The row's failure now lists S5's requests that name the message and its frames on S5's subject.

### Rollout take wait, fixed after lanes11

- The wait for S5's take of the base direct message looked for a comment's take (PUT `…/deliveries/1/state`).
- pi-envoy takes a message with `POST /api/v1/messages/{id}/deliveries/{attempt}/accept` (`acceptMessageDelivery`, envoy-client src/dispatch-http.ts:2191-2208). The wait now matches that path with a 2xx answer.
- On failure it still lists S5's requests and frames for the message.

### Where Round 5 stands

- **Committed by Main as 292e180e:** the 13 files lanes10 passed.
- **Held in the working copy:**
  - browser.live.test.ts: roots-only count, and S's answer as the conversation's one reply.
  - base-first-rollout.live.test.ts: the Stop rounds, the base direct message, and the take wait on the accept route.
  - packages/dispatch/e2e/agents-direct-post.e2e.ts: named steps, the row deadline, and `sessionLabel`.
  - Checks on the final files: tsc exit 0 (envoy-client and dispatch e2e), biome exit 0, leak check exit 0.
- **Next, once run-stack.sh's H is 292e180e:**
  - lanes12: `run-stack.sh lanes12 browser base_first_rollout claude`.
  - lanes13: apply `controls/stack_stop_withdraws_nothing.patch`, run `run-stack.sh lanes13 direct_holds base_first_rollout`, then revert the patch.

### lanes12: `gs://<build-bucket>/out/legion/20261224T092140Z-73716c980e11-b60f` (H 73716c98, patch `jj diff --from H --to @`)

- **browser: passed**, 8673 ms. Roots-only count, and S's answer is the one reply.
- **claude: passed**, 6395 ms.
- **base_first_rollout: failed**, 7722 ms.
  - Both Stop rounds passed: comment and message cards held through their take; the base direct message withdrawn (Stop answer, `comment.withdrawn`, absent from later lists); base messages' frames `message.created`.
  - It fails at the last leg (:348), "the post whose delivery S5 has not received, shown as a mention". The fourth post is in none of S5's lists.
  - The base lists each base message twice, as `/comment/<id>` "mentioned you" and `/message/<id>` "sent you a message" (base_first_rollout.test.log:72-120).
  - Guess, not checked: the fourth post's message twin carries the base's `targeted` mark, and pi-envoy marks the comment item targeted by id (`markedTargeted`, pi-envoy src/session-answers-context.ts:587-602) and holds both.
  - The failure now prints the base's answers items of the fourth post.

### lanes13: `gs://<build-bucket>/out/legion/20261224T093834Z-73716c980e11-82bc` (control `stack_stop_withdraws_nothing.patch`)

- direct_holds fails at the Stop answer: `withdrawn` `[]` instead of the queued direct post (direct_holds.test.log:57-65). Attempt 39512 ms on a slow node: setup took 26.7 s.
- base_first_rollout fails at its first Stop answer: `withdrawn` `[]` instead of the base direct message (base_first_rollout.test.log:49-57). Attempt 24433 ms.
- The control was reverted after the snapshot.

### lanes14: `gs://<build-bucket>/out/legion/20261224T100235Z-73716c980e11-3fdd` (base_first_rollout alone)

- The Stop parts passed again.
- The last leg fails (base_first_rollout.test.log:45): `the base's items of it: []`. The base's answers route lists the fourth post neither as a comment nor as a message.
- Cause: the base lists a comment only through S1 (`reached_by_destination`), the events whose `published_destinations`, which the outbox records in `outbox.recordBatch` when it publishes, hold the session's topic (a8f01faa sessionanswers/sessionanswers.go:46-66, :72-87). The row holds the base's send before the listener, so no destination is recorded and the base lists nothing.
- This is not a production defect, and pi-envoy is not holding the post.
- Options sent to Main for the architect:
  - (A) move the hold to after the listener: new harness hold on S5's Envoy connection, not yet shown possible;
  - (B) change the leg to what the base gives: listed nowhere while the send is held, then received, held while untaken, and taken.
- I recommended (B). The leg is unchanged until the architect answers.

### Files and state

- **In the working copy, not yet committed:**
  - browser.live.test.ts and packages/dispatch/e2e/agents-direct-post.e2e.ts: lanes12 passed them.
  - base-first-rollout.live.test.ts: Stop parts passed in lanes12 and lanes14; its last leg waits for the architect.
- **Controls:** `stack_stop_withdraws_nothing.patch` (lanes13) and `stack_stop_message_cards.patch` (lanes8), both run and reverted.

### The last leg on a paused consumer (architect's choice (A), envoy 451f28ba)

**Change:**
- `pauseSessionConsumer(natsUrl, session)` (test/release-one-stack.ts) pauses `s-<session>` on `ENVOY_NOTIFICATIONS` with nats.js `jsm.consumers.pause` and resumes it after.
  - Those names are the listener's fixed consumer names; the stack sets no `ENVOY_CONSUMER_NAMES`.
  - The repo had no TS helper to reuse: its other pauses are Go `js.PauseConsumer` calls.
  - The stack's natsd embeds nats-server 2.15.4.
- The rollout's last leg now runs in this order:
  1. Pause S5's consumer, then post the fourth comment.
  2. Wait for its frame on S5's subject and for the base to list it.
  3. S5's next list shows it as a mention.
  4. Resume the consumer. S5 takes it in a later turn, and the taking request does not list it.
- The old hold of the base's send before the listener is removed.

**lanes15** (`gs://<build-bucket>/out/legion/20261224T104602Z-73716c980e11-52bd`): base_first_rollout passed, 13519 ms.
- Setup 0.7 s; base stack 4.1 s; head process 0.9 s; Oh My Pi S5 4.6 s; the row 11.7 s.

**Control** (`controls/stack_unreceived_base_post_dropped.patch`):
- `sessionAnswerTargeted` (envoy-client src/session-answers.ts:506) also counts an unmarked item as reached. The plugin then holds a base-listed post it has not received, so the mention never shows.
- It runs as lanes16.

### lanes16: `gs://<build-bucket>/out/legion/20261224T110440Z-73716c980e11-4649` (control `stack_unreceived_base_post_dropped.patch`)

- base_first_rollout fails at its claim, 21815 ms, base_first_rollout.test.log:52: "the post whose delivery S5 has not received, shown as a mention".
- The earlier legs passed under the control. The control was reverted.
- run-stack.sh changed while the run went on and stopped at a syntax error on line 33, so I fetched the artifacts by hand.

## Control list (V57, read with `dispatch doc-read --issue INFRA-9373 --artifact verification-md`; INFRA-187's controls from its verification-md)

V57 names a control as "INFRA-187's" for c-one-frame-family, c-agent-mention, c-direct-post and c-message-acts. It adds its own clauses for c-one-frame-family, c-agent-mention and c-direct-post. For c-rollout it names its own controls.

Below, "run" means run on a Job; it gives the run and the failure line. Patches are in `merge2/controls/`.

### Run, and failing at the claim

| Check: control | Lane, row | Patch | Run | Failure |
|---|---|---|---|---|
| c-rollout: "Keep … the model list …" (the E2 model-list hold); c-direct-post: "List a post that reaches S by its own attempt as main lists a comment …" | direct_holds window; base_first_rollout window | `stack_s_model_list_holds` | lanes9 `20261224T073035Z-73716c980e11-3a2c`; lanes6 `20261224T060241Z-8a8774da62f4-1724` | direct_holds.test.log:43, the window, places [0, 1]; base_first_rollout.test.log:45 in lanes6, the twin at [0] |
| Architect: Stop withdraws nothing (negative control of leg (b)) | direct_holds Stop; base_first_rollout Stop | `stack_stop_withdraws_nothing` | lanes13 `20261224T093834Z-73716c980e11-82bc` | direct_holds.test.log:57 and base_first_rollout.test.log:49, `withdrawn` `[]` |
| Architect: plugin drops a base-listed post it has not received | base_first_rollout last leg | `stack_unreceived_base_post_dropped` | lanes16 `20261224T110440Z-73716c980e11-4649` | base_first_rollout.test.log:52 |
| c-one-frame-family (V57): claude-envoy answers a base message frame at the head's message reply route | base_first S3 | `stack_s3_base_message_frame` | lanes5 `20261224T053834Z-8a8774da62f4-27d3` | "until gave up waiting for S3's answer … at the head's message reply route" |
| Architect: host broker | claude S2 rows | `stack_s2_host_broker` | lanes4 `20261224T044012Z-4084d831ce4e-ea59` | "requests at the host's secrets broker: POST /v1/oauth/token" |
| Architect: B's take | mentions_reviewer row 3 | `stack_c_reply_root_through_agent_token` | lanes8 `20261224T070529Z-73716c980e11-af24` | mentions_reviewer.test.log:73, the take (acceptance 0, events 0) |
| Comparison (no failure wanted): message cards behind Stop | base_first_rollout | `stack_stop_message_cards` | lanes8 | evidence only; now kept as a round in the row |

### Named, written, not run yet

| Check: control | Lane, row | Patch | Planned job |
|---|---|---|---|
| c-agent-mention: drop `--delivery` | mentions row 1 | `stack_cli_drops_delivery` | B |
| c-agent-mention: close K without posting its reason | mentions row 4 | `stack_close_posts_no_reason` | A |
| c-agent-mention (V57): post the close reason through the message route | mentions row 4 | `stack_close_reason_message_route` | B |
| c-direct-post: claude-envoy's take reads only message frames | claude row 1 | `stack_claude_takes_only_message_frames` | B |
| c-one-frame-family and c-direct-post (V57): a client answers a direct post at the message reply route | claude row 1 | `stack_answer_at_message_reply_route` | D |
| c-direct-post: record S2's comment take only on a turn | claude row 2 | `stack_s2_session_start_list` | A |
| c-direct-post: inject the frame's text | direct_takes row 4, forged frame | `stack_inject_frame_text` | A |
| c-direct-post: record no take of a comment delivery | direct_lists row 1 | `stack_s_next_list_takes` | A |
| c-rollout: hold and drop a base listing by the list's mark alone | base_first_rollout | `stack_step18_base_listing` | B |
| Earlier worker's control for the cookie-stack fix (session's own post) | direct_takes row 1 | `stack_session_post_lands_as_session` (Go, server.go; via CONTROL_PATCH) | C, alone: it refuses every bearer request |
| Harness control: browser row skipped | browser | `stack_browser_send` (remade, applies) | A |

### Named, located in code, patch not yet written (all Go, via CONTROL_PATCH)

| Control | Row | Code |
|---|---|---|
| Stop the claimant's copy | mentions row 2 | `takesClaimantRoute`, outbox/recipients.go:75-77: invert `claimant == ""` |
| A `--session` post stored without the person scope | mentions row 3 | api/direct_posts.go:114-120 `createDirectPost` with `optionalActor` in place of `actingPerson`, and drop `OAuthScopes: v2PersonScope` in route_api_v2_agents_{session_id}_comments+post.go:27 |
| A direct post stored with an extra mention | mentions_reviewer row 2 | api/direct_posts.go:64-69: no refusal |
| C's reply stored / remove the session check of either answer route | mentions_reviewer row 4; direct_acts row 2 | api/comment_delivery.go:1131-1134 (direct-replies, the comment reply route and the message reply routes all reach this check through `answerCommentDelivery`) |
| V57: the comment-backed message reply routes' own session check | direct_acts row 2 | the same check, made to skip only where `messageRouteOf(r)` holds (message_shape.go:36) |
| Deliver a direct post to a session its body names | direct_acts row 1 | api/direct_posts.go:77 `named: true` changed to `false` |
| Put back a message frame producer (broadcast `message.created`) | mentions_frames row 1 | api/comment_create.go:1097: event type `message.created` when `comment.BroadcastID != nil` |
| Take the side question's answer only at the comment reply route | mentions_frames row 2 | api/direct_posts.go:433-440: refuse `!found` at direct-replies |
| Drop Dispatch's own queue | direct row 1 | api/relay_intent.go:124: pass `false` for queued |
| Drop connected_only | direct row 2 | api/direct_posts.go:95 `connectedOnly: false` |
| Drop urgency | message_acts row 1 | api/direct_posts.go:95 `urgency: nil` |
| Drop the command outcome | message_acts row 2; direct_lists row 2 | api/direct_posts.go:444 `CommandOutcome: nil` |
| Drop the mode in the retry's key | message_acts row 3 | api/comment_delivery.go:825-827 `retryKeyOfComment` with a fixed mode |
| Accept an edit of a direct post | message_acts row 4 | api/comment_actions.go:209 skip `refusedDirectPostWrite` in `editComment` |
| V57 c-rollout: keep a withdrawn item in the model list | base_first_rollout withdrawn leg | pi-envoy `withdrawnMessages` (src/stop-withdrawn.ts) returns none (to write) |

### Named, but on targets outside these 13 lanes (no stack row)

- c-direct-post: the take checks' refusal rows, the read rule, the reference reads, the parties, follow rows, the delegated replies, the private-project rows, the successor, readablePost (the answers row), the agent list, and the session query parameter. These run in `api_release_one_test` and TestTheSessionRuleReadsADirectPostPastTheSightGate, which V57's c-direct-post run names.
- The T0 rows (older reader, head pi-envoy build): no T0 row is in these lanes. The held draft is `merge/held/E2-T0-rows.live.test.ts.draft`.
- c-one-frame-family: drop a base-schema member from a direct post's frame. This runs in `bun_test_base_release` (base-release-decodes-release-one-frames.test.ts).
- c-message-acts: "answer pending when the relay settled within the second": TestADirectPostCreateAnswersTheOutcomeTheRelaySettled.
- c-rollout steps 1-17 and 19: the two-build Go test.

### Rows whose check names no control of their own (V57: none beyond the check's)

- direct_takes row 2 (aside), row 3 (Stop withdrawal; `stack_stop_withdraws_nothing` covers the same rule in direct_holds).
- mentions_reviewer row 1 (role mention in aside; `stack_cli_drops_delivery` also changes it).
- message_acts row 5 (an issue comment's edit and delete by its author).
- browser row 2 (S still answers after the browser step).

### Job plan, not started

Each job applies its patches for the snapshot only and reverts them after. Go patches go through `CONTROL_PATCH=<file>`. Several Go controls share files, so each job's Go controls are one combined patch file.

- **Job A**, lanes mentions, mentions_reviewer, mentions_frames, direct, direct_acts, direct_takes, direct_lists, message_acts, claude, browser:
  - TS: `stack_close_posts_no_reason`, `stack_s2_session_start_list`, `stack_inject_frame_text`, `stack_s_next_list_takes`, `stack_browser_send`.
  - Go: claimant, person scope, extra mention, session check, body-named delivery, broadcast producer, side question, queue, connected_only and urgency, command outcome, retry key, edit.
- **Job B**, lanes mentions, claude, direct_acts, base_first_rollout: `stack_cli_drops_delivery`, `stack_close_reason_message_route`, `stack_claude_takes_only_message_frames`, `stack_step18_base_listing`, plus the Go message-route-only session check.
- **Job C**, direct_takes alone: `stack_session_post_lands_as_session` (Go).
- **Job D**, claude and base_first_rollout: `stack_answer_at_message_reply_route`, plus the keep-withdrawn pi-envoy control.

Added to "Named, located in code, patch not yet written":
- c-agent-mention "A direct post that an issue's conversation shows" and c-direct-post "Store the post with an issue owner": mentions_reviewer row 3. That row checks `issue_key: null` and the issue's comments (mentions-reviewer.live.test.ts:133-139).
- The control would make api/direct_posts.go:147 `writeComment(w, r, sessionOwner(session), …)` use an issue owner. It needs a fixed issue key, so it is a harness-built Go patch. It is not yet written.

## Round 6: the named controls on Jobs

### Patch files in `merge2/controls/`

- **Go patches**, applied through `CONTROL_PATCH`, built on H's files. Each patch combines its job's Go controls; the hunks are listed per control below.
  - `stack_jobA_go_controls.patch`
  - `stack_jobB_go_message_route_session_check.patch`
  - `stack_jobE_go_broadcast_message_created.patch`
  - `stack_jobF_go_direct_post_issue_owner.patch`
  - `stack_session_post_lands_as_session.patch` (Job C)
- **pi-envoy:** `stack_keep_withdrawn_in_list.patch` (Job D).

### Jobs

- **A (lanes17):** lanes mentions, mentions_reviewer, mentions_frames, direct, direct_acts, direct_takes, direct_lists, message_acts, claude, browser.
  - TS controls: `stack_close_posts_no_reason`, `stack_s2_session_start_list`, `stack_inject_frame_text`, `stack_s_next_list_takes`, `stack_browser_send`.
  - Go controls in `stack_jobA_go_controls.patch`:

| Code | Change | Row |
|---|---|---|
| outbox/recipients.go:76 | no claimant copy | mentions row 2 |
| api/direct_posts.go:114-124 | a credential without the person scope writes the post | mentions row 3 |
| route_api_v2_agents_{session_id}_comments+post.go:27 | `OAuthScopes` dropped | mentions row 3 |
| api/direct_posts.go:66 | no refusal of an extra mention | mentions_reviewer row 2 |
| api/comment_delivery.go:1131 | no session check at the answer routes | mentions_reviewer row 4, direct_acts row 2 |
| api/comment_create.go:594-597 | a direct post also reaches the sessions its body names | direct_acts row 1 |
| api/direct_posts.go:442-445 | direct-replies refuses an id no comment holds (the side question) | mentions_frames row 2 |
| api/relay_intent.go:124 | no queued state | direct row 1 |
| api/direct_posts.go:95 | no urgency, no connected_only | message_acts row 1, direct row 2 |
| api/direct_posts.go:449 | no command outcome at direct-replies | message_acts row 2, direct_lists row 2 |
| api/comment_delivery.go:826 | retry key without the mode | message_acts row 3 |
| api/comment_actions.go:209 | an edit of a direct post is accepted | message_acts row 4 |

- **B:** lanes mentions, claude, direct_acts, base_first_rollout.
  - `stack_cli_drops_delivery` (mentions row 1).
  - `stack_close_reason_message_route` (mentions row 4).
  - `stack_claude_takes_only_message_frames` (claude row 1).
  - `stack_step18_base_listing` (base_first_rollout).
  - Go: the session check skipped at the message reply routes alone (direct_acts row 2).
- **C:** direct_takes alone, `stack_session_post_lands_as_session` (row 1).
- **D+E:** direct_holds, base_first_rollout and mentions_frames.
  - `stack_keep_withdrawn_in_list` (withdrawn legs).
  - Go broadcast `message.created` (mentions_frames row 1).
- **F:** mentions_reviewer alone, Go: the direct post stored with an issue owner (row 3).
- **G:** claude alone, `stack_answer_at_message_reply_route` (row 1).

### Job A, lanes17: `gs://<build-bucket>/out/legion/20261224T115427Z-73716c980e11-2ac4`

Build exit 0. All 10 lanes failed, as expected under controls. Log lines are in `jobs-stack/lanes17.art/out/stack/<lane>.test.log`.

Fails at its claim:

| Check | V57 / INFRA-187 control words | Lane, row | Log line | Failure |
|---|---|---|---|---|
| c-agent-mention | "Stop the claimant's copy of an unmentioned comment" | mentions row 2 | mentions.test.log:53 | "until gave up waiting for the claimant's copy on B's subject" |
| c-agent-mention | "a --session post stored without the person scope" | mentions row 3 | mentions.test.log:74 | `expect(run.code).toBe(1)`, received 0: A's session stored the post |
| c-agent-mention | "Make the command close K without posting its reason: K's comments hold no reason" | mentions row 4 | mentions.test.log:88 | the comments holding the reason have length 0 |
| c-agent-mention | "a direct post stored with an extra mention" | mentions_reviewer row 2 | mentions_reviewer.test.log:51 | `--mention session:…` exit 0, not 1 |
| c-one-frame-family | "take its answer only at the comment reply route" | mentions_frames row 2 | mentions_frames.test.log:54 | "until gave up waiting for T's answer to the Define side question at direct-replies" |
| c-message-acts | "Drop … Dispatch's own queue" | direct row 1 | direct.test.log:41 | "until gave up waiting for the post's attempt to be queued" |
| c-message-acts | "Drop … connected_only" | direct row 2 | direct.test.log:52 | the attempt's `connected_only` is null, not "connected_only" |
| c-direct-post | "Remove the session check from either answer route: T's answer is stored" | direct_acts row 2 | direct_acts.test.log:75 | T's `/direct-replies` answer stored (the answer's body printed) |
| c-direct-post | "Inject the frame's text: the forged-frame row fails" | direct_takes row 4 | direct_takes.test.log:90 | S's request trail holds "body: Forged words a publisher wrote …", so S injected the frame's text; the row stops at the answer wait, since the stand-in finds no stored body to answer |
| c-message-acts | "Drop … the command outcome" | direct_lists row 2 | direct_lists.test.log:92 | "until gave up waiting for the command post … to record ran" |
| c-message-acts | "Drop … the command outcome" | message_acts row 2 | message_acts.test.log:89 | `command_outcome` not "ran" |
| c-message-acts | "Drop … urgency" | message_acts row 1 | message_acts.test.log:45 | urgency not "high" |
| c-message-acts | "Drop … the mode in the retry's key" | message_acts row 3 | message_acts.test.log:133 | "until gave up waiting for the answer of attempt 2" |
| harness | browser row skipped | browser row 1 | browser.test.log:57 | "the browser step's report, which must hold … passed alone" |

Not judged in this run:
- The forged-frame control (`stack_inject_frame_text`) changes every take that pi-envoy injects. So these rows failed first at the take's own-turn check: mentions_reviewer row 3 and row 4, direct_acts row 1, direct_takes row 2, direct_lists row 1, message_acts row 4, browser row 2.
- As a result, their own controls are not judged here:
  - mentions_reviewer row 4: session check;
  - direct_acts row 1: body-named delivery;
  - direct_lists row 1: no take recorded;
  - message_acts row 4: edit accepted.
- claude row 2 (`stack_s2_session_start_list`) failed at the wait for its opening direct post's answer (claude.test.log:54), not at the list count. lanes8 showed the same failure on that wait without any control. Not judged.
- These go to **Job A2**, which runs without the injection control.

### Job A2, lanes18: `gs://<build-bucket>/out/legion/20261224T122840Z-73716c980e11-0576`

Build exit 0. Controls: `stack_jobA2_go_controls.patch` (the session check; body-named delivery; edit accepted), `stack_s_next_list_takes`, `stack_s2_session_start_list`.

| Check | Control words | Lane, row | Log line | Failure | At the claim |
|---|---|---|---|---|---|
| c-agent-mention | "C's reply stored" (the session check removed) | mentions_reviewer row 4 | mentions_reviewer.test.log:73 | `expect(run.code).toBe(1)`: C's reply stored | yes |
| c-direct-post | "Remove the session check from either answer route" | direct_acts row 2 | direct_acts.test.log:52 | T's `/direct-replies` answer stored | yes, as in Job A |
| c-message-acts | "Accept an edit of a direct post: the refusal row fails" | message_acts row 4 | message_acts.test.log:67 | the PATCH did not reject | yes |
| c-direct-post | "Record no take of a comment delivery: S's next list holds neither the card's issue post nor the taken direct post" | direct_lists row 1 | direct_lists.test.log:45 | "the issue post S had as a card, in S's next list" | yes |
| c-direct-post | "Record S2's comment take only when S2 takes a turn: S2's session-start list lacks the card's issue post" | claude row 2 | claude.test.log:59 | "the issue post S2 showed as a card, in its session-start list" | yes |
| c-direct-post | "Deliver a direct post to a session its body names: T receives it" | direct_acts row 1 | direct_acts.test.log:44 | **row passed** | **no** |

**Rework, once:** the row's body names T as plain text, `session:<T>`, which `readBodyParties` does not read as a party. The reworked control adds every `session:<id>` word of the body to the post's targets (api/comment_create.go:594-599). It is in `stack_jobB_go_controls.patch` and runs in Job B (lanes19).

### Job B, lanes19: `gs://<build-bucket>/out/legion/20261224T125239Z-73716c980e11-e10a`

A slow node: setups took 26-45 s. Build exit 0.

| Check | Control words | Lane, row | Log line | Failure | At the claim |
|---|---|---|---|---|---|
| c-direct-post (V57) | "remove the session check of the comment-backed message reply routes: T's answer there is stored" | direct_acts row 2 | direct_acts.test.log:77 | T's `/api/v1/messages/{id}/reply` answer stored | yes |
| c-rollout | "Let S's plugin hold and drop a base listing by the list's mark alone: S's model list shows the received, untaken issue post" | base_first_rollout | base_first_rollout.test.log:68 | "the moved issue post's comment twin, from S5's receipt of it through the request that takes it: the places … whose lists hold it" | yes |
| c-direct-post | "Deliver a direct post to a session its body names: T receives it" (reworked) | direct_acts row 1 | direct_acts.test.log:55 | S's take refused: acceptance 0, events 0. The post now has a second target, T, and the row stops at S's take before its "reaches only S" checks. | **no**: it fails, but not at the claim |
| c-direct-post | "Leave claude-envoy's take reading only message frames: S2 shows the post as a card" | claude row 1 | claude.test.log:70 | **row passed** | **no** |
| c-agent-mention | "Drop --delivery"; "post the close reason through the message route" | mentions rows 1 and 4 | mentions.test.log:65 | the lane setup failed first (session A did not register; setup ended at 44.8 s) | not judged |

**Reworks:**
- **claude take control:** I routed a non-message candidate to `routing.router.prepare`. That router takes direct comments itself (pi-shared `acceptUserTurn`), so S2 still took the post. The reworked control returns no handoff for such a candidate, so claude-envoy shows it as a card (envoy-channel-server.ts:889-891). It runs in Job H.
- **Body-named control:** this was its one rework, and it still does not fail at its claim. Sent to Main.
- **mentions rows 1 and 4:** rerun in Job H, since the setup failure says nothing about the controls.

**Body-named control, Main's ruling (a):**
- The reworked control (lanes19, `20261224T125239Z-73716c980e11-e10a`) counts as failing direct_acts row 1. The failure line is direct_acts.test.log:55: the take of attempt 1 has acceptance 0 and events 0.
- The control breaks exactly the property the row holds, that a direct post goes only to the session it is written to. The take check meets T's extra attempt before the row's attempts and frame checks run.
- The row is unchanged.

### Job C, lanes20: `gs://<build-bucket>/out/legion/20261224T133353Z-73716c980e11-93bf` (`stack_session_post_lands_as_session`, Go, server.go:2284)

| Check | Control | Lane, row | Log line | Failure | At the claim |
|---|---|---|---|---|---|
| c-direct-post (the cookie-stack fix) | `optionalActor` calls `signInLogin` before the bearer arms | direct_takes row 1 | direct_takes.test.log:46 | "dispatch comment exited 1: NO_IDENTITY: unauthorized": the session's own post does not land | yes |

The control refuses every bearer request, so the lane's other rows fail too (at S's takes). They are not attributed to it.

### Job D+E, lanes21: `gs://<build-bucket>/out/legion/20261224T135432Z-73716c980e11-51c2`

All three lanes **passed** under both controls (direct_holds 12134 ms, base_first_rollout 23691 ms, mentions_frames 22996 ms). Neither control failed its claim.

**Reworks, once each, running as lanes22:**
- **c-rollout "Keep a withdrawn item in the model list".**
  - Why the first form passed: emptying `withdrawnMessages` is not enough. The withdrawn post was never recorded as taken, so it stays an untaken targeted item, which the hold keeps out of the list.
  - The rework (pi-envoy src/stop-withdrawn.ts and src/untaken-messages.ts):
    - `withdrawnMessages` returns none, so nothing is dropped;
    - `sessionTakes` counts the Stop-withdrawn ids as taken, so the hold lets them into the list.
- **c-one-frame-family "Put back one message frame producer (the broadcast's message.created)".**
  - Why the first form passed: changing the stored event's type alone made the relay find no `comment.created` event. The relay then built a carried `comment.created` event for the frame (`carriedCreatedEvent`, api/relay_comment_intent.go:44-75), so the frame still read `comment.created`.
  - The rework sets the type to `message.created` for a broadcast copy there too.

### Reworked D+E, lanes22: `gs://<build-bucket>/out/legion/20261224T141554Z-73716c980e11-eba7`

| Check | Control words | Lane, row | Log line | Failure | At the claim |
|---|---|---|---|---|---|
| c-rollout | "Keep a withdrawn item in the model list: the withdrawn post shows in S's next list, and step 18 fails" | base_first_rollout | base_first_rollout.test.log:44 | "the direct message S5 accepted as a pending turn, which the Stop withdrew, at every later request" | yes |
| same rule, direct_holds' withdrawn leg | same | direct_holds | direct_holds.test.log:71 | "the direct post Stop withdrew, at every later request" | yes |
| c-one-frame-family | "Put back one message frame producer (broadcast's message.created)" | mentions_frames row 1 | mentions_frames.test.log:51 | the answer wait for the row's first post (its mention); no request named it | **not judged** |

mentions_frames was not judged: the lane's setup ended at 35.7 s on a slow node, which left the row a 4.2 s guard, and the row timed out on its first post before it reached the broadcast copy. The reworked control reruns alone, on mentions_frames, after Jobs F, G and H.

### Job F, lanes23: `gs://<build-bucket>/out/legion/20261224T144421Z-73716c980e11-b431` (`stack_jobF_go_direct_post_issue_owner`, api/direct_posts.go:147)

| Check | Control words | Lane, row | Log line | Failure | At the claim |
|---|---|---|---|---|---|
| c-agent-mention / c-direct-post | "A direct post that an issue's conversation shows" / "Store the post with an issue owner: an issue's conversation shows it" | mentions_reviewer row 3 | mentions_reviewer.test.log:61 | "until gave up waiting for the answer of attempt 1 … to session:B" | yes, under Main's ruling (a) |

The control stores the direct post with an issue owner. The post lands in STACK-1's conversation: B's request at :62-80 shows `owner: STACK-1`, `type: comment.created` and an issue `reply_with`. The row fails because of it.
