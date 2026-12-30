# The daemon follows a check's published state

Run `CHECK_STATES_E2E_CASES=published-state bash scripts/e2e/check-states.sh`.

The daemon takes the state of a check from the check sets in Dispatch's workflow snapshot, for its failure notice and for both of its automatic close requests (case group `published-state`).
It needs the prerequisites of [`check-states.sh`](../check-states.md) and nothing more.

The driver is the team of each issue's tasks: it takes, launches and reports them with a client of the daemon's own identity, straight at Dispatch.
The daemon ignores tasks that another team holds.
Once it has an issue it runs that issue's retro, and in the last two rows its architect, on the driver's stand-in runtime, so no agent process starts.
The driver approves each issue's primary document and its `verification.md`, because Dispatch readies no implementation without those approvals.
Each issue has a plan of one merging implementation and one test of it, and the CI check `k3` on the job `acme-unit`.

A proxy stands between the daemon and Dispatch.
It answers the results routes of these issues with every answer changed to `yes`, and counts those reads.
It also records each close request: which path sent it, its key, the revision it expects, the snapshot that the daemon read last before it, and Dispatch's answer.
The task graph's key is the UUID of `task/<issue>/<revision>`; every other key is the delivered-work path's.
In every row but `unread-scope-holds-the-merger`, whose issue the daemon does not hold, the daemon asks the results routes nothing (`results-reads`) and reads no CI of the head from GitHub (`github-reads`).

After a merge the driver also takes, launches and reports the retro.
The delivered-work path asks only once every task has ended, the retro too, so without that report its silence would prove nothing.

A row that needs a set to outlive its merge first takes the lease `check-states:<issue>` on Dispatch's database, under which Dispatch settles the issue's states.

| row | driven by | read back as |
| :--- | :--- | :--- |
| `failure-told-once` | work and test pass at an open pull request's head; the daemon runs the retro (`retro-runs`); `acme-unit` fails there; the fix that Dispatch opens is reported at the same head and the test passes again; the daemon restarts and reads the issue again | one notice to the implementer (`failure-notice`); the merger stays unready (`merger-unready`); after the restart still one notice and no merger (`told-once-after-restart`) |
| `pass-readies-the-merger` | the same issue; `acme-unit` passes at the same head | the merger is ready (`merger-ready`) |
| `unread-scope-holds-the-merger` | a third planned check, a review; `k3` is `yes`; under the lease, Dispatch owes the set a new basis, and then owes its pull request's scope; the review passes; the lease is freed | the merger stays unready while the set is not current (`not-current`) and while its scope is owed (`scope-unread`); then it is ready (`merger-ready`) |
| `tester-decides-without-ci` | a test in progress when `acme-unit` fails; its pass is reported with the manual check `m1` unrecorded, then `m1` is recorded: `pass` on one issue, `fail` on another | the test waits, then decides as `m1` does (`tester-decision`); the failure is told once; with the fix unreported there is no merger and no close request (`fix-pending`) |
| `no-close-while-a-check-holds` | `acme-unit` failed and its fix was reported; under the lease the pull request merges; only then does the daemon get the issue | every task is done and the set still says `no` (`set-after-merge`); neither path asks for the close (`close-requests`) |
| `both-paths-ask-once-it-passes` | the same with `acme-unit` passed; the proxy holds the close requests until both paths have asked and the driver has labelled the issue | both paths ask (`both-paths-ask`); Dispatch closes on one request and answers every other `already_closed` or `CLOSE_REVISION_STALE` (`one-close`) |
| `dispatch-refuses-without-a-set` | the pull request merges and Dispatch removes the set: with `acme-unit` failed at the merged head on one issue, and with no CI there on another; the proxy holds the close requests as in the row before | both paths ask, and Dispatch refuses each with `CLOSE_CHECK_FAILED` or `CLOSE_CHECK_PENDING`, naming `k3` (`dispatch-refuses`); the issue stays open (`close-state`) |
| `the-architect-asks-again` | the first of those issues; `acme-unit` passes at the merged head; ten seconds; its architect calls `close_root` | no new close request in the ten seconds (`no-close-on-ci`); then a request with a new key at a later revision, on which Dispatch closes the issue (`closed-again`, `new-revision`) |

A key that Dispatch has already answered gets its stored answer again.
The daemon may send such a key again, and no row counts it as evidence.

## Controls

Each is one planted fault in product code, run alone with the driver unchanged.
The named assertion must fail; a setup failure or a failure in another row alone is no evidence.

- `failure-told-once` / `failure-notice`: `tellTaskCheckFailures` takes the check's state from the results route.
  The daemon reads the planted `yes` and sends no notice.

- `failure-told-once` / `failure-notice`: a running retro silences the notice, as a running merger does.

- `failure-told-once` / `told-once-after-restart`: the daemon forgets at its start which failures it told.

- `unread-scope-holds-the-merger` / `not-current`: `scopeCurrent` takes a set whose basis or scope is unread as read.

- `no-close-while-a-check-holds` / `close-requests`: `publishedCheckHolds` takes the check's state from the results route.
  Both paths ask, and the assertion counts each.

- `no-close-while-a-check-holds` / `close-requests`: `Decide` ignores `CheckHolds`.
  The task graph alone asks.

- `no-close-while-a-check-holds` / `close-requests`: `closesDelivered` ignores `publishedCheckHolds`.
  Delivered work alone asks.

- `dispatch-refuses-without-a-set` / `dispatch-refuses`: Dispatch leaves the failed checks out of what blocks a verified close.

- `dispatch-refuses-without-a-set` / `dispatch-refuses`: Dispatch leaves the checks without a standing pass out of it.
