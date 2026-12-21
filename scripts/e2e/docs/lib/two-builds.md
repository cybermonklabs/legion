# lib/two-builds.sh

The harness the five live two-builds proofs share: `dispatch-two-builds.sh`, `dispatch-search-two-builds.sh`, `dispatch-historical-search-two-builds.sh`, [`dispatch-references-two-builds.sh`](../dispatch-references-two-builds.md) and `dispatch-cosine-retirement-two-releases.sh`, each of which runs the `envoy-dispatch` binary of an older commit beside this checkout's against one PostgreSQL, the way a rolling release serves both at once.
Everything the proofs do before their own cases is here, so a fix to the loopback guard or to the schema reset lands in one place: the `--base-commit` argument, the sweep of what a pane exports, the teardown, the HTTP call, the prerequisites, the build of both binaries, the reset of the database's `public` schema, the fake Envoy and the start of a server.
`dispatch-historical-search-two-builds.sh` and `dispatch-cosine-retirement-two-releases.sh` ask the shared build to stamp each binary with its commit, since they read each build's commit back from `/healthz` and from its registry row; the other three proofs build both binaries unstamped, as they always have.
The retirement proof also builds a third binary, the reader release between its base and its head, stamped the same way, starts it through `start_server` too, and stops it, with its maintenance session, through `cleanup_hook` before the harness stops the rest.
Each proof keeps its own header, its own ports, its own seed and its own cases.

```sh
. "$root/scripts/e2e/lib/two-builds.sh"     # sourced, never run
```

It sources [`lib/rig.sh`](./rig.md#librigsh) and [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh) itself, so a proof sources this file alone and gets all three.
Before it does, the caller sets what `lib/rig.sh` asks of it — `root`, `evidence` (empty; `two_builds_build` sets it to the work directory) and `timeout_hook` — defines `note` and `fail`, keeps `check` and `started`, which `cleanup` reads, and sets its three ports.
A proof that starts processes of its own beyond the base, the head and the fake Envoy names a function in `cleanup_hook`, empty by default, which `cleanup` runs first, before it stops those three.
The proof's last statement is `run_end`, after its last check: `cleanup` prints PASS only for a run that reached it, so a `HUP`, which no trap of the harness catches, reads FAIL.

Each item below names a function, then what it does.

- `two_builds_setup LABEL ARGUMENT…`

  reads the run's `--base-commit` and its `DATABASE_URL`, drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, and arms the teardown.
  LABEL is the run's name in `cleanup`'s last line (`dispatch two builds e2e: PASS in Ns`), which is the one thing the proofs' teardowns differ in

- `two_builds_prerequisites REFUSAL [CHECK…]`

  makes every check the proofs share, in the order they make them: the required `DATABASE_URL`, the caller's own `--base-commit` refusal REFUSAL, the URL scheme, the tool list, the loopback guard ([`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn`, which is why `python3` is in that list and why the guard runs after it), the `--base-commit` resolution into `base_sha`, the three ports and the `vector` extension.
  CHECK, when given, is the proof's own prerequisite, run after the shared ones and before the two notes, so what it notes lands where it did

- `two_builds_build NAME [HEAD_SOURCE]`, `two_builds_reset_database`, `two_builds_fake_envoy`

  make the work directory under `TMPDIR` named for the proof NAME and build both binaries into it, empty the database's `public` schema with [`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` so the base build migrates it from nothing and this build migrates it forward, and start the harness's fake Envoy listener.
  With HEAD_SOURCE the build stamps each binary with the commit it is built from (`-ldflags "-X main.buildCommit=<sha>"`): the base with `base_sha`, and the head with HEAD_SOURCE, built from this checkout (which the caller has checked is that commit and clean), or from the base tree again where HEAD_SOURCE is `base_sha`.
  Without it neither binary is stamped, so the registry names both processes one build, `commit unstamped` (`processes.Process.Build`)

- `two_builds_identity`

  sets `agent_token`, `signin_key`, `base_url` and `head_url`: one agent token good against either build, and one sign-in key, since a process with a key of its own is refused registration by the one already live

- `start_server NAME BINARY PORT [VAR=VALUE…]`

  starts one build through [`lib/rig.sh`](./rig.md#librigsh)'s `start_with_settings`, with the run's own settings as its environment and nothing else of the caller's, so the database password and the agent token are in no process's arguments, taking any extra variable the proof needs — which is how only the search proof passes `DISPATCH_DEV_EMBEDDER=1`.
  Each build presents `packages/dispatch/e2e/fake-listener-account-token` as its identity at the fake listener, which checks no bearer, as `packages/dispatch/e2e/run-server.sh` does, since a Dispatch with no identity refuses every send before it calls the listener

- `call METHOD PATH [BODY]`, `json_field FIELD`, `cleanup RC`

  the HTTP call as an agent bearer against `target_url`, waiting `call_seconds` (20 here; a proof whose reads take longer sets its own), one string member of a JSON object on stdin, and the teardown the three traps run, which prints the last line through `run_verdict`

- `sign_in LOGIN`, `call_person METHOD PATH [BODY]`

  signs the person LOGIN, an email, in at the dev sign-in route of the build on `target_url` (`GET /auth/_dev/signin`, which `start_server`'s `DISPATCH_DEV_SIGNIN=1` mounts), which records them in `people` as a real sign-in does, and keeps their session cookie in the work directory;
  then `call` as that person, with the cookie and the build's own origin as `Origin`, which every cookie write needs, and no bearer, so Dispatch takes the write as the person's and the body names no actor.
  Every project names a person (its `default_assignee`), and the agent bearer acts for nobody, so each proof's seed creates its projects through these:
  `dispatch-two-builds.sh` creates CORE on the base build as the person, whose `project.created` event is what this build's migration fills CORE's default assignee from, since nobody holds its issues, and `dispatch-search-two-builds.sh` and `dispatch-historical-search-two-builds.sh` sign their person in and name them as `default_assignee` in the agent's create of SRCH and ALFA, or of HIST

Running the proofs at once takes a database each: each resets its own `DATABASE_URL`'s `public` schema, so one database given to two of them leaves each build migrating a schema the other emptied.
Their ports differ, so nothing else collides.
