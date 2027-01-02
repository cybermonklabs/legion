**Outcome:** Legion's daemon and `legion rank-readers` read their project from Dispatch at the three addresses under `/api/internal`, so the old addresses of `/api/v2` can go. A daemon also goes on while Dispatch can read no order of its project.

**Why:** the four calls that these programs make today go with Dispatch's old request decoder on 6 January (INFRA-10582). #22664 brings the addresses that take their place.

**Change:**
- The daemon reads the order in which its issues start from `GET /api/internal/projects/{key}/work`. It no longer calls `rank-order` or `POST …/delivery-rank`.
- Where Dispatch can read no order, the same answer holds the ranks of the open issues, and the daemon orders its line by them. It did not start before with such an answer; now it does. The `rank:` line of `legion state` names the code and the reason of Dispatch.
- Where Dispatch leaves the rank of one issue of the line unread, the daemon takes no rank for that line, as it does today: the line keeps the places that it has without a newer rank, and the issue stays in it.
- The daemon reads the tasks of other projects' issues that its teams hold from `GET /api/internal/projects/{key}/held-tasks`. A 404 there is a read that failed. Before, the daemon took it for an empty list.
- `legion rank-readers` lists the projects and reads the block of each from `GET /api/internal/projects/{key}/admission-block`. Only `404 ADMISSION_BLOCK_NOT_FOUND` means that a project has no block. Any other refusal is `UNKNOWN`, exit 3. What it prints and its exit codes stay as they are.

**Proven by:** @@PROOF@@

**Not proven:** @@NOT@@

Chain: this stands on #22664 (`legion/INFRA-10582.project-calls` at `0ee247d02530ed1451bf01505536115a34993cb5`). It is ready for review. The merge train holds it until production serves the three addresses, since a daemon that calls them before that reads no order.

## Contract change census

| Contract | Producer | Readers | What changes for them |
| --- | --- | --- | --- |
| The three addresses | Dispatch's server, in #22664 | the daemon (`internal/dispatch/project_work.go`, `task_workflow.go`) and `legion rank-readers` | they call these in place of `rank-order`, `delivery-rank`, `outside-task-grants` and `admission-blocks` |
| `admission.rank.noOrder` of `GET /legion/v1/state`, new | the daemon | `legion state`, and who reads the daemon's state | contract entry `20270102050941_rank-without-an-order`: a caller below it gets the state without the member |

- **The old addresses stay** and answer as before. Releases of the daemon before this one call them.
- **Search for a caller that is left:** `git grep -nE '/(rank-order|delivery-rank|outside-task-grants|admission-blocks)\b' -- packages/daemon packages/pi-legion packages/pi-envoy packages/claude-envoy packages/pi-shared plugins scripts skills docs`. No program of this tree calls the four old addresses any more. What it still finds:
  - `delivery_rank_proxy_live_test.go` records the calls of an earlier release of the daemon, which it starts (`c-no-setting-reader`).
  - `delivery_rank_across_live_test.go`, the site's pages and a skill scenario name `POST /delivery-rank`, the rank of any issues, which is another call, or describe the server.
- **Order of the rollout:** #22664 in production, then this, then a release of the daemon, then the deletion of the old addresses.

## Verification

| What must hold | Test, under `packages/daemon/` |
| --- | --- |
| The order, its absence and each answer that the daemon cannot use | `internal/dispatch/client_test.go` |
| No 404 is an empty list of held tasks, or a project with no work | `internal/dispatch/client_test.go`, `internal/daemon/rank_order_read_test.go`, `internal/daemon/task_outside_test.go` |
| The daemon starts, and orders its line, while Dispatch can read no order | `internal/daemon/boot_rank_order_test.go`, `internal/daemon/unread_rank_order_test.go`, `internal/admit/rank_test.go` |
| A line with an issue whose rank is unread keeps its places, after an order and after ranks | `internal/daemon/unread_rank_order_test.go` `TestALineWithAnIssueWhoseRankIsUnreadKeepsItsPlaces` |
| `legion rank-readers`: each answer, each refusal, a redirect and a token that Dispatch repeats | `cmd/legion/rank_readers_test.go` |

@@RUNS@@

The server's tests of the three reads gain what the second review of #22664 asked for: a whole admission block in the comparison with the old list, more callers in the comparison with the old addresses, and a change of the block after each read of the caller (`packages/envoy/internal/dispatch/api/tests/legion/project_admission_block_test.go`, `…/delivery/project_work_test.go`).

`TestComposedOutsideScopedWakeReachesWorkerReceipt` (`internal/daemon/composed_workflows_take_live_test.go`) waits for the daemon's call of the held tasks, so its address changes here. No script and no CI job runs it. @@COMPOSED@@

Checks: `dispatch results --issue INFRA-10582`, at `@@HEAD@@`.
