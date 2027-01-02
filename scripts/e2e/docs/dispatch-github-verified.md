# dispatch-github-verified.sh

- `dispatch-github-verified.sh`

  repeats five before-merge checks against local builds of the two commits production serves, Dispatch's and the GitHub webhook listener's:
  `c-snippet`, `c-github-account`, `c-snippet-events` and `c-snippet-lifetimes` (GitHub line snippets, the GitHub account link and the snippet cache) and `c-sublist-editor` (a sublist kept under its item in the Proof editor).
  An after-merge check runs it from a checkout of the `main` commit that merged it, with the serving commits as its inputs.
  It builds each commit as CI builds it, starts a PostgreSQL and a file store of the run's own, runs each check's Go tests and each check's specs alone in Chromium, and exits 0 only when every step met its wanted exit and the driver itself is at a merged commit of `main`

```sh
bash scripts/e2e/dispatch-github-verified.sh --dispatch-commit <commit> --listener-commit <commit>
# → a table of every step, then "dispatch github verified e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Run the proof in a browser environment pinned by digest.
It needs Node, PostgreSQL 18 in `/usr/lib/postgresql/18/bin`, Playwright's Chromium under `PLAYWRIGHT_BROWSERS_PATH`, `weed`, `jq` and `wget`.
Run it from a clone of this repository whose `origin` is `https://github.com/cybermonklabs/legion`, at a commit of `main` that holds the driver; a clone made with `--filter=blob:none` is enough.

Needs:

- a user other than root, such as the image's `pwuser` (uid 1001), which CI's container jobs run as:
  `initdb` refuses root, and the run and the browser harness both run it

- `go` on `PATH`, a binary and not a shim that reads the caller's `HOME`; the version `packages/envoy/go.mod` names at the Dispatch commit, or a `go` whose `GOTOOLCHAIN` fetches it

- `bun` on `PATH`, a binary too, at the version `.bun-version` pins at the Dispatch commit: the `toolchain` step fails on any other

- `node` on `PATH`, which runs Playwright's CLI; the image's own Node does

- the network to GitHub and to the Go and npm registries

- ports 15092 to 15099 of `127.0.0.1` free, which the file store binds (S3 and its gRPC port, then the master's, the filer's and the volume server's), and the Go tests' PostgreSQL port.
  Neither PostgreSQL nor `weed server` can serve on a socket the run holds or report a port 0 bind, so these ports are fixed, belong to this proof alone, and must lie below the machine's ephemeral port range ([`lib/port-range.sh`](lib/port-range.md)): a gVisor pod's range is 16000–65535, and a port inside it can be held by a client socket of the run itself.

- 8 CPUs, 24 GiB of memory, 45 GiB of disk under `TMPDIR` and a 2 GiB `/dev/shm` (or `--ipc=host`, as CI's container jobs run).
  CI makes these builds and runs its browser suite on GitHub-hosted `ubuntu-24.04` runners of 4 CPUs and 16 GB, split over several jobs.
  Bound the run at an hour.
  A step still running after 30 minutes gets a TERM and fails with exit 124; the run waits up to 2 minutes until no process of that step runs, KILLs what still does, which leaves a browser harness's detached stacks running, and goes on to its next step ([How it fails](#how-it-fails)).
  A run of this driver at a commit carrying the change, in a container limited to 8 CPUs and 24 GiB, took 532 s, about 9 minutes.
  Keep `TMPDIR` short: the browser harness puts each stack's PostgreSQL socket under it

Each item below names an input and its default, then what it means.

- `--dispatch-commit` — required

  the commit production's Dispatch serves, by its 40 lowercase hex characters.
  The run builds Dispatch, its dashboard and the harness's binaries from it, and runs every Go test and spec at it.

- `--listener-commit` — required

  the commit production's GitHub webhook listener serves, by its 40 lowercase hex characters.
  It may be the Dispatch commit.
  The run builds only the listener from it, which the cache profile runs.

- `DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR` — a fresh directory under `TMPDIR`

  where the run keeps its evidence, printed at its start and kept whatever the run did:
  `provenance.txt` (the merged-commit rule's reads), `logs/<step>.log` (each step's whole output, and `postgres-server.log`), `playwright/<name>.listed` (the row count the spec's list step writes and its run step reads), `playwright/<name>.json` and `playwright/<name>/` (the JSON report and the traces of the spec `ui`, `account`, `cache`, `places` or `sublist` runs), `file-store/weed.log`, `steps.tsv` (a row a step: its name, its checks, its exit, the exit it wanted, its seconds and its reason) and `summary.md`.
  A directory given here must be empty, so the summary is the run's alone.

- `DISPATCH_GITHUB_VERIFIED_PG_PORT` — `15091`

  the loopback port of the PostgreSQL the Go tests run on, refused when something already answers on it, when it is one of the file store's ports, or when it lies inside the machine's ephemeral port range.

## What it builds

The run fetches each commit from `origin` into the repository it runs from (`git fetch origin <commit>`) and checks it out in a worktree of its own under `TMPDIR`, so the checkout's own files are never touched.
At the Dispatch commit it builds what CI's browser jobs run:

- `bun install --frozen-lockfile --ignore-scripts` at the root, as CI's browser jobs install

- the contracts, `bun run build:dispatch` in `packages/contracts`

- the dashboard, `DISPATCH_TEST_HOOKS=1 bun --bun run build:web` in `packages/dispatch` (the test build, `build:web:test` spelled out, since the Dispatch commit may predate that script, on Bun whatever that commit's script says), the build CI makes as `//packages/dispatch:web_dist`, into the `web/dist` the harness serves

- the verified profile's binaries into `packages/envoy/out/dispatch-verified-github`, each with cgo off by a `CGO_ENABLED=0` line with `-ldflags='-s -w'`, as `//packages/envoy:dispatch_e2e_binaries` and `//packages/envoy:dispatch_e2e_verified_github_binaries` build them:
  `dispatch` with `go build -tags testhooks`, the test server, as `//packages/envoy/cmd/dispatchd:dispatch_test_plain` is built; `dev-oidc-issuer` and `natsd` with `go build`, untagged as Bazel builds them, and `cipher-fake` the same way where the commit holds `cmd/cipher-fake`; `dispatch-iap-e2e`, the test-only signed-IAP server, with `go test -c -tags testhooks ./cmd/dispatchd`; and `fixturebuckets` where the commit holds `internal/testnats/cmd/fixturebuckets`.
  A commit without it predates `e2e/run-github-listener.sh`'s provisioning of the stack's bus, and the run builds none there.
  Where the commit holds `scripts/nats-server-stamp.sh`, `natsd`, `fixturebuckets` and `dispatch-iap-e2e` also take the flags it prints, in the same `-ldflags`; so does the ordinary profile's `natsd`.

- the ordinary profile's binaries, with cgo off as `//packages/envoy:dispatch_e2e_binaries` builds them, each by a `CGO_ENABLED=0 go build -ldflags='-s -w'` line (`dispatch` with `-tags testhooks`; `dev-oidc-issuer`, `requestseed` and `natsd` untagged, and `cipher-fake` where the commit holds `cmd/cipher-fake`; `cipherd` as `broker`), into `packages/envoy/out/dispatch-e2e-broker`, the one directory a commit's `e2e/run-broker.sh` may serve its broker from

- the connection limit of each browser stack's PostgreSQL, `go run ./internal/dispatch/store/cmd/connections`, the number `packages/dispatch/e2e/tools/dispatch-browser-built-inputs.sh` reads from the `connections` program of `//packages/envoy:dispatch_e2e_binaries`, which the specs get as `DISPATCH_E2E_PG_CONNECTIONS`

At the listener commit it builds `packages/envoy/cmd/listener`, the cache profile's `DISPATCH_E2E_LISTENER_BIN`, with cgo off as `//packages/envoy:dispatch_e2e_verified_github_binaries` builds it, so the snippet cache's rows run against the listener code production serves even where the two commits differ.
Where the Dispatch commit's `e2e/run-github-listener.sh` provisions the operator-managed buckets, the `fixturebuckets` it runs goes beside that listener.
It is the listener commit's own where that commit holds `internal/testnats/cmd/fixturebuckets`, else a copy of the Dispatch commit's from the verified binaries, which the step's log names; the step fails, naming why, where neither exists.
Where that script provisions nothing, the step places no `fixturebuckets`.
The Go builds, `verified-binaries`, `listener` and `static-binaries`, print the SHA-256 of each binary they made.
At a Dispatch commit older than the move to `cmd/dispatchd`, each build and test of the server takes the server's directory before the move in its place.

## Everything the run takes is its own

The run reaches no production database, bus, listener or secret, and uses no credential:

- the worktrees, the builds, the Go tests' PostgreSQL and the file store's data are under a work directory of the run's own in `TMPDIR`, which the teardown removes with the worktrees, whatever the run did

- the Go tests run on a PostgreSQL 18 the run starts with the image's `initdb` in its work directory, on `127.0.0.1` at `DISPATCH_GITHUB_VERIFIED_PG_PORT`, as `DISPATCH_TEST_DATABASE_URL`.
  Its unix socket is in a short directory of its own under `/tmp` (`mktemp -d /tmp/dgv-pg.XXXXXXXX`, made with `umask 077`), which the teardown removes with the work directory: a unix socket's path holds at most 107 bytes, and a long `TMPDIR` puts the work directory past it.
  Its settings are the words after `postgres` in what `.github/scripts/postgres-service-settings.sh --command` prints at the Dispatch commit, the file every CI PostgreSQL service's command line is held to; at `main` 8d2eb382 it prints `postgres -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1030 -c max_prepared_transactions=10`.
  At a commit without that file the run uses those five settings, and its `postgres` step's log says so.
  The image holds no `en_US.utf8` locale, which production's database uses.
  So the run compiles that locale with `localedef` into its work directory, names it to the server with `LOCPATH` beside the image's own `C.utf8`, and creates and drops a database in it before any test runs

- each browser spec's stacks are the harness's own: their PostgreSQL from `DISPATCH_E2E_PG_BIN` (`/usr/lib/postgresql/18/bin`), their NATS bus, their fake GitHub and their issuer, all on loopback ports the harness picks.
  The harness puts its PostgreSQL sockets under `TMPDIR` and refuses a socket path past 107 bytes ("run it with a shorter TMPDIR", `packages/dispatch/e2e/harness-postgres.ts`), so each browser step runs it with `TMPDIR` a fresh directory under one the run makes in `/tmp` (`mktemp -d /tmp/dgv-pw.XXXXXXXX`, made with `umask 077`), which the teardown removes.
  Every browser step runs the harness with one stack, and a one-stack harness removes its whole run directory when it stops its stack, its `postgres.log` files included, whether the run passed or failed (`clearRunDir` in `packages/dispatch/e2e/harness-pool.ts`), so the step's directory holds no log once the harness has stopped.
  A step the run KILLs ([How it fails](#how-it-fails)) leaves its run directory, PostgreSQL's log included, until the teardown removes it: the TERM before the KILL ends the step's shell, so its `pw_run` never reaches its own removal.
  A failed step's kept evidence is its step log (`logs/<step>.log`: the output of every server but PostgreSQL, which writes only to its `postgres.log`; the failure; and any line the harness printed when it refused to start), its Playwright JSON report (`playwright/<step>.json`), and the error context, screenshot and trace under `playwright/<step>/`

- the file store is `weed server` with the `shard` job's command on this run's ports (`-s3.port=15092` and the other seven flags) and the filer's own collection (`-filer.collection=dispatch-e2e-objects`), waited for with the driver's own `packages/dispatch/e2e/tools/dispatch-browser-wait-for-store.sh`, called as `dispatch-browser-shard-suite.sh` calls it: under `bash`, the store's pid and its collections (the filer's own, then the bucket) as its arguments, the driver's checkout as `GITHUB_WORKSPACE`, the endpoint and bucket, and the master and filer ports as `SEAWEED_*_PORT`.
  Its ports, its start and its readiness are [`lib/github-verified-store.sh`](lib/github-verified-store.md), which the driver sources

- every step runs in the run's own environment: every variable the shell inherited is dropped but `PATH`, the locale (`LANG`, `LANGUAGE` and `LC_*`), `TMPDIR`, `TZ`, `TERM`, the shell's own `USER`, `LOGNAME`, `SHELL`, `HOSTNAME`, `PWD`, `OLDPWD` and `SHLVL`, `GOROOT`, `GOTOOLCHAIN`, the Go module proxy settings (`GOPROXY`, `GOSUMDB`, `GONOSUMDB`, `GOPRIVATE`, `GONOPROXY` and `GOINSECURE`), the HTTP proxies (`http_proxy`, `https_proxy` and `no_proxy`, in either case) and `SSL_CERT_FILE` and `SSL_CERT_DIR`, and `HOME` is a directory of the run's own.
  The Go build and module caches, Bun's package cache and Playwright's browsers are the caller's, named by path, so no step reads a configuration file or a credential under the caller's `HOME` (an `.npmrc`, a `.netrc`, a `.config`).
  Only `git`, on the checkout the run starts from, keeps the caller's `HOME`, for its own configuration of that checkout, and it never prompts for a credential

- the driver's own variables reach no process a step starts.
  Its step functions read the ones they need from their own shell's environment, each named `dgv_*`, a prefix no script under `packages/dispatch/e2e` or `packages/envoy` uses, and each step's shell stops exporting them and the driver's functions before it runs its command.
  So Playwright, the harness and each script the harness starts inherit none of them: such a script, as `e2e/run-github-listener.sh` does, may assign a name of its own and then unset every exported variable, and a driver variable of the same name would have left the script's own exported, to be unset with the rest

## What each check runs

The checks' words name their specs and the profiles they run under, and no Go test.
The Go steps run the supporting Go tests that these checks' before-merge results ran at the change's head, each in `packages/envoy` with the selection that result ran.
`go-store` differs in the tests of the check rows: it runs `TestTheCheckRowsAgreeWithTheirGoCode`, or, on a serving commit from before that name, `TestEveryPredicateCheckAgreesWithItsGoCode` alone.
A Go step fails unless `go test` exits 0 and prints at least one top-level `--- PASS` line and no `--- FAIL` line, since `go test` exits 0 for a `-run` that matches nothing.
It also fails when a package it names ran no test, printed with `[no tests to run]` or `[no test files]`, or was not built or set up, printed as `FAIL <package> [build failed]` or `[setup failed]`, as a package whose directory does not exist is.
A skipped Go test is printed and allowed, since a package run whole holds the opt-in tests that skip without their own setting.

Every spec runs alone, from `packages/dispatch`, as `node <cli> test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0`, first with `--list` and then run with the `list` and `json` reporters and `--output`, through one function, so the list and the run select the same rows.
`<cli>` is the `@playwright/test/cli` that `node -p 'require.resolve("@playwright/test/cli")'` finds there after the install step; where it finds none, the step fails and says so.
The CLI runs under `node` and not `bunx`, which forwards each TERM it gets to its child: one TERM to the step would reach the runner more than once, and the harness takes a second SIGTERM during its stop as stop now ([How it fails](#how-it-fails)).
The list's step fails when the list selects no row.
The run's step fails unless Playwright exits 0 and its report counts as many expected rows as the list did, with no unexpected, flaky or skipped row.
Each spec runs under its check's profile:

- verified, the two-process OIDC profile: `DISPATCH_E2E_PROCESSES=2`, `DISPATCH_E2E_SIGNIN=oidc` and the verified binaries as `DISPATCH_E2E_SERVER_BIN`, `DISPATCH_E2E_IAP_SERVER_BIN`, `DISPATCH_E2E_ISSUER_BIN` and `DISPATCH_E2E_BROKER_BIN_DIR` (for `natsd`), with the listener as `DISPATCH_E2E_LISTENER_BIN`

- cache, the verified profile with `DISPATCH_E2E_GITHUB_EVENTS=1`, under which the harness gives both Dispatch processes the stack's own JetStream and starts the listener on it

- ordinary, the `shard` job's profile: the static `dispatch` and `dev-oidc-issuer`, `DISPATCH_E2E_BROKER_BIN_DIR` naming `packages/envoy/out/dispatch-e2e-broker`, and the file store as `DISPATCH_E2E_FILE_STORE_ENDPOINT` (`http://127.0.0.1:15092`) and `DISPATCH_E2E_FILE_STORE_BUCKET` (`dispatch-e2e-files`)

Every browser spec also gets `DISPATCH_E2E_PG_BIN` and `DISPATCH_E2E_PG_CONNECTIONS`.
Each `go test` below also takes the flags that the commit's `scripts/nats-server-stamp.sh` prints, where the commit holds it.
The steps, by check:

- `c-snippet`

  `go-store`, `go test -tags testhooks -count=1 -v -timeout 300s -run 'GitHub|Refresh|Link|Migration|^TestTheCheckRowsAgreeWithTheirGoCode$|^TestEveryPredicateCheckAgreesWithItsGoCode$' ./internal/dispatch/store/ ./internal/dispatch/store/integration/` (a serving commit without `store/integration` gets `./internal/dispatch/store/` alone);
  `go-github`, `go test -tags testhooks -count=1 -v ./internal/dispatch/githubapp/ ./internal/dispatch/github/`, both packages whole;
  `go-api-github`, `go test -tags testhooks -count=1 -v -run GitHub ./internal/dispatch/api/tests/checks/ ./internal/dispatch/api/tests/delivery/ ./internal/dispatch/api/tests/github/ ./internal/dispatch/api/tests/issues/ ./internal/dispatch/api/tests/closes/ ./internal/dispatch/api/tests/issuestate/ ./internal/dispatch/api/tests/legion/ ./internal/dispatch/api/tests/workflow/ ./internal/dispatch/api/tests/rest/ ./internal/dispatch/api/tests/requests/ ./internal/dispatch/api/tests/routes/`;
  `go-api-read-class`, `go test -tags testhooks -count=1 -v -run 'EveryRead|ReadClass' ./internal/dispatch/api/tests/asks/ ./internal/dispatch/api/tests/checks/ ./internal/dispatch/api/tests/conversations/ ./internal/dispatch/api/tests/artifacts/ ./internal/dispatch/api/tests/issuelists/ ./internal/dispatch/api/tests/issues/ ./internal/dispatch/api/tests/projects/ ./internal/dispatch/api/tests/rest/ ./internal/dispatch/api/tests/requests/ ./internal/dispatch/api/tests/routes/`;
  `ui-list` and `ui`, `e2e/github-line-snippets.e2e.ts` under the verified profile;
  `cache-list` and `cache`, `e2e/github-snippet-cache.multiprocess.e2e.ts` under the cache profile;
  `places-list` and `places`, `e2e/github-snippet-places.e2e.ts` under the ordinary profile

- `c-github-account`

  `go-store` and `go-github`, as above;
  `go-githuboauth`, `go test -tags testhooks -count=1 -v ./internal/dispatch/githuboauth/`;
  `go-routes`, `go test -tags testhooks -count=1 -v -run 'GitHubLink|BrowserPrincipal' ./internal/dispatch/routes/`;
  `go-cmd-dispatch`, `go test -tags testhooks -count=1 -v -run 'Settings|README|GitHub' -skip '^TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository$' ./cmd/dispatchd/`, which skips the one test it matches that needs ClickHouse, since the driver starts none (a Dispatch commit older than the move gets the server's directory before the move);
  `account-list` and `account`, `e2e/github-account-link.multiprocess.e2e.ts` under the verified profile, whose identity rows also run against the signed-IAP pair `DISPATCH_E2E_IAP_SERVER_BIN` names

- `c-snippet-events`

  `cache-list` and `cache`, the snippet cache's spec under the cache profile, whose repository-invalidation rows send signed webhooks through the listener built from the listener commit

- `c-snippet-lifetimes`

  `go-github`, as above, with its exact-boundary deadline tests;
  `cache-list` and `cache`, whose lifetime rows run under both API versions

- `c-sublist-editor`

  `sublist-list` and `sublist`, `e2e/sublist-kept.e2e.ts` under the ordinary profile

Before them the steps `fetch`, `dispatch-tree`, `listener-tree` (when the listener commit is another commit), `toolchain`, `install`, `contracts`, `dashboard`, `verified-binaries`, `listener`, `static-binaries`, `connections`, `postgres`, `file-store`, `file-store-ready` and `chromium` (a launch of Playwright's Chromium) make what the checks run on.
A step that fails does not keep the next one from running, except `fetch` and `dispatch-tree`, the Dispatch commit's worktree, which every later step needs: when one of them fails, the run reports and ends there.
`listener-tree` does not end the run: only the `listener` build needs it, and the steps that run the listener fail on their own without it.

The run ends with a table of every step and a line for each check, both kept as `summary.md`.
The table gives each step's name, the checks it serves, its exit, the exit it wanted, which is 0 for every step, and its seconds.
A check's line counts the steps whose checks name it:

```text
<check>: PASS, all <n> of its steps met their wanted exit
<check>: FAIL, <k> of its <n> steps missed: <step> (exit <e>): <reason>; <step> (exit <e>): <reason>
```

A step's reason is the last line its own judge printed, else its log's last non-empty line, else `its log holds no line`.
The judges' lines are a Go step's one line, its counts (`go tests: top level <n> passed, ...`) followed, where there are any, by `not built or set up: <packages>`, `no test ran in <packages>` and `skipped: <tests>`; a list's `the list selects no row of <spec> under the <profile> profile` or `listed <n> rows`; a run's `rows: <n> expected, <n> unexpected, <n> flaky, <n> skipped; <n> listed`, `Playwright wrote no JSON report to <file>` or `could not make the browser harness's TMPDIR under <directory>`; a list's or a run's `node finds no @playwright/test/cli from packages/dispatch, which the install step installs`; and the line `toolchain`, a worktree's step, `connections` or `postgres` prints for the check of its own that failed.
A Go step's line names what fails it before its skipped tests, since a reason is cut at 400 characters and a skipped test fails nothing.
A step that printed no judge line, such as a build, or one whose command failed before its judge ran, gives its log's last non-empty line, as a rule the failed command's own error.
So a run shows, check by check, what passed, what failed and why, even when the merged-commit rule makes its exit 3.

## The merged-commit rule

A driver that exists only in someone's evidence cannot pass.
Before anything is built, the run prints the driver's own commit, the checkout's `HEAD`, and each fact this rule reads, kept as `provenance.txt`.
The driver is at a merged commit of `main` when all four hold:

- `origin` is `https://github.com/cybermonklabs/legion` (with or without `.git`), so its `main` is this repository's; the run does not print the URL, which can carry a token

- `git fetch origin +refs/heads/main:refs/remotes/origin/main` succeeds

- `HEAD` is an ancestor of `origin/main`

- the running file is `HEAD`'s `scripts/e2e/dispatch-github-verified.sh`, and the `scripts/e2e/lib/run-verdict.sh` it sources is `HEAD`'s, each compared by its blob

A run whose driver is not at a merged commit of `main` (an unmerged branch, a local edit, a copy from elsewhere) still makes every step and prints its table.
It then prints `this run is no evidence: the driver is not at a merged commit of main (<reason>)` and exits 3, whatever its steps did.

## How it fails

- exit 0: every step met its wanted exit and the driver is at a merged commit of `main`; the last line is `dispatch github verified e2e: PASS in <n>s (evidence: <dir>)`

- exit 1: the driver is at a merged commit of `main` and a step missed its wanted exit, or the run stopped before its end; the table names each step, and its log under `logs/` holds the whole output

- exit 2: the run refused to start, before it fetched or built anything: an argument that is not a 40-hex commit, a tool the run needs not on `PATH` (`git`, `go`, `bun`, `node`, `curl`, `wget`, `weed`, `jq`, `timeout`, `localedef` or `sha256sum`), `go` or `bun` that does not run without the caller's `HOME`, no PostgreSQL 18 in `/usr/lib/postgresql/18/bin`, root, a `DISPATCH_GITHUB_VERIFIED_PG_PORT` that is not a port or is one of the file store's, a port it binds that lies inside the machine's ephemeral port range, a port something already answers on, a directory that is no clone with an `origin`, or an evidence directory that cannot be made or holds files

- exit 3: the driver is not at a merged commit of `main`, so the run is no evidence, whatever its steps did

A run that an INT, a TERM or a HUP ends (a Ctrl-C at its terminal, a `kill`, a closed terminal) exits 130, 143 or 129, and its last line says FAIL.
A driver started in the background of a shell without job control, such as a script's `&`, inherits INT and QUIT ignored, and bash can neither trap nor restore a signal it starts with ignored: such a run never sees an INT, so stop it with a TERM, or start it with INT restored to its default action.
Each step runs under `timeout`, which leads a process group of its own that a Ctrl-C at the run's terminal never reaches, so the run starts each step in the background and waits for it, and the trap of those three signals runs at once.
The trap sends one TERM to the running step's `timeout` alone, which passes it to its child, the step's shell, and then to its process group: the step's shell gets two TERMs, and every other process of the step, Playwright's runner among them, gets one.
That is why the runner must never be `timeout`'s direct child: the step's shell runs it from a function of the driver, so the shell stands between them.
On that TERM the runner stops its stacks, as the browser harness does on its first TERM; a second TERM during that stop would end it at once and leave the stacks, whose processes it starts detached in sessions of their own, running.
`timeout` waits only for the step's shell, which the TERM ends at once, so the trap then prints on its error output that it waits, with the step's log and the bound, and waits up to 120 seconds until no process of the step's group runs: longer than the harness's own stop, which its 15-second grace for a start in flight, its supervisor's KILL 10 seconds after its TERM and `pg_ctl stop` bound.
What still runs after those 120 seconds gets a KILL, and the run says so on its error output: a harness KILLed that way leaves its detached stacks running.
So the run goes on to no later step, and nothing of the step but such stacks still writes in the work directory.
Then that trap, as the `EXIT` trap of a run that ends otherwise, stops the file store and the Go tests' PostgreSQL, removes the worktrees and the work directory, then prunes the worktrees' entries from the repository, and prints the last line through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh), so a run that did not reach its end never reads as a pass.
While that teardown runs, the driver ignores every INT, TERM or HUP, and prints a line on its error output for each: that the teardown is running, and how long it can take.
A second Ctrl-C during the wait above would otherwise end the driver before it stopped the file store and PostgreSQL, so the next run would find their ports taken and refuse to start, and the run would print no last line.
The commands that stop the file store and PostgreSQL and remove the worktrees and the work directory ignore those three signals too.
A Ctrl-C at the terminal reaches the driver's whole process group, and bash starts each command with the default action for a signal the driver traps, while a signal the driver ignores stays ignored: a second Ctrl-C would otherwise end the removal and leave the work directory, or end the read of the file store's process ID and leave the file store on its ports.
So the driver runs those commands in a subshell that ignores the three signals, which every command it starts inherits, and runs that subshell in the background and waits for it, so its line for each signal still prints at once.
When the work directory is still there after its removal, the run says so on its error output, with its path.
A KILL to the driver is the way to stop it at once; it can leave the step's processes, the file store and PostgreSQL running and the work directory in place.

A step still running after 30 minutes gets the same TERM from its `timeout` itself: the step's shell gets two and every other process of its group one, and `timeout` exits 124 as soon as the shell has ended, which is at once, while the rest of the group may still be stopping.
The run then waits for that group as the trap does, up to 120 seconds, and KILLs what still runs, with a line on its error output when it starts to wait and when it KILLs, and records the step's exit as 124.
Only then does it start the next step, or tear down after the last one, so no process of an expired step still runs beside the next step or in the work directory the teardown removes, unless the step needed that KILL.
A harness KILLed that way leaves its stacks, which it starts detached in sessions of their own, outside the step's group, running beside the next step and on binaries in the work directory, and the run goes on at most 5 seconds after the KILL.
The run waits so only for a step that exited 124: the file store's `weed`, which its step leaves running, stays in that step's process group until the teardown stops it.

## The negative control

A run of the same driver, from the same merged checkout, with a commit of `main` that holds none of the change as both inputs is `c-production`'s negative control.
That commit is the parent of the earliest commit by which a part of the change merged into `main`.
The sublist repair that `c-sublist-editor` checks merged before the GitHub work, so the parent of the GitHub work's merge still passes `c-sublist-editor` and is not such a commit.
Against a commit that holds none of the change, none of the five checks passes, and each check's line names what failed: a spec the tree does not hold, whose list selects no row; a Go test it does not hold, so that its step runs no test; a Go package it does not hold, which `go test` cannot set up; or a row that runs and fails its assertion.
A step whose list selects no row or that runs no test is a failure, never a pass.
Each check's own reason for failing on code from before the change is proven by that check's before-merge negative control, which this run does not repeat.
Measured: at a commit of `main` from before the sublist repair all five checks read FAIL, and at a commit of `main` after it, from before the GitHub work, the four GitHub checks read FAIL and `c-sublist-editor` PASS.
The control's exit is 1 and not 3, since its driver is at a merged commit; a run of an unmerged driver, the rule's own control, exits 3 even when every step met its wanted exit.

## In CI

Run this proof separately from CI with the commits that production serves.
