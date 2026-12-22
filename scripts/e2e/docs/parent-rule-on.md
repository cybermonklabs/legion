# parent-rule-on.sh

- `parent-rule-on.sh`

  the parent-status rule switched on for a project, driven against the real Dispatch server this checkout builds, with its events on a `nats-server` of the run's own, the whole daemon booted with `dispatch_url` at it, over a PostgreSQL the caller names, and the real `dispatch` CLI run as a person:
  a Dispatch that starts again with the project in `DISPATCH_PARENT_STATUS_RULE_PROJECTS` reopens the one closed parent that holds an open child, and its start log gives the repair count and the time it took to read the candidates;
  the daemon applies that reopen and starts nothing for the parent;
  a person's close of a parent while its child is open is refused `409 PARENT_STATUS_CONFLICT` naming the child;
  a person's reopen of a closed child sets its two closed ancestors `in_progress`;
  and once the person closes the repaired parent's last child, the daemon asks for the parent's status once, and Dispatch takes it as the parent's one `done`.
  The same run with another project listed in its place is the control, and each check must give its rule-absent verdict there.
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
While no project is listed, a person files the parent's child under it and moves it to `backlog`.
The person also makes a closed tree of three issues no daemon runs, the top, the middle under it and the leaf under that, each moved to `done` from the bottom up, and an open parent in `backlog` with an open child in `backlog` under it.
The person then makes a second project, `WIDE`, since Dispatch refuses to start with a key that no project has in the list.
Dispatch then stops and starts again on the same database and port.
In the `listed` run it starts with `DISPATCH_PARENT_STATUS_RULE_PROJECTS=ACME`, and in the `unlisted` run with `DISPATCH_PARENT_STATUS_RULE_PROJECTS=WIDE`.
So the rule is on in both runs, and the control shows it acting on no issue of a project the list does not hold.
The daemon runs throughout, as it does across a deploy of Dispatch.

Every write a check judges is `bun packages/envoy-client/bin/dispatch.ts issue-update ...`, run as a person of the project with a personal token that Dispatch minted with the `person` scope.
Each close carries `--reason`, which the command requires of a close.
Each run of it is kept with its exit code in the run's evidence.

| check | driven by | passes, in the `listed` run, when | its rule-absent verdict, which the `unlisted` run must read |
| :--- | :--- | :--- | :--- |
| `repair-counted-at-start` | Dispatch's start | that start's log holds `dispatch: parent status repair finished` with `reopened=1 failed=0` and the read duration (`read_ms`); Dispatch shows the parent `in_progress` from an event of the actor `system/parent-status-rule`, the child still `backlog` under it and the closed tree still `done` | the repair runs for `WIDE` alone: its line reads `reopened=0 failed=0` with `read_ms`, and Dispatch shows the parent `done` with its child in `backlog` under it |
| `repaired-parent-starts-nothing` | the repair's event on the broker | the daemon applied that event (its `processed_events` row), and after 3 seconds more it holds the parent at the generation and the phase `done` its run ended in, reading `in_progress`; its log holds no new `admission: slot taken`, `admission: a request on a merged issue starts its next change` or `admission: queued a person's handover` line of the parent; the runtime launched no agent of it; and `GET /legion/v1/state` lists it neither active nor waiting | the parent was never repaired: Dispatch holds no repair event of it and shows it `done` |
| `close-of-a-parent-with-an-open-child-refused` | `issue-update --status done --reason …` of the open parent | the command exits 1 with `PARENT_STATUS_CONFLICT` naming the open child, Dispatch answered the person's `PATCH` 409, and it still shows the parent `backlog` | the close is taken: the command exits 0, Dispatch answered the `PATCH` 200 and shows the parent `done` |
| `reopen-of-a-closed-child-reopens-its-ancestors` | `issue-update --status todo` of the leaf | the command exits 0 and Dispatch answered the `PATCH` 200; it shows the leaf `todo`, the middle and the top `in_progress`, and each link as it was | the leaf is `todo`, and the middle and the top stay `done`, each link as it was |
| `repaired-parent-written-done-once-after-its-last-child-closes` | `issue-update --status done --reason …` of the child; the daemon applies the resulting close event (`processed_events`) in both runs | before the close the daemon's session sent no request that can write the parent's status and Dispatch stored none; after the daemon applies the close and makes its first request, the check watches for 3 more seconds and finds exactly one request, answered 200, and one stored status, `done`; Dispatch shows the parent `done` and the daemon holds it `done` at the same generation | the parent was never repaired: Dispatch shows it `done`, and 3 seconds after the daemon applies the child's close, it has sent no such request and Dispatch has stored none |

Both runs require and print `read_ms` on the `dispatch: parent status repair finished` line.
This is the time to read the repair candidates in the scratch database, in milliseconds, not the time to reopen them.
The transcript and per-run Dispatch logs retain the readings.

Before Dispatch starts again, each run counts the parent's own admission lines from its walk, and the run ends at its fixture unless that count is at least one.
So the reader of the daemon's log that `repaired-parent-starts-nothing` counts with is shown to find an admission of the parent before it is trusted to find none.
Each check answers one of its two verdicts or neither.
In the `listed` run the check must give the rule's verdict, and in the `unlisted` run its rule-absent verdict; any other answer prints `FAIL <run>/<check>` and fails the driver, in either run.
An answer that judged nothing prints `FAIL <run>/<check>: judged nothing`: Dispatch did not log exactly one status request for a command, did not accept a precondition write (reopening the leaf or closing the child), or did not answer a read; the second start logged no repair result with a read duration; the daemon did not apply the repair event; or the child's close event was not found or the daemon did not apply it.
So the control passes only on the reading each check names for the rule's absence, never on a step that did not happen or on another fault.
Both the person's and the daemon's status requests are read from Dispatch's request log of its second start (`msg="dispatch: request"`, the caller, a `PATCH` of the issue or a `POST` of its `status-change` or `status-writes` route), so a write Dispatch refused, which stores no event, counts.
The driver prints `--- PASS: TestParentRuleOnLive` only when every check of the `listed` run gave the rule's verdict and every check of the `unlisted` run its rule-absent verdict.

## Real parts and stand-ins

Dispatch is the real server this checkout builds, the daemon is the whole daemon with `dispatch_url` at it, and the `dispatch` command is this checkout's.
The rig stands in for GitHub's REST API, the Apps' tokens and Envoy's listener, and the package's fake runtime launches every agent, which the driver plays over the daemon's worker stream and its own routes.

`PARENT_RULE_ON_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the driver's output (`proof.log`).
Its `listed/` and `unlisted/` directories each hold that run's `daemon.log`, `dispatch.log` with the output of each start of Dispatch and what each `dispatch` command printed (`close-open-parent.txt`, `reopen-leaf.txt`, `close-child.txt`).
The listed run also keeps the parent's whole Dispatch event log (`events-ACME-1.json`) after the last check passes.
The run's own `daemon.log` stays empty.
