# dispatch-live-stop.sh

- `dispatch-live-stop.sh`

  Chromium presses Stop on a real Oh My Pi session, then sends another message to the same process.
  The proof checks the session file, Dispatch's stored receipts, the NATS control subject and the stop log.
  It compares the base and released plugins, the released CLI and the production dashboard.
  It runs against a local stack and needs no model provider key.

This proof stops a running turn from Dispatch's live view.
It runs on Linux with Go, Bun, Git history, `jq`, `curl`, `psql`, `tar` and Python 3.
Set `LEGION_TEST_PG_DSN` to a loopback PostgreSQL server with pgvector in its template database.
The script creates and drops only its own database.
It builds the checkout and the comparison commits under `TMPDIR` and starts an Envoy listener, NATS and two Dispatch processes on loopback.
They share the database and bus.
Each Dispatch process serves a different dashboard.
The default Oh My Pi checks use only a local stand-in model.
It answers text, calls `sleep 60`, or streams for 60 seconds.
The opt-in `claude-*` checks forward real requests to the operator's model gateway.
The queue check holds a streaming reply.
Oh My Pi can move a sleeping bash tool to the background and run the next Send before Stop.

Read `.commit` from production Dispatch's `/healthz` into `production_commit`.

```sh
LIVE_STOP_OLD_WEB_COMMIT="$production_commit" bash scripts/e2e/dispatch-live-stop.sh
```

- `LIVE_STOP_OLD_WEB_COMMIT` is required and must name that commit in local Git history.

- `LIVE_STOP_BASE_COMMIT` defaults to `git merge-base HEAD origin/main`.
  The script packs the base commit's pi-envoy as the negative control.

- `LIVE_STOP_RELEASED_PI_ENVOY` defaults to `21.71.0`.
  The script prints the release tag and commit.
  An override needs its local Git tag.

- `LIVE_STOP_CHROMIUM` defaults to `/usr/local/bin/chromium`.
  `LEGION_TEST_OMP` defaults to `/opt/omp/bin/omp`.

- `LEGION_E2E_NATS_BIN` can name a local `nats-server`.
  If unset, the script builds v2.15.1 inside the run's directory.

- `LIVE_STOP_ONLY` takes comma-separated check names.
  The selected checks run in the order below.
  A check can prepare its own stopped turn or withdrawal when the earlier check did not run.

- `LIVE_STOP_BUILD_CACHE` can name a directory you created under `TMPDIR`.
  The script reuses Go and Bun build inputs there and leaves that directory for you to remove.

| Check | What it verifies |
| --- | --- |
| `stop-running-turn` | The browser click ends the active bash turn, with at most 2 seconds between the click and the saved abort, and the page says the turn stopped. |
| `next-message-same-session` | The same Oh My Pi process and session answer the next Send. |
| `queued-send-runs-after-stop` | Oh My Pi holds the next Send in its steering queue during the first reply, then records the abort, publishes an idle frame and a new turn id, and runs the queued Send with Stop available again. |
| `base-plugin-negative-control` | The base plugin finishes its bash turn while the page offers no Stop and says the session does not report its turns. |
| `nothing-to-stop-when-idle` | Stop answers `nothing_to_stop` and changes no session entry. |
| `ended-turn-stops-nothing` | Stop names a past turn, and the current turn finishes on its own. |
| `press-as-turn-ends` | When the session ends its turn without publishing a frame, the stale Stop press reports that there was nothing to stop. |
| `cannot-stop-sessions` | Neither session shows Stop: one gives its reason, and the silent session shows that it is not answering. |
| `codex-session` | The rig reports whether Codex is installed and why it starts none; the live-view browser matrix covers the corresponding page states. |
| `who-may-stop` | Unauthenticated, shared bearer and malformed-session requests publish no interrupt, while a trusted-header person and a personal token with `person` scope each stop a turn. |
| `withdrawn-not-run` | Both people see the same two withdrawal marks, including after reload; HTTP omits `withdrawn_at` on the other session's attempt, the released CLI reads the body, and Send again stores one new message. |
| `released-pi-envoy-ignores-interrupt` | Stop times out in five seconds, the turn finishes, and the released plugin answers a later replay. |
| `old-page-ignores-turn-frame` | The older page receives a withdrawal event and shows its normal update banner, with the same conversation and without Stop or withdrawal marks. |
| `stop-log-line` | Dispatch logs each admitted Stop once, with caller, plugin, outcome, elapsed time and withdrawal counts. |

The script prints the evidence directory under `TMPDIR`.
It contains the transcript, Playwright traces, screenshots, the session files and service logs.
The transcript records the Stop click and its time to the saved abort, the unchanged session id and PID, withdrawn receipt ids and the refused calls that published nothing.

## Real Claude browser checks

Run only one kind of Claude session at a time.
List comma-separated checks of that kind in `LIVE_STOP_ONLY` to reuse one build and local stack.
The driver completes each check before it starts the next.
Run `claude-base-plugin-tmux` alone in `LIVE_STOP_ONLY`, because the driver stops at its first failing check and must not skip `claude-delayed-browser-stop`.
No Claude check starts an Oh My Pi session, but the existing setup still requires its pinned executable.
Each run records that executable's absolute path and SHA-256.
All existing Oh My Pi check names and assertions remain unchanged.
The default selection does not run Claude checks.

The launcher builds `legion claude-bridge` and claude-envoy from the archived head.
It runs the exact Claude Code version in `packages/daemon/docker/claude-code/package.json` through `bunx`.
Claude uses the shared local listener, NATS, Dispatch database and head dashboard in real Chromium.
Each Claude launch has its own HOME, project, config and short private runtime directory under `TMPDIR`.
The private tmux pane starts interactive Bash without profile or rc files.
The harness types `claude` at that shell during startup.
A private `claude` command execs the pinned `bunx` invocation, which starts native Claude as the shell's foreground job.
Claude starts the selected plugin's channel server through its explicit MCP configuration.
The tmux client uses the same `PATH`, including the private command directory.
Other launch values reach the pane through tmux's `new-session -e` options.
Tmux supplies `TMUX` and `TMUX_PANE`.
The CLI uses `--setting-sources project,local`, as the `/clear` smoke launcher does, to exclude unrelated user settings and plugin installs.
After the initial command, only startup and trust dialogs receive test input.
After Stop, the product must recover from the next Dispatch Send without test input to the terminal.

Set these inputs beside the existing database, production-dashboard and Oh My Pi inputs:

- `LIVE_STOP_ONLY`: Comma-separated check names from the list below.
  Run one session kind at a time.

- `LIVE_STOP_CLAUDE_GATEWAY`: The real Anthropic-compatible gateway URL.
  Defaults to the caller's `ANTHROPIC_BASE_URL`.

- `LIVE_STOP_CLAUDE_KEY_FILE`: Mounted model key file.
  Defaults to `/var/run/model-gateway-key/key`.
  Never put key bytes in an argument.

- `LIVE_STOP_CLAUDE_MODEL`: Defaults to `claude-haiku-4-5`.

- `LIVE_STOP_CLAUDE_TMUX`: Absolute path to tmux 3.5a built with `lib/build-tmux.sh`.
  If omitted for a tmux check, the launcher builds it under the run directory.

- `LIVE_STOP_CLAUDE_KIND`: `bridge` or `tmux` for `claude-delayed-browser-stop`.
  Defaults to `bridge`.

The launcher selects the newest stable remote `claude-envoy-vX.Y.Z` tag during setup.
It downloads that release's published `sjawhar-claude-envoy-X.Y.Z.tgz` asset, not a source archive.
`claude-release.txt` records the exact tag, source commit and download URL.
`claude-released-package.sha256` records the SHA-256 of the downloaded archive.
The launcher extracts the package into `claude-plugin-released` without an install or rebuild.
It requires the package manifest to declare `@sjawhar/claude-envoy` and the selected version.

The base bridge and base plugin always come from `5b588242a2ecb93bbdec78643e035dfe5dfa0dc0`, not `main`.
`LIVE_STOP_BASE_COMMIT` still controls only the existing Oh My Pi comparison.

```sh
LIVE_STOP_ONLY=claude-bridge-live \
LIVE_STOP_OLD_WEB_COMMIT="$production_commit" \
LIVE_STOP_CLAUDE_GATEWAY="$ANTHROPIC_BASE_URL" \
LIVE_STOP_CLAUDE_KEY_FILE=/var/run/model-gateway-key/key \
  bash scripts/e2e/dispatch-live-stop.sh

LIVE_STOP_ONLY=claude-tmux-live \
LIVE_STOP_CLAUDE_TMUX="$private_tmux_prefix/bin/tmux" \
LIVE_STOP_OLD_WEB_COMMIT="$production_commit" \
  bash scripts/e2e/dispatch-live-stop.sh

LIVE_STOP_ONLY=claude-tmux-note-control \
LIVE_STOP_CLAUDE_TMUX="$private_tmux_prefix/bin/tmux" \
LIVE_STOP_OLD_WEB_COMMIT="$production_commit" \
  bash scripts/e2e/dispatch-live-stop.sh

LIVE_STOP_ONLY=claude-base-plugin-tmux \
LIVE_STOP_CLAUDE_TMUX="$private_tmux_prefix/bin/tmux" \
LIVE_STOP_OLD_WEB_COMMIT="$production_commit" \
  bash scripts/e2e/dispatch-live-stop.sh

LIVE_STOP_ONLY=claude-delayed-browser-stop LIVE_STOP_CLAUDE_KIND=tmux \
LIVE_STOP_CLAUDE_TMUX="$private_tmux_prefix/bin/tmux" \
LIVE_STOP_OLD_WEB_COMMIT="$production_commit" \
  bash scripts/e2e/dispatch-live-stop.sh
```

Keep the gateway input available for every invocation.
Use each other check name in the same `LIVE_STOP_ONLY` form.

- `claude-bridge-live`: Head bridge and head plugin.
  Browser Send starts an intended 35-second foreground tool.
  Stop withdraws the next Send, ends aborted within two seconds, marks it Not run and permits a reply from the same native process/session.
  Also checks early Stop, a stale turn ID, and two queued messages behind a running first message.

- `claude-tmux-live`: The same lifecycle in interactive tmux, three fresh positive runs.
  The next literal multiline Dispatch Send has a native UUID, mod-stamped Dispatch ID and matching delivery acknowledgement.
  Its first conversation model request after Stop must contain the withdrawal note.

- `claude-tmux-command-after-stop`: A separate interactive tmux session.
  Chromium stops a real foreground turn, then sends `/context`.
  The native transcript must contain its real echo, stdout and Markdown context report.
  The reply must equal that native context report, not the printed-nothing fallback.
  The same native process/session must remain, and the live page, reload and replay must show the command once without its native echo.

- `claude-tmux-note-control`: Three fresh runs with only the note append removed from an archived scratch copy.
  Saves the exact mutation diff, withdrawn token, marker-file outcome and native tool-call outcome.
  It requires the first conversation request after Stop to lack the note.
  It records, rather than hides or presupposes, whether the model acted on the withdrawn request.

- `claude-no-bridge-cannot-stop`: Real noninteractive Claude with no bridge or tmux.
  While its native turn runs, the page shows its reason without Stop.
  The route answers `cannot_stop` with that same reason.

- `claude-base-bridge-cannot-stop`: Head plugin behind the actual pre-change bridge, with matching page and route refusal.
  While its native turn runs, the page shows its reason without Stop.

- `claude-base-plugin-bridge`: Actual pre-change plugin behind the head bridge takes a Send that asks for a long plain answer.
  This is the bridge negative control for `c-claude-live`.

- `claude-base-plugin-tmux`: Actual pre-change plugin in interactive tmux takes a Send that asks for a long plain answer.
  This is the tmux negative control for `c-claude-live`.

- `claude-released-plugin`: The published package for the newest stable remote release, selected during setup, behind the head bridge.
  While its native turn runs, the page shows no Stop and says the session does not report its turns.
  The released handler's interrupt-ignored test remains a separate `c-bridge-sign` prerequisite.

- `claude-delayed-browser-stop`: A one-shot barrier holds a genuine completed gateway answer containing this Send's unique token.
  Chromium presses Stop while its native turn still runs.
  A persistent `page.route` interceptor holds that original request, then releases the unchanged answer bytes.
  After the native answer and normal turn end, the interceptor continues that same request.
  It must finish with `nothing_to_stop`, and the page must agree.
  The proof rejects retries and checks request-object identity, unchanged native transcript/mod conversation and unchanged process/session identity.
  Run once per kind.

The command-after-stop check does not run inside `claude-tmux-live`.
It leaves that check's first literal Send and withdrawal-note experiment unchanged.

Each recovery Send requests a fresh reply token, without restricting other actions or tools.
The proof matches the exact native user row to a later final assistant row containing that token.
The assistant row must precede a normal completion of its own native turn.
The live page must show the token in a visible assistant answer that is no longer running.
The native PID, process start time and session ID must still match the launch.
The delayed-Stop check uses the same native-answer and page-token proof.

All compatibility comparisons send a long plain-answer request, wait for the page's reason without Stop, and confirm the native turn still runs.
They match the plain Send in the mod's events and record the reply and stop reason when the turn ends.
Any stop reason is allowed except `aborted`, which fails because no Stop was pressed.
A missing assistant reply is recorded as `null`, distinct from an empty answer.
They require neither a tool call nor a reply token: Haiku refused script Sends in runs of these cases.
A transcript row can arrive after the mod reports `turn-complete`, so a single read at that moment can miss the reply.

Ordinary Sends do not create stored Dispatch replies.
Only slash-command reply assertions wait for those records.

The withdrawal-note check matches the last user message's exact text string or text block to the native Send.
It must be the first conversation request after Stop, classified against text blocks from observed native user rows.
Auxiliary title requests wrap that input in other text and do not match.
Selection never depends on the withdrawal note, and a later request cannot replace a selected request whose note is missing.
Evidence keeps the Stop boundary, original request indices and skipped auxiliary requests beside the selected conversation request.

The delayed-Stop barrier uses the same exact native user-text match and excludes auxiliary title requests.
It buffers that Send's model responses and holds only a complete final answer containing its unique token.
Tool-call responses continue with their original bytes, so the real native operation can reach its final answer.
All unarmed requests keep the normal streaming pipe.
The barrier changes no model output, page timer or keyed-write timeout.
Remote generation finishes before the click, so it does not consume the held Stop request's 15-second attempt deadline.
Native completion and the exact unique-token check must still finish before that original request continues.
The live page must receive the ended frame and remove its Stop control before that request continues.
The interceptor remains active through the response and page checks.
It aborts extra requests and fails the proof on any retry or failed original request.
Failure cleanup releases the model bytes, aborts an unreleased Stop request and awaits the route callbacks without an unhandled rejection.

Acknowledgement capture accepts only actual reply subjects from observed relay deliveries.
It watches both relay-reply subjects and `_INBOX.*` subjects before delivery can complete.
It discards unrelated private-inbox messages before decoding or recording their payloads.
The Send check still requires `done` on its delivery's exact reply subject and a matching accepted receipt.

Each queued Stop keeps the real delivery, mod, model and session-frame taps active for five minutes after the click.
The next prompt does not independently prohibit the withdrawn marker, tool or unique reply token.
Positive runs refuse any created marker or later native tool call naming that marker path.
A reply that quotes the withdrawn token, including a refusal, is not an action.
The three-message cases also refuse either queued marker or a later native tool call naming its path.
Mutation runs report marker-file and native tool-call outcomes even when the model does not act on the withdrawn request.
A control with no observed violation is not evidence that the note made the difference.

Evidence includes the real Playwright trace and screenshots, native transcript, PID/executable/start time and session ID.
It also includes raw bridge streams, transparent mod HTTP bodies, session frames, relay deliveries and acknowledgements.
The existing launch record captures native, parent and group-leader executable paths, `argv0`, PIDs, process groups, OS sessions and terminal foreground groups.
Its tmux fields include the server PID, session/window/pane IDs, pane PID, current command, terminal, dead state and copy-mode state.
It also records the pane process's identity and groups.
Process evidence contains no environment values or command arguments other than `argv0`.
Per-launch `verdicts.jsonl` records browser timing, withdrawal IDs, stored receipts, exact literal input and first next conversation model request.
`model-requests.jsonl` contains real forwarded request bodies, never authentication headers.
The forwarding proxy alone reads the mounted real key.
Claude receives a local placeholder, and build, browser, Oh My Pi and service children receive no real model key.
Evidence remains outside the checkout.

The owner-approved memory workaround is separate from this extension.
Until the rig's memory allowlist fix merges, run from the approved scratch copy under `TMPDIR`.
Its only unrelated delta passes `NODE_OPTIONS`, `GOGC` and `GOMEMLIMIT`.
Record that scratch path and exact diff with each proof.
Do not change an existing assertion for that workaround.

Run the scoped static checks after editing:

```sh
bunx tsc --noEmit -p scripts/e2e/lib
bunx biome check --error-on-warnings --diagnostic-level=warn --max-diagnostics=none scripts/e2e/lib/dispatch-live-stop.ts scripts/e2e/lib/live-stop-claude.ts
shellcheck --norc --severity=error --format=gcc -- scripts/e2e/dispatch-live-stop.sh
```

If ShellCheck is absent, use the pinned ShellCheck 0.11.0 executable supplied by the proof environment.
Do not substitute a whole-library test suite for these real browser checks.

