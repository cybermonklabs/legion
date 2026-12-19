# Brief: each module's wiring in its own files

## Goal

Three hand-written hubs of the Dispatch server take edits of every module: the dependency wiring of `packages/envoy/internal/dispatch/api/server.go` (`Deps`, `DepsInput`, `NewDeps`, the `server` struct), the boot settings of `packages/envoy/cmd/dispatch/boot_config.go` (`bootConfig` and its resolvers), and the server-test fixtures of `packages/envoy/internal/dispatch/api/server_test.go` (`testServerOptions` and `buildTestServer`).
After this pull request, a new field of one module's dependencies, input, boot settings or test fixtures edits only that module's files.
No behaviour, answer, setting row or test changes: it is a reshaping of structs and of where their wiring code lives.

## Workspace

- jj workspace `/legion/scratch/tmp/ws/wiring` (main `b53a7a8dc628`). Absolute paths; `jj -R /legion/scratch/tmp/ws/wiring` for jj.
- Writable: `packages/envoy/internal/dispatch/api/**` (the files this brief names, the new module files, and the test files whose literals change), `packages/envoy/cmd/dispatch/**` (same), and the few other packages whose `api.DepsInput` or `api.Deps` literals set a moved field (`internal/dispatch/routes/router.go` and the ones the census lists), plus the `BUILD.bazel` files Gazelle writes for them.
- Commits: you may commit only on a scratch bookmark `legion/hubs-wiring-scratch` (`jj -R … bookmark set legion/hubs-wiring-scratch -r @-` after `jj commit`), and push only that bookmark (`jj -R … git push --bookmark legion/hubs-wiring-scratch --allow-new`), so a build Job can clone it. Never create or push any other bookmark. Commit messages: a conventional commit subject, no issue key. The implementer makes the pull request's own commit.
- Scratch under `$TMPDIR` (mktemp -d), never in the workspace.

## Read first

- `AGENTS.md`, `packages/envoy/AGENTS.md`, `packages/envoy/cmd/dispatch/AGENTS.md`, `docs/testing.md` and `docs/testing/a-test-in-internaldispatchapi-internaldispatchdocs-or-the-daemons-internalintake-runs-beside-the-others.md`.
- Module ids are the module notes' names, `.dispatch/architecture/dispatch-<id>.md` without `dispatch-` and `.md`.
- A scout's assignment of every `Deps`, `DepsInput`, `bootConfig` and `testServerOptions` field to a module: `local://hubs-go-research.md` (sections 5 to 7) and the literal census `local://hubs-literal-census.md`. Read both with the `read` tool. Settle each `[J]` by the field's users.
- `/legion/scratch/tmp/rt/legion-remote-test.md`, "Ordinary modes" and the `--sh` lines, for build Jobs.

## Change

1. `Deps` and `DepsInput`. Shared fields stay direct: `Store`, `Identity`, `AgentTokens`, `Docs`, `Events`, the `Envoy*` fields and `Envoy`, `Clock`, `Logger`, `Metrics`, `Origins` and the origin inputs, `TestHooksEnabled`, the test clocks, and any other field every module reads or that names no module. Every other field moves to its module: per module a file `api/deps_<module>.go` with an unexported struct embedded in `Deps`, an exported struct embedded in `DepsInput` (packages outside `api` write `DepsInput` literals), and a plain function (not a method: methods of embedded structs are promoted and would clash across modules) that builds the module's `Deps` part from the input. `NewDeps` keeps its shared steps and calls each module's function in today's order (platform's steps, then github, then architecture, which needs github's client, as today). Fix each keyed literal that sets a moved field (the census: `NewDeps`'s, four test literals of `Deps`, about twelve of `DepsInput`).
2. The `server` struct: it already embeds one state struct for each concern (`server_*_state.go`). Move each of its remaining direct fields that belongs to one module into that module's state struct (or a new state file of that module), keeping `deps` and `lifetime` direct.
3. `bootConfig`: per module a file `cmd/dispatch/boot_config_<module>.go` with a struct embedded in `bootConfig` and that module's part of `resolveBootCore`, `resolveBootTestSettings` and `resolveBootFeatures`, called from them in today's order (`resolveBootConfig` keeps its three phases). The settings table of `boot_config_testing.go` takes `&boot.X`, which keeps working through promotion. Fix the 12 keyed literals that set a moved field. Shared settings (database, listen addresses, NATS, web, file store, pool, envoy, process heartbeat and the like: the platform module's) stay in `boot_config.go`.
4. `testServerOptions`: per module a file `api/testserver_<module>_test.go` with a struct embedded in `testServerOptions` holding the module's fields (with their doc comments), and a function that applies its part to the `DepsInput` that `buildTestServer` builds, to `deps` after `NewDeps`, and to `served` after `register`: the three blocks of `buildTestServer` (the `DepsInput` literal's module fields, the `deps.X =` lines, the `served.X =` lines) move into those functions. `settle`, `identity` and `documentClock` stay direct fields (tests of many modules set them), with the platform fields (`store`, `clock`, `logger`, `tracer`, `testHooks`, `envoyURL`, `envoyTimeout`, `lifetime`, `metrics`, `files`, the live-socket clocks and the like). Every keyed literal that sets a moved field changes to name its module's struct (`testServerOptions{searchOptions: searchOptions{embedder: e}, clock: c}`): the census counts 447 such literals in 162 files. Make that change with a throwaway `go/ast` rewriter under `$TMPDIR` (it rewrites only composite literals of type `testServerOptions`, moving each moved key into its module's nested literal and keeping the others and their order), run gofmt, and report its command and the count it changed. Do not hand-edit those literals one by one.
5. Order the fields inside each module struct as they stood, keep each field's doc comment with it, and keep `buildTestServer`'s order of side effects (the module functions run where their lines ran).

## Proof (each one run, output in your report)

- In the pod: `gofmt -l` over the changed packages prints nothing; your rewriter's count; `git diff --stat` summary.
- In a build Job (never in the pod: these compile `internal/dispatch/api`), at your pushed scratch commit, with `/legion/scratch/tmp/rt/legion-remote-test.sh --ref <40-hex> --out "$TMPDIR/<name>.log" --mem 12Gi --deadline 3600 --sh '<command>'` (call it with no pipe; exits 64, 65, 70, 75 are the runner's own: read the guide):
  - `go -C packages/envoy build ./... ` is too broad; run `go -C packages/envoy vet ./internal/dispatch/api/ ./cmd/dispatch/ ./internal/dispatch/routes/` and `go -C packages/envoy vet` of each other package whose literal you changed (vet compiles the tests too).
  - `go -C packages/envoy test -count=1 -run '^(TestNewDepsRefusesNoDocumentService)$' ./internal/dispatch/api/` and `go -C packages/envoy test -count=1 -run '^TestSettings' ./cmd/dispatch/` (find the exact test names of the settings table and the boot resolvers in `cmd/dispatch/*_test.go` first and name them), each `-v`, each named test listed as PASS.
  - From `packages/envoy`, `go run ./cmd/dispatch settings` at your commit and at `b53a7a8dc628` give the same output (two runs, or one `--sh` that builds both trees; diff them).
- At most two Jobs at once. Read each log before a rerun.

## Limits

- Shared pod: nothing that compiles `internal/dispatch/api` or `cmd/dispatch` runs in the pod; one compile at a time otherwise.
- Comments: "Comments and guides hold what the code cannot show, such as an outside constraint or a reason that a reader might undo. A comment never restates the code, narrates the change, records history or an incident, quotes a Dispatch issue or leaves a TODO: delete such a line where you find it. A link to an outside source, such as an upstream bug, stays. Evidence and history go to Dispatch, commits and pull requests." Each new struct gets a one-line doc comment that says which module's part it holds and nothing more.
- No issue key in any file or commit message.
- Report: the module of each moved field (a table file under `$TMPDIR`), each judgment call, the rewriter's command and counts, each Job's command, exit and log path, the final scratch commit id, and any departure from this brief with its reason.
