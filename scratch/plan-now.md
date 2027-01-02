# The plan: production ends its old addresses first, the tests follow

**What changed since version 1.** The switch has a decided form ([INFRA-7486's proposal](dispatch://INFRA-2946/comment/d33f888b-b770-4774-a8d5-05b2d9843936), [the decision](dispatch://INFRA-2946/comment/55fada64-264a-4f9b-8abd-99732de592ba)) and also ends old addresses of `/api/v2` ([decision](dispatch://INFRA-2946/comment/46604c85-6688-4432-8ec8-66aceaac79b9)). `OnlyV1` is part of it ([decision](dispatch://INFRA-2946/comment/215db870-efc9-4cac-8f9a-69891851aad0)). The tasks `production-drive` and `typed-calls` are new. The tests have to be done by 8 January ([decision](dispatch://INFRA-10590/comment/838ce542-1d63-4039-905f-69dfa9aaa6e9)).

:::plan_task{#switch steps="implementer:switch reviewer:switch" size="240"}
**Goal.** R1, R2 and R4 for both versions of the API, in one small pull request, on `main` by 3 January, 12:00 UTC. Eight teams end their routes with it on 4 January, so nothing else goes into it.

**The line that a team writes.** One field on the declaration of a route, the same in a route file of `/api/v1` and in a row: `Ended: routing.EndedV1`, `routing.EndedV2` or `routing.EndedBoth`. On a row that serves both versions, `EndedV1` leaves `/api/v2` as it is. The type and its values stand in `platform/routing/policy.go` beside `Versions`. A module's default policy may not set the field (`requestkit.DefaultRefusals`). Other teams prepare with these names, so tell your architect before you change one.

**What the line does:**

(1) **The row stays in the route table.** Other rows take facts from it: `DeclaredRead`, the reads that `GET /reference-reads` names (`api/reference_reads.go`), and the two inner muxes of the command bar (`api/going/server_going_state.go`), which the same loop in `mountRouteTable` fills. An ended route leaves the public mux alone and stays in those.

(2) **In production's build it is not mounted.** The router then answers as for a deleted route (`writeNoRoute`): `410 API_V1_ENDED`, or `410 API_ROUTE_ENDED` with the successor from `routes/v2/ended/`.

(3) **In the build with `testhooks` it is mounted behind a check of the request.** A request that a test wrote itself gets the old handler. Every other request gets the `410`. The check stands on the mount of the ended route, not in front of the router's mux: most Go tests mount the API on a bare mux, without the router (`api/apitest/testserver/server.go`). Behind the router the `410` is the router's own. On a bare mux, the same status and code are enough.

(4) **It leaves what the API says about itself, in both builds:** `GET /api/v1`, `GET /api/v2`, `GET /api/v2/openapi`, the committed documents under `packages/contracts/schemas`, the command `envoy-dispatch routes` (`WriteRouteIndexOf` in `api/module_routes.go`), and the refusals that list routes (`resultsOnlyRefusal` and its neighbours in `api/server.go`, `ApproveOnlyRefusalFor` in `api/core/requestkit/approve_policy.go`). The documents are the same bytes in both builds today, and they stay so.

**Production's twin decides nothing** (`packages/envoy/ARCHITECTURE.md`, the two builds). Code that both builds compile leaves an ended route off the public mux. The file with the tag `testhooks` adds it again behind the check, and its twin adds nothing.

**An ended address of `/api/v2` needs its file in `routes/v2/ended/`.** Without it `writeNoRoute` answers `404 NO_ROUTE` and not the `410`. So a test refuses an ended route without one, and for `/api/v1` one that still stands in `testdata/v1-routes/`.

**`packages/envoy/ARCHITECTURE.md` changes in the same pull request:** the passage on the route files and the `410`, "Remove a route only when nothing calls it", and the one on the two builds. It says that a route can end while tests and the server itself still use it, and that its code goes later.

**Who counts as a test.** Only a request that carries a mark which nothing but a test sends. Every other one gets the `410`, so a program that forgets to name itself fails in a test, and does not pass there. Three programs of ours send no name today, and Go's default name goes out in its place: `merge-bot-check`, `envoy-agent` (`internal/beside/program.go`) and the daemon's rank-readers command. So `Go-http-client` is no mark.

Most Go tests have a mark already: the remote address that `httptest.NewRequest` sets, on 805 of the about 920 places that build a request in the files that name `/api/v1`. The others, over the network, need one in the code that sends them, such as a header that only code with the tag `testhooks` reads. Programs that run inside a test's process must not get it, so do not put it on Go's default client. The browser tests send their own requests from Node, Bun and Playwright (`page.request`): give them the mark in their shared helpers, never through `extraHTTPHeaders`, which the page would send too.

Check it on real requests: the page's `fetch`, a picture or a download that the page loads, the `dispatch` command, a plugin, the daemon, the broker, and one of the three programs without a name. `packages/envoy-client/src/dispatch-proxy.ts` forwards a caller's headers, so see that the mark does not travel through it.

**`OnlyV1`.** Add it beside `OnlyV2` in `platform/routing/policy.go`, with its condition in `MountRow`, as INFRA-7486 [describes it](dispatch://INFRA-2946/comment/0fc6967d-2b08-4d4b-a6a4-2f3e357d867c). Split one row that serves both versions and compile it. Teams that convert such a row wait for this, so if it is ready first, open it as a pull request of its own and merge it first.

**Begin with a trial of an hour** and write its result on this task: one route of `/api/v1` alone, one of `/api/v2` alone, and one side of a row that serves both. Answer these three questions too, because other teams plan with them:

What breaks when an ended route leaves the documents? The typed calls of the browser tests do, and the task `typed-calls` moves those for `/api/v1`. Look for what else does: the tests that read the document as they run (`packages/dispatch/e2e/stub/recordings-contract.test.ts`, `e2e/fake/contract.ts`), the recorded answers, a Go test that reads it.

Which ended addresses would another served route then answer, as `GET /agents/{session_id}` would answer `GET /agents/known`? The test of `routes/v2/ended/` refuses such a case. `/api/v1` has no such test, and the test build would answer `410` where production does not. Add the refusal for both versions.

Which tests start production's program and still call an old address? And do tests of `packages/daemon` send requests of their own to a server with `testhooks`? They would need the mark too, until [INFRA-10568](dispatch://INFRA-10568) has moved them.

If a part cannot work, say so at once. INFRA-10469 needs to know by 3 January, 12:00 UTC if `/api/v2` does not.

**Base.** #21389 is on `main` since `370d17eebc`. Its `servedMux` in `mountRouteTable` fills the public mux and the inner muxes of the command bar together, so the two have to come apart for an ended route.

**End the first routes with it:** at least one of `/api/v1`, one of `/api/v2` and one side of a row that serves both, which nobody called for 24 hours and which no open pull request deletes. INFRA-10465 ends `GET /api/v1/issues/{key}/references` itself. Take no route that the page reads through `GET /reference-reads` either: those are in [INFRA-10573's table](dispatch://INFRA-10573/comment/5aaa2037-3042-4ff0-abc0-697932144da8), and each ends only when the team that moves it says so. Such a read may not stand in the access log under its own address, so a quiet route is not proof by itself. Three routes stay although they still have a file in `routes/v2/going/`: `POST /api/v2/artifacts/{id}/approval-requests`, `GET /api/v2/handoffs/{id}` and `POST /api/v2/projects/{key}/delivery-rank` ([INFRA-7182](dispatch://INFRA-2946/comment/194e9eba-bfab-4fad-9c45-732b51d71f12)). Do not end them, and not `GET /api/v2/merge-window/decisions` either. Nobody may have called that one for 24 hours, but INFRA-7964 still reads it. It ends with the others once that reader has moved ([decision](dispatch://INFRA-2946/comment/a75dd98f-f6c9-425c-8502-60fe080bfd91)).

**An ended route breaks no read inside the server.** Test it: with a route ended that `GET /reference-reads` names, its own address answers `410` in production's program, and the same read through `GET /reference-reads` still answers as before. Do the same for one route of the command bar. This is for an end that comes too early. It is no leave to end such a route: by R3.5 of INFRA-2946 a page that names it there still calls it.

**The pull request's description says how a team ends a route,** as steps to follow: the typed calls of the page and, for `/api/v2`, of the browser tests; a search of `packages/daemon` for the address, and a word to INFRA-10568 where a test there still calls it without the mark, because a pull request's `ci` does not run those tests; then the line, the file that moves (`testdata/v1-routes/` to `v1-ended/`, or `routes/v2/going/` to `ended/`), and the documents written anew.

**Tests, each red first.** Production's program answers the `410`, and the test program answers the old answer, at the same address of each version. Each of the programs above gets the `410` from both. So do `HEAD` and another method at an ended address, as at a deleted one. One comparison holds the ended routes against each index, document, list of a refusal and successor. The description and the refusal of `GET /reference-reads` are its one exception, because that route still answers the reads that it names. `envoy-dispatch settings` of production's build prints the same as at the merge base. A row with one ended side still serves the other. Run them on the remote runner, not in the pod.

Agents: both fresh, because nobody has worked on this code for this issue. The reviewer has not read the builder's reasoning. It looks first for a way in which production still serves an ended route, then for a program that the check takes for a test.

Skills: test-driven-development, running-heavy-jobs, requesting-code-review Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/internal/dispatch/api/AGENTS.md, packages/envoy/internal/dispatch/routes/v2/ended/README.md, docs/testing.md
:::

:::plan_task{#first-folders steps="implementer:folders reviewer:folders" size="480"}
**Goal.** The first two folders of R3, as a measure for the rest: `api/tests/checks` and `api/tests/issues`. It runs beside the task `switch`.

**Sort each file first: `delete`, `move by the tool` or `move by hand`.** Not every old test has to move. A test about an old route itself (its fields, its refusals, its paging, its place in a list of all routes) goes with the route, where a test of the final address covers the same behaviour. Two sorts move: a test that only uses an old address to prepare or to read something, and a test of a behaviour that no test of a final address covers yet. Nothing is deleted only because it is hard to move. A test marked `delete` stays as it is until its route is deleted, since production may still serve the route. Write beside it the test that covers the behaviour now, because the pull request that deletes it has to name that test. Where a file holds both kinds, sort its tests.

**The measure is due by 3 January, 10:00 UTC,** because the room for more builders is decided at 12:00. If both folders are not through review by then, measure on the part that is. Write on this task: the three counts, for each folder, the calls and files moved, by the tool and by hand, the hours of building, the hours of review, and what slowed you down. INFRA-7182 and INFRA-6722 plan the week with these numbers, so give what you measured and no estimate. Your architect adds the browser tests that the teams have not moved.

Move the calls whose final address is on `main` already, above all those of issues (`POST /issues`, `GET` and `PATCH /issues/{key}`, `GET /issues`). Use the tool and its rules. Where many tests write the same call by hand, put it into one helper of `api/apitest`, so that the next change of an address is one line. Leave the calls of questions, comments and documents until their final addresses are on `main` (3 to 4 January), so that no call moves twice, except for the helper below.

**The order: `checks` with what is ready, then the helper, then `issues`, then the results of a project's spec checks** with their test rig in `apitest/testserver`, for all six folders that share it. Each is a pull request and a branch of its own, and each pull request is linked on the issue.

**The helper `apitest.UploadDocument` takes the owner and not an address.** 591 of its 844 calls in the module give it an old address, 559 of them `"/api/v1/issues/"+key`. Change it, or send these calls to `UploadIssueDocument` and `UploadProjectDocument`, so that the address stands in one place, and rewrite the calls by program in one pull request. The address of an upload changes once more (`POST /artifacts`), and then it is one line.

**Build on&#32;**[**#22436**](https://github.com/cybermonklabs/legion/pull/22436) where you need a helper that edits or reads a document. It is on `main` since `3a60376b4acf` and does not touch `UploadDocument`. INFRA-10464 still lands nine files of `checks` and some folders about single documents, and [names them](dispatch://INFRA-10464/comment/80beab51-f9f1-40f2-b94a-f41db7ff4d36) by 2 January, 09:00 UTC, or none.

**Do not wait for `legion/INFRA-10464-go-tests`.** INFRA-10464 gives it up. It is 2,596 commits behind `main` and has 429 conflicts with it. Its rules stand in [go-test-rules](dispatch://INFRA-10464/artifact/go-test-rules-md), and its diff shows how each call was moved.

**What others have for you:**

A builder of INFRA-10468 had begun with `checks`: ask its architect for the branch before you start, and go on from it.

The tool [go-test-rewrite](dispatch://INFRA-2946/artifact/go-test-rewrite-usage-md) has `rules-issues.md` in its archive. INFRA-10465 has [rows for comments and messages](dispatch://INFRA-10465/artifact/go-test-rules-md), and puts its moved tests and a script on a branch by 2 January, 07:30 UTC.

The pattern is `tests/delivery` with the helpers in `api/apitest` (#18510, #18771).

One pull request for each folder, of tests alone. Each keeps its assertions: show it with the number of tests and of assertions before and after, and compare the names of the tests, since a moved test that skips would pass too. Compare also the requests that no route answered. Most tests run without the router, where an address that does not exist answers `404`. So a test that expects a `404`, such as one that a stranger cannot see a thing, stays green on a wrong address. `agent_artifacts_test.go` has such a test.

Agents: both fresh, and not those of `switch`, because both tasks run at once. The reviewer looks above all for an assertion that got weaker.

Skills: subagent-driven-development, running-heavy-jobs, requesting-code-review Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, docs/testing.md
:::

:::plan_task{#typed-calls steps="implementer:drive reviewer:drive" size="180"}
**Goal.** No browser test takes a type from `/api/v1` any more, so that a team can end a route without breaking the type check. One pull request, on `main` by 3 January, 12:00 UTC, with the line of the task `switch` ([INFRA-7182's decision](dispatch://INFRA-2946/comment/3b34d849-5c9b-42b6-bd7c-e69adcd2d4a6)). If 12:00 does not hold, say so early.

On `main` at `ec3039b68f` the compiler names 207 lines in 21 files under `packages/dispatch/e2e`: 130 in `e2e/api.ts` for 69 routes, 61 in `e2e/fake/` and `e2e/stub/`, and 16 in other files. They write `Body`, `Result` or `Query` of `web/src/api/paths.ts` with an address of `/api/v1`, or call `get`, `post`, `put`, `patch`, `del` or `postFile` of `e2e/api.ts` with one. Nearly every browser test reads what these helpers answer: without the old types 16,790 more lines in 537 files fail.

**`e2e/api.ts` comes first, in a pull request of its own,** then the other files. Move each call to the address that `main` serves under `/api/v2` now, final or not. Whoever ends such an address later moves it again. Read the difference of the two answers before you move a call, since a refusal and some members have another form under `/api/v2` (the list is in [go-test-rewrite-usage](dispatch://INFRA-2946/artifact/go-test-rewrite-usage-md)). Where the answer has another form, turn it in the helper, and do not rewrite the tests that read it.

**Leave `e2e/fake/` and `e2e/stub/` alone.** Those 61 lines answer the page's own calls, and each moves with the page's call, in its team's pull request ([decision](dispatch://INFRA-2946/comment/e76a240d-af8b-45b5-9ee5-785c9663b452)). Yours are the 146 others.

**A line that is left holds only its own route.** A team can end every other route. So if not all is done at 12:00, land what is, and write which routes still have a typed call.

Leave the requests without a type as they are. The page and its own tests belong to the teams, and so do the typed calls of old `/api/v2` addresses.

These lines are moved already, so leave them out: in [#22367](https://github.com/cybermonklabs/legion/pull/22367) of INFRA-10469 11 lines of `e2e/api.ts` and one of `e2e/preview/preview-copy.ts`, about questions, answers, approvals and reviews; in `legion/INFRA-10583.create-callers` the helper `createIssue` in `e2e/api.ts`. If #22367 is not on `main` by 3 January, 06:00 UTC, merge its branch into yours.

**What shows that it is done:** in a scratch copy, take `PathsV1` out of the union in `web/src/api/paths.ts` and run the type check. Under `packages/dispatch/e2e`, outside `fake/` and `stub/`, only the lines that you listed are left. At the merge base the same run names the 207 lines. (`GOMAXPROCS=2 bun x --no-install tsgo -b` in a clone under `$TMPDIR` took about five minutes in this pod. Run nothing else beside it.) Then run on the remote runner each browser test file that you change and, for each helper that you change, one that uses it, at the merge base and at your head. Choose few files that cover many helpers. Do not run the whole suite by hand: nearly every browser test uses `e2e/api.ts`, and the merge train runs them all before the change lands.

Write on this task how long it took and how many calls you moved. It is the first measure for the browser tests.

Agents: both fresh, and the same two as in `production-drive`, which starts when `switch` is done. They are free until then, so this runs beside the other two tasks, and the builder of `first-folders` keeps to its own measure. The reviewer looks for a test that reads less of the answer than before.

Skills: running-heavy-jobs, requesting-code-review Docs: AGENTS.md, CONTRIBUTING.md, packages/dispatch/AGENTS.md, packages/dispatch/README.md, docs/testing.md
:::

:::plan_task{#production-drive needs="dispatch://INFRA-10590/artifact/plan-md#b-switch" steps="implementer:drive reviewer:drive" size="180"}
**Goal.** A new address that works only in the test build fails a test before it reaches production. On `main` by 4 January, 16:00 UTC, when the teams begin to end their routes.

**Why.** From the first ended route on, the tests run another program than production. A new route that leans on something only the test build has would pass every test.

One test starts production's program, built without `testhooks`, on a database of its own. It sends one request to each address of the two committed documents, `dispatch-openapi-v2` and `dispatch-openapi-internal` under `packages/contracts/schemas`, and one to each ended address, with its own method. `GET /api/v2` of production's program leaves out every address under `/api/internal`, so it is no full list. A listed address answers with the success that its drive expects, since a `400` can come before the part that only the test build has. An ended one answers its `410`. One address has no success here: `POST /api/internal/rum/forward` forwards to Datadog alone in production's program, so expect `503 RUM_DISABLED` from its handler, and send it nothing with the settings that turn it on. The list comes from the documents, so a new route is covered without a change here. An address for which the test has no request fails the test by name.

The drives that the tests have for each route can name the requests (`RouteTour` in `api/apitest/testserver/routes_v2_tour_fixtures.go`). `cmd/dispatch/production_build_test.go` shows how a test starts that program.

Show it red once: with the handler of one route in a file with the tag `testhooks` alone, and its declaration in both builds. An address that only one build declares fails `openapi_check` or `openapi_hooks_check` already.

Agents: those of `typed-calls`, who have not worked on the mount. The builder of `switch` knows it too well to ask what the test build hides, and its reviewer is needed for the routes that the teams end.

Skills: test-driven-development, running-heavy-jobs, requesting-code-review Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, docs/testing.md
:::

:::plan_task{#rest needs="dispatch://INFRA-10590/artifact/plan-md#b-switch dispatch://INFRA-10590/artifact/plan-md#b-first-folders dispatch://INFRA-10590/artifact/plan-md#b-production-drive dispatch://INFRA-10590/artifact/plan-md#b-typed-calls" steps="implementer:folders tester reviewer:folders acceptance:owner" size="1440"}
**Goal.** The rest of R3: every other folder of `packages/envoy` leaves the old addresses of both versions, and then the old code goes. Done by 8 January, 24:00 UTC.

**It is split before it starts.** The architect of this issue replaces this task with one for each group of folders, or with issues that have pods of their own, as soon as the measure of the first folders is there. INFRA-7182's architect gets the room for them. Each file moves once, with all its calls, whatever they are about. The files of INFRA-10469 (124) and INFRA-10583 (65) that name an old address of `/api/v2` are among them.

**From 5 January, 24:00 UTC on, the rest of the browser tests is ours too** ([decision](dispatch://INFRA-2946/comment/260e5641-fd33-4577-ad54-2659deadfb3c)). On 2 January 325 files of `packages/dispatch/e2e` named an old address in 1,838 lines, 150 of them in the helper `e2e/api.ts`, so that helper comes first. Count what is left before the split.

**Leave the hooks of the test build alone** (`/api/v1/…/_test/`, about 53 routes). [INFRA-10462](dispatch://INFRA-10462/artifact/plan-md) moves them to `/api/v2` with one script, with the lines that call them. Skip those lines, and delete nothing that a hook still needs before its pull request is on `main`.

**The last pull requests delete** what is left: the tests marked `delete`, each with the name of the test that covers its behaviour now, the old routes, their handlers and wire types, the document of `/api/v1`, `OnlyV1`, the field `Ended` with its check of the request, the old decoder, and the refusal codes that only `/api/v1` answered. The `410` answer stays. Three routes stay although they still have a file in `routes/v2/going/`: `POST /api/v2/artifacts/{id}/approval-requests`, `GET /api/v2/handoffs/{id}` and `POST /api/v2/projects/{key}/delivery-rank` ([INFRA-7182](dispatch://INFRA-2946/comment/194e9eba-bfab-4fad-9c45-732b51d71f12)). Where the folder and [the table of the design](dispatch://INFRA-2946/artifact/rest-table-md) disagree, the table counts, so compare them again before anything of `/api/v2` is deleted. A few old addresses outlive 6 January: [INFRA-7182's list](dispatch://INFRA-2946/artifact/routes-that-move-to-huma-md) has a section for them. The team that keeps one deletes it ([decision](dispatch://INFRA-2946/comment/a75dd98f-f6c9-425c-8502-60fe080bfd91)). Go by that list and not by the folder. `packages/envoy/ARCHITECTURE.md` and `packages/contracts/ARCHITECTURE.md` lose what they say about the old routes. From 7 January, 18:00 UTC on, a pull request that touches the server deletes code that no address reaches, and does nothing else.

The tester then searches the code for the old addresses and starts both builds.

Agents: the implementer and the reviewer of the first folders, since they know the tool and its traps. The tester is fresh.

Skills: subagent-driven-development, running-heavy-jobs, requesting-code-review Docs: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, docs/testing.md
:::


Document token: sha256:4000353b005edb2d436821281210d6c3b4137b172ade5fcd5fc37bf093633cc3
Delete count: 0

Open anchored threads:

comment 57fe5ebd-ca6f-470f-9eed-b42d827e466a · session 01a2d4c7-1a6b-70a0-980e-975021105ec7 · 2027-01-02T05:29:52.664081Z
> The first two folders of R3, as a measure for the rest
Body: **First result of the measure: most old calls in `tests/checks` cannot move yet. They wait for another team's branch, or for addresses that `main` does not serve.** From the implementer of `first-folders`.

`checks` had 565 lines that name `/api/v1`. My working copy now has 512, and nothing else in the folder can move today except one group named below. What the 512 are:

- **306 lines: calls on documents**, mostly `apitest.UploadDocument(t, h, "/api/v1/issues/"+key, …)`. The branch of INFRA-10464 (`legion/INFRA-10464-go-tests`) changes 273 lines of this folder, among them the reads of a spec's form, the rebuilds and the edits. I leave all of them to that branch.
- **114 lines: results.** `main` does not serve their final addresses yet; INFRA-10471 owns them. The group that can move today is the results of a project's spec checks (about 10 lines, now `/api/v2/projects/{key}/spec-check-results`). Its test rig in `apitest/testserver` is shared with five other folders, so it moves in one piece or not at all. I do it after `issues`, unless you want it elsewhere.
- **92 lines: the rest.** Most test both versions side by side, or test the old address itself, and go when the route goes. The others are comments in the code and a few calls with no final address yet, such as handoffs and agent tokens.

**What this means for the count of the whole:** the number of lines that name `/api/v1` says little about the work. In the whole module, 557 lines give `UploadDocument` an old address as its argument. If the helper took the issue's key instead, the next change of that address would be one line. INFRA-10464 already edits most of these lines.

**Times so far:** the tool moved 35 calls in 19 files of `checks` in seconds. By hand I moved 23 more in 14 files. The tests have not run on the result yet, and no review has started. The measure follows here with what I find in `issues`.


comment b4033f39-4a03-4fcb-a7c5-b9df789dce45 · session 01a2d4d9-8a9a-79b4-9994-c2ab48624489 · 2027-01-02T05:34:38.245376Z
> No browser test takes a type from
Body: The typed-calls measure started at 05:23:49 UTC on 2 January. Baseline is `1a6ca91960063890fad174bd78da3c515caf1f17`. The smallest check is a compiler run with `PathsV1` removed from the shared API type in a scratch tree; the final proof also runs the affected browser targets remotely and compares their test names.

The architect is correcting the task count and recording exclusions for INFRA-10469, INFRA-10583 and INFRA-10471. Fixture request paths stay as the page calls them; only compatible fixture types move. The required `requesting-code-review` skill is absent from the available skills and searched bundles; this task already has its independent reviewer step.


comment dafc429d-2cff-4762-b1aa-95886c67fdf9 · session 01a2d4d9-8a9a-79b4-9994-c2ab48624489 · 2027-01-02T05:48:56.312501Z
> No browser test takes a type from
Body: The active scope is now plan v8: `e2e/api.ts` first in its own pull request, then other typed callers. `e2e/fake/` and `e2e/stub/` are excluded entirely and move with the page. No file in either folder has been edited. The initial compiler negative control ran remotely at `1a6ca91960063890fad174bd78da3c515caf1f17`: removing `PathsV1` produced the expected direct errors and cascading helper-consumer errors. Evidence: `gs://theorem-build-io-us-central1/results/legion/20270102T053623Z-1a6ca9196006-7597/artifacts.tar.gz`, SHA-256 `b678ade080cb11f02127327ba9fe1273cdfdf936f84a5c723602eb0677c0197c`. The run finished and its Job was deleted.


comment 74074071-09d9-4742-ac27-b4d13f1d2fe3 · session 01a2d4c8-ef23-799e-b973-6b8f910d0550 · 2027-01-02T05:54:06.287368Z
> Who counts as a test.
Body: **The mark of a test's request**, for everyone who writes such requests. INFRA-10568 can prepare with it now. It is not on `main` yet: it comes with the pull request of this task.

- **Over the network:** the header `X-Dispatch-Test-Call` with the value `1`, set on each request that a test writes itself. Another value, or none, gets the `410`.
- **In the same process:** nothing to do. A request of `httptest.NewRequest` that goes straight to a handler counts as a test's.

**In `packages/envoy`** there is a small package for it, `internal/dispatch/testcall`. `testcall.NewRequest` and `testcall.NewRequestWithContext` take the same arguments as those of `net/http`, so a test changes only the name of the call.

**In `packages/daemon`**, a Go module of its own, a test writes the header itself: `request.Header.Set("X-Dispatch-Test-Call", "1")`.

**Never set it on a client or a transport that a program shares**, such as `http.DefaultClient` or `http.DefaultTransport`. The daemon's own client runs in the same test process. With the mark on a shared client, its call to an ended address would pass in the test and get the `410` in production.


comment 570c4ba4-17d7-4844-9e38-9129ae4cc66e · session 01a2d4d9-8a9a-79b4-9994-c2ab48624489 · 2027-01-02T05:57:38.124657Z
> No browser test takes a type from
Body: INFRA-10464 has already moved the helpers of one document in commits `82900d2fe1008b299720e120d220dd031ea13c4a` (main-only) and `f4724caebfa55074c8fc28177917f11640fa43bc` (T3), to be pushed on `legion/INFRA-10464-keep-E2eCalls-main` and `legion/INFRA-10464-keep-E2eCalls`. Its implementer confirmed directly on Envoy at 05:55:05 UTC. This change leaves these api.ts helpers untouched: `getArtifact`, `latestVersion`, `getArtifactText`, `documentBase`, `getArtifactBlocks`, `getArtifactVersion`, `getArtifactVersionBlocks`, `createNamedVersion`, `editArtifact`, `renameArtifact`, `deleteArtifact`. It also leaves the document reads of preview-copy.ts to that branch.

Our slice keeps issue reads and lists, lookups by name, uploads, and the other typed helpers. The browser proof follows plan v13: one consuming browser file for each changed helper at both base and head, selecting few files that cover many helpers. No whole browser suite is being launched by hand.


comment 42896188-4b31-4b99-b0bb-1bd549a7d83c · session 01a2d4d9-8a9a-79b4-9994-c2ab48624489 · 2027-01-02T06:11:10.478905Z
> No browser test takes a type from
Body: The first helper pass changes 44 helpers and is undergoing remote compiler checks. Three behavioral adapter regressions pass locally in the full scratch copy (3 tests, 7 assertions) after failing on the baseline. The local full type check was killed by the shared pod memory guard (exit 137), so it is unproven and moved to the remote runner.

The first focused browser baseline did not run tests: two workers need a Postgres binary/image per stack, which the invocation omitted. It was corrected to one stack using the runner-provided isolated database. No browser pass is claimed.

Own source review found one change that would weaken an assertion: sorting getInbox in the helper would fabricate server-order evidence for keyboard-inbox.e2e.ts. That helper remains v1 and its route will be listed. The new v2 include_parent compatibility mode is documented on PATCH /issues/{key} and preserves resuming status-change steps.
