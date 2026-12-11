# broker-boot-recovery.sh

- `broker-boot-recovery.sh`

  K9: a Legion daemon's boot against the secrets broker, reproduced with real processes, so that the daemon's paced pod-session registration writes meet the same fixture as the base's writes.
  Its driver, `TestBrokerBootRecoveryLive` (`packages/daemon/internal/daemon/broker_boot_recovery_live_test.go`, built with `-tags e2e`), runs two real `cipherd` processes on one PostgreSQL database behind two real nginx sidecars in Docker, the real Dispatch, a real RS256 issuer (`dev-oidc-issuer`) and the daemon's own registrar (`brokerRegistrar` over `cipher.Client`), through the timeline of the case it is given.
  Every role that trades runs the real Go broker client's `cipherclient.Client.Run`.
  No part of the credential path is stood in for.

## The command

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/broker-boot-recovery.sh [--evidence-dir <dir>] [--nginx-image <ref@sha256:...>]
```

With no `--case` the script makes the whole of K9.
It reads the merge base of `HEAD` with `main` from GitHub's anonymous compare through [`lib/merge-base.sh`](./lib/merge-base.md#libmerge-basesh), fetches that one commit where the checkout lacks it, and runs five cases in this order:

- `candidate-all`: `--case all` against the checkout's daemon code, the sidecars at `--cpus 0.2` with one nginx worker.

- `base-all`: `--case all` against the merge base's daemon code, the sidecars at `--cpus 0.1` with `worker_processes auto`.

- `candidate-upgrade`, `candidate-stall` and `candidate-cancel`: `--case upgrade`, `--case stall` and `--case cancel` against the checkout's daemon code, at the candidate's settings.

Where the merge base is the checkout itself, as in a run on `main`, the script runs the candidate's four cases alone and says that no base differs.
It prints each condition line under its run's name, one line for each run saying whether that run ended as K9 expects, and one verdict line.

The hosted proof runs only by dispatch, since a nightly run at `main` has no distinct merge base:

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=broker-boot-recovery
```

One run by hand takes `--case restart|replace|all|upgrade|stall|cancel`, with `--legion-under-test <dir>`, `--nginx-cpu <cores>` and `--nginx-workers <n|auto>` beside it.
`--legion-under-test` names the checkout whose daemon code the run drives, by default the script's own.
Another checkout, such as a worktree of the base commit, is copied from its `HEAD` commit into scratch, with the script's driver beside its daemon packages.
`--nginx-cpu` and `--nginx-workers` default to the candidate's `0.2` and `1`.
`--nginx-image` names the sidecars' image by digest, by default the copy of `nginx:1.27-alpine` in this repository's CI package (`.github/ci-images.yaml`), at the digest production's sidecars run.
The script takes no production value: every identity, key and address is a fixture of the run's own.

## The two sides

Both sides run the same driver source, the same three external binaries, the same fixture and the same resources but for the sidecars' CPU quota and worker count.
The script builds `cipherd`, Dispatch and `dev-oidc-issuer` once from the checkout and names the same files to both sides, and the driver prints each file's SHA-256 under its side's name.
A run whose binaries are not the ones built is a harness failure.

The base's tree is a `git archive` of the merge base.
The script copies the checkout's driver files into it and writes the base's adapter, `scripts/e2e/lib/broker-boot-recovery-base.go.txt`, in place of the candidate's adapter, `broker_boot_recovery_adapter_live_test.go`.
The candidate's adapter marks each registration a binding write or not with `supervise.BindingWrite` and sets `Binding`, `Now` and `Taken`, as `Machine.ensureRegistered` does.
The base's adapter writes every registration in the call, as the base does.
The adapters hold only that difference, and no candidate production code goes into the base's tree.
`LEGION_E2E_REPO_ROOT` names the checkout to both sides.
The script refuses a head whose daemon code is the base's, since the two runs would then compare nothing, and a head that changes `packages/envoy`, whose broker client both sides' drivers link.

## The fixture

- A PostgreSQL database of the run's own, on the server `LEGION_TEST_PG_DSN` names, which [`require_loopback_env`](./lib/loopback-dsn.md#libloopback-dsnsh) holds to a loopback host.

- Two `cipherd` processes on that database, each with `pool_max_conns=10` and `BROKER_TRUSTED_PROXY_HEADER=X-Forwarded-For`, and one `BROKER_PUBLIC_URL`, since every DPoP proof signs that origin.

- Two nginx sidecars in Docker, each with `--cpus` and `worker_processes` from the run's settings, TLS with a fixture authority's ECDSA P-256 certificate, `keepalive_timeout 0`, and `X-Forwarded-For` passed through as the caller sent it.
  A round-robin TCP forwarder on the public origin hands each connection to one sidecar or the other, so each sidecar does the whole TLS handshake of the calls it takes.

- A recording hop between each sidecar and its `cipherd`, which records every call the broker received and holds the faults the controls need.

- 630 fixture pods with 1,900 fixture sessions, each session with its key, each pod with an RS256 token for the broker's audience and one for the exchange's, and each pod with a source address of its own.
  The daemon's calls come from one address, and Dispatch's from another.

- The live rows a reconnecting boot finds, written before timeline zero through the broker's own registration route with known keys and generations; no row is written into the database by hand.

- The real Dispatch, introspecting each broker token at the broker, read at 29 a second through 180 live role tokens, so each token comes round past Dispatch's 5 s cache of a live answer, and token exchanges at 15 a second through the real broker client.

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
  Against the candidate's daemon code it also checks that every stopped registration has one registration `cancelled` line; the base's registrar logs none.

- `authorization`: a token the broker never issued is refused 401 `BROKER_TOKEN_NOT_ACTIVE` at Dispatch, and a registrar the broker does not list is refused 403 `POD_REGISTRAR_NOT_LISTED`.

- `transport-evidence`: every retained diagnostic line was persisted after its producers stopped, with no capture, encoding, write, close or drain error.
  Its account gives `kept_lines`, `kept_bytes`, `lost_lines`, `lost_bytes`, `unencodable`, `flushed_lines`, `flushed_bytes`, `unwritten`, `budget_bytes`, `write_errors`, `drain_errors`, `late_lines`, `active_dials` and `producers_quiesced`.
  Byte counts include JSONL newlines; an unencodable record has no encoded length and adds only to `lost_lines` and `unencodable`.
  `unwritten` counts retained lines whose terminating newline was not written.
  Before judging any pass, base, stall or cancel expectation, the script requires exactly one PASS account, nonnegative integer counts within their bounds, quiesced producers, zero losses and errors, and persisted counts equal to retained counts.
  It also parses every JSONL record and checks the file's exact line and byte totals against the account.
  A missing, duplicate, malformed, failed or incomplete account is `HARNESS:`, even when a control's Go test otherwise fails as expected.

The candidate's `all` and `upgrade` must pass every condition.
The base's `all` must fail `introspection-availability`, having counted introspection deadlines and 503 `BROKER_UNAVAILABLE` answers, with `setup`, `fixture-load`, `timeline-complete` and `sidecar-cpu` passed.
Its sidecars' `nr_throttled` must also grow on every sidecar from minute 2 to the end, as nginx doing a full TLS handshake for each call under its CPU quota is the cause the base reproduces: a base that fails without that throttling does not match, since it did not reproduce the cause.
A base whose `sidecar-cpu` failed, or printed no line, is a harness failure: a read that failed or lacked a figure, a counter that fell, a sidecar with no read in the window, or a missing line leaves a figure not measured, and a figure not measured is no measured zero.
A failed build, a test that skipped or matched nothing, a dead component, and a failed setup, load or timeline are harness failures, never a control that bit.

## The controls

`--case stall` makes the hop hold every introspection from second 30 past Dispatch's 5 s deadline, until second 90.
It must fail `introspection-availability`, with `setup`, `fixture-load`, `timeline-complete` and `stall-observed` passed: `stall-observed` counts the held introspections that reached their deadline.

`--case cancel` stops 100 roles whose writes are queued and 20 roles whose writes are in flight, held at the broker by the hop, and ends one registrar process's context while 20 of its writes are in flight.
The 100 queued roles ask a second after the other 1,760 writes of their process, so their turns come well after the stop.
The 40 held writes are retries: each first write meets the hop's 503, and the hop holds the retry, which runs outside its `KeepPodSession` call, where a stop reaches it.
`cancel-queued`, `cancel-stop-flight` and `cancel-end-flight` count the write `cancelled` and registration `cancelled` lines of each against the roles stopped, with the stage each write reached: `queued`, then `call` for the writes whose call ended with no answer.

## Evidence

`BROKER_BOOT_RECOVERY_EVIDENCE_DIR` or `--evidence-dir` names the evidence directory, by default a fresh one under `TMPDIR`, which the script prints and keeps.
Each run has a directory of its own, holding:

- `go-test.log`, the driver's output with its condition lines.

- `requests.csv`, one row for each broker call as each observer saw it, offered and received, and for each client-facing Dispatch read of the load: operation, caller class, start, duration, deadline and status.

- `transport-errors.jsonl`, one JSON line for each instrumented broker-path event: successful TCP connection mappings (`transport`'s `dial-connected` and `forwarder`'s `accept-connected`), a caller's failed round trip (`transport`'s `round-trip`), the pass-through's 502 to Dispatch (`dispatch-proxy`), and the forwarder's failed accept, unix dial, copy or half-close, or EOF before any byte from the sidecar (`forwarder`).
  Mapping operations have no `error` and record normal connections too; they do not assert that TLS or HTTP succeeded.
  It also records process-start failures where observed (`issuer`, `cipherd-<n>`), component exits and liveness observations, and cleanup (`issuer`, `cipherd-<n>`, `dispatch`, `sidecar`).
  The [transport diagnostics](#transport-diagnostics) below describe the joins, capture bounds and interpretation.

- `fixture.json` and `final-fixture.json`, each role's pod, session, key thumbprint, generation, source address and claim record.

- `registered-writes.json`, each `registered` line joined to its call and the broker's applied write.

- `daemon-<process>.log`, each registrar process's log, its queue lines among them.

- `issuer.log`, `cipherd-0.log`, `cipherd-1.log`, `nginx-0.log`, `nginx-1.log`, `dispatch.log` and `roles.log`: every other component's log, the roles' broker clients' among them, and each sidecar's `nginx-<n>.conf`.

- `nginx-<n>-cpu.stat`, each read of that sidecar's cgroup v2 `cpu.stat` as it was taken: a line naming its UTC time and its second since the case's start, then the file as read, or the read's error.
  The controls and any run that ends early take their final read at the test function's end, before the sidecars are removed.

None of them holds a token.
The fixture's tokens, keys and the sidecars' certificate stay in scratch that the script removes.

### Transport diagnostics

Each `transport-errors.jsonl` line names its UTC `time`, its `arm` (`base` or `candidate`), its `case`, its `phase`, its `seconds` since timeline zero once the timeline has started, its `component`, its `operation`, the `side` that failed where the observer can tell it (else `unknown`), and its `direction`.

#### Joining calls to sidecars

`request_id` is the `id` of the call's `requests.csv` row: a caller's line carries it, and so does the pass-through's 502 line, which reads it from a holder the pass-through puts in its own request's context, never from a header.
Every outgoing call also carries its generated ID and caller metadata in its context for the dial observer, independent of that holder.
A successful TCP dial records its actual `local_tcp_port` alongside `request_id` before TLS begins, even if TLS or HTTP later fails or the request returns before its dial finishes.
The forwarder carries TLS it does not decrypt and so has no request ID.

For every accepted connection, `accept-connected` records its actual `remote_tcp_port`, `connection_id` and `sidecar`, the zero-based index of the sidecar it chose, even if its subsequent unix dial is refused.
The two numeric ports name the same loopback TCP socket: join `requests.csv`'s `id` to `dial-connected.request_id`, then `local_tcp_port` to `accept-connected.remote_tcp_port`, then `connection_id` to that forwarder's sidecar and error records.
Port zero or an unavailable port is omitted, never a measured port.

Scope the join to the same arm and case and the socket's lifetime, using the event times and request and connection IDs to distinguish port reuse.
A port is not globally unique across a 32-minute run, and time alone is not an unambiguous per-call join.
Caller records in `requests.csv` and `transport` lines still have no sidecar index.
The observer records only numeric ports, never complete addresses, and adds no protocol or header value for this join.

Dial mappings are captured in the dial callback, not by `RoundTrip`, so a callback that finishes after its request returns still retains its mapping.
Accept mappings retain their acceptance time and phase but are captured after the forwarder's original close and half-close sequence, outside the error-only predicate that suppresses normal intentional-close errors.

#### Bounded capture and persistence

Callbacks encode sanitized JSONL into memory only, including transport errors and encoding failures.
They never invoke the evidence sink or stderr, or wait on a lock held during persistence.
Storage grows lazily in fixed 1 MiB chunks to a 256 MiB retained-byte budget; a line larger than 1 MiB, a line beyond that budget and an encoding failure are counted losses, never waits for space.

Final cleanup stops and joins offered load, roles and registrar work, preserves Dispatch's process wait and proxy-handler join, then stops the sidecars and closes the origin listener.
The forwarder owns and joins its accept loop and both copies of each connection after their final captures.
Active dial observers are counted through their final capture and drained after origin close; a transport callback starting later cannot connect to that closed run origin and so cannot create another successful connection mapping.
Forwarder and dial drain waits each have a 30 s cleanup bound, which changes no network call deadline; failure to drain fails evidence integrity.

The final cleanup seals and detaches the retained chunks under the memory lock, releases that lock, persists them, closes the evidence file, and prints the integrity account.
An unexpected post-seal record performs no I/O and counts as lost; no PASS account is valid without producer quiescence.

#### Error and process observations

`caller` and `process` name the fixture caller, and `context` says whether the failed request's own context was `active`, `canceled` or at its `deadline` when the failure returned.
A caller's or the pass-through's failure is charged to the caller, or to Dispatch, only where the error is that ended context's own error.
`error` holds only a class, every errno found through wrapped and joined errors, each `net.OpError`'s operation and network and each `os.SyscallError`'s call from a fixed list (anything else reads `unknown`), whether a deadline, a cancellation, a timeout or TLS is in it, and a process's exit code and signal.
The `error` object holds no error's text, address, URL, query, token, header or body.
The class is the first that holds of `deadline`, `canceled`, `timeout`, `refused`, `would-block`, `reset`, `aborted`, `broken-pipe`, `closed`, `tls`, `unexpected-eof`, `eof`, `process-exit` and `errno`, and an error that matches none stays `unknown`.

A unix dial's `EAGAIN` (a full listen queue) or `ECONNREFUSED` is `refused` on the sidecar's side: the sidecar refused the connection, which is neither a fixture fault nor a timeout.
A copy's side is the end its read or write names: a read or write on the unix socket is the sidecar's, one on the TCP connection the client's.
An outer `readfrom` or `writeto` wraps whichever end failed, so it names no side, and a bare `splice` error names neither end and stays `unknown`.

`copy-eof` is a sidecar that ended its side of the connection without sending a byte; it alone proves no overload.
Once the sidecar's side ends, the forwarder closes the client connection, which ends the copy toward the sidecar with this process's own `closed` error: on a connection with another error line that copy is written with `side: forwarder` and `intentional: true`, never charged to the client or Dispatch, and a connection with no other error line writes none for it.

A process `exit` line holds its exit code, and its signal where one ended it, with `cleanup_requested` where the run had signalled it; `exit-observed` is a liveness check that found a component gone, and `inspect` a liveness check whose `docker inspect` failed, which proves no exit.
Dispatch's `exit` line records what its existing teardown wait observed, not when the process exited; `cleanup_requested` does not prove cleanup caused that exit.
If Dispatch startup fails before returning, its existing fatal output is retained, but this recorder has no saved process for a structured exit line.
`intentional` marks the run's own close or stop.

`phase` is `setup` before timeline zero, `t+<offset>` from each step of the timeline or control, `stall-active`, `cancel-stop` and `cancel-release` at those controls' transitions, then `load-stop` while the run stops its load and roles, `evaluation` while it reads its conditions, and `cleanup` from the test's deferred stops on.

#### Interpreting transport evidence

A refusal or reset supports the measured overload only beside the same sidecar's `nr_throttled` growth in that minute and no Dispatch-side, component-exit, setup or cleanup line that explains it; an unknown cause proves no overload.

Diagnostic evidence does not change behavioral conditions, thresholds or `requests.csv` rows.
Loss, incomplete persistence or failed producer shutdown instead fails the separate `transport-evidence` harness guard.
The recorder and its regressions have no build tag (`broker_boot_recovery_diagnostics_test.go`, `broker_boot_recovery_capture_test.go` and `broker_boot_recovery_forwarder_test.go`), so they also compile in ordinary daemon tests.
`broker_boot_recovery_capture_test.go` also calls `testtmp.Socket`, `testwait.Receive` and `testwait.Context` from the daemon module's `internal/testtmp` and `internal/testwait` packages.

## Exit status

Exit 0 is K9's pass, or a run by hand that ended as its case expects of a candidate: every condition passed.
Exit 2 is an input the run refuses: a missing tool (`go`, `psql`, `python3`, `docker`, `git`, `tar`, `curl` or `jq`), a Docker that does not answer, a Docker that does not run its containers under cgroup v2, a missing or non-loopback `LEGION_TEST_PG_DSN`, an argument the script does not take, or, with no `--case`, a compare or a fetch of the base commit that failed.
Once the nginx image is pulled, `docker info` must give cgroup version `2`, and a probe container of the image at `--cpus 0.1 --memory 256m` must read `nr_periods`, `nr_throttled` and `throttled_usec` in its `/sys/fs/cgroup/cpu.stat`; the script prints one line saying what it found.
Exit 1 is every other failure, each named by its step.
A run by hand of the base's timeline or of `--case stall` exits 1 too, as K9 expects of it: its line under the run's name says whether it failed as expected (`matches`) or not (`DOES NOT MATCH`).
