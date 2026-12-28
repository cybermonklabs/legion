# envoy-session-recovery.ts

The native Send stop, death and recovery proof.

`envoy-session-recovery.ts` drives the current checkout's served stack with one Chromium browser and real Oh My Pi, Claude Code and published Codex processes, and Codex router processes of its own.
The driver owns the stack, HTTP holds, browser, replacement processes and cleanup.
`lib/session-recovery-host.ts` holds the process-identity checks, shared host operations, death/resume windows and the open-accept-recovery step (`openAcceptRecovery`); `lib/session-recovery-cc.ts`, `lib/session-recovery-pi.ts` and `lib/session-recovery-codex.ts` hold the host-specific scenarios, and `lib/session-recovery-stop.ts` holds the stop-open-accept step (`stopOpenAccept`).
This proof builds only the current checkout: it has no mode that builds another commit, and pins no revision.

The held-model-step Claude reproduction sends a person's Send, stops the host after its native user row exists, publishes another Send while it is stopped, and resumes it.
Both Sends must appear once as native user rows, with no card, written receipts and drained consumer acknowledgements.
The proxy holds every written receipt the first process posts, starting before the Send and ending when the process exits.
It drops those requests without forwarding them, and the check requires Dispatch to store the held Send's receipt on its original attempt after the resume begins.
Every scenario that requires one native user row, these two Sends included, also requires the live view to show that Send as delivered: its row carries no Waiting, Not delivered or Failed notice.
The view draws a Send its session's stream carries as that conversation row with no notice, and one the stream does not carry as the stored message with the notice "Delivered to the session's conversation."
For both Claude and Pi, six more windows hold actual HTTP requests at a loopback reverse proxy:

- `accept-never`: SIGTERM while accept is in flight, commit that accept only after process death, never resume that session, and require Dispatch's unconfirmed outcome and the live-view not-delivered/late-resume notice.
  Then send the same synthetic text as a new stored message to a genuinely new session, and require one native row.

- `accept-dropped`: first resume the session the host's own scenarios ran on, whose process they leave ended: on Claude, the session of the held-model-step reproduction and `/rename`; on Pi, the session of the unknown-slash prompt and `/whoami`.
  Every other window starts a new session.
  Then hold the actual accept, SIGTERM, answer the held accept 503 without forwarding it, so Dispatch never receives it, and require that the attempt holds no acceptance.
  Resume the same session again at once, and require one native user row, no card, a written receipt, a drained consumer and the live-view row with no failure notice.
  The resumed process may call `/recover` for the attempt at most twice before its ordinary accept settles, once from its recovery pass and once from the redelivered frame, and never after: the count must not change in the five heartbeats after the receipt is written.
  Dispatch refuses an accept of an attempt more than a minute old (`ACCEPT_STALE`), so a first forwarded accept refused that way fails the run, naming the delay since the Send: the proof needs a prompt resume.

- `slash-never`: hold the actual slash-refusal reply, reject any native user row or written receipt before SIGKILL and again after death, drop the reply, and require the same bounded unconfirmed outcome.
  Claude receives an unknown slash command.
  Pi receives `/record`, whose built-in has only a terminal handler at `.omp-pin`; unknown Pi slash text is a prompt, not a refusal input.
  It runs the open-accept-recovery step first (below): the proxy also holds the answer of the Send's accept.

- `before-bound`: resume after the held accept commits and before expiry, require one native row, no card and a written receipt, and reject any not-delivered DOM transition.

- `after-bound`: wait for the persisted unconfirmed outcome and its visible warning, resume, and require one native row and a written receipt that removes the warning.

- `receipt-never` holds the handoff request for three heartbeat intervals and requires no native user row or card during the hold.
  The proxy forwards the handoff, requires Dispatch's 200, then holds the written receipt after one native user row exists.
  The driver kills the process and the proxy answers the held receipts with 503 without forwarding them.
  After the listener reports the session gone and the receipt deadline passes, Dispatch must keep the same attempt with its handoff recorded and its write receipt pending.
  After a reload, the live view must show “Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.” without a Not delivered notice or Retry.
  The driver resumes the session and requires one native user row and a written receipt on the same attempt.

Pi's separate unknown-slash prompt must finish with one native user row, no card and a written receipt.
After its assistant turn finishes, a real heartbeat must advance the listener's `last_seen`, with no false interruption reply stored.
Pi's `/whoami` must complete without output, acquire a written receipt and show delivered while live.
After SIGKILL, the listener's `gone` response and a browser reload, it must still show delivered, with no added native user row, card or fabricated reply.
Claude's `/rename <generated name>` must retain its stored reply visibly after host death.
Its evidence includes `replyReportsNoOutput` and `replyReportsNotRun`, so it records what the actual host answered.
All these scenarios remain in `all`.

The same browser and stack then drive three live Codex 0.154.0 cases: `UserPromptSubmit` missing, disabled and untrusted.
The driver packages this checkout's Codex plugin once under its evidence directory, copying the served stack's existing `claude-envoy/dist` through the builder's `--dist` option instead of bundling the same sources again.
It runs the native admission driver's served fixtures serially.
Each fixture installs that plugin through the published host's own marketplace commands.
The installed MCP plugin registers with the production listener relay and uses the real `DispatchClient`; its isolated fake-client router is not used as browser evidence.
The browser sends a unique plain Send and requires the explicit failure explaining that it did not reach the agent and how to enable and trust `UserPromptSubmit` in `/hooks`, while the recorded native PID still lives.
The live view must show it as `Failed:` and that failure, with no Waiting or Not delivered notice.
A Send the plugin queued instead fails the case on that first assertion, once Dispatch holds it written or unconfirmed, naming its accept requests and native user rows.
It requires no acceptance or accept request, no native user row, no marked inbox file or durable host-queue handoff, no change in the published host's native queue revision, and no new model request for that session.
The untrusted fixture chooses "Continue without trusting" at the host's own hook-review screen with `3`, never Enter, once the screen has drawn nothing for 300 ms.
It writes `3` again only when Codex drew nothing in the 2 s after a press, and its `served-codex-hook-review` record counts the presses.
Only model replies and the HTTP hold boundaries are fixtures; no SQL row mutation supplies these assertions.

The same browser and stack then drive Codex's recovery after its process ends, `codexRecovery` in `lib/session-recovery-codex.ts`, which the selection `codex-recovery` runs alone.
Its session process, `packages/claude-envoy/tests/codex-served-recovery.ts`, is the Codex plugin's session side without a native host:
the real `createCodexUserTurnRouter`, persistent user-turn state and channel delivery path (`createChannelDelivery`), and the plugin's own Dispatch client and `postDispatchReply`, against the served Dispatch through the driver's proxy.
Its native queue call stays open in the first process and acknowledges the queue in the resumed process.
The fixture writes no native transcript, and its admission readiness answers what the driver names.
Each case registers a new session id with the stack's listener through envoy-client's registration, under the Codex package and its delivery modes, so the listener stores a person's Send for that id and the live view lists it with Send.
The browser sends from that session's live view.
The driver reads the frame the listener stored on the session's agent subject, hands it to a `take` process and ends that process, then starts a `resume` process.
Both run the router's recovery at start and at each heartbeat, as the plugin's session does (`startChannelSession`), and write each line the router logs as a `log` record.

- `recovery-slash`: an unknown `/unknown-<token>` command.
  The open-accept-recovery step runs first (below), on the `take` process.
  The proxy holds the refusal reply that `prepare`'s `/` branch posts, the driver SIGKILLs the process and drops the reply, and Dispatch must store its unconfirmed outcome once the session is gone, which the live view shows as not delivered.
  The resumed process must post one reply, which Dispatch stores as the session's answer with the plugin's command refusal, and none on three later heartbeats.
  That reply's request must report `command_outcome: "refused"`, and Dispatch's command history (`/api/v1/agents/<session>/answers?command_outcomes=true`) must store the command as refused.

- `recovery-untrusted`: a plain Send that Dispatch accepts with a pending write receipt while the admission hook is ready.
  The driver SIGKILLs the process in its native queue call, which leaves an accepted, unwritten reservation in its state file.
  The resumed process's admission hook is not trusted: it must post the plugin's admission refusal once through the production reply path, Dispatch must store it as the attempt's failure, and three later heartbeats post nothing.
  The live view must show the Send's notice as `Failed:` and that refusal, naming `/hooks`, with no Waiting or Not delivered notice.

- `recovery-written` holds the first process's actual handoff request for three heartbeat intervals and requires zero native queue calls while it is held.
  The driver releases the request, waits for the queue call, then kills the process before the queue answers.
  After the listener reports the session gone and the receipt deadline passes, Dispatch must keep the same accepted attempt with its handoff recorded and its write receipt pending.
  The live view must show “Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.” with no Not delivered notice or Retry.
  The resumed process must queue the Send once, with no duplicate during three later heartbeats.

- `recovery-record-pending` kills the first process while the proxy holds its handoff request, then answers 503 without forwarding it.
  After the deadline, Dispatch must show an unconfirmed write receipt on the same attempt, the live view must show Not delivered with no Retry, and the first process must have made no native queue call.
  The proxy holds the resumed process's handoff request for three heartbeat intervals and requires zero queue calls during the hold.
  The resumed process must record the handoff, which clears the expiry without changing the attempt, then queue the Send once, with no duplicate during three later heartbeats.

A warning or a card fails any Codex recovery case.
`recovery-slash` and `recovery-untrusted` also fail on any native queue call by the resumed process.

The same browser and stack then drive Codex's shared app server on the published Codex 0.173.0, `codexSharedDelivered` and `codexSharedRefused` in `lib/session-recovery-codex-shared.ts`, which the selection `codex-shared` runs alone.
Each case runs a served fixture of its own, `packages/claude-envoy/tests/codex-shared-admission.ts`.
It installs this checkout's Codex plugin into a fresh Codex home through the host's own marketplace commands, writes hook trust through Codex's own `config/batchWrite`, as a person's review in `/hooks` does, starts the daemon with `codex app-server daemon start`, and runs a plain `codex` client in a terminal of its own.
The client's thread runs in the shared app server: the fixture requires the plugin server's parent to be `codex app-server --managed-daemon` and the thread's record of that app server to exist.
A wrapper around the shipped admission hook records each `UserPromptSubmit` decision; the installed MCP plugin uses the served stack's configuration, the real `DispatchClient` and the listener relay, and only the model is a stand-in.
A prelude of the installed `dist/envoy-channel.js` records each plugin process with its parent, and copies each line the process writes on stderr, which still reaches Codex, to `plugin-stderr/<pid>.log` in the fixture's evidence directory.
The fixture hands the plugin the run's heartbeat as `ENVOY_HEARTBEAT_MS`, as the stack hands its own sessions, so the thread reads live through the run's live window.

- `shared-trusted`: every plugin hook is trusted.
  The browser sends a unique plain Send from the thread's live view.
  It must become one user row in the thread's rollout, Dispatch must record it written and sent, and the live view must show it with no Waiting, Not delivered or Failed notice.
  The driver then has the fixture queue the Send's marked prompt again with `codex queue`, and one more prompt after it.
  Once that prompt's turn has ended, the rollout must still hold one user row of the Send, the admission hook must have admitted the first prompt and blocked the second, and the plugin must have made one accept request.

- `shared-untrusted`: every plugin hook but `UserPromptSubmit` is trusted, so the thread still registers, and the fixture leaves the client's hook review with "Continue without trusting".
  The browser sends a unique plain Send, and the case requires what the 0.154.0 cases require while the app server lives: the plugin's admission refusal naming `/hooks`, stored at once and shown as `Failed:` with no Waiting or Not delivered notice, and no accept request, native user row, marked inbox file, host-queue record, native queue change or model request.

Five more cases, `codexSharedRecovery` in the same file, end the shared app server while a person's Send is in flight, each on a trusted fixture of its own.
The proxy holds the Send's accept, or the refusal reply of a `/` Send, while the fixture ends the app server, and then lets it go: a held accept is forwarded, so Dispatch commits it after the end, and a held reply is answered 503 unforwarded, so Dispatch never stores it.
The fixture ends the app server as a killed process ends: it stops (SIGSTOP) and then SIGKILLs, each by its exact PID and start, the app server, every plugin process (the plugin server and any standby) and the plain client attached to it.
A lone SIGKILL of the app server would leave processes that act for it: the plugin server sees its stdin close and stops, a standby deregisters the thread once the app server has exited, and the plain client starts the daemon again itself.
With all of them frozen first, nothing of the app server takes a step after its end, as when its process is killed with no chance to clean up: the listener learns of the end only from the thread's missing heartbeats, and Dispatch only from the listener.
A resume runs `codex app-server daemon start` on the same Codex home and a new plain client, `codex resume <thread> <prompt>`, and the plugin server of the new app server registers the thread again and runs its recovery.
The resume carries a prompt of its own, as a person who comes back and types: Codex runs a resumed thread's `SessionStart` hooks, whose record the plugin registers the thread from, at the thread's first turn, not at the resume.

- `shared-accept-never`, as `accept-never`: the accept is held and nothing resumes the app server.
  Dispatch must store the Send `unconfirmed` with `write_receipt_expired_at`, the open live view must show "Not delivered: … It may still arrive if the session resumes" with its composer still usable, and the listener must read the thread gone.
  The rollout holds no user row of the Send, and Dispatch was asked to recover nothing.

- `shared-before-bound`, as `before-bound`: the accept is held and the app server is resumed at once.
  The Send must arrive as one user row of the thread, written and sent, with a drained consumer, and the live view must show it delivered, never once Not delivered.
  The resumed plugin may ask `/recover` about it at most twice, once from its recovery pass and once from the redelivered frame, and never again in the five heartbeats after the write.
  No reply POST may reach the proxy, even one it drops, and Dispatch must hold neither a reply id on the attempt nor any stored answer to the Send after those five heartbeats.

- `shared-slash-never`, as `slash-never`: an unknown `/unknown-<token>` command, whose refusal reply is held, and nothing resumes the app server.
  It runs the open-accept-recovery step first (below).
  Before the end and after it, the Send must be an accepted user turn with no user row, written receipt or reply; the person is then told as in `shared-accept-never`, and Dispatch stores no answer.

- `shared-recovery-slash`, as `recovery-slash`: `shared-slash-never`, then the app server is resumed.
  The resumed plugin must post one reply, answered with success, and no more in five heartbeats, and Dispatch must store it as the thread's one answer to the Send: the plugin's command refusal.
  That reply's request must report `command_outcome: "refused"`, and Dispatch's command history must store the command as refused.
  The live view, opened again, shows that answer.

- `shared-recovery-untrusted`, as `recovery-untrusted`: the accept is held, and the app server is resumed after the fixture has taken the trust of the plugin's `UserPromptSubmit` hook away through `config/batchWrite`; the resumed client's hook review is left with "Continue without trusting".
  Dispatch must store the plugin's admission refusal, naming `/hooks`, as the attempt's failure, posted once and not again in five heartbeats, and the live view must show it as `Failed:` with no Waiting or Not delivered notice.

Each outcome the person waits for must come within the bound: twice the run's gone horizon (60 s) from the app server's end, or from the resume for the reply of `shared-recovery-slash`.
Dispatch expires an accepted Send at its first due check after the thread reads gone, one horizon after its last heartbeat.
An outcome that does not come within the bound fails the case after a `send-after-bound` record of Dispatch's stored attempt, the Send's row and its notices in the live view, and a screenshot.

Two negative controls show that `shared-trusted` and `shared-untrusted` can fail; neither is part of `all`, and each must exit nonzero.
Each forces the plugin's admission readiness to answer ready in its fixture's installed copy of `dist/envoy-channel.js`, whose `nativeAdmissionReady` then returns true at once; the shipped bundle has no such switch.
`codex-shared-control-a` runs `shared-trusted` with the plugin's `UserPromptSubmit` hook taken out of the installed plugin.
It must fail on the one-row assertion with two user rows; a run that finds one row fails on a line of its own, saying the control did not take the hook's deduplication away.
`codex-shared-control-b` runs `shared-untrusted` with the hook still not trusted: the plugin queues the Send, and the case fails on its first assertion, with no `/hooks` refusal stored.

The negative control of the five cases that end the app server is a run of a copy of this driver and fixture, in a scratch clone outside this checkout, against a stack and Codex plugin built from a commit without the recovery these cases check.
There, each Send shows accepted with no word after the bound, and each case ends on its `send-after-bound` record.
This proof has no mode that builds another commit, so that control runs by hand.

The open-accept-recovery step makes a frame's open accept and a recovery pass of the same process meet on every run, in `slash-never` on Claude Code and Oh My Pi, Codex's `recovery-slash`, `shared-slash-never` and `shared-recovery-slash` (`openAcceptRecovery` in `lib/session-recovery-host.ts`).
Beside the request gate, the proxy holds the answer of the Send's accept (`holdAnswer`): it forwards the accept, so Dispatch commits it, and keeps Dispatch's answer from the session until the run lets it go, as Dispatch's own answer or as a 503.
Within 5 s of the hold's start, the run waits for a recovery pass's step for that attempt that waits behind the accept, and never for that step to run.
On Claude Code and Codex that point is the channel's stderr line `the recovery of attempt <message>#<attempt> waits behind another action on that attempt`.
At a build with no owner of the attempt, it is the proxy's record of a `/recover` of the attempt answered 200.
Claude Code keeps none of an MCP server's stderr once it has connected, so the driver rewrites the Claude session's `mcp.json` (restored at cleanup) to start the channel through `channel-stderr.sh`, which appends the channel's stderr to `channel-stderr/<pid>.log` in the evidence directory; the case first replaces a Claude Code process the stack started before that rewrite.
On shared Codex the run reads the plugin servers' `plugin-stderr/<pid>.log`: Codex keeps the same lines in `logs_2.sqlite` in its home, as `MCP server stderr (bun): …`, but commits its rows in batches, so a queued line may not be readable there within 5 s of being written.
The `take` process writes the line as a `log` record.
The run then lets the answer go and waits, within 5 s, for that step's end: the line `the recovery of attempt <message>#<attempt> that waited has ended`, or, at a build with no owner, the refusal post that ends the handling of that `/recover`'s answer.
Each hold ends well inside the 10 s after which every host's accept gives up.
Two heartbeats after the first refusal post, the run records `open-accept-recovery`: the hold's start and release, the point seen and when, the attempt's `/recover` requests while the answer was held with their answers, every refusal post of the Send, and the Send's user rows and cards.
It then requires one refusal post, at most one user row and no card.
On Oh My Pi no recovery pass reaches an attempt whose accept is open.
Its pass recovers only a receipt that waits for recovery to prove its native write (`recoverNative`; `NativeWriteReceipts.flush` and `send`), and `restore` sets that only for a `reserved` receipt beside a native row of its message.
`acceptForHandoff` persists the `accepted` record before the turn reaches Oh My Pi, so no native row stands beside a `reserved` receipt.
So Pi's `slash-never` holds the answer for three heartbeats, requires that no log line said a step waits behind it and that no `/recover` of the attempt came, and records that in `open-accept-recovery` with the point `none`.

The stop-open-accept step, `stopOpenAccept` in `lib/session-recovery-stop.ts`, runs on Oh My Pi and on the Claude Code session behind `legion claude-bridge`, each on a new session and twice: `stop-open-accept-success` lets the held answer go as Dispatch's own, and `stop-open-accept-failure` as a 503 after Dispatch committed the accept.
A first Send whose model step is held keeps a turn running, so the live view offers Stop.
The proxy holds the answer of a second Send's accept.
While it is held, a recovery pass comes: on Claude Code, the channel's line that the pass's step for that attempt waits behind the accept; on Oh My Pi, whose pass leaves the attempt alone, a heartbeat, read as the listener's `last_seen`.
Then the browser presses the live view's Stop button.
Within 7 s of the hold's start, with the answer still held, the Stop must answer `stopped` and name the Send, Dispatch must hold the Send's `withdrawn_at`, the session's own record must hold the withdrawal, and the Send's row must show `Not run`.
The session's record is the `withdrawn` entry of the Claude turn-state file, or Oh My Pi's private native-write receipt in the `withdrawn` state.
A missing one fails the run on a line that names it and what Dispatch and the session hold.
The run then lets the answer go.
For the bound (60 s), through a later heartbeat and until the session's consumer has acknowledged every frame, the Send must never reach the session, and Dispatch must keep it withdrawn and unwritten.
Reaching the session means a user row, a card or a queued Claude Code command in the transcript, or an entry in Oh My Pi's steering or follow-up queue (`get_state`).
Each run records `stop-open-accept`.
Codex offers no Stop: nothing under `packages/claude-envoy/src/codex/` wires `turnStop`, so the stop-open-accept step does not run there.
The open-accept-recovery and stop-open-accept steps run in `all`.

The negative control of the open-accept-recovery step runs `codex-shared-recovery-slash` from a scratch checkout of a commit with no owner of the attempt, with only this proof's driver files copied in: this driver, `lib/`, `packages/claude-envoy/tests/codex-served-recovery.ts` and `packages/claude-envoy/tests/codex-shared-admission.ts`, and no product code.
There `/recover` answers 200 while the accept is open, the refusal is posted twice, and the step fails on its count of refusal posts.
The negative control of the stop-open-accept step runs `stop-open-accept` against a build that defers the withdrawal until the accept ends: it stores no withdrawal while the answer is held, and the run fails on the line that names what is missing.
Both controls run by hand, and neither is part of `all`.

Run from the authoritative checkout.
Set `TMPDIR` to a writable directory and `LEGION_TEST_PG_DSN` to a loopback PostgreSQL DSN for a server with pgvector and a role that can create and drop the run's database.
Run `bun install --frozen-lockfile` from the repository root to install the JavaScript dependencies, including Playwright.
The Linux host needs `bash`, `bun`, `go`, `jq`, `curl`, `socat` with `ACCEPT-FD` support, `setsid`, `psql`, `git`, `tar`, `mkfifo`, `python3`, Chromium and Oh My Pi at `.omp-pin`.
Bun runs the Claude Code release pinned in `packages/daemon/docker/claude-code/package.json` unless `SESSION_DELIVERY_CLAUDE_CODE` selects a release.
The run needs no model gateway and reads no key: it hands the stack a placeholder key file, whose key only the driver's stand-in model receives.
`LEGION_TEST_CODEX` is required for `all` and `codex-admission` and must name the real absolute published 0.154.0 executable, not a shim.
`LEGION_TEST_CODEX_SHARED_BINARY` is required for `all`, `open-accept-recovery`, `codex-shared`, `codex-shared-recovery-slash` and both controls and must name the real absolute published 0.173.0 executable, as `packages/claude-envoy/scripts/check-codex-shared.sh` installs it with its integrity pins; the fixture requires `codex --version` to print `codex-cli 0.173.0`.
No copy of a sessions database is needed: the stack creates and drops its own database.
The driver reuses caller-supplied `GOCACHE`, `GOMODCACHE` and `BUN_INSTALL_CACHE_DIR`; otherwise the stack uses caches under its evidence directory.
Keep caller-supplied caches, installations and toolchains under `TMPDIR`.

```sh
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 LEGION_TEST_CODEX=/absolute/path/to/codex LEGION_TEST_CODEX_SHARED_BINARY=/absolute/path/to/codex-0.173.0 bun scripts/e2e/envoy-session-recovery.ts all
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 bun scripts/e2e/envoy-session-recovery.ts command-completion
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 bun scripts/e2e/envoy-session-recovery.ts silent-command
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 LEGION_TEST_CODEX_SHARED_BINARY=/absolute/path/to/codex-0.173.0 bun scripts/e2e/envoy-session-recovery.ts open-accept-recovery
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 bun scripts/e2e/envoy-session-recovery.ts stop-open-accept
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 LEGION_TEST_CODEX=/absolute/path/to/codex bun scripts/e2e/envoy-session-recovery.ts codex-admission
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 bun scripts/e2e/envoy-session-recovery.ts codex-recovery
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 bun scripts/e2e/envoy-session-recovery.ts receipt-never
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 LEGION_TEST_CODEX_SHARED_BINARY=/absolute/path/to/codex-0.173.0 bun scripts/e2e/envoy-session-recovery.ts codex-shared
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 LEGION_TEST_CODEX_SHARED_BINARY=/absolute/path/to/codex-0.173.0 bun scripts/e2e/envoy-session-recovery.ts codex-shared-recovery-slash
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 LEGION_TEST_CODEX_SHARED_BINARY=/absolute/path/to/codex-0.173.0 bun scripts/e2e/envoy-session-recovery.ts codex-shared-control-a
cd -- "$LEGION_WORKSPACE" && GOMAXPROCS=2 LEGION_TEST_CODEX_SHARED_BINARY=/absolute/path/to/codex-0.173.0 bun scripts/e2e/envoy-session-recovery.ts codex-shared-control-b
```

Omitting the selection selects `all`.
`command-completion` runs only Claude's reply probe and Pi's silent command.
`silent-command` runs only Pi's silent command.
`open-accept-recovery` runs only the cases of the open-accept-recovery step: `slash-never` on Claude Code and Oh My Pi, Codex's `recovery-slash`, `shared-slash-never` and `shared-recovery-slash`.
`stop-open-accept` runs only the stop-open-accept step, its success and failure runs on Claude Code and on Oh My Pi.
`codex-admission` runs only the three live served Codex cases.
`codex-recovery` runs only the four Codex recovery cases.
The same cases run in `all`.
`receipt-never` runs the Claude and Pi `receipt-never` windows and Codex's `recovery-written` and `recovery-record-pending` cases.
It uses the Codex router fixture and needs neither published Codex executable.
`codex-shared` runs only the seven shared-app-server cases, and `codex-shared-control-a` and `codex-shared-control-b` each run only their negative control.
`codex-shared-recovery-slash` runs only `shared-recovery-slash`, the case of the open-accept-recovery step's negative control.
All selections use the same stack/browser owner; focused selections omit the other scenarios, not stack setup.

The driver's stand-in answers every model request of Oh My Pi and Claude Code, so the run sends nothing to a model provider.
It answers the stack's setup prompt as a model does: a call of the subscription tool with the prompt's topics, then a call of the role tool with its role, each under the name the request offers the tool and with Oh My Pi's one-line intent where the tool's input takes one, and then `ok`.
Where Claude Code offers the tool only as deferred, the stand-in first calls `ToolSearch` with `select:<tool>`.
A tool that its search leaves unoffered ends the setup turn with a `model-setup-refused` record naming the tools the request offered, and the stack's wait for the subscription fails.
Every other answer is `ok`; explicit conditions release held steps, never a readiness sleep.
The model never reads a key or logs requests.
The Oh My Pi wrapper removes only `--no-ui`.
Neither resumed host receives an extra prompt.
A fresh Claude session gets an initial prompt so it can register.
A fresh Pi session gets a separate `recovery-bootstrap-<uuid>` native prompt before any tested Send, because Pi persists no empty session.
Its terminal `agent_end` and real session file must contain the bootstrap user row followed by a successfully finished assistant row before the tested Send starts.
`SESSION_DELIVERY_OMP` selects an absolute real Oh My Pi executable, and `SESSION_RECOVERY_CHROMIUM` may select another Chromium executable (default `/usr/local/bin/chromium`).
If `/opt/omp/bin/omp` predates `.omp-pin`, install that exact revision under `TMPDIR` and pass its real executable as `SESSION_DELIVERY_OMP`.
This changes no global tool path, authentication or shared configuration.

Readiness comes from the stack's atomic `serve.json`, recording the actual PIDs, process start identities and session IDs after setup.
The driver validates the initial hosts' run-specific arguments against the stack directory's real path before capturing their resume environment, so a symlink in `TMPDIR` does not reject the stack's own children.
It records replacement identities immediately after creation and checks them again at registration.
The stack and replacements start under `setsid`; signalling uses `lib/process-tree.sh`, held to the recorded start identity, not a pod-wide process search.
An ended process, zombie or reused PID receives no termination signal.
The stack owns its original children and database; the driver owns replacements, Codex recovery processes, HTTP servers, NATS connection and persistent browser context.
Each native served fixture owns its own native child, terminal and local model until the driver closes its stdin and awaits its exit.
The shared fixture also stops the Codex daemon, its app server, the daemon's updater and every plugin process, each by its exact PID and start, and then ends any process left that runs with its own Codex home, such as a `git ls-remote` of Codex's plugin catalog.
Cleanup releases holds, attempts every close, restores local configs and lets the stack tear down its services and database even after a failure.
The original proof error remains the thrown cause if cleanup also fails.
The stack's teardown keeps its saved exit status even if another SIGINT or SIGTERM arrives.

The driver sets run-local heartbeat `1000ms`, live window `10s`, gone horizon `30s` and listener reap interval `1s`.
The stack passes the windows to both listeners and Dispatch and the reap interval to both listeners.
Production defaults remain five minutes, one hour and one minute.
Expiry assertions wait for the persisted outcome.
`LEGION_PROOF_DEADLINE_MS` is one whole-run guard (epoch milliseconds, default one hour from launch), not a separate timeout per readiness condition.

The final `all-scenarios-passed` record appears only after every browser/process scenario, live Codex admission case, Codex recovery case and shared-app-server case passes.
`selected-scenario-passed` identifies a focused selection.
`proof.jsonl` contains times, IDs, PIDs/start identities, counts, receipt outcomes and evidence paths.
`http.json` records each accept, recover, handoff, written and reply request on arrival (`phase: request`), including any held request, each forwarded response (`phase: response`) with its status and a refusal's code, and each held request the proxy answered 503 without forwarding it (`phase: dropped`).
Neither file contains request bodies, credentials or process environments.
A browser Send whose click or wait for the POST's response fails records `browser-send-failed` in `proof.jsonl` and throws an error naming it.
The record holds the click's outcome and the wait's (`succeeded`, or the error), how many times the POST was requested, its failures and response statuses, the console messages and page errors of the step, the Send button's visible and enabled state, whether the composer still held the Send's text, and its length, and a screenshot, or the error that stopped one.
Where the page holds no single Send button or no single textarea, the record holds how many it holds in place of that element's state; where a read of them throws, it holds the error as `stateError`.
`codex-<capability>.jsonl` holds the served fixture's start, ready and exit records, and the untrusted fixture's hook-review record; its `evidence` path holds the private native transcript, model-request identities, terminal log and installed plugin state.
Admission `scenario-complete` records include the still-live PID, refusal latency, acceptance and native-row counts, queue revisions, model count, receipt, the row's notice and screenshot.
`codex-shared-<case>.jsonl` holds the shared fixture's ready, queue, end, resume and exit records, and a `served-codex-leftover` record for each process it ended after the daemon's stop; its `evidence` path holds the Codex home with the thread's rollout, the hook decisions, the model-request identities, the plugin-process log and each client's terminal log.
Shared `scenario-complete` records (host `codex-shared`) carry the thread id as `session` and the app server's identity; in the five cases that end it, that is the app server that ended.
`shared-trusted` adds the user rows before and after the second copy, the hook's decisions, the accept count, the receipt, the row's notices and both screenshots; `shared-untrusted` adds the admission fields above.
The five cases that end the app server add each process the fixture ended and Dispatch's attempt once the held request went on; `shared-accept-never` and `shared-slash-never` add the times from the end to the unconfirmed outcome and to the notice, the stored attempt, the notice, the deadline screenshot, the accept and recover counts, the reply POSTs and the user rows.
`shared-before-bound` adds the resumed app server, plugin server and client, the times from the end to the resume and to the written receipt, the user rows, the accept and `/recover` counts, the reply POSTs (none), the final receipt and a screenshot; `shared-recovery-slash` adds to the expiry fields the resumed processes, the reply POSTs, the `/recover` count, the receipt, the stored reply and a screenshot; `shared-recovery-untrusted` adds the resumed processes, the hooks Codex resolved, the hook-review presses, the time from the end to the refusal, the reply POSTs, the `/recover` count, the receipt, the notice and a screenshot.
Codex recovery `scenario-complete` records include the session, the message, both processes' identities, the message's reply POSTs (requests, dropped, forwarded statuses and the resumed process's count), the recovery passes and Dispatch's stored attempt;
`recovery-slash` adds the time from the kill to the unconfirmed outcome, the stored reply and the deadline screenshot, and `recovery-untrusted` adds the notice text and screenshot.
`recovery-written` adds the attempt and screenshot past the deadline and the live-view row text, and `recovery-record-pending` adds the expired and recorded states of the attempt.
Each case's `codex-<case>/` directory keeps its processes' records (`take.jsonl`, `resume.jsonl`), stderr and user-turn state.
The held-model-step reproduction's `scenario-complete` record (host `cc`, scenario `held-model-step`) names the held Send and the Send sent while the host was stopped.
It records the held Send's attempt before resume, whether the first process posted any receipt, when resume began and the attempt with the stored receipt.
The Claude and Pi `receipt-never` records hold Dispatch's attempt past the gone deadline and the live-view row text.
The `accept-dropped` `scenario-complete` record includes the session, the resumed process's `/recover` count, the stopped process's, the message's accept rows and the milliseconds from the Send to the first forwarded accept.
The evidence directory also keeps stack/build/process logs, model-step markers and screenshots.
`stack-ready` reports Dispatch, listener, config path, initial sessions and the loopback Chromium CDP address.
Keep the automated proof's tab in front.
Do not open an observer tab during the run: a background page can pause the registry poller.
Use the separate served stack below for interactive browser checks.
Screenshots remain evidence for a separate visual review, not a claim that review happened.

For manual browser controls, start a separate `envoy-session-delivery.sh --serve` stack and keep it running.
Its `serve.json` supplies session IDs and the banner supplies Dispatch's URL; the browser must send `X-Dispatch-User: live-delivery`.
The real local config is `<stack evidence>/sessions/pi/home/.config/legion/envoy.json` (or `sessions/cc/config/envoy.json`).
Pass it as `LEGION_TEST_ENVOY_CONFIG` to `packages/claude-envoy/tests/codex-native-admission.ts --served untrusted`, with `LEGION_TEST_CODEX_PLUGIN` pointing at a build of the plugin from another commit, supplied separately outside this checkout.
The native fixture accepts `missing`, `disabled` or `untrusted`; it has no mode that builds another commit, and pins no revision.
Its `served-codex-ready` record supplies the native session ID, PID/start identity, transcript, Codex home, plugin state, installed plugin, model-request log and evidence path.
Open `/agents/<sessionId>/live`, choose Steer and send from the composer while fixture stdin stays open.
The parent owns that build, the message/HTTP assertions and the screenshot of Waiting while that untrusted host lives.
The same separate stack/browser seam lets the parent inspect a stored mixed-writer delivery row at `/agents/<sessionId>/live`, without adding SQL mutation to this proof.
The parent owns that row's setup and must capture its stored fields and the visible Failed outcome.
Close the native fixture's stdin (EOF, not a newline) and await its exit before stopping the stack with SIGTERM to its recorded controller PID.
The fixture closes its native host/model/terminal; the stack stops its services and drops only its own database.
Close the external browser context separately and retain only the evidence required for publication.
