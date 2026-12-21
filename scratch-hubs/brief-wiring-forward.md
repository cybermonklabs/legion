# Take the hubs-wiring merge forward to route-form-prep's new head

## Goal

Pull request #10910 (`legion/hubs-wiring`, head `c445d2eb`) puts each Dispatch module's wiring in files of its own: its dependency struct, input struct, boot settings with their setting rows, and server-test fixtures. Read the design whole in `/legion/scratch/tmp/hubs/plan-live.md`, lines 378-394 (the `hubs-wiring` block). It is the rule for every placement below.

Pull request #10759 (`legion/route-form-prep`) lands on `main` first. #10910 will then merge that `main` once. An earlier prepared merge, `d5519ca1`, merged #10910 with route-form-prep as it stood at `602eeebd`. Route-form-prep has since moved to `ba69c45f`, which also carries `main` up to `b1ddce75`.

The jj workspace `/legion/scratch/tmp/ws/wiring` has `@` = `7fea43e8`, a merge of `d5519ca1` and `ba69c45f`. It holds conflicts in 11 files (`jj -R /legion/scratch/tmp/ws/wiring resolve --list`). Resolve every conflict, and place each change that `ba69c45f` brings since `602eeebd` where the hubs-wiring design puts it, including changes that merged without a conflict but landed in a shared file.

## What changed since 602eeebd

Read it with `git -C /legion/scratch/tmp/hubs/c7997 diff 602eeebd6e3e ba69c45f96fa6920265bdb2fdbcf2b838ba1168d -- <paths>`; that clone has both commits. The changes that touch the wiring:

1. A new test setting, `DISPATCH_TEST_GOING_FROZEN_SEARCH` (#11013): `bootConfig.GoingFrozenSearch`, its parse at the end of `resolveBootTestSettings` (`boot_config_testing.go`), its setting row in `settings_local.go` and reader case in `settings_local_test.go`, `api.Deps.GoingFrozenSearch` and `api.DepsInput.GoingFrozenSearch` with the copy in `NewDeps` (`api/server.go`), `routes.AppContextOptions.GoingFrozenSearch` with its copy in `BuildAppContext` (`routes/router.go`), the copy in `cmd/dispatch/startup_services.go`, and `testServerOptions.goingFrozenSearch` with its line in `buildTestServer` (`api/server_test.go`). This is the going module's setting (the card). hubs-wiring already has `boot_config_going.go`, `deps_going.go`, `server_going_state.go` and, where it exists, going's setting and test-server files. Move every piece of it into going's files, the way hubs-wiring placed going's existing settings and dependencies: going's boot struct and its resolver part, going's setting rows file with the reader case beside the row (keep `envoy-dispatch settings`' output order: hubs-wiring keeps each row's place with groups whose `Order` keeps today's order), going's `Deps` and `DepsInput` structs and its part of `NewDeps`, going's exported input struct in `AppContextOptions` and the fill function in `boot_config_going.go`, and going's test-server struct and its part of `buildTestServer`. A git auto-merge left several of these as direct fields of the shared structs (`api/server.go` around lines 160-164, 390-391 and 511-512, `routes/router.go` around 214-216 and 341, `startup_services.go` around 393): move them too.

2. A new test setting, `DISPATCH_TEST_ENVOY_CALL_DEADLINE` (#10687): `bootConfig.EnvoyCallDeadline`, its parse in `resolveBootTestSettings`, its row and reader case, `api.DepsInput.EnvoyCallDeadline`, `AppContextOptions.EnvoyCallDeadline` and its copies. The `Envoy*` fields are shared and stay direct fields of their structs (the design's list of shared fields). Keep each piece in the shared file at its place, next to the other `Envoy*` fields and checks.

3. `routes/router.go` dropped its `randomToken` for `auth.RandomToken` and gained the `clock` import; `routes/BUILD.bazel` gained `//packages/envoy/internal/clock`. Keep both.

4. `settings_github_test.go` lost two `t.Run(...)` lines from the cancel App's reader cases. Keep that removal in whichever file holds those cases after hubs-wiring.

5. `settings_local_test.go` gained reader cases (about 77 lines). Each reader case stays beside its row's file as hubs-wiring arranges them.

6. `server_test.go` gained a comment rename (`xidwindowtest.XidTracer`) and `SearchTermStatsProjects` exported. Keep both wherever that code lives after hubs-wiring.

7. `.dispatch/architecture/dispatch-api.md`: take `ba69c45f`'s `depends_on:` line and `d5519ca1`'s `paths:` line.

Read the whole diff of `packages/envoy/cmd/dispatch`, `packages/envoy/internal/dispatch/api/server.go`, `server_test.go`, `deps_*.go`, `testserver_*_test.go` and `packages/envoy/internal/dispatch/routes/router.go` between the two commits, and handle any other wiring change it holds the same way.

## Generated files

`packages/envoy/internal/dispatch/api/BUILD.bazel`, `packages/envoy/internal/dispatch/routes/BUILD.bazel` and the generated sections of `packages/envoy/.golangci-boundaries.yml` are written again by Gazelle and `dispatch-modules write` in a build Job after you finish. Resolve the two `BUILD.bazel` files by taking `ba69c45f`'s side whole (`jj -R /legion/scratch/tmp/ws/wiring restore --from ba69c45f96fa 'root:<path>'` is one way). In `.golangci-boundaries.yml`, keep `d5519ca1`'s edits to the hand-written rules and exclusions (hubs-wiring moved per-file exclusions of `boot_config*.go` to follow the code that imports their packages), keep `ba69c45f`'s edits, and take `ba69c45f`'s side inside the generated sections.

## Limits

- Edit only files in `/legion/scratch/tmp/ws/wiring`. Do not commit, describe, squash, run `jj new` or push. jj records your edits in `@` by itself.
- This pod is shared and small. Do not compile `internal/dispatch/api`, `cmd/dispatch` or `internal/dispatch/routes`, or anything that imports them: no `go build`, `go vet` or `go test` of them. `gofmt -l` and `gofmt -d` on the files you edit are fine. A build Job compiles and tests your result afterwards, so read each call site carefully: a field you move must be read through its new struct everywhere (a promoted field of an embedded struct keeps its name in selectors and composite-literal keys under Go 1.27, so most readers need no edit).
- Guides: `AGENTS.md`, `packages/envoy/AGENTS.md`, `packages/envoy/cmd/dispatch/AGENTS.md`.
- Comments say why, and only where the code cannot show it. A comment never restates the code, narrates the change, records history or an incident, quotes a Dispatch issue or leaves a TODO. Keep main's comments with the code they describe when you move it.
- Name no Dispatch issue key in any file.

## Done when

- `jj -R /legion/scratch/tmp/ws/wiring resolve --list` lists nothing, and no file holds a conflict marker.
- `gofmt -l` prints nothing for the Go files you edited.
- Your report lists, for each of main's changes above, the file and function or struct where it now lives; each judgment call with its reason; and every file you edited.
