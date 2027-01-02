# Part F: delivery, GitHub and the graph census

Read `local://c1-part-common.md` first; it applies here.

**Worktree and branch:** `/legion/scratch/tmp/c1-delivery`, branch `legion/INFRA-7303-c1-delivery`, scratch branch `legion/INFRA-7303-c1-delivery-scratch`.

**Paths (under `packages/envoy/internal/dispatch/` unless named whole):**
- `delivery/deploy_attribution_repair.go`, `delivery/deploy_current.go`, `delivery/deploys.go`, `delivery/parent_pull_requests.go`, `delivery/groups_testhooks.go`, and their tests in C1 (`deploy_lock_order_test.go`, `lock_waits_test.go`, `parent_pull_requests_test.go`), with `delivery/BUILD.bazel`;
- `github/snippets.go`, `github/lock_waits_test.go`, `github/BUILD.bazel`;
- `githubsend/allowances.go`, `githubsend/BUILD.bazel`;
- `graphcensus/backfill_fence.go`, `graphcensus/orphans.go`, `graphcensus/projects_backfill.go`;
- `packages/envoy/cmd/dispatch/merge_bot_results_runtime_test.go`;
- in `store/pool.go`, `QueueExec`'s return of the queued query, which `delivery/groups_testhooks.go` uses to track its take in the batch (part G+H's `legion/store.go` uses it later too).

**Registry names your callers need that part A left out** (start from these): `LockDeliveryChangeLog`, `LockGitHubSnippetCache`.

**What C1 does here, which stays:** it moves 1 of C1's 11 raw calls onto its row: `deploy_attribution_repair.go`'s change-log call. After your part, the registry search finds no CALL line in these files; if it finds one C1 did not move (for example in `delivery/changes.go`), move it onto its row too and tell me. Keys, modes and scopes as C1 has them.

**Main moved here too:** #21032 changed the `github-snippet-cache` row's `Guards` (part A carries it in `families.go`) and the snippet cache's code; INFRA-7423's slices may meet these takes. Keep main's behaviour and put C1's takes on top, each with its key and mode.

**Checks of your own, at your head on the build cluster:** the delivery, github, githubsend and graphcensus test targets, `cmd/dispatch`'s `merge_bot_results_runtime_test.go` target, and the api keyed-write guard. Then the control of the search: put `deploy_attribution_repair.go`'s call back to its raw SQL in a local copy (not committed), and show that the registry search prints it there and not at your head.

**Body:** **Change** names the takes that moved onto rows. **Not proven** names what no test here reaches.
