
**Proven by:** the four tests of the issue's check and three tests of the races beside them, run on the deployment's runner at this head (`## Verification`), and the route tour, in which the database refuses each graph write that does not hold its trees.

**Not proven:**

- That two writes of one project never wait for each other. A move and a status change still do: each takes the owner lock of its project, because each can change the project's delivery order.
- How often a write under load answers `503 WRITE_CONFLICT`. A marked write never waits for a row that it computes, so a move of a large tree whose issues are written all the time can meet one in each of its three runs. Production's `envoy_dispatch_write_conflicts_total` will show it.
- The live test of the daemon that serves Dispatch of block schema 23 (`TestQualifiedReferencesAcrossTwoDispatchBuilds`) compiles and did not run. It needs that earlier build.
