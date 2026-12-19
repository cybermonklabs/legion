## hubs's plan

Spec: dispatch://INFRA-7486/spec@v27, R14 (and R8, R22 for each part). Checks: dispatch://INFRA-7486/artifact/verification-md@v11, c-hubs, c-unchanged and c-landing, each at the heads the table below gives. The architect's decisions that bind this plan: dispatch://INFRA-7486/comment/461366ef-53ff-4ac6-8ee0-5c95dff15d7e (the guide waits for #7055; no map for `D/api/search.go`; the first map on main is a split that moves no package) and dispatch://INFRA-7486/comment/207233b5-f00b-4eaa-bf0f-3d4d9fae2a7e (no issue key in a part's branch, title, body or commits). Facts read at main `b53a7a8d` on 2026-12-19.

The parts. Each is one pull request from its own branch, linked nowhere on the issue, with no issue key and no `Dispatch:` trailer. The implementer opens it as a draft, marks it ready when its checks pass, records its number and head in a comment on the issue, and sends the architect that comment's link for `assign_review`. This issue's reviewer reviews it at its head and records its checks there. The architect enqueues it. A map's part starts from a main that holds the parts it waits for.

| Block | Branch | What lands | Waits for |
| --- | --- | --- | --- |
| `hubs-carry-glob` | `legion/hubs-carry-glob` | the carry's glob destination beside the shared file, and the Go splitter and joiner (hand) | nothing |
| `hubs-apicode-groups` | `legion/hubs-apicode-groups` | `apicode/codes.go` and `conditions.go` with each mixed `var` block cut into one block per module (hand) | nothing |
| `hubs-wiring` | `legion/hubs-wiring` | each module's dependency struct, input struct, boot settings and server-test fixtures in its own file (hand) | nothing |
| `hubs-split-model` | `legion/hubs-split-model` | map: `D/model/model.go` into `model_<module>.go` | #7997, `hubs-carry-glob` |
| `hubs-split-codes` | `legion/hubs-split-codes` | map: `apicode/codes.go` into `<module>_codes.go` | #7997, `hubs-carry-glob`, `hubs-apicode-groups` |
| `hubs-split-conditions` | `legion/hubs-split-conditions` | map: `apicode/conditions.go` into `<module>_conditions.go` | #7997, `hubs-carry-glob`, `hubs-apicode-groups` |
| `hubs-guide` | `legion/hubs-guide-readers`, `legion/hubs-guide-split` | only where a section that one module owns remains in `C/README.md` once #7055 merged: its readers' hand edit, then its map | #7055 |

The first of the three maps to merge is the first map on main, and its replay of open heads proves the carry (461366ef). `D/api/search.go` gets no part: every declaration in it is the search module's (461366ef, 2).

**Where a heavy run goes.** As route-form's plan says ("Where a heavy run goes"): every command that compiles `D/api` or `C/` (a build, `go vet`, a test, `envoy-dispatch openapi --check`, `envoy-dispatch settings`, `envoy-dispatch routes`), a carry, a replay of open heads, `TestRegistryMoves` and each scratch-commit control runs at a pushed commit through agent-infra's `legion/remote-test/legion-remote-test.sh` in a Job of namespace `builds`; a carry in a Job of `--class build-nosandbox --mem 12Gi` with the carry script of route-form's plan (Bazelisk from `.github/ci-tools.yaml`, `legion-carry` built from the Job's `origin/main`, or from #7997's merge once it has merged). In the pod: a `go test` of a `tools/` package, a build, vet and test of `D/api/apicode` or `D/model` alone (neither compiles `D/api`), gofmt, `git grep`, `git diff`, and one named Bazel target with the pod's bounds.

**Records.** `dispatch result` per check and head, as route-form's plan says ("Records"), each with its negative control. A part's record line goes into the issue comment that records it, never into the pull request's body.

:::plan_task{#hubs-carry-glob serves="dispatch://INFRA-7486/spec#b-r-hubs" parent="dispatch://INFRA-7486/artifact/plan-md#b-hubs"}
**The carry's glob destination, with the Go splitter and joiner (hand).** Skills: `skill://test-driven-development`, `skill://legion-fast-feedback`. Docs: `tools/moves/README.md`, "A file split".

A `file_split` destination may be a glob in the shared file's own directory (`pkg/model/model_*.go`): only its last segment holds `*`, `?` or `[`, no `**`, and it does not select the shared file. `checkSplitMap` (`tools/moves/internal/transform/split.go`) refuses, as `bad-move-map`, a glob destination elsewhere, a glob in another segment, `**`, a pattern that selects the shared file, and a glob in `sources`. The files a glob destination selects are the tracked files it matches in that directory, the shared file excluded, in path order: each reader that today reads "the files under the destinations" reads them (the already-split check, the occupied check, `MapEntries`, `Rejoin`, the whole-file merge, settle). `writesInto` (`internal/carry/whole.go`) counts a later map's write that a glob destination selects.

`tools/moves/gosplit/split.go` and `join.go`: single-file programs, standard library only, `//go:build ignore`, which a map copies into its registry directory. `go run split.go -local <module prefix> <table> <shared path>`; the joiner takes the same arguments. The table is one line per run, `<part file> <start declaration>` (`-` keeps the run in the skeleton); a part may hold several runs, in file order, so a file whose modules interleave splits with no reorder. The skeleton keeps a `//carry:part <part file>` line in each run's place and the import declaration that its own code uses; each part file is `package <name>`, its imports and its runs, and compiles on its own. Both rebuild the import declaration in one canonical form (standard library, other, `-local`; each group sorted) and the splitter refuses a shared file whose imports are not in that form, so the join gives back the exact bytes. A part whose header or run count no longer matches fails the join, so the carry merges that map entry by entry.

README: "A file split" states the glob destination and its refusals, and a subsection states the Go splitter and joiner.

Tests, each failing before its code: `transform/split_test.go` (a split beside the package's other files leaves them alone; a selected file the split does not write is refused; an entry outside the glob is refused; each new `bad-move-map` row); `carry/split_test.go` (a carry across a glob split, entry by entry and merged whole; a later map that writes a selected path gives NOT MERGED WHOLE); `gosplit`'s own test (join(split(x)) == x on a fixture with several runs of one part, `-` runs, a grouped block, a method run, named and blank imports and a local variable that shadows an import name; the skeleton splits to itself; skeleton and parts compile together; each refusal); and one carry test that applies a map using the two programs and carries a branch's edit inside a run to its part.

Small case: the named tests, `go -C tools test ./moves/<pkg> -run '<names>'`, in the pod. Full check once: the part's CI (`//tools/moves/...` targets).

The architect asks the carry's tree for a reader of this pull request (918fc2ca). It overlaps #7997 in `writesInto`, `split.go` and the README: whichever merges second takes the other forward.

Checks at its head: c-unchanged (it changes no server file: `git diff --stat` against its merge base lists only `tools/moves/**`, so the entry trees and the index are the base's; recorded with that diff as the proof).
:::

:::plan_task{#hubs-apicode-groups serves="dispatch://INFRA-7486/spec#b-r-hubs dispatch://INFRA-7486/spec#b-r-landing" parent="dispatch://INFRA-7486/artifact/plan-md#b-hubs"}
**The grouping edit of `apicode` (hand).** Skills: `skill://legion-fast-feedback`, `skill://running-heavy-jobs`.

`D/api/apicode/codes.go`: 7 of its 12 `var` blocks mix modules (116-513, 518-546, 550-594, 646-704, 723-735, 738-774, 881-1009 at `b53a7a8d`). `conditions.go`: 19 of 29. Each mixed block becomes consecutive blocks of one module each, in module-id order, each block's names in their present order, each block with a doc comment that reads true for it alone. Codes and conditions that the platform module owns stay in the base files with the machinery (`Code`, `declare`, `All`, the constructors, `Condition`, `Refusal`). No name, constructor call, status or condition text changes.

`All()` returns codes in declaration order, which the edit changes. Its readers build maps (`api/openapi.go`, the `x-refusal-codes` writer) or use the order only for which code a clash message calls earlier (`apicode/codes_test.go`); the record names each reader.

R22: before it enters the queue, the open pull requests whose files include `codes.go` or `conditions.go` (from the census of open pull requests, every page of each one's files) are replayed across it in a Job (`git merge-tree` of the part's head merged as the queue would, with each open head), each result recorded; the implementer comments to the architect of each head it breaks, with the conflicting hunks, and the record links each comment (c-landing).

The later maps' tables (`<part file> <first declaration>` per run) are written from this edit and kept with the maps.

Small case: `go -C packages/envoy build`, `vet` and `test -count=1` of `./internal/dispatch/api/apicode/` in the pod; a script that compares the multiset of `name = expression` pairs at the base and the head prints no difference. Full check once: the part's CI, and in a Job at its head `go run ./cmd/dispatch openapi --check` and `git diff --exit-code <merge base> -- packages/contracts/schemas/dispatch-openapi packages/contracts/schemas/dispatch-openapi-v2` (c-unchanged).
:::

:::plan_task{#hubs-wiring serves="dispatch://INFRA-7486/spec#b-r-hubs" parent="dispatch://INFRA-7486/artifact/plan-md#b-hubs"}
**Each module's wiring in its own files (hand).** Skills: `skill://test-driven-development`, `skill://legion-fast-feedback`, `skill://running-heavy-jobs`.

Module ids are the module notes' (`.dispatch/architecture/dispatch-<id>.md`). Shared fields, which every module reads or which name no module (`Store`, `Docs`, `Events`, `Envoy`, `Clock`, `Logger`, `Metrics`, `Origins`, `Identity`, `AgentTokens`, `TestHooksEnabled`, the test clocks and the like), stay direct fields of their struct; every other field moves to its module's struct. A field's module follows its users (the packages and handlers that read it); the pull request's body lists each field with its module and names each judgment call.

`D/api/server.go`: each module's `Deps` fields are an unexported struct of the module, embedded in `Deps`, in `D/api/deps_<module>.go`, beside the module's `DepsInput` fields, an exported struct embedded in `DepsInput` (outside packages write `DepsInput` literals), and the module's part of `NewDeps`, a function of the input that builds the module's struct. `NewDeps` keeps the shared steps and calls each module's function in today's order. Reads (`s.deps.X`, `deps.X = …`) keep working through promotion; the keyed literals that set a moved field change (`NewDeps`'s own and four tests' for `Deps`, the few `DepsInput` literals that set module fields). The `server` struct already embeds one state struct for each concern, each in its own file; its eight direct fields move into the state struct of their module.

`C/boot_config.go`: each module's `bootConfig` fields are a struct embedded in `bootConfig`, in `C/boot_config_<module>.go`, beside the module's part of `resolveBootCore`, `resolveBootTestSettings` and `resolveBootFeatures`, called in today's order. The 13 keyed `bootConfig` literals change. `envoy-dispatch settings` prints the same rows.

`D/api/server_test.go`: each module's `testServerOptions` fields are a struct embedded in `testServerOptions`, in `D/api/testserver_<module>_test.go`, beside the module's part of `buildTestServer` (the `DepsInput` fields it sets, the `deps.X` and `served.X` it sets after `NewDeps`), a method that `buildTestServer` calls for each module. Reads and assignments keep working through promotion; each keyed `testServerOptions` literal that sets a moved field changes to name the module's struct: at `b53a7a8d`, 1,013 keyed literals in 370 test files, of which the moved fields' uses are about 700 (`settle` 209, `embedder` 119, `specRoots` 91, `agentStream` 54, `identity`'s and `oidc`'s 60, `documentClock` 26, …). A throwaway `go/ast` rewriter makes that change, and the pull request's body gives its command and the count it changed; the diff is mechanical apart from the module files.

After this part, a new field of one module's dependencies, input, boot settings or test fixtures edits only that module's files (c-hubs' scratch change).

An open pull request that writes a literal with a moved field fails to compile once it merges main; the body says so with the one-line fix, and the implementer comments to the architect of each open Legion head that touches `server.go`, `boot_config.go` or `server_test.go` (from the census of open pull requests) once the part is approved, so its next merge of main carries the fix.

Small case: `go -C packages/envoy build ./internal/dispatch/api/ ./cmd/dispatch/` and `vet` of both in a Job, then the named tests of the touched fixtures (`TestNewDepsRefusesNoDocumentService` and the settings tests of `C/`) in a Job. Full check once: the part's CI, and in a Job at its head `openapi --check`, the entry-tree diff (c-unchanged) and `envoy-dispatch settings` at the head against the base.
:::

:::plan_task{#hubs-split-model serves="dispatch://INFRA-7486/spec#b-r-hubs dispatch://INFRA-7486/spec#b-r-unchanged dispatch://INFRA-7486/spec#b-r-landing" needs="dispatch://INFRA-7486/artifact/plan-md#b-hubs-carry-glob" parent="dispatch://INFRA-7486/artifact/plan-md#b-hubs"}
**Map: `D/model/model.go` by module.** Skills: `skill://legion-fast-feedback`, `skill://running-heavy-jobs`. Docs: `tools/moves/README.md` at #7997's merge, whole.

Starts once #7997 and `hubs-carry-glob` have merged. `model.go` (5,237 lines at `b53a7a8d`, 360 top-level declarations) holds no `const` or `var` block of two modules, and its modules sit in about 34 runs, so it needs no grouping edit.

The map `tools/moves/registry/<YYYYMMDDHHMMSS>-dispatch-model-split/`: `manifest.json` with `kind: file_split`, `sources` `["packages/envoy/internal/dispatch/model/model.go"]`, `destinations` `["packages/envoy/internal/dispatch/model/model_*.go"]`, `splitter` and `joiner` the copies of `tools/moves/gosplit/split.go` and `join.go` beside it, run with `-local github.com/sjawhar/envoy parts.txt packages/envoy/internal/dispatch/model/model.go`, `reads` the shared file, `writes` the shared file, the glob and `packages/envoy/internal/dispatch/model/BUILD.bazel`, and `patches` with `patches_base`, the full-index diff of the `BUILD.bazel` `srcs` that the checkout's Gazelle writes in a carry Job over the kind applied to `patches_base` (d129dabc); `parts.txt` gives each run's part file `model_<module>.go` (the module note ids: identity, projects, github, priorities, architecture, issues, search, platform, documents, checks, outbox, posts, asks, agents, legion, graph, going), and `-` for what every module uses and stays in `model.go` (`Actor` with its methods, `Event`, the `ReferenceChanges` family and `EventBody`, which R19 later moves to lib).

`legion-carry apply <id>` in the carry Job makes the head; the part's head is exactly the map applied. Before it enters the queue: the open pull requests whose files include `model.go` are replayed across it with `legion-carry` in a carry Job (more than six heads split into two Jobs), each result recorded, and the priority check of `tools/moves/README.md` ("Before a move enters the queue") is run and recorded (c-landing).

Small case: `go -C packages/envoy build` and `vet` of `./internal/dispatch/model/` on the applied tree in the pod; the splitter's own join check. Full check once: in a Job, `TestRegistryMoves`, `//:gazelle_test`, the by-name comparison of each test of the targets the diff reaches (base against head, from `test2json`), and `openapi --check` with the entry-tree diff (c-unchanged, c-landing).
:::

:::plan_task{#hubs-split-codes serves="dispatch://INFRA-7486/spec#b-r-hubs dispatch://INFRA-7486/spec#b-r-unchanged dispatch://INFRA-7486/spec#b-r-landing" needs="dispatch://INFRA-7486/artifact/plan-md#b-hubs-carry-glob dispatch://INFRA-7486/artifact/plan-md#b-hubs-apicode-groups" parent="dispatch://INFRA-7486/artifact/plan-md#b-hubs"}
**Map: `apicode/codes.go` by module.** As `hubs-split-model`, for `packages/envoy/internal/dispatch/api/apicode/codes.go` with `destinations` `["packages/envoy/internal/dispatch/api/apicode/*_codes.go"]` (a glob that `codes_test.go` does not match), part files `<module>_codes.go`, the table from `hubs-apicode-groups`, `-` for the machinery and platform's codes, which stay in `codes.go`, and its `BUILD.bazel` patch. Starts once #7997, `hubs-carry-glob` and `hubs-apicode-groups` have merged; replays the open pull requests whose files include `codes.go`.
:::

:::plan_task{#hubs-split-conditions serves="dispatch://INFRA-7486/spec#b-r-hubs dispatch://INFRA-7486/spec#b-r-unchanged dispatch://INFRA-7486/spec#b-r-landing" needs="dispatch://INFRA-7486/artifact/plan-md#b-hubs-carry-glob dispatch://INFRA-7486/artifact/plan-md#b-hubs-apicode-groups" parent="dispatch://INFRA-7486/artifact/plan-md#b-hubs"}
**Map: `apicode/conditions.go` by module.** As `hubs-split-codes`, for `conditions.go`, with `destinations` `["packages/envoy/internal/dispatch/api/apicode/*_conditions.go"]` and part files `<module>_conditions.go`; `-` for `Condition`, `Refusal` and platform's conditions. Its last map's head is where c-hubs runs, unless `hubs-guide` or `hubs-wiring` merges later, in which case c-hubs runs at the last of them.
:::

:::plan_task{#hubs-guide serves="dispatch://INFRA-7486/spec#b-r-hubs" parent="dispatch://INFRA-7486/artifact/plan-md#b-hubs"}
**The guide, after #7055.** Once #7055 (INFRA-7393) has merged, read `C/README.md` at main: list each section and the module that owns it. If no section that one module owns remains, record that read and its citation read (each citation of the guide by a heading names a heading the guide holds) at #7055's merge, as c-hubs' guide clauses, and no pull request follows. Otherwise: a readers' hand pull request (`cmd/dispatch-readme-guard` and `scripts/semantic-line-breaks.guides.test.ts` read the guide and its parts; `packages/dispatch/e2e/acceptance/writer-refusals.sh text` reads them too), then the map, which cuts at the remaining module sections, each part `readme/<module>.md` with its title, the skeleton keeping each moved heading with a line naming its part, and a hand pull request right after that has each module's note claim its part.
:::

**Which part makes each check pass.**

| Check | Part heads | What is read there |
| --- | --- | --- |
| c-unchanged | every part's head | `openapi --check` and the entry-tree diff against the merge base (a part that changes no server file: its `git diff --stat`) |
| c-landing | each map's head; `hubs-apicode-groups`' head | the map clauses; the replay record with its comments |
| c-hubs | the last of R14's splits to merge (with route-form's preparation, which moves the read drives) | the scratch change and its controls, `envoy-dispatch settings` against the base, the guide's clauses as `hubs-guide` gives them |
