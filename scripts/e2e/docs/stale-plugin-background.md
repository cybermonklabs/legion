# stale-plugin-background.sh

- `stale-plugin-background.sh`

  an automatic plugin-contract refresh waits for the background work a worker's process reported, refreshes that worker once the work ends, keeps the project controller's immediate refresh, serves an old plugin its re-registration, its ready and its activity reports while its refresh waits, and tells the held role's owner once a refresh is held past `worker_background_hours`, once for the hold and once more for a waiting task that no telling named, once it has waited past the limit, while the held work goes on, driven through two builds of the daemon run one after the other as external `legion start` processes under the tmux runtime, over one store, one state directory, one tmux server and one held API socket, with real Oh My Pi panes on each build's own plugins and the old build's packed plugins under a stand-in host:
  a second run of the driver builds the fixed side with a fault overlay, so the machine's activity read fails while a file exists, and holds that a failed read replaces nothing.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), a loopback PostgreSQL (`LEGION_TEST_PG_DSN`), `go`, `git`, `jj` 0.38 or later, `bun` with this checkout's `node_modules`, `tmux`, `tar`, `jq`, `awk`, `python3` and `sha256sum`; with published releases, `curl` and `npm` too
  Runs from a checkout on a Linux host, amd64 or arm64, since the run executes each side's linux build.
  `LEGION_OMP_PATH` is the absolute path of an executable file, the Oh My Pi every pane runs; one that is unset, not absolute or not executable is refused with exit 2.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/stale-plugin-background.sh     # → "stale plugin background e2e: PASS (main pass read-fault pass) in <n>s", exit 0
bash scripts/e2e/stale-plugin-background.sh --part main          # the main run alone
bash scripts/e2e/stale-plugin-background.sh --part read-fault    # the failed-read run alone
bash scripts/e2e/stale-plugin-background.sh --old-commit <rev>   # exactly this old commit; no automatic substitution
bash scripts/e2e/stale-plugin-background.sh --old-release legion-v<x.y.z> --fixed-release legion-v<x.y.z>
```

## The two sides

The fixed side is `HEAD`.
[`lib/stale-plugin-baseline.sh`](./lib/stale-plugin-baseline.md#libstale-plugin-baselinesh) keeps the merge base with `origin/main` only when it is distinct, speaks a supported lower numeric contract and precedes the repair.
Otherwise it selects the first parent of the stale-plugin-drain entry's introduction on main's first-parent history held by `HEAD`.
That boundary stays before the repair even after main adds other contract entries.
`--old-commit <rev>` instead resolves exactly that revision; an invalid revision, `HEAD` itself, an equal contract, a contract below 48, a commit that already holds the repair's contract entry or one `HEAD`'s history does not hold is refused without substitution.
A revision that passes these checks still fails at the driver's seed, after both builds, where its store lacks a column the head's seed writes or reads (below).
The script first fetches the history of `HEAD` and of `main` with no blobs (`fetch_head_and_main` of [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)), since each side's stamp reads both.
Before any build, the selector reads both numeric contracts with `scripts/daemon-contract.sh` and both stamps with `scripts/daemon-contract-order.sh --stamp`.
Missing history, an unsuitable baseline or a failed contract or stamp read refuses the run.
Each side's tree is a `git archive` of its commit in the run's own directory.
`.github/scripts/release-build-legion.sh` builds each side's `legion` there, with that commit's stamp (`scripts/daemon-contract-order.sh --stamp`), which is the build the release makes.
A stamp is the merge order that numbers a commit's contract entries, so a build speaks the contract its stamp gives the entries its tree holds.
The build first narrows the tree's target list, `.github/go-release-targets.json`, to this host's linux target, whose `legion` (and `legiond` beside it, in a tree that has one) the run executes, rewriting that file in the tree.
Each side's two plugins are packed with [`lib/pack-plugin.sh`](./lib/pack-plugin.md#libpack-pluginsh) of that side's tree; the fixed side's are packed from the checkout itself, whose plugins no control patch changes.
Each pair is installed into an Oh My Pi profile, `old` or `new`, with [`lib/install-plugin-profile.sh`](./lib/install-plugin-profile.md#libinstall-plugin-profilesh)'s three steps: unpacked, `omp plugin install`, and `omp plugin list` showing it enabled at the unpacked directory.
The script takes those steps itself, since that helper packs this checkout's package and these tarballs come from the old side's tree or from npm.
The metadata and install probes explicitly execute external binaries inside isolated pipeline children, subshells or command substitutions, so replacing those children leaves the parent script and its cleanup running.
Both profiles live under one home made by [`lib/omp-home.sh`](./lib/omp-home.md#libomp-homesh)'s `make_omp_home`, and each run of the driver takes a copy of that home, which its driver removes at its end.

`--old-release <tag> --fixed-release <tag>` take both sides from published releases instead, each tag `legion-v<version>`.
Each side is the release's `legion-linux-<arch>.tar.gz`, held to the release's `SHA256SUMS`, and the `@sjawhar/pi-legion` and `@sjawhar/pi-envoy` versions that binary's `legion version` names on its second line, packed from npm and held to the integrity npm records.
A published release takes no fault overlay, so those flags make the main run alone and print `read-fault: not run on a published build`.
Release-pair mode bypasses the history selector and retains the published-build preflight below.
The optional failed-read build path starts empty and is set only when that build is made, so main-only and published-release runs probe no inherited failed-read executable.

Before the old daemon boots, the driver migrates its store with the old side's own store migration files, taken from its commit by name with [`lib/stale-plugin-baseline.sh`](./lib/stale-plugin-baseline.md#libstale-plugin-baselinesh)'s `stale_plugin_migrations`, and then the few `HEAD` migrations its seed needs that only create functions of `legion_` names no other `HEAD` migration creates, which the old daemon never calls, or add a column with a constant default and no constraint but not null that it never names, and that side lacks (`seedMigrations`, which the driver's output names): a release's commit is the one its `legion version` names, whose trees the script fetches with no blobs.
`bindings.txt` names their count, the commit and the newest.
An older side works only if its store then holds every column the head's seed writes or reads: one from before the `HEAD` migrations that add such a column, which `seedMigrations` cannot take, fails at the seed with SQLSTATE 42703, after both builds.
The fixed side's boot applies each migration its build embeds that the store does not record, as an upgrade does, so every other `HEAD` migration the old side lacks, such as one that drops what the old daemon reads or one numbered below the old side's newest, never runs under the old daemon.

## Preflight

The preflight refuses the run with exit 2, naming the fact, unless all of these hold:

- the two contracts differ;

- each side's `legion version --contracts` opens with `contract <n>`, and that `<n>` is the `legion.daemonApiVersion` its profile's `pi-legion` manifest declares;

- the failed-read run's build speaks the fixed side's contract;

- the old contract is 48 or above, the contract the activity route arrived at;

- where the fixed side's `legion version --contracts` lists the daemon API contract entry `20261130025255` (state-read-credential), the old side's lists it too.
  From that entry on, an issue's record answers only a credential of the daemon, and a plugin from before it sends none, so an old side without it would fail `host-read-record` with a 403.
  The entry's number is its place in the order that numbers it (360 in main's order), and a branch whose main base predates the entry can speak a higher contract without it, so the old side's own list decides, not a contract floor.
  A build's `legion version --contracts` lists each contract entry it registers above `api.LastNumberedContract`, which never moves, as a line `<id> <number> <slug>`, whatever order numbers it, so an entry the old side's list lacks is one the old side does not register.

`bindings.txt` keeps each side's commit or release, each binary's sha256, each `legion version` and its first contract line, and each plugin's version and integrity (npm's form, `sha512-<base64>`).

## The driver

`TestStalePluginBackgroundLive` and `TestStalePluginActivityReadFaultLive` (`internal/daemon/stale_plugin_background_live_test.go`, `-tags e2e`) are built once for both runs, with `HEAD`'s stamp, or with none where both sides are published releases, and each runs through [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) with that driver handed over, a `nats-server`, a store database, a state directory and an evidence subdirectory of its own.
`STALE_PLUGIN_BACKGROUND_DRIVER` names a driver its caller built with `HEAD`'s stamp in place of that build, as [`stale-plugin-background-controls.sh`](./stale-plugin-background-controls.md#stale-plugin-background-controlssh) and [`stale-plugin-background-limit-controls.sh`](./stale-plugin-background-limit-controls.md#stale-plugin-background-limit-controlssh) hand one to every arm.
The driver migrates its store as the old side's (above), seeds each worker through the store as a claim mid-launch holding its start task, as [`busy-relaunch-delivery.sh`](./busy-relaunch-delivery.md#busy-relaunch-deliverysh)'s driver seeds its panes, and boots the old daemon, which launches them and the daemon-launched controller.
The main run's workers launch in the order B, L, W, R, D, H, I, M, and the failed-read run's in the order B, F.
B is the sweep's beacon in both runs: its child B0 never ends, so B is held background at every pass of the fixed daemon and posted with no credit, and every pass writes its pass line.
A pass writes that line only where it posts a claim, so without B a wait for more pass lines after the last other stale claim has refreshed would wait for a line no sweep writes.
In the main run B and L are the limit case's roles ([below](#the-limit-case)).
M launches last, so the phase reminder timer its start turn arms fires five minutes later, well after `missing-report`'s two passes.
That timer starts no turn: the fixed daemon refuses its owed check (`claims/owed`) of M's stale claim, so it sends no reminder, clears M's wake and has the pane report that wake's change, and that activity report between turns is what ends M's unreported hold.
The driver waits for M's start turn to end on its own report before the swap clears M's report.
It stops the old daemon with `legion stop` under the same `XDG_STATE_HOME`; the stop keeps every pane, and the fixed daemon then boots on the same socket.
Each daemon's `PATH` starts with the shared state's launcher directory, as tmux boot requires even before the daemon writes its wrappers, followed by that side's binary directory and the caller's `PATH`.
Each daemon gets its own `LEGION_OMP_PATH`, a wrapper that runs the real Oh My Pi under that side's profile, because the tmux server the old daemon forks keeps the old daemon's environment, `OMP_PROFILE` among it, for every later pane.
Each wrapper sits at `<side>/omp`, so a pane's command line names `omp`, by which the tmux runtime tells that a pane runs the agent (`runsAgent`).
The old side's wrapper also holds the Oh My Pi start of worker I until the driver creates I's flag.

Each pane's model is a scripted stand-in of `busy_relaunch_live_test.go` (`scriptedStandin`), one for the workers and one for the controller.
An older side's pi-envoy appends a message after a request's last one when its read of people's answers from Dispatch changed or failed, and the panes' Dispatch answers that read 404, so a request of an old pane's turn can end in that line rather than in its prompt or its tool's result: the stand-in's rules find their marker anywhere in a request's conversation (`turnHolding`).
Its `async` bash calls start the children, each with `timeout: 0`, since the bash tool's default deadline of 300 s would end a child the old daemon started before the swap: each child is `bash -c` that writes its own pid, waits for a flag file the driver creates, and then writes a marker that holds its finish time.
The pacing is one wake a minute and one refresh credit (`worker_wakes_per_minute: 1`, `worker_wake_burst: 1`), which is what makes R's refresh park behind D's.
The limit is short: `worker_background_hours: 0.3`, 18 minutes, with `worker_silence_minutes: 16`.
The registration deadline is thirty boot timeouts, so I's held start is still adopted, not relaunched, when `initial-registration` lets it go.

Each check prints one line `check <name>: pass|fail <detail>`, in the order of the tables below, and a run stops at its first failed check.
After each run the script prints `stale plugin background <run>: first failed check: <line>` where one failed; a control arm reads the run's `checks.txt` itself.
A race the pacing did not give prints `check <name>: void <detail>`, which the script answers with exit 2.
So does a main run in which a wait on pass lines before the limit case ended past the fixed boot plus the limit ([below](#the-limit-case)).
A refused input exits 2 as well, naming the fact; in release-pair mode, so does a release file or npm package the script cannot fetch.
Every other failure, a failed check among them, exits 1.
The last line is `stale plugin background e2e: PASS (<outcomes>) in <n>s (evidence: <dir>)`, or `stale plugin background e2e: FAIL at <check> (<outcomes>) after <n>s (evidence: <dir>)`.
Every wait is on a fact — a store row, a log line, a file, a field of the daemon's state or of its claim listing, a publish the listener took — under the wait's own bound, and no sleep decides an order.
From each child's flag on, the driver reads the claim's row and the processes bound to that child (its claim's Oh My Pi and the child itself, at `/proc/<pid>`) every 200 ms, so the first read that finds a process gone or a generation moved comes within 200 ms of the change; those reads stop once both have been seen.
A relaunch is bound to a child's marker when that first read of the old Oh My Pi gone and the first read of the row at the next generation both come after the marker's time.

The plugin dates activity reports with `Date.toISOString()`, which retains milliseconds.
For a command or marker time sampled by the driver, `reportedSince` uses that time's millisecond as the lower bound.
A report in an earlier millisecond remains stale.
This precision rule applies only to the driver's command and marker bounds, not the daemon's activity admission.

## The main run

| check | driven by | read back as |
| :--- | :--- | :--- |
| `boot-hold` | the old daemon's stop and the fixed daemon's boot, with W, R, D and H each running a child and M's report cleared | the hold lines of W, R, D and H with `trigger=boot` and `hold=background` and M's with `hold=unreported`, at their generations; B and L at theirs too; none of them in `wakesWaiting`; every child running; a fail names the claims with no `trigger=boot` hold line, and a claim the boot relaunched, with its child [observed](#a-relaunch-at-the-boot) where it has one |
| `controller-relaunch` | the controller in its turn, held at its model request | the controller relaunched at once, with no wake waiting and no hold line, and its new process registered at the fixed contract |
| `missing-report` | two pass lines of the stale-plugin lane | M kept its generation |
| `paced-take` | D0's flag | D relaunched once, bound to D0's marker |
| `paced-park` | R0's flag, once D's new process registered at the fixed contract | R's `plugin-refresh` wake waiting with its due time, R not relaunched |
| `race` | an Envoy message on R's session's consumer subject whose turn starts child R, its next model request held | child R running and R's wake still waiting |
| `race-report` | the plugin's own 5 s report, then the held request let go | the report naming child R at R's generation and after its last turn start, and R idle, both before R's due time, or the run is void |
| `race-child-alive` | R's wake's turn | child R running, R not relaunched, and R's hold line with `trigger=wake` and `hold=background` |
| `sweep-hold` | two pass lines after `boot-hold` | W kept its generation and has the boot's hold line alone |
| `w-refresh-once` | W's flag | one relaunch bound to child W's marker, the same session, the fixed contract, `launch_failures` unchanged, and no further relaunch over two more pass lines |
| `r-refresh-once` | child R's flag | the same for R |
| `initial-registration` | I's flag | I's first registration at the old contract, its relaunch uncharged, and its replacement registered at the fixed contract |
| `host-register` | the host's `session_start` with H's launch environment, session id and session file | the old bundles' re-registration answered 200 and their ready 204, and the host still running 10 s later |
| `host-activity` | the bundle's own report naming child H2, a process the host started | 204, and H's row reading running |
| `host-fences` | reports with a wrong secret, another session and a malformed body | 403, 403 and 400, and H's row unchanged |
| `host-read-record` | the bundle's `legion` tool `read_record` | 200 with H's issue record |
| `host-grant-refused` | the bundle's `legion` tool `request_backward_move` to `planning` | `POST /legion/v1/grants` answered 409 `STALE_PLUGIN_CONTRACT` in the host's request log, and no backward-move request |
| `host-refresh-once` | H1's flag, then H2's once the turn H1's result started in H's pane has ended, then the host's settled report | the pane's own report from that turn, made with its replaced secret, changing nothing, and one relaunch of H bound to both markers |
| `host-old-generation` | a task delivered to H's new process whose bash call starts child H3, then one turn the host emits | the old bundle's zero-work turn-end report, made with the old generation's secret, answered 403, and the new generation's row still reading running with its report time unchanged; H's row is read after any answer, and a fail at another answer names the answer and that row as `row-after-old-report answered=<status> current=<generation> generation=<generation> state=<state> running=<bool> reportAt=<time> kinds=<kinds>` |
| `no-refusal` | the fixed daemon's whole log | no stale refusal of `claims/ready` or `claims/activity` for W, R, D or H |
| `limit-child-alive` | the time, from the fixed boot to that boot plus the limit and a margin | L kept its generation and its original child L0 runs; on a relaunch, the limit witness below and a fail |
| `limit-told` | the decision or sweep that finds each hold past the limit | L's first telling and B's first telling, each past its hold's start plus the limit, on its owner's topic, with each field of the telling's words: L's naming its task, B's naming none; each hold begun at the fixed boot; no telling to any other topic |
| `limit-told-once` | two pass lines | still one telling of L's hold and one of B's, and none to any other topic |
| `limit-later-task` | B's later task, queued once B's first telling is read | one more telling of B, first read past that task's queue time plus the limit, naming that task, with each other field as before; L told once, B twice, no other topic |
| `limit-marker` | L0's flag | the same as `w-refresh-once`, for L |

The host is [`stale-plugin-background-host.ts`](../stale-plugin-background-host.ts), run with `bun --preload lib/stale-plugin-background-host-stub.ts` and the environment H's Oh My Pi was launched with, read from that process's `/proc/<pid>/environ`.
It loads the old side's unpacked `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` unmodified, and the driver speaks to it in JSON lines, one request on stdin and one answer on stdout matched by `id`: `start`, `child`, `report`, `raw-activity`, `tool`, `turn` and `alive`, and its stdin closed ends it.
A packed bundle leaves four Oh My Pi packages external, which the host supplies at run time, so the unpacked bundles resolve none of them outside an install: the stub is the Bun runtime plugin that supplies them, `@oh-my-pi/pi-coding-agent` as `packages/pi-envoy/scripts/role-takeover/host-stub.ts`'s stand-in, and `@oh-my-pi/pi-utils` and `@oh-my-pi/pi-tui` as the real packages pi-envoy's install holds, imported by the path resolved at run time because no specifier written in `scripts/e2e/lib` resolves pi-envoy's dependencies.
`@oh-my-pi/pi-ai` and every subpath of `@oh-my-pi/pi-coding-agent` stay unresolved: the bundles import them only on demand, inside a `catch` or a failure path of their own, and none of those runs in the host's steps.
The host never writes H's transcript: every entry a bundle appends stays in its process.
The timers the bundles arm on the session context are kept and never run on their own: a report pass runs only when the driver sends `report`, so no pass of the host's own comes between the driver's steps.
`report` runs pi-legion's report interval, the first 5 s interval a bundle arms once its boot `claims/ready` is answered: a bundle from before `CAPABILITY_TICK_MS` arms that interval alone, a later one whose claim has a capability arms the capability schedule's own 5 s interval right after it, and the stall sweep's 5 s interval is armed before the claim boots.
`host-register`'s 10 s is twice the 5 s that pi-legion's `exitAfterHostStop` gives a stopped client before it exits.
The driver closes the host after `no-refusal`, before the limit case.

### The limit case

The limit case is the main run's last five checks, in `internal/daemon/stale_plugin_background_limit_live_test.go`.
Its limit L is the run's `worker_background_hours`, 0.3 hours, set from the measured run 49520716423: the fixed daemon booted 8m24s after the old one, and the last hold of another role ended 10m18s after that boot (H's relaunch), so 18 minutes leaves every role but L and B untold.

Its roles:

- L, with child L0, is held at the fixed boot.
  Right after that boot the driver gives L a task of the operator's, which waits, since a stale claim's task is held for its replacement, so L's first telling names it.
  L0 runs until `limit-marker`.

- B, held for the whole run and with no task until its first telling, is first told with no task named.
  At the first read that finds that telling, the driver gives B a task of the operator's.
  B's first telling named no task, so that task is a waiting task no telling named: once it has waited past L, B is told once more, naming it.
  The later task runs on B rather than on L because a claim with an unconfirmed pending task refuses a newer one.

No architect is seeded, and B and L are each the one role of a root of their own.
The daemon publishes each telling to the role topic of the root architect of the held role's issue, which no claim holds, and the driver reads it from the notice listener's publishes there (`envoyFront`).
It counts only `refresh-held` tellings: exactly one for L, one for B's hold and one for B's later task, and none on any other topic, so none for W, R, D, H, I, M or the controller.

The driver writes the words it expects of each telling itself and compares the notice's reason with them sentence by sentence, in this order: the held role and its issue with the hold's start, `The limit is 18m0s.`, the class `background`, the last report as the held claim's row holds it at the first read of the telling (its time and kinds), the waiting task (its id, and its phase where it has one; an operator's task has none) or that none waits, that the hold and the work continue, the five acts that end a phase worker's hold, and the last sentence that tells the reader to read the role's state first.
The notice's role is `implementer`, its phase the waiting task's, and its `heldSince` the hold's start the store keeps (`stale_refresh_holds`).
That start lies at or after the moment the driver started the fixed daemon, and no later than the held role's hold line with `trigger=boot`, which the daemon writes after the decision it told.

`limit-child-alive` watches L and L0 until the fixed boot plus L plus a margin: one sweep that finds the hold past L, one more where B's replacement takes the refresh gate's one credit first, and one relaunch (`staleRelaunchWithin`).
The driver pins L0's PID and start ticks before the fixed daemon boots.
If L's generation moves, the driver observes the pinned L0 as it observes child R at R's final wake ([below](#unexpected-generation-at-the-final-wake)), keeps that observation in `limit-child-observations.jsonl`, and writes `limit-interrupted-work.jsonl` before the failure, only where it saw L0 ended with no marker.
That witness is one JSON object with the fields of the interruption witness, `check` being `"limit-child-alive"` and `child` `"L0"` ([`stale-plugin-background-limit-controls.md`](./stale-plugin-background-limit-controls.md#the-limit-witness)).

Every main-run check before the limit case that waits on pass lines (`missing-report`, `sweep-hold`, `w-refresh-once`, `r-refresh-once` and `host-refresh-once`) records when that wait ended in `pass-waits.jsonl`.
A wait that ended at or past the fixed boot plus L voids the run: the holds those checks read could then have stood past L, so a telling of one would not be a fault.
The limit case's own waits, `limit-marker`'s among them, are not held to that bound.

The limit case ends about 2L + 5 minutes after the fixed boot: B's later task is queued about L after it and waits L more, and `limit-marker` takes about three minutes.

### Unexpected generation at the final wake

Before R's wake, the driver pins child R's original PID and start ticks from `/proc/<pid>/stat` while that child runs without its marker.
It never follows a later PID file to a replacement child.
The positive `race-child-alive` check requires a running child, the same generation and a background hold at the wake.
If R's generation moves, the driver leaves the daemon running and observes the original child without creating its flag or invoking teardown.
The observation lasts at most five minutes: `staleRelaunchWithin` is two minutes plus the three-minute `paneReady`.
The driver records its final child observation even if the lifecycle watch has already stopped.

| observation | driver outcome | `m-wake` / `m-final` credit |
| :--- | :--- | :--- |
| Same generation, original child alive, expected background hold | Pass | No failure to credit |
| Generation moved, original child observed ended, marker absent | Persist the interruption witness before the named failure and teardown | Only with the complete witness and every earlier check passing |
| Generation moved, child alive through the observation bound | Named failure, no witness | No control |
| Generation moved, marker exists, even empty | Named failure, no witness | No control |
| Initial identity missing, empty, malformed or unreadable | Failure naming the read, no inferred end | No control |
| Stat read returns ENOENT or ESRCH, state is Z, or start ticks differ from the pinned identity; marker read returns ENOENT | Original child ended without its marker | Only with a generation move and the complete witness |
| Stat read returns EACCES or cannot be parsed (missing parenthesis, short fields or invalid ticks) | Unknown; retry within `staleRelaunchWithin`, never infer death | No control unless a later valid observation establishes interruption |
| Marker read fails other than ENOENT | Unknown; retry within the same bound, no witness from the error | No control unless a later valid observation establishes interruption |
| Witness absent, empty, unreadable, malformed or incomplete | Wrapper refuses credit | No control |
| Another arm's expected first failure | Named failure | Credit only when every earlier check passes, without an interruption witness |

The witness is one JSON object in `interrupted-work.jsonl`, beside `checks.txt`, with the fixed fields and reader rules in [`stale-plugin-background-controls.md`](./stale-plugin-background-controls.md#the-interruption-witness).
Only an observed end of the original child and ENOENT on its marker authorize that row.
Read failures and a generation move alone never do.

### A relaunch at the boot

Before the fixed daemon boots, the driver pins each worker's child (B0, L0, W, R0, D0 and H1) by its PID and start ticks, as it pins child R before R's wake.
`boot-hold` reads B and L beside W, R, D and H because a build before the fix spends the boot's one free credit on the first claim in token order, B, and the first sweep's on L.
A relaunch writes the claim's new generation before the runtime stops its child, so a read that finds the child ended at the old generation reads the claim's row again.
Where `boot-hold` reads one of those claims at a moved generation, the driver observes its pinned child as it observes child R above, keeps that observation in `child-observations.jsonl`, and writes `interrupted-work.jsonl` with `check` `"boot-hold"` and `child` that child's name before the failure, only where it saw the child ended with no marker.
M, which has no child, fails at a moved generation with no observation and no witness.

## The failed-read run

Its fixed side is `HEAD` with [`lib/stale-plugin-fault-activity-read.go.txt`](../lib/stale-plugin-fault-activity-read.go.txt) written into `internal/daemon/`.
The script points the daemon package's one wiring of the machine's activity read, `ClaimActivity: st.ClaimActivity` in `supervise.Deps`, at that file's `faultActivityRead`, whichever of the package's non-test files holds it, and refuses a tree that holds no such wiring or more than one.
That read then fails while the file `LEGION_E2E_ACTIVITY_READ_FAULT_FILE` names exists; the driver names `activity-read-fails` in its run's own directory.
The overlay reads that variable once, at the wiring, so a daemon started without it reads the store as before.
The sweep's own claim read, every store write and the activity route keep the tree's code.

| check | driven by | read back as |
| :--- | :--- | :--- |
| `fault-boot-hold` | worker F's task turn starting child F1 under the old daemon, then the faulted fixed daemon's boot | F's hold line with `trigger=boot` and `hold=background` |
| `read-failed-hold` | the fault file | within two pass lines, F's hold line with `hold=read-failed` and the overlay's error, F not relaunched, child F1 running, and a pass line, which shows the sweep still read the claims |
| `read-failed-marker` | F1's flag | F's settled report recorded, F not relaunched over two pass lines after its turn's end, and every hold line of F since the fault file naming `read-failed` |
| `read-recovered` | the fault file deleted | one relaunch of F bound to F1's marker, and its new process registered at the fixed contract |

## For the control arms

[`stale-plugin-background-controls.sh`](./stale-plugin-background-controls.md#stale-plugin-background-controlssh) and [`stale-plugin-background-limit-controls.sh`](./stale-plugin-background-limit-controls.md#stale-plugin-background-limit-controlssh) make the main run once per arm, each with `--part main`, `--old-commit <baseline> --old-tree <dir>`, `STALE_PLUGIN_BACKGROUND_DRIVER`, and one of two flags for its fixed side.
`--control-patch` and `--fixed-tree` each need `--part main`, and the script refuses either without it with exit 2.
`--control-patch <file.patch>` builds the fixed side from a `git archive` of `HEAD` with that patch applied by `git apply`: a unified diff of the repository, in `git diff`'s form, of files under `packages/daemon/` alone, renaming and copying none.
A patch that breaks that rule is refused with exit 2, naming why ([`lib/stale-plugin-control-patch.sh`](./lib/stale-plugin-control-patch.md#libstale-plugin-control-patchsh)), since the fixed side's plugins are packed from the checkout and a hunk anywhere else would never reach the run; so is a patch that does not apply cleanly to that tree, naming the patch and git's words.
The patch is applied to the archive's files with `GIT_CEILING_DIRECTORIES` at the tree's parent, so git finds no repository above the tree, where `git apply` would skip every path outside the directory it runs in and still succeed.
`--fixed-tree <dir>` builds and packs a prepared tree as the fixed side, with `HEAD`'s stamp, which numbers `HEAD`'s contract entries, so the tree must hold those entries.
`--old-tree <dir>` names a tree of `--old-commit`'s commit, which it needs, built and packed as the old side in the same way, so a caller that makes several runs builds that tree once and each run finds Go's build cache and `node_modules` there.
The build writes into such a tree: `out/`, `assets/`, the narrowed `.github/go-release-targets.json` and, where the tree has none, `node_modules`.

## What stands in, and the evidence

The broker is a native `nats-server`, Dispatch is the daemon package's board for the daemon's own calls, and a pane's own Dispatch call is answered 404 and logged.
A side whose build refuses a daemon on the shared Dispatch bearer boots on `dispatch_token_broker`, from a `legion-broker.yaml` that is the run's `legion.yaml` with that one line added, and trades its Dispatch token at the daemon package's scratch broker, whose answers to the daemon's `whoami` and controller publication the board gives.
The driver reads that refusal in the side's `legion`, and in the `legiond` beside it where there is one, since a tree that has `legiond` holds its boot checks there.
A side whose build predates that refusal boots on the panes' bearer, `dispatch_token_file`, since such a build may not take the broker under tmux.
Envoy's listener is one server, routed by path (`envoyFront`): a publish and a role read reach the package's `noticeListener`, a role set is recorded there as that role's holder, and every other call reaches the stand-in that answers a registration with the session's own consumer subject.
GitHub is the loopback HTTPS stand-in `delivery_rank_base_live_test.go` gives an external `legion start`, over a bare `acme/widgets` holding `main` and each issue's branch, and the two Apps' tokens are placeholders.
The daemons, their tmux runtime, the panes, the plugins and their clients, the store and the children are real.

`STALE_PLUGIN_BACKGROUND_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps `stale-plugin-background.log`, `bindings.txt`, each build's log and one subdirectory per run, which the run empties first.
The run empties its subdirectory first so that no file of an earlier run, a child's marker above all, answers for this one.
`stale-plugin-background.log` holds all the script prints once its arguments and `LEGION_OMP_PATH` pass, appended, so a reused evidence directory keeps earlier runs' output too.
The script removes the run's own directory when it exits, whatever the outcome, so of the directories it makes only this evidence directory stays; the history it fetched stays in the checkout's Git, and what the build writes stays in a tree that `--old-tree` or `--fixed-tree` names.
Each run's subdirectory keeps its transcript, `proof.log`, `checks.txt`, `bindings.txt`, `old-daemon.log` and `fixed-daemon.log`, `daemon-lines.jsonl` (each hold, pass, wake and relaunch line), `lifecycle.jsonl` (each 200 ms read, from a child's flag until the replacement it binds is seen), `rows.jsonl` (each row a check read that differs from that claim's last one), `markers/` (each child's pid file, flag and marker), `host-requests.jsonl` and `host.log`, and `dispatch-pane-requests.log`.
`checks.txt` holds the run's `check <name>:` lines, and `old-daemon.log` and `fixed-daemon.log` are the two daemons' JSON logs.
`host-requests.jsonl` is the host's request log, which holds no secret and no body, `host.log` is the host's stderr, and `dispatch-pane-requests.log` holds the Dispatch calls the panes made.
For an unexpected generation at R's final wake, or of a claim with a child at the boot, `child-observations.jsonl` keeps the explicit final observation of the pinned child, including read errors.
`interrupted-work.jsonl` exists only when that observation proves the original child ended without its marker, and is written before the named failure starts teardown.
The main run's limit case adds `tellings.jsonl` (each `refresh-held` notice the listener took, with its topic and when the driver first read it), `pass-waits.jsonl` (when each wait on pass lines before the limit case ended, beside the fixed boot plus the limit), and, where L's generation moves in `limit-child-alive`, `limit-child-observations.jsonl` and, only for an observed end of L0 with no marker, `limit-interrupted-work.jsonl`.
Before it ends the panes, the driver adds what a reader of a failure needs: `model-requests.jsonl` (every request each model stand-in took, with its last message's text), `model-rules.jsonl` (each scripted answer and whether a request took it), `sessions/` (every Oh My Pi session file of the run) and `panes/` (each tmux pane's screen).
