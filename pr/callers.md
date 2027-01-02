**Outcome:** Legion's daemon and `legion rank-readers` read their project from Dispatch at the three addresses under `/api/internal`, so the old addresses of `/api/v2` can go. A daemon also goes on while Dispatch can read no order of its project.

**Why:** the four calls that these programs make today go with Dispatch's old request decoder on 6 January (INFRA-10582). #22664 brings the addresses that take their place.

**Change:**
- The daemon reads the order in which its issues start from `GET /api/internal/projects/{key}/work`. It no longer calls `rank-order` or `POST …/delivery-rank`.
- Where Dispatch can read no order, the same answer holds the ranks of the open issues, and the daemon orders its line by them. It did not start before with such an answer; now it does. The `rank:` line of `legion state` names the code and the reason of Dispatch.
- Where Dispatch leaves the rank of one issue of the line unread, the daemon takes no rank for that line, as it does today: the line keeps the places that it has without a newer rank, and the issue stays in it.
- The daemon reads the tasks of other projects' issues that its teams hold from `GET /api/internal/projects/{key}/held-tasks`. A 404 there is a read that failed. Before, the daemon took it for an empty list.
- `legion rank-readers` lists the projects and reads the block of each from `GET /api/internal/projects/{key}/admission-block`. Only `404 ADMISSION_BLOCK_NOT_FOUND` means that a project has no block. Any other refusal is `UNKNOWN`, exit 3. What it prints and its exit codes stay as they are.

**Proven by:** a daemon and a Dispatch server of this tree on real Postgres and NATS, on the build cluster.
- `scripts/e2e/delivery-rank.sh --rollback` passes. A daemon reads the order of its project and stores its admission block, and `legion rank-readers` then reads that block: exit 1 and the project's name for a block from before the deploy time, `CLEAR` for a later one, and `UNKNOWN`, exit 3, for a Dispatch with no project and for a refused token (steps `c-release-read-stale`, `-clear`, `-no-list`).
- `TestComposedOutsideScopedWakeReachesWorkerReceipt` passes: a daemon reads the held tasks at the new address before it wakes the worker. With an address that Dispatch does not serve, it fails.
- The tests under "Verification" cover each answer. What ran, and where, stands there too.

**Not proven:** `legion rank-readers` and the daemon against production, which does not serve the three addresses yet. One real run of `legion rank-readers` follows when it does, before this merges; its output goes here.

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

What ran on the build cluster:
- **The callers' whole list:** the tests of `packages/daemon` that this change reaches and those of `packages/envoy` that read its files pass at `aaa7c195ac`, but for two groups.
  - `cmd/legion:codex_child_shell_test` and `cmd/legion:codex_guard_routing_test` need user namespaces, which those machines do not give. They run at `1312523ae3` on a machine that gives them; the result follows here.
  - One new test of this change expected the wrong place. Its repaired form, `TestALineWithAnIssueWhoseRankIsUnreadKeepsItsPlaces`, passes three times of three at `1312523ae3`, and fails when the code ranks the unread issue last.
- **The server's tests that the last changes reach:** every test of `packages/envoy/internal/dispatch/api/tests/legion`, `delivery`, `issues`, `routes` and `sight`, and the checks of `packages/envoy/checks`, pass at `caa24eaddd`, which has the same server as the head. 14 targets ran into their time limits on a machine that took about twice the usual time, and pass in a second run at `1312523ae3`. The test that the block comes from one snapshot fails when the read stands in none: it then gets the block of after the change.
- **`go vet`,** with the tags `e2e` and `testhooks`, and `//:gazelle_test` pass.
- After `aaa7c195ac` only that test, the server's two tests named below, a sentence of `packages/envoy/ARCHITECTURE.md` and one line in each of two reads of the server changed.

The server's tests of the three reads gain what the second review of #22664 asked for: a whole admission block in the comparison with the old list, more callers in the comparison with the old addresses, and a change of the block after each read of the caller (`packages/envoy/internal/dispatch/api/tests/legion/project_admission_block_test.go`, `…/delivery/project_work_test.go`).

`TestComposedOutsideScopedWakeReachesWorkerReceipt` (`internal/daemon/composed_workflows_take_live_test.go`) waits for the daemon's call of the held tasks, so its address changes here. No script and no CI job runs it. It ran by hand at `1312523ae3`, with a NATS server of this tree, and passed. With the daemon's address changed to one that Dispatch does not serve, it failed: "timed out waiting for the executing daemon's initial grant census".

Checks: `dispatch results --issue INFRA-10582`, at `1312523ae3d9d65067d886e5116c4f92905d9d96`.
