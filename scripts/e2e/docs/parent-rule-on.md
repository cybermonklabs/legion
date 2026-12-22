# parent-rule-on.sh

- `parent-rule-on.sh`

  the parent-status rule switched on for a project, driven against the real Dispatch server this checkout builds, with its events on a `nats-server` of the run's own, the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names, and the real `dispatch` CLI run as a person:
  a Dispatch that starts again with the project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS` reopens the one closed parent that holds an open child, and its start log names that count;
  the daemon applies that reopen and starts nothing for the parent;
  a person's close of the parent while its child is open is refused `409 PARENT_STATUS_CONFLICT` naming the child;
  a person's reopen of a closed child sets its two closed ancestors `in_progress`;
  and once the person closes the parent's last child, the daemon writes the parent `done`, once.
  The same run with the project unlisted is the control, and each check must fail there.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/parent-rule-on.sh     # → "parent rule on e2e: PASS in <n>s", exit 0
```

It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and the driver also creates Dispatch's own database on that server and drops it on exit, so the DSN's role must be allowed to create and drop databases and the server must offer `pgvector`.
The script starts no database, and the broker is the run's own.
The four checks of the run are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun` or no `node_modules` (`require_dispatch_cli`).

| check | what it holds |
| :--- | :--- |
| `prerequisites` | as for [`owner-steps.sh`](./owner-steps.md#owner-stepssh) |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestParentRuleOnLive` (`internal/daemon/parent_rule_on_live_test.go`, `-tags e2e`) |
| `proof` | the driver's two runs, `listed` and `unlisted`, each printing its checks between `== <run>/<check>` and one line `ok <run>/<check>` or `FAIL <run>/<check>` |

## The two runs

Each run boots its own rig, the package's rig of an issue that closes when its checks pass (`doneByChecksRig`, `internal/daemon/done_by_checks_rig_test.go`), on the run's broker.
Its project is `ACME`, and its issue `ACME-1`, the parent, walks from planning through its merge to `done` on the pass of its one check.
A person then files the parent's child under it and moves it to `backlog`, which Dispatch takes while the project is unlisted.
The person also makes a closed tree of three issues no daemon runs, the top, the middle under it and the leaf under that, each moved to `done` from the bottom up.
Dispatch then stops and starts again on the same database and port.
In the `listed` run it starts with `DISPATCH_PARENT_STATUS_RULE_PROJECTS=ACME`, and in the `unlisted` run with no such setting.
The daemon runs throughout, as it does across a deploy of Dispatch.

Every write a check judges is `bun packages/envoy-client/bin/dispatch.ts issue-update ...`, run as a person of the project with a personal token that Dispatch minted with the `person` scope.
Each close carries `--reason`, which the command requires of a close.
Each run of it is kept with its exit code in the run's evidence.

| check | driven by | passes, in the `listed` run, when | fails, in the `unlisted` run, because |
| :--- | :--- | :--- | :--- |
| `repair-counted-at-start` | Dispatch's start | that start's log holds `dispatch: parent status repair finished` with `reopened=1 failed=0`; Dispatch shows the parent `in_progress` from an event of the actor `system/parent-status-rule`, the child still `backlog` under it and the closed tree still `done` | no repair runs, so the log holds no such line |
| `repaired-parent-starts-nothing` | the repair's event on the broker | the daemon applied that event (its `processed_events` row), and after 3 seconds more it holds the parent at the generation and the phase `done` its run ended in, reading `in_progress`; its log holds no new `admission: slot taken`, `admission: a request on a merged issue starts its next change` or `admission: queued a person's handover` line of the parent; the runtime launched no agent of it; and `GET /legion/v1/state` lists it neither active nor waiting | Dispatch holds no repair event of the parent |
| `close-of-a-parent-with-an-open-child-refused` | `issue-update --issue ACME-1 --status done` | the command exits nonzero with `PARENT_STATUS_CONFLICT` naming the child, and Dispatch still shows the parent `in_progress` | the parent is closed already, so no refusal names its child |
| `reopen-of-a-closed-child-reopens-its-ancestors` | `issue-update --status todo` of the leaf | the command exits 0; Dispatch shows the leaf `todo`, the middle and the top `in_progress`, and each link as it was | the reopen moves the leaf alone, and both its ancestors stay `done` |
| `repaired-parent-written-done-once-after-its-last-child-closes` | `issue-update --status done` of the child | before the close the daemon's session wrote no status of the parent; after it the daemon writes the parent `done` within the wait for a read of its checks, and 3 seconds later that is its one status write since Dispatch started again; Dispatch shows the parent `done` and the daemon holds it `done` at the same generation | the parent was never reopened, so the daemon writes nothing |

Before Dispatch starts again, each run counts the parent's own admission lines from its walk, and the run ends at its fixture unless that count is at least one.
So the reader of the daemon's log that `repaired-parent-starts-nothing` counts with is shown to find an admission of the parent before it is trusted to find none.
A check of the `listed` run that fails prints `FAIL listed/<check>` and fails the driver; a check of the `unlisted` run that passes prints `FAIL unlisted/<check>` and fails it too.
A check that judged nothing prints `FAIL <run>/<check>: judged nothing` in both runs: Dispatch answered no `dispatch` command of the check, or a read of Dispatch did not answer.
A command counts as answered when it exits 0, or exits 1 printing a refusal code of Dispatch's; it exits 1 with no code where it reached no Dispatch, and 2 where it refused its own call before any request ([`packages/envoy-client/README.md`](../../../packages/envoy-client/README.md)).
So the control never passes on a fault of its own instrument.
The driver prints `--- PASS: TestParentRuleOnLive` only when every check of the `listed` run passed and every check of the `unlisted` run failed on what it judges.

## Real parts and stand-ins

Dispatch is the real server this checkout builds, the daemon is the whole daemon with `dispatch_url` at it, and the `dispatch` command is this checkout's.
The rig stands in for GitHub's REST API, the Apps' tokens and Envoy's listener, and the package's fake runtime launches every agent, which the driver plays over the daemon's worker stream and its own routes.

`PARENT_RULE_ON_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the driver's output (`proof.log`).
Its `listed/` and `unlisted/` directories each hold that run's `daemon.log`, `dispatch.log` with the output of each start of Dispatch, what each `dispatch` command printed (`close-parent.txt`, `reopen-leaf.txt`, `close-child.txt`), and, once the last check passed, the parent's whole Dispatch event log (`events-ACME-1.json`).
The run's own `daemon.log` stays empty.
