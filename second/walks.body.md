**Outcome:** seven walks over the API's routes can send their requests to a route that only a module declares, and a test holds each of them to it.

**Why:** the walks read their rows, their server and their document from package-level lists. A route of a module was on those lists only where somebody had written it in by hand, and no test showed that a walk reaches a composed route (INFRA-7486).

**Change:**

- **An inventory for each walk.** `routeInventory` holds the routes, the function that registers them on a server, the document, and the rows of each list. `tableInventory` is the table's, and the existing tests pass it. So they send what they sent before.
- **Rows for the made-up module of the mount.** Its operations are there already (`app/scratch/inventoryops`), and no deployment serves them: three operations, two of them at addresses of both versions. This change adds the module's store for the tests and its row in each list. `TestAScratchModuleRouteNeedsNoCentralList` adds its rows to the table's and runs the seven walks. Each walk fails on a composed route that no row covers, and sends its requests to the routes of that module alone, since the walk of its own test sends the table's.
- **The seven walks:** the tour of `/api/v2`, the refused first commits, the rows that a read may write, the nodes that a create stores on `/api/v1` and on `/api/v2`, the reads as of a cut, and the tokens of a cut.
- **`NameProject` of the made-up module answers under `/api/v2` alone.** So Huma reads its request, and the walks cover both ways in which a request is read.
- **Two requests moved into `TestV2RouteTour`:** the refused writer on a key of no issue, and the replay of a command sign-in. They send requests of the table only.
- **The comments that `tools/uncomment` takes out** are gone from the files that this change touches. That is a commit of its own.

**Stays on the table alone:** the walks of requests across projects, of refusals, of resolving ids, of GETs that write, of the box sign-in's approve token, of the conditional reads of `/api/v1`, and of the slugs. The made-up module has no route in their class, so such a walk would pass and prove nothing. `TestTheGoingCatalogueIsTheSameWhereAModuleServesItsRoutes` holds the table of ended routes.

Only tests and the made-up module change. No deployment serves a line of this.

**Proven by:** the seven walks pass with the made-up module's rows, and each of them fails when a fault is planted in that module: see `## Verification`.

**Not proven:** that the walk of the reads as of a cut sees a module's read that ignores the cut. A second planted fault hid that one, so it runs again alone. The walk of the tokens of a cut compares a token's answer with the answer as of the same cut, so it can't see that fault.

## Contract change census

No route, field, answer or refusal changes.

## Verification

Checks: `dispatch results --issue INFRA-10470` at 8579ed212ef93d1f01c60886ab477b4c2e2eeff3

Merges after #22047.

This head stands on #22047 at `8379dd5584f94ddc247e134e4a3708850b3fbf3a`.

JOINRUN

The same change on the mount at `a5a9ec7b4ead`, before it was put on #22047:

- **Green:** `go_vet_linux`, `gazelle_test`, `route_tour_test` (the seven walks with the made-up module), `route_inventory_1_test`, `read_class_drive_test`, `first_commits_1_test` to `first_commits_6_test` and `routes_test_shard_1`.
- **Red:** `routes_test_shard_2`. Every test in it passed. The count of undeclared refusals at its end found `POST /api/v2/projects/{key}/new-named`, a made-up route of `operation_bodies_test.go` in that base. Main declares that refusal since.

Faults planted in the made-up module, on the same base. Only `TestAScratchModuleRouteNeedsNoCentralList` failed, and in each of its seven walks:

| Planted | What the walk says |
|---|---|
| no tour row for `PUT .../scratch-name` | the tour: "the walk did not visit 1 composed routes of its class", with that route |
| a read of a missing project answers 200 | the tour: want 404 `PROJECT_NOT_FOUND` |
| no row of the create on `/api/v1` | the nodes of a create there: that route is not visited |
| no node for the remark | the nodes of a create on `/api/v2`, and the refused first commits: the store refuses the write, and it answers 500 |
| the read updates `projects` | the rows that a read may write: "the window holds update projects, which a read may not write" |
| no row of the read on `/api/v2` | the reads as of a cut and the tokens of a cut: that read has no row |
