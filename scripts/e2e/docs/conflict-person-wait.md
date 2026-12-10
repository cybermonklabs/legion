# conflict-person-wait.sh

- `conflict-person-wait.sh`

  A tree waiting on a person is sent no push.
  The proof runs the daemon with PostgreSQL and NATS, and publishes Dispatch's ask events and GitHub's push and settlement as envelopes on the `ENVOY_NOTIFICATIONS` stream:
  while the tree's question is open on the person's turn, a confirmed conflict on a base that requires `ci` and a red settlement of `ci` send the implementer nothing on its role topic or its connection, the record holds the implementer's ask, told to no launch, and no conflict notice, the architect still takes the settlement's message, and the daemon logs each send it held, naming the question;
  the person's answer ends the wait, and the daemon asks the implementer once to merge the base forward, the ask the record held, sent to its live launch, and tells it the red settlement it held, once;
  the approval's arm holds the same sends while the spec step stands closed and its approval request is with the person, the held line naming the document and version, and the person's approval of the spec ends the wait with the same one ask and the held CI message;
  and the control, with no question and no request, asks at the second read and holds nothing

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/conflict-person-wait.sh     # → "conflict person wait e2e: PASS in <n>s", exit 0
```

This live proof checks that a tree waiting on a person is sent no push.
`TestAPersonsWaitHoldsTheMergeForwardAsk` and its siblings in `internal/workflow/person_wait_test.go` check each held send on its own.
Runs on any Linux host with `go`, `git`, `jj` 0.38 or later, `awk` and `python3`, as [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh) does, with the same `LEGION_TEST_PG_DSN` and broker.
The proof waits out the minute between a conflict's two reads three times, so a run takes more than three minutes.
The four checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s; the driver is a test binary of `TestAPersonsWaitHoldsEveryPushLive` (`internal/daemon/conflict_person_wait_live_test.go`, `-tags e2e`).
A question's wait that ends without the person's answer, by a reply that hands the question's turn to the agent, is proven by unit tests alone (`TestThePersonsWaitEndsOnlyWhenNothingIsWithThePerson` in `internal/workflow/person_wait_fence_test.go`).
So is a wait that ends where no hook sees it end, such as the boot's reset of the design gates after an earlier release (`TestAWaitEndedByTheGateResetIsToldAtTheNextSettlementOrReady` in `internal/workflow/person_wait_held_test.go`).

Each arm boots a daemon of its own over PostgreSQL and NATS.
It seeds an issue in `implementing` with an open pull request onto `main`, which requires `ci`, and no `ci` run recorded for the head; the boot relaunches its implementer, which registers and starts a turn.
The question's arm runs three steps:

| step | what it holds |
| :--- | :--- |
| `step1-the-tree-waits-on-the-persons-answer` | Dispatch's `ask.opened` of a question by a session of the tree: the record holds it open, the tree's own and with the person |
| `step2-a-confirmed-conflict-and-a-red-settlement-send-the-implementer-nothing` | a push onto `main` leaves the head conflicting; the second read a minute on is logged with a held send naming the question; CI's red settlement of `ci` follows; the implementer's connection is sent nothing and its role topic takes nothing, the architect's takes the settlement's message, and the record holds the implementer's ask, told to no launch, and no conflict notice |
| `step3-the-persons-answer-asks-the-implementer-once` | Dispatch's `ask.answered` by a person: the daemon logs the end of the wait, asks the implementer once to merge `main` forward, the ask the record held, sent to its live launch with no read first, and tells it the red settlement it held; its role topic takes that CI message and the one ask, and the record holds the ask told to a launch |

The approval's arm seeds the issue's spec step registered at version 1 and not approved, and runs three steps:

| step | what it holds |
| :--- | :--- |
| `approval1-the-tree-waits-on-the-persons-approval` | Dispatch's `ask.opened` of the architect's approval request of version 1 of the spec: the record holds it open, an approval of the spec's document with the person, and the spec step closed |
| `approval2-a-confirmed-conflict-and-a-red-settlement-send-the-implementer-nothing` | the question arm's step 2, with the held line naming the spec's document and version 1 |
| `approval3-the-persons-approval-asks-the-implementer-once` | Dispatch's `artifact.approved` of version 1 by a person: the spec step opens, the daemon logs the end of the wait, asks the implementer once to merge `main` forward and tells it the red settlement it held; its role topic takes that CI message, the one ask and at most the gate's opening message, which asks no push, and the record holds the ask told to a launch |

The control, `control-a-confirmed-conflict-asks-the-implementer-at-once`, makes the same push with no question and no request open: the second read asks the implementer once, and the daemon logs nothing held.

What the proof stands in for is [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh)'s, with Dispatch's ask and approval events published as Dispatch's event log carries them.
`CONFLICT_PERSON_WAIT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`.
