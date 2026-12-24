# StackLanesFix: interim report (stopped at the request budget)

Status: **BLOCKED (partial).** No lane has passed on a Job yet. The mod link has a cause, a reproduction and a fix in the harness. The lanes are split and their environment is limited to an allow-list. The first diagnostic Job run (`lanes1`) had not ended when I stopped. The browser row, the measured layout and the Job controls remain.

## 1. Why the Claude Code mod link never connects

**Cause.** The stack passes Bazel's runfile of `:release_one_claude_plugin` to Claude Code as `--plugin-dir`:

- `packages/envoy-client/scripts/release-one-stack-run.sh:56-59` exports `RELEASE_ONE_CLAUDE_PLUGIN`.
- `stack-harness.ts` (former `:490`) reads that variable.
- `test/release-one-stack.ts` `startClaudeSession` gives it to Claude Code.

Every file of a test's runfiles is a link into the output tree. Claude Code 2.1.311 refuses a hooks module that resolves outside the plugin directory, so it never loads `hooks/mod.ts`. The cause is not in `hooks/mod-protocol.ts` or `src/mod-link.ts`: the socket path is about 60 bytes, well under the 100-byte limit.

Without the mod, the channel server's `startModLink` never hears a poll. `sessionCapabilities` (`packages/claude-envoy/src/envoy-channel-server.ts:276`) then never adds `btw`, and the listener entry lacks it ("last read: false" in run `20261224T003043Z-62dda5fc394d-6adf`). Hooks and the MCP server do load through links, which is why the session still registers.

**Not a production defect.** A plugin installed by Claude Code is real files.

**Evidence.** These are pod runs of the pinned Claude Code 2.1.311; npm integrity matched `.bazel` `tools.MODULE.bazel:512`. They ran before Main stopped local session runs.

- Claude's debug log for a plugin directory of links:
  `Plugin loading errors: Path escapes plugin directory: ./mod.ts (hooks) — it resolves to …/plugin/hooks/mod.ts, outside the plugin directory`
  The same run with real files loads it: `hooks module claude-envoy@inline loaded`.
- `bun test tests/answers-claude.test.ts -t 'real mod link'` (packages/claude-envoy) gave:
  - real-file plugin: **1 pass**
  - plugin made of links (`cp -rs`): **fail**, "until gave up waiting for the actual mod's delivery-capability registration"
  - read-only dereferenced copy (as the fix makes it): **1 pass**

These local runs are the failing control of the fix. The broker calls they caused are reported to Main separately. Nothing is still running; the binary and scratch are deleted.

**Fix** (`test/release-one-stack.ts`):

- `ownPluginCopy(plugin, directory)` copies the plugin with `dereference: true` into the lane's scratch.
- The harness gives every Claude session that copy (`stack-harness.ts` start: phase "Claude Code plugin copy").

**Capture** (`test/release-one-stack.ts` `startClaudeSession`):

- Claude Code runs with `--debug-file <root>/debug-<uuid>.log`.
- If the session never registers with BTW, the error carries the log's `Plugin loading errors` lines and its `Server stderr` lines. The second kind is where the channel server's own refusals show, for example `envoy-channel: no link to this session's Claude Code mod — …`.

## 2. Host credentials (the architect's decision)

Audit of each process the stack starts:

- These already had explicit environments, not `process.env`:
  - omp: `ompEnv` plus the harness env
  - claude: `startClaudeSession`
  - the dispatch CLI: `dispatchCliEnvironment`; `shellStep` commands run inside those sessions
  - the Dispatch server: `dispatchServerEnvironment`
  - natsd, fixturebuckets and the listener: `test/envoy-stack.ts`
- Only the browser lane's Playwright child spread `...process.env`. It now takes an explicit allow-list of host names: `BROWSER_HOST_SETTING` in `browser.live.test.ts`, covering `HOME`, `TMPDIR`, `TEST_*`, `RUNFILES_*`, `PLAYWRIGHT_*`, `DISPATCH_E2E_*`, Bun's and locale settings. Its `DEBUG`/`// PROBE-ONLY` line is deleted.
- Go builds through `goOutput` inherit the host's environment only where no binaries are declared. That is not in the Bazel lanes. Unchanged.

**Guard.** `startHostBroker` in `test/release-one-stack.ts` is a recording stand-in that answers 503. Each lane's `start()` points the test process at it:

- `AGENT_SECRETS_URL`
- `AGENT_SECRETS_MACHINE_IDENTITY=kubernetes`
- `AGENT_SECRETS_MACHINE_TOKEN_FILE`
- `DISPATCH_TOKEN_BROKER=1`

`expectNoMessageRoute`, which most rows call, now also asserts that the stand-in recorded no call.

**Control: not run yet.** Plan: in `startClaudeSession`, spread `...process.env` before the explicit settings, then run the `claude` lane with run-stack.sh. Expected: S2's rows fail on "requests at the host's secrets broker".

## 3. Lane split (no BUILD change so far)

| Lane (file) | Sessions started | Rows |
|---|---|---|
| `mentions` | A, B (B claims) | A's btw mention; unmentioned comment to claimant B; direct post to B; 403 without person scope; close reason |
| `mentions-reviewer` (new) | B, C (C holds the role) | role mention in aside; direct post naming C or a role refused 400; C's reply refused 403 |
| `mentions-frames` (new) | T, C | 2 c-one-frame-family rows |
| `direct` | none; rows start Claude U | 2 U rows (post to an unknown session; switch to a stopped session) |
| `direct-takes` (new) | S, with the listener proxy | own post, aside, Stop withdrawal, forged frame |
| `direct-lists` (new) | S | take list, model list, command outcomes |
| `direct-acts` (new) | S, T | names-T, T refused, urgency, command, retry, edit/delete refused, issue comment edit/delete |
| `claude` | S2 | its 2 rows |
| `browser` | S | 2 rows |
| `base-first` | none | S3 row |
| `base-first-rollout` (new) | none | step-18 row |

- The harness's per-lane `if`s are now a `LANES` table (`LaneSetup`).
- Sessions start **one at a time**. Starting them side by side made omp give up ("Still starting after 10s — phase: loadExtensions"). The claim and the role still run side by side.
- Every row keeps its title. One departure: the role-mention row's sender is B, not A, so that `mentions-reviewer` needs no third session. A only sent the mention through the CLI; the row checks what C received.
- The lanes that need Claude data keep the names BUILD lists (`direct`, `claude`, `base-first`), so no BUILD hunk is needed yet.
- **Cost at 4 CPUs.** The run that set the 45 s plan (62dda5fc) ran on an 8 CPU / 32Gi container. `lanes1` ran on 4 CPU / 16Gi, as run-stack.sh asks. There, the cookie Dispatch stack (database and migrations included) took 6.4-23.1 s, one Oh My Pi start took 10.5-15.7 s and a Claude Code start took 1.5-4.0 s. A lane with two omp sessions therefore spends about 30-45 s in setup alone. If `lanes2` confirms that, those lanes go to the architect with their phase times, as the plan says; the setup cost sits in `test/dispatch-stack.ts` and the omp start, both outside this task's files.

Test fixes since `lanes1`, all in my files:
- `RecordingProxy.settled()`, and `answerOfAttempt` awaits it. A server commits a reply before the proxy records the request, so `wrote(...)` right after an answer could read 0. This failed the targeted-deliveries row on the role mention's `/reply`.
- Three waits used `until(... filter(...))`, which returns `[]` (truthy) at once. They now use `find`: post to an unknown session (it failed on this), switch to a stopped session, role mention reaching C.
- S's take-list row (`direct-lists`) used to wait for a request whose newest message is the card. An omp session in RPC mode shows a card that comes before its startup ends with no turn of its own (`pi-envoy/src/card-wake.ts:139-153`, `#startupPhase`). The row now waits for a request that reads the card outside the answers lists (`readsOutsideLists`), after S's direct post. The list assertions are unchanged.
- The aside row (`direct-takes`) now waits for S's take before the answer. The take and the answer were both asserted already; a failure now says which one is missing.

## 4. Controls (written, not run)

Each was checked with `git apply --check` on the workspace.

| File in `merge2/controls/` | Row | Change | Expected failure |
|---|---|---|---|
| `stack_session_post_lands_as_session.patch` | session's own post | `optionalActor` calls `signInLogin` before the bearer arms (server.go:2286) | first agent request is refused |
| `stack_browser_send.patch` | browser row | the stack row made `test.skip` | the report lacks the title passed |
| `stack_s3_base_message_frame.patch` | S3 | head-first stack, base by `startProcess`, post through the base | no answer at the head's proxy in 30 s |
| `stack_s_next_list_takes.patch` | S take row | `sessionTakes` returns `NO_TAKES` | the card's count is 0, not 1 |
| `stack_s2_session_start_list.patch` | S2 list row | card-path take write removed, `envoy-channel-server.ts:989-991` | the card's count is 0 |
| `stack_s_model_list_holds.patch` | model-list row | `targetedComments: false` plus `answersReceived` ignoring the record | untaken and withdrawn posts are listed |
| `stack_step18_base_listing.patch` | step 18 | `answersReceived` ignores the record | the received, untaken issue post is listed |

The pi-envoy and Go patches are outside the paths run-stack.sh snapshots (`packages/envoy-client`, `packages/claude-envoy`), so run-stack.sh cannot run them.

`stack_s3_base_message_frame.patch` targets `base-first.live.test.ts`. Regenerate it if that file changes again.

## 5. Runs

- `lanes1`, run `gs://<build-bucket>/out/legion/20261224T015858Z-4084d831ce4e-c0ad` (`bash merge2/run-stack.sh lanes1 mentions mentions_frames direct direct_takes direct_lists direct_acts claude browser base_first base_first_rollout`; build exit 0, stack exit 3). Logs: `merge2/jobs-stack/lanes1.art/out/stack/`.
  - It ran the earlier harness: no host-broker guard, the Playwright `DEBUG=pw:api` probe and a 25 s probe row guard. Both probes are now removed.
  - Attempt times (ms): base_first PASSED 14326; direct FAILED 25518; mentions_frames FAILED 37715; claude FAILED 51800; direct_acts FAILED 57076; base_first_rollout FAILED 59134; mentions TIMEOUT 60096; direct_lists TIMEOUT 60255; browser TIMEOUT 60472; direct_takes TIMEOUT 60692.
  - **The mod link fix holds on the Job.** Claude Code S3 registered with BTW in 1.5 s, and the S3 row passed (base_first, 14.3 s). S2 registered in 4.0 s, and its first row passed in 2.9 s.
  - **Starting omp sessions side by side failed.** `Oh My Pi` starts took 10.5-21.4 s each, against 4-6 s one at a time. In mentions (A, B, C) and in direct_acts (S, T), omp exited at start with "omp closed its RPC stream before the step settled". In the same lanes the cookie Dispatch stack took 13-23 s, against 3.4-5.7 s before. The next run should start sessions one at a time again, or find what the omp processes share.
  - Rows that failed on their own:
    - aside to S: no answer within the guard (direct_takes).
    - S's take list: no request of S takes the issue post's card (direct_lists).
    - S2's session-start list: no answer to S2's direct post (claude).
    - post to an unknown session: a `toMatchObject` mismatch (direct).
    - targeted-deliveries row: the role mention's `/api/v1/comments/<id>/reply` expectation failed (mentions_frames).
    - step 18: hit 45 s (base_first_rollout).
    - browser: hit 60 s.
  - Rows that passed: S's own post, Stop withdrawal, switch to a stopped session, Rewrite/Define side questions, S2's direct post with broadcast copy and mention, S3.
- `lanes2`, run `gs://<build-bucket>/out/legion/20261224T024024Z-4084d831ce4e-a846` (`bash merge2/run-stack.sh lanes2 mentions mentions_reviewer mentions_frames direct direct_takes direct_lists direct_acts claude browser base_first base_first_rollout`; build exit 0, stack exit 3), on the current harness. Logs: `merge2/jobs-stack/lanes2.art/out/stack/`.
  - **PASSED, each under 45 s:** `direct` 16902 ms (both U rows); `mentions_frames` 19123 ms (both rows); `base_first` 22610 ms (S3).
  - FAILED: `mentions_reviewer` 58544 ms; `base_first_rollout` 45229 ms.
  - TIMEOUT at 60 s: `direct_lists`, `direct_acts`, `direct_takes`, `mentions`, `claude`, `browser`.
  - Setup with sessions started one at a time: the cookie Dispatch stack took 3.9-6 s in most lanes and 13.6-13.7 s in `direct_lists` and `claude`. One Oh My Pi start took 3.5-8 s, except S5 at 20.6 s and S in `direct_lists` at 11.5 s. A Claude Code start took 2.1-2.5 s.
  - Rows that passed: role mention in aside; direct post naming C or a role refused 400; A's btw mention; S's own post; Stop withdrawal; the two frame-family rows; both U rows; S2's direct post with broadcast copy and mention; S3.
  - Rows that failed with a message:
    - Aside to S: S **took** the aside (the new wait for `accepted_at` passed), but no answer came within 45 s. pi-envoy seems to show an aside to an idle session with no turn, so the stand-in is never asked. Open question: whether the row's required answer stands, or an aside needs a turn to be answered (a product question).
    - C's reply refused: B never answered the person's direct post sent through `dispatch comment --session` with the person token. The stand-in answers only posts whose author kind is `user` (`answerDirectPosts`), so the author this route records may be the session DESK. Check before changing the row.
    - Step 18: no request of S5 takes the base twin post within 45 s. S5's start alone took 20.6 s.
  - Lanes the 60 s kill cut, with no row message: `mentions` after its first row; the first row of `direct_lists` and of `direct_acts`; S2's session-start row in `claude`; `browser`. The next run should cut each to fewer rows, or give these rows a guard under the lane's time, so their own failure is printed.
- Checks on the current files: `slot.sh … bunx tsc --noEmit -p .` (packages/envoy-client) exit 0; `bunx biome check --diagnostic-level=warn packages/envoy-client/src/__tests__/release-one-stack/ packages/envoy-client/test/release-one-stack.ts`: "Checked 13 files in 81s. No fixes applied."

## 6. What remains

1. Read `lanes2`. Fix each row that still fails at its cause: the aside, S2's session-start list, step 18, the browser. Report each production defect with file:line.
2. Split each lane whose attempt passes 45 s into new lane files. A new Claude lane needs a BUILD hunk in `merge2/build-edits/envoy-client.patch`. A lane whose setup alone nears 45 s at 4 CPUs goes to the architect with its phase times.
3. Run the host-broker control on a Job: `startClaudeSession` env spreads `...process.env` first, `claude` lane, and S2's rows should fail on "requests at the host's secrets broker".
4. Find what the browser row spends its time on. `lanes1` carried no `pw:api` lines: the Playwright child was killed before it wrote any.
5. Give each lane's measured attempt time with its run id.
