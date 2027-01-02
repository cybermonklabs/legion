# Approvals carried by a forward merge

Run `CHECK_STATES_E2E_CASES=approval-forward-carry bash scripts/e2e/check-states.sh`.
The group uses the real Dispatch server with its verification writer, results route and merge window, the listener, the daemon, a run-owned database and broker, the GitHub stand-in, and the real `dispatch` CLI under bun, so the checkout needs `node_modules`.
The conflict worker is the real `merge-window` binary built from the checkout; it serves a real git origin of `acme/legion`, and Dispatch reaches it through `DISPATCH_MERGE_WINDOW_WORKER_URL` as production does.
Every commit of a row is a real commit in that origin: clean merges of `main`, a merge that resolved a conflict, a merge with an added edit, a merge of three parents and ordinary commits.
The group's project is `ACME`.

Each run files an issue of its own and opens its Legion pull request (`legion/<key>`) at H1.
The issue's Verification document holds `k1`, a manual check, and `k3`, a check the CI job `carry-unit` proves.
The daemon's records go through Dispatch's routes under the daemon's credential: the open design gate, a plan of steps whose tasks `a` and `b` the reviewer's step of task `r` attests, the implementer's run of task `a` naming the pull request, the reviewer's attestations of `a` and `b`, and the architect's acceptance (task `accept`, role `acceptance`, acting through the architect's session, end commit H1).
An agent records `k1`'s pass at H1 with `dispatch result`, and CI's runs of `ci` (the window's required job) and `carry-unit` at H1 pass.
Each run starts with a stored decision at H1 that passes with every record at H1, and a `Dispatch verification` success at H1 whose summary names that decision's revision.

Each row runs three times, with the window's readiness:

- `absent`: the pull request is a draft and the window stand-in does not hold it; the merge bot's window judges every open pull request that is not a draft, so the window runs nothing at H1.
- `held`: the row `holder` opens, first, an issue whose pull request ranks above every run, changes `carry/contested.txt`, and passes the window; each held run's H1 changes that file too, and the window's run at H1 is titled `Held by #<holder>`.
- `ready`: the stand-in holds the pull request approved at its head, and the window's run at H1 is a success.

Before the row reads a new head, `main` moves: the driver pushes a commit to `main`, delivers GitHub's `push`, and waits until Dispatch reads `main` there as the carry's base.
At each new head the agent carries `k1`'s pass from H1 with `dispatch result --carried-from H1 --reason "no change since H1 reaches an input of this check"`, as spec R41 asks, except where the row says it records none.
Each decision is read through `GET /api/v2/verification`, and each run through the stand-in's record of the writer's runs: the run at a head reads the verdict of the stored decision whose revision its summary names.
Before each row the rig deletes Dispatch's resolved check-run write attempts (`merge_window_post_attempts`, `check_run_post_attempts`), as Dispatch does once each is an hour old: Dispatch holds the window's and the writer's check-run writes to 480 an hour per installation, and the group's rows spend that in minutes, after which the writer would hold every later row's run back for the rest of the hour.

| Row | Input | Assertions |
| :--- | :--- | :--- |
| `k3-form` | Read `CHECK_STATES_CUT_MERGE_COMMIT`. | Empty: no head under test holds the cut, so `k3` takes the pre-cut form. Set: `git rev-parse --is-shallow-repository` answers `false` (after `git fetch --unshallow` where it answered `true`), and `git merge-base --is-ancestor <cut> HEAD` exits 1; exit 0 fails the row, since the cut's form needs a seed Dispatch this group does not start, and any other exit is an error. |
| `holder` | Open the holder's issue and pull request, record `k1`'s pass and the assignee's acceptance, pass CI. | The window's run at the holder's head is a success. |
| `carry-clean` | H2 merges `main` with a merge whose tree is the one `git merge-tree --write-tree` writes of its parents; CI passes at H2. Then H3 merges `main` the same way. | At H2 and H3 the decision passes: the attestations `a/r.1` and `b/r.1` and the acceptance are at H1, carried from H1 by `forward_merge_only`; `k1` is at the head, carried from H1 by `agent`; `k3` is CI's at the head. The issue holds only the two attestations of H1, and the decision counts the acceptance of H1. Each head has a run of its own, not H1's, that reads success. |
| `carry-resolved-conflict` | H1 and the new `main` change one file; H2 merges `main` and resolves the conflict. CI fails at H2, then a later CI run passes there. | After CI's failure the decision misses `k3` alone, with the attestations and the acceptance carried from H1 by `base_merges_only`, and the run reads failure. After CI's pass the decision passes the same way as `carry-clean`, with `base_merges_only`, and the run reads success. |
| `edited-merge` | H2 merges `main` cleanly and adds an edit in the merge commit, so the re-merge writes another tree. CI fails, then passes. | As `carry-resolved-conflict`. |
| `three-parents` | H2 merges H1, the new `main` and the `main` before it. | The decision misses exactly the attestations of `a` and `b` and the acceptance, each naming that the record at H1 does not reach H2 by merges of `main` alone. After a new review run, its attestations and the architect's acceptance of H2, the decision passes with those records at H2. |
| `merge-needs-a-record` | H2 merges `main` cleanly; no result or carry of any check at H2; CI passes. Then the agent carries `k1` with the reason `the merge changes no file that k1 drives`. Then H3 merges `main` cleanly with no record. A second run records a fresh pass of `k1` at H2 in place of the carry. | Before the carry the decision misses `k1` alone, still counting the attestations and the acceptance of H1 by `forward_merge_only`; the issue holds no new attestation; `dispatch results --issue <key> --json` lists one result of `k1`, at H1; `dispatch results --issue <key> --check k1` is refused. After the carry the decision passes, naming H1 as `k1`'s source, and the stored pass of `k1` at H2 holds `carried_from` H1 and the observed text `carried from <H1>: the merge changes no file that k1 drives`. At H3 the decision misses `k1` again. In the second run the decision passes on `k1`'s own pass at H2. |
| `agent-pass` | H2 is an ordinary commit, with new attestations and the architect's acceptance of H2; CI passes. Then the agent carries `k1`, tries to carry `k3`, and records a fail of `k1` at H2. | Before the carry the decision misses `k1` alone. After it the decision passes, with `k1` carried from H1 by `agent`. `dispatch result --check k3 --carried-from H1` is refused `CHECK_PROVED_BY_CI`. After `k1`'s fail at H2 the decision misses `k1` alone. |
| `base-merges-absent` | H2 is the merge of `carry-resolved-conflict`, read by the worker built at `89493d705a1e72927e50315e787e43960f7f2f08`, which answers with no `base_merges_only` key. | The decision misses exactly the attestations and the acceptance, each naming the carry unread: `the conflict worker's answer has no base_merges_only`. |
| `old-worker` | H2 is the merge of `carry-clean`, read by the worker built at `a28e45060da25a728d72016f478d9ae1c6783778`, which answers with no `conflict_merges` list. | The same three items, each naming `the conflict worker's answer has no conflict_merges list`. |
| `retro-push` | H2 is an ordinary commit with no new records. | The same three items, each naming that the record at H1 does not reach H2. |
| `worker-unread` | H2 merges `main` cleanly but is not in the origin, so the worker answers the range with an error. A second run stops the worker before its H2 merge reaches Dispatch. | The same three items, each naming the carry unread: `the conflict worker answered <error>`, then `the conflict worker did not answer`. |
| `needed-task-own-pr` | Not the shared start: a plan whose own task `t1` of #70 needs `t2`, attested by step 1 of task `test` (tester) and of task `r` (reviewer). #71 opens at H3 and a daemon run of `t2` names it; `main` moves; #70 opens at H1, a two-parent merge of `main` into H3, and a daemon run of `t1` names it. `t2`'s attestations name #71 at H3, `t1`'s name #70 at H1; the architect accepts H1, `k1` passes and CI passes at H1. | The first decision at H1 passes: `t2/test.1` and `t2/r.1` are at H3, carried from H3 by `forward_merge_only`; `t1/test.1`, `t1/r.1`, the acceptance, `k1` and `k3` are at H1. The first run at H1 reads success. |
| `needed-task-own-pr/third-task` | As `needed-task-own-pr`, but the daemon run that names #71 is of `t3`, a task no own task needs. | The decision at H1 misses exactly `t2`'s two attestations (`task t2: step 1 of task test has no attestation record at H1`, and the same for task `r`), and the run at H1 reads failure. |
| `own-task-other-pr` | As `needed-task-own-pr`, but the daemon run that names #71 is of `t1`; `t2`'s attestations and `t1`'s reviewer attestation name #70 at H1, and `t1`'s tester attestation names #71 at H3. | The decision at H1 misses exactly `task t1: step 1 of task test has no attestation record at H1`, and the run at H1 reads failure. |

In every run, the run at each new head is the writer's own run at that head, with its own id.
`report-no-carry` belongs to another task's change and is not in this group.
The last three rows start with no run at H1, so the first decision at H1 is the one under test.

## Controls

Plant each fault alone in product code; do not change the driver or its fixtures.

| Row | Fault | Required failure |
| :--- | :--- | :--- |
| `carry-clean` | The writer posts no run at a head where a confirmed run of its own stands at another head of the same pull request, so H1's run stands for H2. | `h2-run` finds no run at H2. |
| `carry-clean` | The writer posts no run at a head after a pull request's first until the window's success stands there. | `h2-run` finds no run at H2 in the absent and held runs. |
| `carry-resolved-conflict` | Read the worker's `base_merges_only` as false. | `h2-ci-failure` finds the attestations and the acceptance missing. |
| `edited-merge` | The worker takes main 08b377c8's rule: a two-parent merge whose clean re-merge writes another tree reads `base_merges_only` false. | `h2-ci-failure` finds the attestations and the acceptance missing. |
| `three-parents` | Carry every range the worker answered, whatever `base_merges_only` reads. | `h2-unreached` finds the decision passing. |
| `base-merges-absent` | Read a missing `base_merges_only` key as true. | `h2-unread-resolution` finds the decision passing. |
| `retro-push` | Carry wherever `conflict_merges` is empty although `forward_merge_only` is false. | `h2-unreached` finds the decision passing. |
| `old-worker` | Drop the guard on a missing `conflict_merges` list. | `h2-unread-answer` finds the decision passing. |
| `worker-unread` | Take a refused or unanswered worker request as forward-merge-only. | `h2-error` finds the decision passing. |
| `agent-pass` | Let Dispatch count `k1`'s pass at an earlier head of the pull request at its head, whatever the worker answers. | `h2-needs-k1` finds the decision passing. |
| `merge-needs-a-record` | Let the check read count `k1`'s pass at H1 at H2 where the worker answers `forward_merge_only`, as `carryManualChecks` in `packages/envoy/internal/dispatch/api/gate_results.go` does at main af7f83d9. | `h2-needs-k1` finds the decision passing. |
| `merge-needs-a-record` | Let Dispatch write a copy of the newest pass of each manual check at the head it reads, where the head has no result of it. | `h2-needs-k1` finds the decision passing. |
| `merge-needs-a-record` | Let the merge of `main` drop the records of H1: count an attestation or acceptance only at the head. | `h2-needs-k1` finds the attestations and the acceptance missing. |
| `needed-task-own-pr` | Count a needed task's attestation only where it names #70, as for an own task. | `h1-pass` finds `t2`'s attestations missing. |
| `needed-task-own-pr/third-task` | Count a needed task's attestation that names any pull request. | `h1-fail` finds the decision passing. |
| `own-task-other-pr` | Count an own task's attestation on the pull request a daemon run of that task names, as for a needed task. | `h1-fail` finds the decision passing. |
