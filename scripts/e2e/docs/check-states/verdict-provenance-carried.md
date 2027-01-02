# Provenance of carried approvals

Run `CHECK_STATES_E2E_CASES=verdict-provenance-carried bash scripts/e2e/check-states.sh`.
The group uses the same real-process stack as `approval-forward-carry`: the real Dispatch server with its verification writer, the listener, the daemon, a run-owned database and broker, the GitHub stand-in, the real `dispatch` CLI under bun, and the real `merge-window` conflict worker built from the checkout over a real git origin of `acme/legion`.
The group's project is `ACME`.

The row starts as each `approval-forward-carry` run starts, with the window's readiness absent: at H1 of a Legion pull request, the reviewer's attestations of tasks `a` and `b` (step 1 of task `r`, acting through the reviewer's session), the architect's acceptance (task `accept`, acting through the architect's session), `k1`'s pass and CI's pass of `k3`.

| Row | Input | Assertions |
| :--- | :--- | :--- |
| `carried-disposition` | Move `main`, merge it into H1 cleanly as H2, which the worker answers `forward_merge_only` with an empty `conflict_merges`; the agent carries `k1` from H1; CI passes at H2. | The writer's run at H2 reads success and its summary names a revision. `GET /api/v2/verification?repo=acme/legion&number=<n>&revision=<r>` answers that decision at H2 for the issue. It counts `a/r.1` and `b/r.1` at H1 with the source `session <reviewer session> (step <review step>, plan generation 1)` and the details `task a, step 1 of task r, pass` and `task b, step 1 of task r, pass`, and the acceptance step at H1 with the source `session legion-daemon:ACME, acting through <architect session> (task accept, plan generation 1)` and the detail `role acceptance, passed`; each is carried from H1 by `forward_merge_only`. No attestation or acceptance is counted at H2. `dispatch verification --repo acme/legion --pr <n> --revision <r>` prints `revision <r>`, the decision at H2, and a counted line for each of the three records with `(carried from <H1>: forward_merge_only)`. |

## Controls

Plant the fault alone in product code; do not change the driver or its fixtures.

| Row | Fault | Required failure |
| :--- | :--- | :--- |
| `carried-disposition` | Count each carried attestation and acceptance as a new record at the head: commit the head, no carried source. | `h2-pass` finds the records at H2 and not carried. |
