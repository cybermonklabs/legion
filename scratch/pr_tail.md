## Contract change census

Searches: `rg` over this repository, and GitHub code search over the owners `cybermonklabs`, `theorem-labs` and `sjawhar`, for `deployment-issue-dependencies`, `dispatch-issue-dependencies-deployment`, `tree_lock_conflicts_total` and `qualified-need floor`. Only files of this repository match.

- **The advisory key `dispatch-issue-dependencies-deployment`.** Takers until now: `treelocks.Lock` and five functions of the database. None is left (`TestNoWriteWaitsForTheOldDependencyLock`). The release before still takes it shared, which nothing meets any more.
- **The advisory key `dispatch-priority-members`.** `priority_members_lock`, `priority_members_lock_shared`, `priority_members_trigger_lock` and the new `dependency_trees_hold` take it. Every writer that does not set `dispatch.dependency_locks` keeps its mode.
- **The series `envoy_dispatch_advisory_lock_*{lock="deployment-issue-dependencies"}`** end. No dashboard, alert or program in the searches reads them.
- **`envoy_dispatch_tree_lock_conflicts_total`** keeps its name and labels. Its help text says what it counts now.
- **The reader floor of `server_processes`.** Its writers are `processes.admit` and `processes.RefreshSchema`, which pass the block schema of their build, and test fixtures. Each fixture names version 25 now, or goes past the floor's trigger because the test is about a process or a block schema from before it. The words of the refusal change; only tests read them.
- **`503 WRITE_CONFLICT`** can now come from the commit of a graph write. Each route that commits one already declares it and answers it with `Retry-After: 1`.
- **Rollout:** any order. The migrations run before the new build serves, and the build before keeps working on them (the two-build tests).
