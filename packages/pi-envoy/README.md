# Pi Envoy Extension

`@sjawhar/pi-envoy` is the Oh My Pi extension for Envoy messaging and the `dispatch` command,
the plugin every session loads.

## Development install

This package declares one OMP extension entry in `package.json`, `extensions/envoy.ts`: Envoy
messaging, subscriptions, inbound delivery, and the Dispatch tools. For local development, link
the entry into OMP:

```sh
ln -sfn "$PWD/packages/pi-envoy/extensions/envoy.ts" \
  ~/.omp/agent/extensions/envoy.ts
```

The repository root `package.json` likewise loads `extensions/envoy.ts` for dev sessions inside
this repo.

## Local checks

From this directory:

```sh
bun run test
bun run test:main extensions/envoy.test.ts -t "<name>"   # one test, under the scripts' guard
bun run typecheck
bun run lint
bun run build
```

The real-binary tests (`extensions/*-omp.test.ts`) skip unless `LEGION_TEST_OMP` names an Oh My Pi
binary and, for those that start a session on NATS, `LEGION_TEST_NATS_URL` names a NATS server; the
tmux place test's row in a pane (`extensions/tmux-place-omp.test.ts`) also needs `LEGION_TEST_TMUX`,
the tmux it runs and reads the layout of (tmux 3.8 writes its layout as JSON, an older tmux in the
old form). On GitHub
Actions they never skip. `bun run test:omp` runs them in one process, under the one
`--timeout 50000` and the row-deadline preload.
`bun run test:omp-long` keeps the full acceptance windows: 90 s after the turn and 10 s after Stop.
It is a plain script (`test/live-stop-long-session-full.ts`), not a test file: it runs the same case
and checks, and exits 0 on a pass, 1 on a failure, and 2 when either variable is unset. Its waits
and its own timer share one deadline, 266 s: a wait running at that deadline usually ends the case
first, as a failure (exit 1), and the timer's exit 124 ends a run stuck outside any wait.

```sh
LEGION_TEST_OMP=<omp> LEGION_TEST_NATS_URL=nats://127.0.0.1:<port> LEGION_TEST_TMUX=<tmux> bun run test:omp
LEGION_TEST_OMP=<omp> LEGION_TEST_NATS_URL=nats://127.0.0.1:<port> bun run test:omp-long
```

`saved-lines-omp.test.ts` needs only `LEGION_TEST_OMP`. It uses a SQLite file in its temporary
directory, holds a write lock, and checks that the pinned program does not report a missing line
as saved. Once the lock is released, another call saves the same line once. Its second row checks
that a plain-file save has no promise to wait for. It starts no PostgreSQL or NATS server:

```sh
LEGION_TEST_OMP=<pinned-omp> bun test --timeout 50000 ./extensions/saved-lines-omp.test.ts
```

Bazel runs each real-binary file as a target of its own, `bun_test_<file>` (for example
`//packages/pi-envoy:bun_test_session_answers_omp`), and needs none of the three variables: each
target runs the pinned Oh My Pi as the declared `omp` tool, a file that starts a session on NATS
starts a NATS server of its own (the `nats` service), and the tmux place target runs the pinned tmux
(the `tmux` tool, which sets `LEGION_TEST_TMUX`). The targets are `small` with `--timeout 50000`.
Every test file that no other target
names runs in `bun_test`. `bun_test_lifecycle` and `bun_test_registration` name their files, because
one 60 s target does not hold them all on a busy machine. `extensions/envoy.test.ts` runs in four
targets, each a part of its rows by name: `bun_test_envoy_host_switches`, `bun_test_envoy_a_rows`,
`bun_test_envoy_a_rows_rest` and `bun_test_envoy`. `bun_test_envoy_a_rows_rest` sets no `--timeout`,
so its rows have Bun's 5 s.

## Published package

Released installs come from npm as `@sjawhar/pi-envoy`:

```sh
omp plugin install @sjawhar/pi-envoy
```

A Legion deployment installs
`@sjawhar/pi-legion` as well (`packages/pi-legion/README.md`); the daemon's boot gate refuses a
pane that still loads the pre-split package beside the new ones.

The tarball is self-contained: it ships `dist/envoy.js` — bundling every dependency except the OMP
host packages (`@legion/pi-shared`, `@legion/contracts` and `@legion/envoy-client` are inlined) —
`dist/ask-form-question.js`, `dist/THIRD_PARTY_NOTICES`, and twelve skills staged from the
repository's `skills/` at `dist/skills`. `dist/ask-form-question.js` reads an `ask` form's question
with the HTML parser parse5; the plugin loads it, by a path it builds at run time, at the first
`ask` call it shows in the agent stream, so a start neither loads the parser nor has Oh My Pi parse
that file. Without it, an `ask` call goes out without its question.

When `.github/legion-cli.json` names `pi-envoy` for `envoy`, packing adds `bin/envoy` to the plugin.
Oh My Pi puts the plugin's `bin/` on `PATH`.
The launcher uses the optional platform package or the verified release archive. [Legion CLI packages](../legion-cli/README.md)

`scripts/pi-plugin-prepack.sh` at the repository root is the Oh My Pi plugins' `prepack`. This
package ships the skills its list there names and each skill whose front matter names `pi-envoy`
(`skills/AGENTS.md`). It builds this
package's entry and its form reader, writes the notices, stages this package's skills into `dist/skills`,
and takes group and other write from every
path the pack ships (each `files` entry, the manifest and the root's README and licence files),
so the tarball's modes do not depend on the packer's umask. The published manifest exposes
`dist/envoy.js` for `omp.extensions` (only `omp.skills` ships as committed, since `dist/skills` is
its path in both a repo checkout after the prepack and the published tarball), while the committed
manifest keeps the TypeScript entry for repo checkouts. In `.github/workflows/release.yaml`, the
`pi_envoy_build` job rewrites the manifest before `bun pm pack` and uploads the tarball (its tree
is discarded, nothing is restored); the `publish` job publishes that tarball, and nothing commits
a version: the committed manifest's `.version` stays where it last was, and the `pi-envoy-v` tag
the release makes is what records the release, with this release's changelog entries in its
GitHub release notes.
Packing with the committed source manifest is refused by the prepack, because such a tarball would
point OMP at an extension file it does not contain.

`scripts/host-exports.json` records what upstream Oh My Pi serves, with the source tag and binary it
was read from: it is the one host no CI binary loads. The fork is held by the `*-omp` suites, which
load the extension in the binary `.omp-pin` names. The pack check (`scripts/pack-check.sh`, the
`//packages/pi-envoy:pack` target) runs `scripts/host-imports.ts` on the packed bundle, which fails
on a static import of a name or module the record does not serve and on a dynamic import of a
pi-tui subpath it lacks. To record upstream, run the probe extension under its binary, from this
directory:

```sh
HOST_EXPORTS_OUT=<file> HOME=<empty dir> <omp> --no-extensions -e scripts/host-exports-probe.ts -p probe
```

Replace the host's `modules` with the file's lists and its `recorded` with the
binary they came from.

The prepack and `bun run build` build `extensions/envoy.ts` and `src/ask-form-question.ts` with the
same flags, their whitespace minified (`--minify-whitespace`) and no source map: every identifier,
function name and literal stays, so a stack trace from the plugin still names each function, but
its line and column point into the minified `dist/envoy.js` or `dist/ask-form-question.js`. The Dispatch CLI's `dist/dispatch.js` is built unminified.

## Turn admission socket

When `AGENT_ADMISSION_SOCKET` names a path, the top-level session listens there on a Unix socket,
mode `0600`, in a directory only its user can enter. A killed agent can leave its socket behind:
when nothing answers on the path and it is a socket, the session replaces it. Without the variable
nothing listens and nothing changes.

A client connects, writes one line, `status\n`, `close\n` or `open\n`, and reads one JSON line:

```json
{"turn_running":false,"background_jobs":0,"earliest_wakeup":1800000000000,"mailbox_attached":true,"input_since_close":false}
```

- `turn_running`: a turn runs in any session of the actor, a subagent is running, or Envoy holds
  work the host does not count yet: a message taken from either path and not settled, a card or
  typed turn waiting to be written, an ask self-check, or a turn start waiting for `open`. An
  inert card that waits only for the next model request does not count, since only a new run
  sends it.
- `background_jobs`: the host's running background jobs. The top-level session counts the jobs of
  every agent on its job manager and a subagent its own; the answer is the larger of the two
  counts, so it is more than 0 whenever any job runs.
- `earliest_wakeup`: the earliest timer the host manages (`ctx.setTimeout`, `ctx.setInterval`) in
  any live session, an idle subagent included, in Unix milliseconds, or `null`.
- `mailbox_attached`: the session's path to its messages stands. On the relay, the listener
  accepted the registration at the relay's current epoch, and the NATS connection is up. It is
  false after a refusal, after a disconnect, and while a registration at a new epoch waits for
  its answer. On Envoy's native path, Envoy has stored the session's topics since the session
  came to that path, the last sign-in gave the session rights, and the connection is up. It is
  false while the session signs in again.
- `input_since_close`: input reached a session after the latest `close`; false before any `close`
  and again after each new one.

Every answer carries exactly these five fields. When any of them cannot be read, the answer is
`{"error":"status_unavailable"}` instead, never an idle status: the host has no
`ctx.pendingWork()` or no agent list, a timer deadline is not a time, reading the host throws, a
subagent session does not answer within 1.5 s or its host cannot say, or an idle subagent never
reported. A `close` answered that way leaves admission as it was; `open` opens either way.

`close` holds every turn Envoy would start until `open`:

- The relay answers no frame that arrives after the close, neither `received` nor `done` nor
  `nak`, and hands none to the host. Frames it took before the close may still settle. This covers
  cards, person turns, controller requests and mail for subagents.
- On Envoy's native path the session gives Envoy no word on a message that arrives after the
  close, and takes it at `open`. Envoy keeps the message open meanwhile and sends no second copy.
  Dispatch shows a person's message as sent and not as taken. A message taken before the close
  may still start its turn.
- Card wakes, ask self-checks and their reminders, failure notices, subagent revivals and the
  hand-back of a withdrawn card that would start a turn wait for `open`. Inert cards and notices,
  which start no turn, are still handed.
- Work that began before the close may finish starting its turn, and the status reports it busy.

A frame the relay holds reaches its listener's reply deadline (3 s): the listener probes, the
relay answers the probe, and the listener sends the frame again, and again at each later deadline
while admission stays closed. Each copy waits in the relay. At `open` the relay takes the frames
in the order they came: a copy joins the first as a second reply address, or, once the first is
written, is found in the session's records and settled without a second card. The host gets each
message once; the relay keeps one small copy per resend until `open`.

`input_since_close` counts these inputs:

- a relay frame that is not a copy of one the relay holds already, whether it waits for `open` or
  goes to the host (cards, person turns, answers to asks, subagent mail);
- a message or a notice of missing messages that Envoy gives on the native path, whether it waits
  for `open` or not;
- the host's `input` event in any session: typed input, RPC prompts and extension input;
- the start of a turn in any session, which also covers wakes, subagent results, IRC messages and
  subagents Oh My Pi revives on its own.

