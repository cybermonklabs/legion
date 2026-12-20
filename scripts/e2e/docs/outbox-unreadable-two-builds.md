# outbox-unreadable-two-builds.sh

- `outbox-unreadable-two-builds.sh`

  Proves across two builds that this checkout's daemon leaves an outbox row it cannot read in place, and that the earlier build reads the database this checkout migrated.
  The earlier build is the commit `--base-commit` names, which is required: the merge base of the change and `main` is the usual one.
  Every case boots the whole daemon (`run`, which `legion start` calls) on a real PostgreSQL and a `nats-server` of the case's own, with the stand-ins of Dispatch and the Envoy listener that this package's live proofs share and the fake runtime, so no agent runs.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] [OUTBOX_UNREADABLE_EVIDENCE_DIR=<dir>] \
  bash scripts/e2e/outbox-unreadable-two-builds.sh --base-commit "$(git merge-base HEAD origin/main)"
# → "outbox unreadable two builds e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Run it from a full checkout, since it takes the tree of `--base-commit` from this repository's history with `git archive`.
It needs `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `tar`, `awk`, `psql` and `python3` with libpq (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)).
`LEGION_TEST_PG_DSN` is required, its host must be loopback (`require_loopback_env`, refused with exit 2 before anything is built), and its role must be allowed to create and drop databases.
The run creates one database of its own there, with `create database … strategy file_copy` and `jit` off, and every case runs on it, so each case reads what the cases before it left.
A run that passes drops it; a failed run keeps it and names it.
The broker of each case is the `nats-server` that `LEGION_E2E_NATS_BIN` names, or the one the run builds once at `packages/envoy`'s pin.
It builds two daemon drivers, so it runs in a build Job, never in an issue pod; give it 45 minutes.

The script takes the tree of `--base-commit` into a work directory of its own and lays this checkout's driver, `packages/daemon/internal/daemon/outbox_unreadable_live_test.go`, over it with [`lib/outbox-unreadable-two-builds.sh`](./lib/outbox-unreadable-two-builds.md)'s `lay_over_base`, which rewrites the driver's imports to that tree's prefix.
The driver imports neither `record` nor `store`: it writes and reads each row by SQL, with kinds and lanes as string literals, and reads the count through an interface of one method on the booted daemon, so it builds over the base as it builds here.
The script builds the daemon package's `-tags e2e` test binary once from each tree, in the directory that holds `internal/record/outbox.go`, and hands each case the one it runs.
Each case is [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s run around one test of the driver, in a subshell of its own.

| case | driver | what it must do |
| :--- | :--- | :--- |
| `head-migrates` | this checkout's `TestOutboxUnreadableHeadMigrates` | migrate the run's database with this checkout's migrations, `outbox.lane` among them, and write no row: pass |
| `base-on-head-schema` | the base's `TestOutboxUnreadableBaseOnHeadSchema` | write a `notice` and a `retro_bound` with no stored lane, boot on the database this checkout migrated, answer `/readyz` and `GET /legion/v1/state` 200, run each row within 75 s, and still run, with `/readyz` at 200, at the end of the 75 s (`runs-the-window`): pass |
| `this-build` | this checkout's `TestOutboxUnreadableRows` | the steps below: pass |
| `base-retries` | the base's `TestOutboxUnreadableRows` | fail, with `crit-row-unread` failing at `row-4-attempts` and `unknown-field-runs` at `row-7-runs`, each on 3 attempts or more; its other steps are printed as they came |

Before its boot, `TestOutboxUnreadableRows` writes, where no row of `OUTBOX-1` stands yet, these rows of the project `OUTBOX`, all due now:

1. the kind `probe_unknown_kind` into `outbox_kinds`, where that table exists;

2. a `probe_unknown_kind` row on `OUTBOX-1` that stores the lane `board`;

3. a later `notice` on `OUTBOX-1`, which waits behind it on that lane;

4. a `notice` on `OUTBOX-2` that carries the key `probeKey`, which its `crit` names;

5. a `merge_forward` on `OUTBOX-3` whose `why` is `probe-why`;

6. a `retro_bound` on `OUTBOX-1`, of its lifecycle lane, and a `notice` on `OUTBOX-4`;

7. a `notice` on `OUTBOX-6` that carries the key `probeOther`, which no `crit` names.

Where rows 1 to 6 stand already, as in `base-retries`, it reads them as `this-build` left them.
It writes row 7 wherever the outbox holds none: `this-build` finishes it, so the base meets a row 7 of its own in `base-retries`.
The window is 75 s after `/readyz` first answers 200: two of the outbox's 30 s sweeps and a margin.
Each step runs as a subtest of its own and prints `== <step>`, what it read, and `ok <step>` or `FAIL <step> at <assertion>`.

| step | what it holds | assertion |
| :--- | :--- | :--- |
| `boots-and-serves` | `/readyz` and `GET /legion/v1/state` answer 200 | `readyz`, `state` |
| `crit-row-unread` | at the end of the window, row 4 has no attempt, no lease, and its `next_at`, `last_error` and payload | `row-4-attempts`, then `row-4-kept` |
| `runs-the-window` | at the end of the window, the daemon's run has not returned and `/readyz` answers 200, so the window's two sweeps ran | `daemon-runs` |
| `unknown-kind-holds-its-lane` | rows 2 and 3 stand as they did, with no attempt and no lease | `row-2-kept`, `row-3-waits` |
| `unknown-why-unread` | row 5 stands as it did | `row-5-kept` |
| `other-lanes-run` | each row of 6 left the outbox or recorded an attempt | `row-6-runs` |
| `unknown-field-runs` | at the end of the window, row 7 has left the outbox: the build ignores its key `probeOther`, reads it as any notice, and finishes it, undelivered, since its issue has no architect | `row-7-runs` |
| `one-line-each` | the daemon's log names each of rows 2, 4 and 5 in one line that the build cannot read it, and no other row | `one-line` |
| `count-by-kind` | the daemon's count of the rows it cannot read is `probe_unknown_kind` 1, `notice` 1 and `merge_forward` 1 | `count` |

The base decodes each payload strictly, refuses rows 4 and 7 for the key each carries, and retries both on its backoff of 1 s, 2 s and 4 s, so the attempts of each pass 3 within the window.
With `--base-commit` set to this checkout's own head, `base-retries` passes where the script requires a failure, and the script exits 1.

`OUTBOX_UNREADABLE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the run's transcript and a directory for each case, with that case's transcript, the `nats-server`'s log, the daemon's own (`daemon.log`) and the driver's output (`proof.log`).
The run's last line is `outbox unreadable two builds e2e: PASS` or `FAIL at <check>`, printed through [`lib/run-verdict.sh`](./lib/run-verdict.md).
Exit 2 is an input the run refuses; exit 1 is every other failure.
