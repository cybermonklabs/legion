# broker-boot-recovery.sh

- `broker-boot-recovery.sh`

  K9: a Legion daemon's boot against the secrets broker, reproduced with real processes, comparing the candidate with the actual merge base and a matched current-source paced/unpaced-registration pair on one fixture.
  Its driver, `TestBrokerBootRecoveryLive` (`packages/daemon/internal/daemon/broker_boot_recovery_live_test.go`, built with `-tags e2e`), runs two real `cipherd` processes on one PostgreSQL database behind two real nginx sidecars in Docker, the real Dispatch, a real RS256 issuer (`dev-oidc-issuer`) and the daemon's own registrar (`brokerRegistrar` over `cipher.Client`), through the timeline of the case it is given.
  Every role that trades runs the real Go broker client's `cipherclient.Client.Run`.
  No part of the credential path is stood in for.

## The command

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/broker-boot-recovery.sh [--evidence-dir <dir>] [--nginx-image <ref@sha256:...>]
```

With no `--case` the script makes the whole of K9.
It reads the merge base of `HEAD` with `main` with git through [`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh), fetches that one commit where the checkout lacks it, and runs these cases in order:

- `candidate-all`: `--case all` against the checkout's daemon code, the sidecars at `--cpus 0.2` with one nginx worker.

- `base-all`: `--case all` against the actual merge base's daemon code.
  A base without `supervise.BindingWrite` runs the original pre-fix comparison at `--cpus 0.1` with `worker_processes auto` and must reproduce the original availability failure and throttling.
  An already-fixed base is a positive regression arm at `--cpus 0.2` with one worker and must pass every timeline condition, just like the candidate.
  It is not the causal bad control.

- `candidate-paced-all`: `--case all` against the checkout's daemon code, the sidecars at `--cpus 0.1` with one nginx worker.
  It reuses `candidate-all`'s binary and must pass every timeline condition.

- `unpaced-all`: `--case all` against the checkout's daemon code with only registration pacing removed, at the matched `candidate-paced-all` arm's `--cpus 0.1` with one nginx worker.
  It must reproduce the original availability failure and throttling.

- `candidate-upgrade`, `candidate-stall` and `candidate-cancel`: `--case upgrade`, `--case stall` and `--case cancel` against the checkout's daemon code, at `--cpus 0.2` with one nginx worker.

Where the merge base is the checkout itself, as in a run on `main`, only `base-all` is omitted; the candidate's four `0.2/1` cases and the matched `0.1/1` pair still run.
The script stops qualification if either matched arm misses its target, after waiting for that arm's Docker cleanup report; it starts no later arm.
It prints each condition line under its run's name, one line for each run saying whether that run ended as K9 expects, and one verdict line.

The hosted proof runs only by dispatch, since a nightly run at `main` has no distinct merge base:

The hosted job's 300-minute limit encloses five timeline arms at their unchanged 45-minute driver bounds, plus stall and cancel at 15 minutes each.
Those bounds total 255 minutes when the actual base is distinct; the remaining 45 minutes covers setup, compilation and evidence handling, not longer observations.
Each timeline still observes 1,920 seconds, and a job timeout or incomplete cleanup is not a pass.

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=broker-boot-recovery
```

One run by hand takes `--case restart|replace|all|upgrade|stall|cancel`, with `--legion-under-test <dir>`, `--nginx-cpu <cores>` and `--nginx-workers <n|auto>` beside it.
`--legion-under-test` names the checkout whose daemon code the run drives, by default the script's own.
Another checkout, such as a worktree of the base commit, is copied from its `HEAD` commit into scratch, with the script's driver beside its daemon packages.
`--nginx-cpu` and `--nginx-workers` default to the candidate's `0.2` and `1`.
`--unpaced` beside `--case all` selects the current-source causal fault; it cannot select another daemon checkout.
To run either matched arm by hand, pass `--nginx-cpu 0.1 --nginx-workers 1` explicitly, adding `--unpaced` for the fault arm.
`--nginx-image` names the sidecars' image by digest, by default the copy of `nginx:1.27-alpine` in this repository's CI package (`.github/ci-images.yaml`), at the digest production's sidecars run.
The script takes no production value: every identity, key and address is a fixture of the run's own.

## The two sides

Every arm uses the same driver source, fixture, failure targets and three external binaries, except that in a base whose tree has no `packages/envoy/logtest` the driver keeps its process output in that tree's own `syncBuffer` (see the base's tree below).
The original `candidate-all` positive and any already-fixed base use sidecars at `--cpus 0.2` with one worker.
The matched `candidate-paced-all` and `unpaced-all` arms both use `--cpus 0.1` with one worker, so only registration pacing differs in production.
They use the same broker-client manifest, candidate adapter, workload and timeline, and keep separate evidence directories.
The actual pre-fix base retains its original `--cpus 0.1` and `worker_processes auto`.
All other resources, thresholds, transport-evidence requirements and cleanup rules are unchanged.
The script builds `cipherd`, Dispatch and `dev-oidc-issuer` once from the checkout and names the same files to every arm, and the driver prints each file's SHA-256 under its arm's name.
A run whose binaries are not the ones built is a harness failure.

The base's tree is a `git archive` of the actual merge base.
The script copies the checkout's driver files into it, including the Docker owner/reaper (`broker_boot_recovery_docker_test.go`).
In a copied tree with no `packages/envoy/logtest`, the base's or another checkout's (`--legion-under-test`), the driver keeps its process output in that tree's own `syncBuffer` of package daemon in place of `logtest.Buffer`, the one change the script makes to the driver's source, and it names each file it changed; a tree that defines no `syncBuffer` either fails the run at that step.
A base with `supervise.BindingWrite` takes the same adapter as the candidate, `broker_boot_recovery_adapter_live_test.go`.
That adapter calls the arm's own production `supervise.BindingWrite`, sets `Binding`, `Now` and `Taken` as `Machine.ensureRegistered` does, and forwards to the arm's own `brokerRegistrar` and `cipher.Client`.
A real pre-fix base instead takes `scripts/e2e/lib/broker-boot-recovery-base.go.txt`, which calls its older registrar without those fields and classifies every first write as in-call.
No candidate production code is copied or overlaid onto the base.
The evidence records both daemon source inventories, both adapter hashes, the exact adapter diff and the actual base-to-checkout daemon diff.
An empty adapter diff is valid for two fixed arms; identical daemon production code is also a valid positive regression comparison.
`LEGION_E2E_REPO_ROOT` names the checkout to every arm.

The broker-client binding starts at the driver's direct imports, `github.com/sjawhar/envoy/cipheraddr` and `github.com/sjawhar/envoy/cipherclient`.
For each arm, `go list -deps -json -tags e2e` resolves those roots from that arm's daemon module in its own workspace, including `go.work` and the daemon module's `replace github.com/sjawhar/envoy => ../envoy`.
The census names and SHA-256-hashes every selected Go, native and embedded source in their transitive Envoy dependency closure, including the public facade, `internal/cipherclient` and its dependencies.
It also records each package's import edges and the selected external dependency module paths, versions and sums.
The arm's Envoy packages must resolve inside that arm's `packages/envoy`; an outside source, unversioned external replacement or unrecorded `GOFLAGS` source overlay fails binding.
The normalized censuses must match exactly before any driver is built.
An unrelated Envoy server, test or documentation edit does not block the proof, but any different selected broker-client source, dependency edge or dependency module does.
The environment, toolchain versions, module/workspace metadata hashes and census files retain the resolution provenance.

The current-source causal control uses the candidate's unchanged adapter and modern accounting.
Its Go build overlay replaces only `at := k.client.registrationLimiter().Reserve(now)` with `at := now` in `packages/daemon/internal/cipher/registration.go`.
It changes no binding classification, token source, clock hook, `Taken` callback, renewal, retry, cancellation, logging, HTTP transport or failure target.
Setting `Binding=true` alone is insufficient: `podSessionKeeper.requestLocked` bypasses the shared limiter only until the broker first takes that registration, so its renewals would still be paced.
Removing the one reservation removes pacing from reconnect writes, retries and renewals while retaining those behaviors.
The script refuses a source where that reservation is not unique and retains the complete overlaid source, its original and mutated hashes, and the exact one-line patch.

## Compile and control preflight

Before building the external servers or starting Docker, the script binds the broker-client sources, compiles the real drivers, and runs `TestBrokerBootRecoveryPacingPreflight` through each selected adapter and its production registrar.
The preflight template is `scripts/e2e/lib/broker-boot-recovery-preflight.go.txt`; a Go overlay adds it to each test build without writing a Go source file into the checkout.
Its local HTTP fixture takes two registrations on one shared registrar client, first for reconnecting claims and then for binding claims.
Manual registration timers and a fixed `Now` make the second reconnect write wait exactly 20 ms in the positive arm; both binding first writes remain synchronous.
After the first successful writes, two renewals at one instant must also be separated by 20 ms, even for binding claims.
The unpaced and historical arms instead send both reconnect writes and both renewals without a queued turn.
Modern arms must call `Taken` exactly once per registration.
An empty thumbprint must be a permanent refusal without another HTTP request or retry.
This small fixture checks the registrar and adapter, not broker authentication or the causal availability/throttling targets, which still require the complete live proof.

The control must pass with its unpaced expectations and fail the positive expectations on both the reconnect write count and the binding-renewal write count.
Build, fixture, adapter or other preflight failures never count as a causal-control success.
To stop after preflight, without Docker, PostgreSQL, the external binaries or the long timelines:

```sh
evidence=$(mktemp -d "$TMPDIR/k9-preflight.XXXXXXXX")
bash scripts/e2e/broker-boot-recovery.sh --preflight --evidence-dir "$evidence"
```

To compile and exercise just the checkout's positive registrar, without comparing a base:

```sh
evidence=$(mktemp -d "$TMPDIR/k9-positive-preflight.XXXXXXXX")
bash scripts/e2e/broker-boot-recovery.sh --preflight --case all --evidence-dir "$evidence"
```

To exercise the single-fault registrar and its rejection by the positive expectations:

```sh
evidence=$(mktemp -d "$TMPDIR/k9-unpaced-preflight.XXXXXXXX")
bash scripts/e2e/broker-boot-recovery.sh --preflight --case all --unpaced --evidence-dir "$evidence"
```

These are preflight results, not live K9 verdicts.

## The fixture

- A PostgreSQL database of the run's own, on the server `LEGION_TEST_PG_DSN` names, which [`require_loopback_env`](./lib/loopback-dsn.md#libloopback-dsnsh) holds to a loopback host.

- Two `cipherd` processes on that database, still listening on loopback, each with `pool_max_conns=10` and `BROKER_TRUSTED_PROXY_HEADER=X-Forwarded-For`, and one `BROKER_PUBLIC_URL`, since every DPoP proof signs that origin.

- Two nginx sidecars on one Docker bridge network, each with `--cpus` and `worker_processes` from the run's settings, `--memory 256m`, TLS with a fixture authority's ECDSA P-256 certificate, ordinary `listen 8443 ssl;`, `keepalive_timeout 0`, and `X-Forwarded-For` passed through as the caller sent it.
  The caller's round-robin dialer connects directly to each container's TCP port 8443, so each sidecar does the whole TLS handshake of the calls it takes.
  Only the TCP destination changes: the origin, TLS name, HTTP `Host`, DPoP `htu` and caller's `X-Forwarded-For` stay unchanged.
  A refusal consumes that sidecar's turn without a retry.
  There is no accept-first forwarder.
  An origin guard keeps the origin's loopback port bound and counts any caller that bypasses the direct dialer as a `HARNESS` failure through the transport-integrity account.

- One held recording-hop listener bound only to that bridge's gateway, between the sidecars and their unchanged loopback `cipherd` processes.
  It routes each sidecar's source address to that sidecar's `cipherd`, records every call the broker received and holds the faults the controls need.
  The gateway address is not a firewall: the source-routing hop rejects an unexpected source with 502 and records `hop` / `unroutable`.

- One sampler per sidecar, sharing its network namespace but running in a separate cgroup with `--cpus 0.1 --memory 64m`.
  Samplers run only `sh` and `cat`, with no listen-probe program.

- 630 fixture pods with 1,900 fixture sessions, each session with its key, each pod with an RS256 token for the broker's audience and one for the exchange's, and each pod with a source address of its own.
  The daemon's calls come from one address, and Dispatch's from another.

- The live rows a reconnecting boot finds, written before timeline zero through the broker's own registration route with known keys and generations; no row is written into the database by hand.

- The real Dispatch, introspecting each broker token at the broker, read at 29 a second through 180 live role tokens, so each token comes round past Dispatch's 5 s cache of a live answer, and token exchanges at 15 a second through the real broker client.

### Caller paths

`bootRun.transport` installs the direct sidecar dialer on the registrar's writes, including first writes, retries and renewals; role seed calls, trades, renewals and exchanges; the Dispatch pass-through's upstream; and the direct authorization control.
The separate readiness transport in `newBootInfrastructure` uses the same dialer and cleanup owner, keeping its 2 s client timeout, no explicit TLS handshake timeout and disabled keep-alives.
The load's `r.reader` still calls Dispatch, and Dispatch setup requests, issuer requests and the post-nginx hop's loopback-to-`cipherd` leg are not redirected.

## The timeline

`--case restart`, `--case replace`, `--case all` and `--case upgrade` each run to minute 32, the 30 minutes after process B's start at minute 2.

- Minute 0: the load starts.

- Minute 1: daemon process A registers the 1,900 sessions.
  A's claims of the reconnecting boot hold no taken registration and were first ready two hours earlier, so A queues their writes.
  The 20 sessions from `fixture-session-1880` on are claims whose first registration A's context ends before A sends it.

- Minute 2: A's context ends, and process B writes all 1,900 again, each claim as A left it.
  The 20 untaken sessions are binding writes, and their roles trade from B's `KeepPodSession` return.

- Minute 2 and 5 seconds, `replace` and `all`: 100 new pods' first registrations, and 50 roles relaunched in their pods with new keys, each a binding write whose role trades from its `KeepPodSession` return.

- Minute 9, `replace`, `all` and `upgrade`: 300 pods replaced, each old registration stopped and each new pod's first registration written.

- Minute 14: every live registration's first renewal, as the boot's renewal wave comes six hours after it.
  The registrar's `After` fires each registration's first wait of exactly `cipher.RegistrationRenewal` at minute 14, and every other wait keeps its length.

- Minute 32: the conditions are read.

`--case all` runs the `replace` timeline.
`--case upgrade` runs it without the 100 new pods and 50 relaunched roles of minute 2 and 5 seconds, and B is the first boot after the migration: no claim records a taken registration.
140 claims are first ready in the 30 minutes before B's start or not yet ready, so B writes them as binding writes.
Among them are the 20 untaken sessions, 6 new pods whose first write met a 503 of the hop late in A's life and whose roles trade from A's `KeepPodSession` return, and 6 roles relaunched with new keys whose rows still hold their old keys, whose first write met the same 503 and whose first trade comes at minute 2 and 5 seconds.

## The conditions

The driver prints one `K9_CONDITION <name> PASS|FAIL <details>` line for each condition, its details one JSON object.

- `setup`: the fixture was prepared.

- `fixture-load`: the reads and exchanges were offered within 5% of 29 and 15 a second over the run, and the broker received them within 10% of those rates before any registrar or fault ran: in the first minute of a timeline case, or the first 30 seconds of a control.
  The reads cycled through at least 150 distinct live role tokens, at least 150 exchange source addresses reached the broker, every source address reached it as the caller sent it, and the load's own clients failed nothing.
  The line also gives the introspections and exchanges offered at the broker and received there over the whole run, since an outage lowers what is received.

- `timeline-complete`: every step started within 2 s of its moment.

- `introspection-availability`: from minute 2 to minute 32, no introspection Dispatch offered ended at its 5 s deadline, and Dispatch answered no 503 `BROKER_UNAVAILABLE`.

- `sidecar-cpu`: each sidecar's cgroup v2 `cpu.stat`, read inside its container with `docker exec` at the case's start, once a minute and at the end of the timeline, held `nr_periods`, `nr_throttled` and `throttled_usec` at every read, and each sidecar has a successful read from minute 2 before its end read.
  A figure that fell from one of a sidecar's successful reads to its next over the whole case, as a restarted container's would, fails the condition: the line names the figure and both reads' seconds, and leaves that sidecar's growth null.
  The line gives how much the three grew from each sidecar's first successful read from minute 2 to its end read, for each sidecar and in sum, and on how many sidecars `nr_throttled` grew.
  A read that failed or lacked a figure fails the condition, never counting as zero.
  How much the sidecars were throttled never fails it: on the candidate those figures are evidence alone.

- `write-bounds`: the broker took every binding write before its `KeepPodSession` call returned, and every other write within 45 s of being asked for.
  A write that a stop or its process's end cancelled is counted apart, and so are A's writes whose failure the fixture makes.

- `role-trades`: every role that traded holds a token by its second trade, or, where its first write met the 503, by its first trade after the broker took its write, and no trade met a final refusal.

- `live-row-freshness`: for every live session, the broker's row is bound to its live process's key and generation, was written after minute 14 and expires at least 24 hours after minute 14; each stopped role is excluded by name.

- `write-accounting`: every write a registrar asked for has exactly one outcome line (`registered`, `retry`, `refused` or `cancelled`), nothing is still queued, and every `registered` line is joined to the hop's record of its call and the broker's applied-write line inside that call, each used once.
  Against modern daemon code, including the already-fixed base and unpaced control, it also checks that every stopped registration has one registration `cancelled` line; the historical registrar logs none.

- `authorization`: a token the broker never issued is refused 401 `BROKER_TOKEN_NOT_ACTIVE` at Dispatch, and a registrar the broker does not list is refused 403 `POD_REGISTRAR_NOT_LISTED`.

- `transport-evidence`: every retained diagnostic line was persisted after its producers stopped, with no capture, encoding, write, close or drain error.
  Its account gives `kept_lines`, `kept_bytes`, `lost_lines`, `lost_bytes`, `unencodable`, `flushed_lines`, `flushed_bytes`, `unwritten`, `budget_bytes`, `write_errors`, `drain_errors`, `late_lines`, `active_dials`, `open_conns`, `bypassed`, `late_dials` and `producers_quiesced`.
  Byte counts include JSONL newlines; an unencodable record has no encoded length and adds only to `lost_lines` and `unencodable`.
  `unwritten` counts retained lines whose terminating newline was not written.
  The Go driver's `complete()` requires `active_dials`, `open_conns` and `bypassed` to be zero; `late_dials` is informational.
  Before judging any pass, base, stall or cancel expectation, the script's `transport_evidence_of` requires exactly one driver PASS account.
  It independently rechecks its existing persistence and quiescence fields: nonnegative integer counts within their bounds, quiesced producers, zero active dials, zero losses and errors, and persisted counts equal to retained counts.
  It also parses every JSONL record and checks the file's exact line and byte totals against the account.
  It trusts the driver's PASS for the added `open_conns` and `bypassed` zero checks; it does not independently check those fields or the informational `late_dials`.
  A missing, duplicate, malformed, failed or incomplete account is `HARNESS:`, even when a control's Go test otherwise fails as expected.

The candidate's `all` at both `0.2/1` and `0.1/1`, its `upgrade`, and an already-fixed base's `all` must pass every condition.
The actual pre-fix base's `all` and the current-source unpaced control's `all` must fail `introspection-availability`, having counted introspection deadlines and 503 `BROKER_UNAVAILABLE` answers, with `setup`, `fixture-load`, `timeline-complete` and `sidecar-cpu` passed.
Their sidecars' `nr_throttled` must also grow on every sidecar from minute 2 to the end, as nginx doing a full TLS handshake for each call under its CPU quota is the cause being reproduced: a control that fails without that throttling does not match.
A control whose `sidecar-cpu` failed, or printed no line, is a harness failure: a read that failed or lacked a figure, a counter that fell, a sidecar with no read in the window, or a missing line leaves a figure not measured, and a figure not measured is no measured zero.
A failed build, a test that skipped or matched nothing, a dead component, and a failed setup, load or timeline are harness failures, never a control that bit.
After the unchanged behavioral judge prints its verdict, a separate cleanup report waits for the case's Docker owner to release `docker-objects.lock`.
It refuses the script's overall PASS as `cleanup HARNESS` unless `docker-objects` has a `done` line and no `leak `, `unknown ` or `unverified ` summary entry.
The report prints every offending entry verbatim and never performs cleanup.
The behavioral verdict and each control's Go exit status stay unchanged; a `HARNESS` result is not a K9 pass.

## The controls

`--case stall` makes the hop hold every introspection from second 30 past Dispatch's 5 s deadline, until second 90.
It must fail `introspection-availability`, with `setup`, `fixture-load`, `timeline-complete` and `stall-observed` passed: `stall-observed` counts the held introspections that reached their deadline.

`--case cancel` stops 100 roles whose writes are queued and 20 roles whose writes are in flight, held at the broker by the hop, and ends one registrar process's context while 20 of its writes are in flight.
The 100 queued roles ask a second after the other 1,760 writes of their process, so their turns come well after the stop.
The 40 held writes are retries: each first write meets the hop's 503, and the hop holds the retry, which runs outside its `KeepPodSession` call, where a stop reaches it.
`cancel-queued`, `cancel-stop-flight` and `cancel-end-flight` count the write `cancelled` and registration `cancelled` lines of each against the roles stopped, with the stage each write reached: `queued`, then `call` for the writes whose call ended with no answer.

## Evidence

`BROKER_BOOT_RECOVERY_EVIDENCE_DIR` or `--evidence-dir` names the evidence directory, by default a fresh one under `TMPDIR`, which the script prints and keeps.
At the evidence root, `sources.log`, `<arm>-sources.json`, `<arm>-client-sources.json`, `<arm>-go-env.json`, `<driver>.test-buildinfo.txt`, `base-adapter.patch`, `base-daemon.patch`, `unpaced-registration.patch` and `unpaced-registration.go.txt` retain the source, module, adapter and single-fault provenance where applicable.
The unpaced source manifest differs from the candidate's only in the registration source hash and shares its broker-client census and adapter.
The driver binary hashes and preflight logs are kept there as well.
Each run has a directory of its own, including `candidate-all/`, `candidate-paced-all/` and `unpaced-all/`, holding:

- `go-test.log`, the driver's output with its condition lines.

- `requests.csv`, one row for each broker call as each observer saw it, offered and received, and for each client-facing Dispatch read of the load: operation, caller class, start, duration, deadline and status.

- `transport-errors.jsonl`, one JSON line for each instrumented broker-path event: direct TCP dial outcomes (`transport`'s `dial` and `dial-connected`), a caller's failed round trip (`transport`'s `round-trip`), the pass-through's error-handler 502 to Dispatch (`dispatch-proxy`), and origin-guard events.
  A successful dial mapping has no `error` and records normal connections too; it does not assert that TLS or HTTP succeeded.
  It also records process-start failures where observed (`issuer`, `cipherd-<n>`), component exits and liveness observations, and cleanup (`issuer`, `cipherd-<n>`, `dispatch`, `sidecar`).
  The [transport diagnostics](#transport-diagnostics) below describe the joins, capture bounds and interpretation.

- `fixture.json` and `final-fixture.json`, each role's pod, session, key thumbprint, generation, source address and claim record.

- `registered-writes.json`, each `registered` line joined to its call and the broker's applied write.

- `daemon-<process>.log`, each registrar process's log, its queue lines among them.

- `issuer.log`, `cipherd-0.log`, `cipherd-1.log`, `nginx-0.log`, `nginx-1.log`, `dispatch.log` and `roles.log`: every other component's log, the roles' broker clients' among them, and each sidecar's `nginx-<n>.conf`.

- `nginx-<n>-cpu.stat`, each read of that sidecar's cgroup v2 `cpu.stat` as it was taken: a line naming its UTC time and its second since the case's start, then the file as read, or the read's error.
  The controls and any run that ends early take their final read at the test function's end, before the sidecars are removed.

- `nginx-<n>-net-setup.stat`, the synchronous setup sanity read from each sidecar's network namespace.
  A failed command or a malformed or missing required figure fails setup.

- `nginx-<n>-net.stat`, raw per-namespace `/proc/net/netstat`, `/proc/net/snmp`, `/proc/net/tcp` and `/proc/net/tcp6`, plus `somaxconn`, `tcp_max_syn_backlog`, `tcp_syncookies` and `tcp_abort_on_overflow`, read at start, once a minute and at the end beside the CPU reads.
  The sampler's `sh`/`cat` read records `TcpExt` `ListenOverflows` and `ListenDrops`, the TCP 8443 `LISTEN` row's `rx_queue` (current accept queue), and the printed sysctls.
  It shares the CPU read's existing 15 s observation bound and adds no caller timeout.
  Later failed samples retain their raw output and cause, and leave figures unknown, never zero.
  No interval reports growth across a failed sample, and a failed sample or counter reset invalidates the affected whole-window growth.
  `K9_DATA sidecar-listen` reports these figures, intervals, failed samples and the derived effective backlog, `min(511, observed somaxconn)`, using the last successful `somaxconn`.
  The 511 is nginx's default Linux backlog (nginx's `listen` documentation), capped by `somaxconn` (`listen(2)`); this is derived, not measured, and does not claim equality with production.

- `docker-objects` and `docker-objects.lock`, the Docker owner's journal and the lock held until its reaper exits.
  The [Docker owner](#docker-owner-and-cleanup-report) below describes their interpretation.

The script also prints `K9_DATA sidecar-listen` and `K9_DATA pass-through-502` under each case's name.
These lines are evidence, not behavioral conditions.

None of them holds a token.
The fixture's tokens, keys and the sidecars' certificate stay in scratch that the script removes.

### Transport diagnostics

Each `transport-errors.jsonl` line names its UTC `time`, its `arm` (`base`, `candidate` or `unpaced`), its `case`, its `phase`, its `seconds` since timeline zero once the timeline has started, its `component`, its `operation`, the `side` that failed where the observer can tell it (else `unknown`), and its `direction`.

#### Joining calls to sidecars

`request_id` is the `id` of the offered call's `requests.csv` row.
Every outgoing call carries its generated ID and caller metadata in its context for the dial observer, independent of headers.
The pass-through's error-handler 502 line reads that ID from a holder in its request's context.
Readiness calls have `RequestID` 0 and may omit `request_id`.

Each direct `dial` or `dial-connected` record carries the generated request ID where available, a `connection_id`, the chosen zero-based `sidecar`, `connect_seconds` and `late` when true.
A successful `dial-connected` records its actual numeric `local_tcp_port` and `remote_tcp_port` before TLS begins.
Port zero or an unavailable port is omitted, never a measured port.
A failed round-trip record adds its last observed `stage` (`connect`, `tls`, `request` or `response`, where available) and `used_local_tcp_port` when the transport selected a connection.

Join an offered introspection's `requests.csv` `id` directly to its dial's `request_id`, which identifies the sidecar and connection without a forwarder socket-port join.
Scope the join to the same arm and case, using request and connection IDs and event times to distinguish port reuse and multiple dials.
A port is not globally unique across a 32-minute run, and time alone is not an unambiguous per-call join.
The observer records only numeric ports, never complete addresses, and adds no protocol or header value for this join.

Dial outcomes are captured in the dial callback, not by `RoundTrip`, so a callback that finishes after its request returns still retains its outcome and mapping.
`late_dials` counts these outcomes without failing the integrity account.

#### Bounded capture and persistence

Callbacks encode sanitized JSONL into memory only, including transport errors and encoding failures.
They never invoke the evidence sink or stderr, or wait on a lock held during persistence.
Storage grows lazily in fixed 1 MiB chunks to a 256 MiB retained-byte budget; a line larger than 1 MiB, a line beyond that budget and an encoding failure are counted losses, never waits for space.

Final cleanup stops and joins offered load, roles and registrar work, preserves Dispatch's process wait and proxy-handler join, then stops the sidecars and closes the origin guard.
After caller roots stop, cleanup closes diagnostic dial admission under the same mutex that admits and counts callbacks, then sends all registered transports, readiness included, `CloseIdleConnections`; final cleanup repeats this, including setup failure.
This cancels abandoned transport work without changing any caller's timeout.
A callback not yet admitted returns `context.Canceled` before any network operation, sidecar turn, capture or accounting change, so it is not a lost diagnostic.
Already admitted callbacks remain counted through their final capture, and successful TCP connections through `Close`.
The existing 30 s cleanup drain waits for zero active dials and open connections and for the origin guard to stop.
Closed admission makes those zero counts prove producer quiescence; an instant zero count does not, and closing the guard alone cannot stop a direct sidecar dial.
A failed drain or an origin bypass fails evidence integrity.

The final cleanup seals and detaches the retained chunks under the memory lock, releases that lock, persists them, closes the evidence file, and prints the integrity account.
An unexpected post-seal record performs no I/O and counts as lost; no PASS account is valid without producer quiescence.

#### Error and process observations

`caller` and `process` name the fixture caller, and `context` says whether the failed request's own context was `active`, `canceled` or at its `deadline` when the failure returned.
A caller's or the pass-through's failure is charged to the caller, or to Dispatch, only where the error is that ended context's own error.
`error` holds only a class, every errno found through wrapped and joined errors, each `net.OpError`'s operation and network and each `os.SyscallError`'s call from a fixed list (anything else reads `unknown`), whether a deadline, a cancellation, a timeout or TLS is in it, and a process's exit code and signal.
The `error` object holds no error's text, address, URL, query, token, header or body.
The class is the first that holds of `deadline`, `canceled`, `timeout`, `refused`, `would-block`, `reset`, `aborted`, `broken-pipe`, `closed`, `tls`, `unexpected-eof`, `eof`, `process-exit` and `errno`, and an error that matches none stays `unknown`.

`bootDescribeError` classifies `ECONNREFUSED` as `refused` and `EAGAIN` as `would-block`; there is no Unix EAGAIN-is-refusal rule.
Only `ETIMEDOUT`, rather than errno's broad `Timeout` answer for EAGAIN, makes an errno a timeout.
`bootTCPDialSide` assigns `ECONNREFUSED`, `ECONNRESET` and `ECONNABORTED` to `sidecar`; local `EMFILE`, `ENFILE`, `ENOBUFS`, `ENOMEM` and `EADDRNOTAVAIL` to `harness`; and other dial causes to `unknown`.

For round-trip and pass-through failures, `bootDiagnosticErrorSide` first assigns an ended request's own context error to its caller (`caller` or `dispatch`).
Otherwise `ECONNREFUSED`, `ECONNRESET`, a peer TLS alert, EOF or unexpected EOF, or a wrapped TCP `read`/`write`, identifies `sidecar`.
Other failures stay `unknown`; a bare `readfrom`/`writeto` wrapper supplies no TCP read/write endpoint.
Intentional cancellation of abandoned dials is recorded on the harness side with `intentional` and `cleanup_requested`.

A process `exit` line holds its exit code, and its signal where one ended it, with `cleanup_requested` where the run had signalled it; `exit-observed` is a liveness check that found a component gone, and `inspect` a liveness check whose `docker inspect` failed, which proves no exit.
Dispatch's `exit` line records what its existing teardown wait observed, not when the process exited; `cleanup_requested` does not prove cleanup caused that exit.
If Dispatch startup fails before returning, its existing fatal output is retained, but this recorder has no saved process for a structured exit line.
`intentional` marks the run's own close or stop.

`phase` is `setup` before timeline zero, `t+<offset>` from each step of the timeline or control, `stall-active`, `cancel-stop` and `cancel-release` at those controls' transitions, then `load-stop` while the run stops its load and roles, `evaluation` while it reads its conditions, and `cleanup` from the test's deferred stops on.

#### Interpreting transport evidence

A peer refusal or reset does not by itself prove overload.
It supports that interpretation only beside the same sidecar's `nr_throttled` growth and queue evidence in that minute, with no Dispatch-side, component-exit, setup or cleanup cause that explains it; an unknown cause proves no overload.
A connect-stage failure versus a TLS-stage failure is not per-call proof of a listen-queue overflow.

Diagnostic evidence does not change behavioral conditions, thresholds or `requests.csv` rows.
Loss, incomplete persistence or failed producer shutdown instead fails the separate `transport-evidence` harness guard.
The recorder, with its regressions, has no build tag (`broker_boot_recovery_diagnostics_test.go`), so it also compiles in ordinary daemon tests.
`TestBootDiagnosticsPreservesArmLabels` checks that an unrecognized arm label is sanitized as `unknown`.
The kernel reader (`broker_boot_recovery_kernel_test.go`), the Docker owner/reaper (`broker_boot_recovery_docker_test.go`), the direct dialer with its origin check (`broker_boot_recovery_origin_test.go`) and the parts of the recorder that only the driver calls carry `//go:build e2e`, as the driver does.

### Attributing Dispatch's 503s

Only an exact offered-introspection-to-sidecar dial join identifies that offered call's sidecar.
The load's Dispatch 503 CSV rows have their own load-request IDs, not the broker introspection's request ID, so they support count/time comparisons only, not an exact per-503 dial attribution.
`K9_DATA pass-through-502` gives the `total` of all proxy 502s: those generated by its error handler and upstream HTTP 502 responses it forwards unchanged.
`error_handler_502s` gives the generated 502s' `total` and `by_class` counts.
`forwarded_upstream_http_502s` counts responses with HTTP status provenance alone, with no transport error or diagnostic error record.
`dispatch_transport_round_trip_failures` separately gives the Dispatch caller's transport failures' `total` and `by_class` counts.
Differences between those counts remain separate causes to explain, never an assumed one-to-one match.

`ciphertoken.New` (`packages/envoy/internal/ciphertoken/brokertoken.go`) defaults to a 5 s client timeout and the default HTTP transport: 30 s dial timeout, 10 s TLS handshake timeout and keep-alives enabled.
The fixture pass-through's upstream (`bootRun.transport`) instead uses a zero-valued dialer, a 30 s TLS handshake timeout and disabled keep-alives.
`Verifier.introspect` (`packages/envoy/internal/ciphertoken/introspect.go`) maps both a transport failure and any non-200 response, including the pass-through's 502, to `ErrBrokerUnreachable`.
Dispatch's `brokerTokenActor` (`packages/envoy/internal/dispatch/api/broker_token.go`) maps those failures to `apicode.BrokerUnavailable`, 503 `BROKER_UNAVAILABLE`, rather than answering the two cases differently.
A proof result that relies on this attribution must quote those sources at the run's commit and state whether the two cases receive different Dispatch answers there.

## Docker owner and cleanup report

Before the first create, `startBootDockerOwner` starts a reaper in its own surviving process group, with request/reply pipes whose driver ends are held only by the driver.
The driver preselects a name with at least 128 random bits, then requests each create or start and waits for its reply.
The reaper processes one command at a time and records the request and outcome in `docker-objects`.
Creation and startup are separate requests, so a failed start still leaves a recorded container ID to remove.
The reaper cannot start cleanup until its command in flight returns, even if the driver is killed during a create.
It ignores SIGPIPE: an EPIPE on the reply pipe starts cleanup using the ID already recorded.

Normal cleanup removes samplers, then sidecars, closes the recording hop, and removes the network.
The owner's fallback removes Docker objects in reverse creation order, samplers before sidecars before the network.
It removes and verifies each object by recorded ID.
A create that prints no ID is unknown, even if it failed before creating anything.
The reaper removes its exact preselected random name and records Docker's answer, but an unknown create never counts as clean.
An object already removed by normal cleanup counts as absent: a container's inspect answers `No such`, or, for a network whose create printed its ID, the inspect gives Docker 28.0.4's whole answer for a missing network: status 1, standard output `[]` and standard error `Error response from daemon: network <ID> not found`, each matched byte for byte with at most one newline after it.
Any other failed inspect is `unverified`: a network's answer that holds `No such`, and that answer for a network whose create printed no ID, included.
There is no prefix, label or name scan, retry or sleep.
The script's EXIT trap removes work/scratch and keeps evidence; it touches no Docker objects.

The reaper holds `docker-objects.lock` from before its ready reply until exit.
After the behavioral judge, `docker_cleanup_of DIR` waits on that lock with a blocking shared flock, then reads only that case's `docker-objects`.
A missing lock, journal or exact `done` line is not clean.
Every start-of-line `leak `, `unknown ` or `unverified ` summary line is printed verbatim and refuses the script's overall PASS as `cleanup HARNESS`, even if the behavioral judge matched.
`result <seq> unknown ...` is not a summary entry.
The helper reports whether cleanup is clean and never runs cleanup itself.
A reaper killed itself and a Docker daemon that never answers remain limits: the former can leave an incomplete journal, and the latter can keep the reporter waiting on the owner lock.

## Named fidelity limits

The Dispatch pass-through remains one accepting hop before nginx, and the post-nginx recording hop also accepts connections.
The nginx-to-hop leg crosses the bridge to its gateway rather than production's in-pod loopback.
Its effect on throttling is unmeasured; every arm shares it, and the CPU gate stays unchanged.
The fixture sets `worker_connections 4096`, whereas production's nginx events settings come from the base image.
The fixture disables caller and nginx keep-alives; the verifier's transport defaults differ from the fixture upstream as described above.
The fixture bypasses Service DNAT but adds no accept-first forwarder.
It passes `X-Forwarded-For` through, whereas production's 8443 listener sets it from `remote_addr`.
The derived backlog is not a claim about production's backlog.
Focused checks in a gVisor pod do not prove Linux listen-queue or SYN behavior; only later authorized complete proofs can supply that evidence.

## Exit status

Exit 0 means the requested cases matched their expected outcomes, transport evidence was complete and Docker cleanup was clean; a complete K9 proof includes the original `0.2/1` positive, the matched `0.1/1` paced positive and unpaced expected failure, the upgrade, stall and cancel cases, and the original bad-base comparison when the actual base predates the fix.
With `--preflight`, exit 0 means only that source binding, compilation and the registrar preflight passed; it supplies no live K9 verdict.
Exit 2 is an input the run refuses: a missing tool (`go`, `python3`, `git`, `tar`, `curl`, `jq`, `cmp`, `sha256sum` or `diff`, plus `psql`, `docker` and `flock` for runtime cases), a Docker that does not answer, a Docker that does not run its containers under cgroup v2, a missing or non-loopback `LEGION_TEST_PG_DSN`, an argument the script does not take, or, with no `--case`, a compare or a fetch of the base commit that failed.
Once the nginx image is pulled, `docker info` must give cgroup version `2`, and a probe container of the image at `--cpus 0.1 --memory 256m` must read `nr_periods`, `nr_throttled` and `throttled_usec` in its `/sys/fs/cgroup/cpu.stat`; the script prints one line saying what it found.
Exit 1 is every other failure, each named by its step.
A run by hand of a pre-fix base's timeline, the unpaced timeline or `--case stall` exits 1 too, as K9 expects of it: its line under the run's name says whether it failed as expected (`matches`) or not (`DOES NOT MATCH`).
