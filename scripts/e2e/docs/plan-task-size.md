# plan-task-size.sh

`bash scripts/e2e/plan-task-size.sh` runs `TestPlanTaskSizeLive`, a focused real-process proof of a plan task's `size`, a whole number of minutes from 1 to 10000, at the size pull request's head, and of a size-only change of a running plan.
It uses `ownerStepsRig`: real Dispatch subprocesses, real HTTP registration, the whole daemon and the claimant worker stream.
GitHub, Envoy's listener and the worker runtime are the rig's stand-ins, and so is a browser page built at `6cece6d2631c`, which the driver plays over the document's room (`plan_task_size_page_test.go`); no model, Docker, user namespace or external service account is used.
The project uses `config.Project{}`, with no experiment override.

## Inputs

- `TMPDIR`: a scratch directory for every database fixture's files, process home and build overlay.

- `LEGION_TEST_PG_DSN`: a loopback PostgreSQL server with pgvector and permission to create and drop databases.
  The harness creates disposable Dispatch and daemon databases; it does not use the named database as the application database.

- `LEGION_E2E_SIZE_V16_BINARY`: the absolute path of Dispatch built at `6cece6d2631cdcae657df24b08c873a9acc6e08d`, the version-16 build of the release before, which creates `size` and stores it as its total minutes followed by one `m` (`size="90m"`).

- `LEGION_E2E_SIZE_READER_BINARY`: the absolute path of Dispatch built with schema 18, before the raise that creates `size`.
  The driver starts it again on the database that the writer build migrated, so build it from the source of `legion-envoy-v51.5.9` or later: every earlier release reads tables that later migrations drop.

- `LEGION_E2E_SIZE_WRITER_BINARY`: the absolute path of Dispatch built with schema 19, the first version that creates `size`.

- `LEGION_E2E_SIZE_DISPATCH_CLI`: an optional absolute path of an executable `dispatch` command of the pi-envoy release Legion's pods run when the check runs, such as a wrapper that runs that release's `dist/dispatch.js` with bun.
  The driver runs it as an omp session's shell runs the CLI (`cliShell`, `internal/daemon/handoff_records_live_test.go`): its home, configuration, state and `TMPDIR` under a directory of its own, `DISPATCH_HOST=omp`, a session of its own, and `DISPATCH_URL` and `DISPATCH_TOKEN` naming the candidate's Dispatch and its agent token.
  Unset, the driver logs that it did not run that read.

- `LEGION_E2E_NATS_BIN`: an optional native nats-server executable.
  The shared wrapper otherwise builds its pinned nats-server into its own scratch directory.

- `LEGION_E2E_SIZE_DRIVER`: an optional absolute path of a prebuilt daemon test binary, built with `-tags e2e`.
  Without it, the shared wrapper builds that driver.

- `PLAN_TASK_SIZE_EVIDENCE_DIR`: an optional directory for the transcript and the Dispatch, daemon and driver logs.

The shared wrapper checks for Go, awk and python3, and its loopback guard requires libpq.
Whole-daemon boot also needs git and jj 0.38 or later.
The wrapper owns a native JetStream broker and passes `LEGION_E2E_NATS_URL`; it does not fall back to Docker.
A direct test invocation must also supply a broker through `LEGION_E2E_NATS_URL`.
The package test harness's own NATS pool requires both `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` when those inputs select an existing server.

The daemon's plan read (`dispatch.HTTPClient.PlanDocument`, which decodes Dispatch's answer as `versionBlockAnswer`) decodes a numeric attribute value with the decoder of cybermonklabs/legion#9125, which this head holds.
A daemon package without it would fail the driver at its first daemon read of a size, the read of the stored `size="90m"`, and fail `register_plan` of a plan holding a size.

## Builds

Build outside the shared issue pod.
Keep the source manifest unchanged.
Use a Go overlay for each build to select its schema version and omit each node, mark, type, attribute and enum choice it cannot read, as `pmdoc.ManifestAsOfForTest` does:
a build refuses to start when its manifest declares an element whose `since` is above its version (`validateElementVersions`).
Both builds use the checkout's migrations.
The version-16 build comes from a worktree of `6cece6d2631c`, fetched first where the checkout lacks it, with [`fetch_base_commit`](lib/merge-base.md): one commit deep into a shallow checkout, and with its history into a whole one, which a depth would make shallow for every worktree of its clone.
For example, from the repository root, with `TMPDIR` already set and `jq` available:

```bash
scratch=$(mktemp -d "$TMPDIR/plan-task-size-build.XXXXXXXX")
. scripts/e2e/lib/merge-base.sh
fetch_base_commit "$PWD" 6cece6d2631cdcae657df24b08c873a9acc6e08d
git worktree add --detach "$scratch/v16" 6cece6d2631cdcae657df24b08c873a9acc6e08d
pkg=./cmd/dispatchd
[ -d "$scratch/v16/packages/envoy/cmd/dispatchd" ] || pkg=./cmd/dispatch
go -C "$scratch/v16/packages/envoy" build -tags testhooks -o "$scratch/v16-dispatch" "$pkg"
git worktree remove --force "$scratch/v16"
manifest="$PWD/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"
for version in 18 19; do
  jq --argjson version "$version" '
    .version = $version
    | .nodes |= map(select((.since // 1) <= $version))
    | .marks |= map(select((.since // 1) <= $version))
    | .types |= map(
        select((.since // 1) <= $version)
        | .attributes |= with_entries(
            select((.value.since // 1) <= $version)
            | .value.choice_versions as $versions
            | if .value.choices then
                .value.choices |= map(select((($versions // {})[.].since // 1) <= $version))
                | .value.choices as $kept
                | if $versions then .value.choice_versions |= with_entries(select(.key | IN($kept[]))) else . end
              else . end))
  ' "$manifest" > "$scratch/blocks-$version.json"
  jq -n --arg source "$manifest" --arg replacement "$scratch/blocks-$version.json" \
    '{Replace: {($source): $replacement}}' > "$scratch/overlay-$version.json"
  go -C packages/envoy build -tags testhooks -overlay "$scratch/overlay-$version.json" -o "$scratch/dispatch-$version" ./cmd/dispatchd
done
go -C packages/daemon test -c $(packages/envoy/scripts/nats-server-stamp.sh) -tags e2e -o "$scratch/size.test" ./internal/daemon
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  LEGION_E2E_SIZE_V16_BINARY="$scratch/v16-dispatch" \
  LEGION_E2E_SIZE_READER_BINARY="$scratch/dispatch-18" \
  LEGION_E2E_SIZE_WRITER_BINARY="$scratch/dispatch-19" \
  LEGION_E2E_SIZE_DRIVER="$scratch/size.test" \
  bash scripts/e2e/plan-task-size.sh     # → "plan task size e2e: PASS in <n>s", exit 0
```

To read the document with the deployed command too, add `LEGION_E2E_SIZE_DISPATCH_CLI=<wrapper>` to the run, where `<wrapper>` is an executable script holding `exec bun <the release's dist/dispatch.js> "$@"`.

The driver first boots the version-16 build on an empty disposable store, which that build migrates, and stores plans through its document API.
It then stops that process and starts the ordinary build on the same database, whose migrations run forward, at its own schema version, 18;
from then on every read and write goes through this source's builds.
The driver then stops that process and starts the candidate on the same migrated database.
It verifies that the candidate serves schema 19.
Each build installs the store's schema up to the version that build can read.
The driver does not change the store's schema rows.
No creation bypass, test-only production setting or mutation control is part of the driver.

## Observations

`c-size-document` starts at the version-16 build, which stores four plans on one issue: `stored-plan.md`, whose task `a` holds `size="90m"` and task `b` none, in one version; `stored-zero.md` and `stored-big.md`, whose task `a` holds `size="0m"` and `size="10001m"`, each in a document and a second numbered version; and `stored-anchored.md`, a copy of `stored-plan.md`, in one version.
The driver reads each stored version's row and requires each task's opening line as it was written, the size in that build's unit form among them.

The ordinary build's schema has `plan_task.size` of kind `minutes`, with no default, `since` 16 and `creatable_since` 19, above the version the build serves.
Until the build that creates `size`, it writes a size as the version-16 build of the release before does, which every build serving the store reads: it takes an edit that adds `size` 90 to a task that holds none, and the creation of a document that holds `size="90"`, and writes each as `size="90m"`, every read giving the JSON number 90.

Each stored plan but the copy, `stored-plan.md` first, reads its sizes as the JSON numbers they count, 90, 0 and 10001, with `b` holding none: through the live document's text read with `blocks=true`, `GET /api/v1/artifacts/{id}/blocks` and `/api/v2`'s document read with `include=text,blocks`, and, for each stored version, `GET /api/v1/artifacts/{id}/versions/{n}?blocks=true`, `/api/v2`'s version read with `include=blocks` and the daemon's plan read, which holds the decimal text of each count.
The parse a write makes of a text alone (`POST /api/v2/markdown-round-trips`), and the creation of a document, each take a size spelled in the version-16 build's grammar or as the plain count, and write it as its count followed by `m`:

- `1h30m` as `90m`, `2h` as `120m` and `90` as `90m`.

Each refuses a size spelled with any other unit, saying a size must be a whole number of minutes, written in whole hours and minutes (45m, 2h or 1h30m) or as the number of minutes (90), and no document is written:

- `90s` and `90M`.

An unrelated edit of each stored plan but the copy, a quote-anchored replace of its task's text, is taken, and the live text, `/api/v2`'s read and the new version keep the stored form, `size="90m"`, `size="0m"` or `size="10001m"`, each read giving the same JSON number.
In `stored-plan.md`, a whole-document upload repeating `a`'s size as `90m`, and another as `90`, each with new text, is taken, and `a` keeps `size="90m"`.
Then each write that changes `a`'s size or gives `b` one is taken in turn, and its version holds every size in the stored form, every read and the daemon's plan read giving the number it counts: a whole-document upload changing `a`'s size to 45, a quote-anchored edit rewriting `a` under its own id with size `1h30m` (stored `90m`), an edit of `a`'s attributes giving it 45, a whole-document upload giving `b` size 30, a quote-anchored edit rewriting `b` with size `2h` (stored `120m`), an edit of `b`'s attributes giving it 30, an insert at the document's end of a new task `c` holding size 30, and, for 0 and then 10001, an upload setting `a`'s size and an edit setting `b`'s.
An attribute edit removing `a`'s size is taken, and every read then lists no size on `a`.
Then a page built at `6cece6d2631c` sets `a`'s size to 45 through the document's room, as that page's editor sends it (`sizePageSetsSize`).
The driver plays the page over the room's Hocuspocus framing: it dials `/ws/doc/{id}` as `step-records` in `X-Dispatch-User`, with `schema_version=16`, `schema_creatable=16` and the token `16` that the page presents, takes the room's document, and sends one update that sets the `plan_task` element's `size` to the number 45, written as lib0 writes a JavaScript integer.
It requires the room to grant the token `read-write`, `a` to hold no size before the update, and the room to answer the update with SyncStatus 1, applied and stored, within 30 s.
The room checks no element of a browser's update, and the room's settlement writes the size in the stored form.
The driver waits up to 30 s for the live text to settle at the next version.
It requires the live text, `/api/v2`'s read and that version to hold `a` with `size="45m"` and `b` and `c` as they were, and the live text, `/api/v2`'s document and version reads, the blocks read, the version read and the daemon's plan read to give `a`'s size as 45.
The creation of a document holding `size="90m"` is taken, and its version keeps `size="90m"`.
Then the driver opens a comment on `stored-anchored.md` through `POST /api/v1/issues/{key}/comments`, anchored on the quote `Make the change` in `a`'s text (`ordinaryKeepsAnchoredSize`), and reads it back through `GET /api/v1/comments/{id}`: open, its anchor quoting those words and not orphaned.
An upload over an open anchor writes its target into a copy of the document first, where it marks the anchor again (docs' `ReplaceText`).
Two whole-document uploads of `stored-anchored.md`, from the token of its live text holding the comment, repeat `a`'s size as `90m` and then as `90`, each giving `b`, a paragraph outside the quote, new text.
Each is taken; its version, the live text and `/api/v2`'s read hold `b`'s new text and `a` with `size="90m"`, every read and the daemon's plan read give 90, and the comment still reads open, anchored on its quote and not orphaned.
The update of a typed block's attribute by the ordinary build's browser editor is not the driver's: the editor of block schema 18 refuses it itself, which two tests of `packages/proof-editor/tests/manifest-schema.test.ts` hold.
In "task skills and docs are created at 16, size is read from 16 and created from 19, and a version-15 editor knows none of them", the editor of the version before this manifest throws on `setBlockAttributes("task", { size: 90 })` for a task that holds no size; in "a size a task holds as a build of 16 stored it is kept, which the editor of the version before this manifest cannot change and this manifest's editor changes", it throws on `setBlockAttributes("task", { size: 45 })` for a task that holds the stored `size="90m"`, which keeps 90.

The candidate creates `size="90"`, changes it to 45, removes it, and writes 120, 1 and 10000 through the edit route, one version each.
Each version is read as the live text with its token and version (`GET /api/v1/artifacts/{id}/text?blocks=true`), as `/api/v2`'s document read with `include=text,blocks`, as `GET /api/v1/artifacts/{id}/blocks`, as the stored version (`GET /api/v1/artifacts/{id}/versions/{n}?blocks=true`), as the stored version rows, and as the daemon client's typed plan read.
Each text holds the plan document's `size="<n>"`, each attribute list gives `size` of kind `minutes` as the JSON number `<n>`, the daemon's plan read holds its decimal text, and a removed size is absent from all of them.
Right after the candidate creates the first version, holding `size="90"`, and where `LEGION_E2E_SIZE_DISPATCH_CLI` names a command, the driver runs `<command> doc-read --issue <issue> --artifact size-values.md --blocks` against the candidate.
It records the command, its exit status and its whole stdout and stderr, and requires exit 0 and, for each block `GET /api/v1/artifacts/{id}/blocks` lists, a printed line whose first word is that block's id.
Where no command is named, it logs one line saying that read was not run and stays a person's record, and goes on.
The driver then attempts each refused value on the candidate in a replacement upload of the document's text, in an edit and in the creation of another document:

- `1h30m`, `90m`, `2d`, `0`, `-1`, `-5`, `+5`, `10001`, `1.5` and `30s`.

Each attempt must be refused 400 with a code, naming `size`.
A replacement and a creation, and an edit giving `0` or `10001`, counts a document can hold, must say the size must be a whole number of minutes from 1 to 10000.
An edit giving any other, a JSON string or a negative or fractional JSON number, gives a value no document can hold, which the check of each tree the edit writes refuses first: that refusal must say the size must be a non-negative safe whole number of minutes.
Refused replacements and edits must leave the live text, its token and version, the stored version rows and every read's attributes unchanged; refused creations must leave no document.
The ordinary build then reads every version the candidate stored, at its own version over the migrated store.
It cannot create `size`, so each version read writes a size the candidate stored as `size="<n>"` in the stored form `size="<n>m"`, and the version read, `/api/v2`'s version read and the daemon's plan read give the same number `<n>`.

`c-size-plan` creates a separate plan with `size="45"`, registers version 1, opens its gate and holds the implementer working without completing it.
It publishes version 2, changing only the task's size to 90 through the edit route, and registers it through the daemon's HTTP route.
It asserts version advancement, that version 2 reads `size="90"` and that every attribute list gives the JSON number 90, and compares task state/counts, plan-step rows, the phase-entry row, worker claim, session, locator, working state, step-start records and Spawn/Resume counts before and after registration and the settle interval (`liveSettle`).
It also refuses any new task sent to that implementer and records both registration responses and the identity observations.
Nothing calls `stop_task`, finishes the task or replaces its worker, and no production issue is used.

The wrapper requires the driver's own PASS line; a skip or an unmatched test name is not a successful proof.
The evidence records observations, not a production deployment result.
Checking the role prompts for whole-minute sizes and reading production's `/healthz` are outside this driver, as is the deployed `dispatch doc-read --blocks` read when `LEGION_E2E_SIZE_DISPATCH_CLI` names no command.

## External controls

Run each mutation alone in a disposable worktree and keep it out of the delivered code.
Build the three Dispatch executables as above, the reader and the writer from the mutated source, and the driver from the mutated source where the mutation is the daemon's.
Each names the first assertion that must fail.
There are fourteen: thirteen of `c-size-document` and, last, the one of `c-size-plan`.
The prompt control among them reads source at the pre-raise checkout rather than running the driver.

- Accept the unit form in a write: in `packages/envoy/internal/dispatch/pmdoc/refusals.go`, `typedDirectiveRefusal`, make the reader a write uses where this build creates the attribute (`read = parseTypedAttributeValue`) take `1h30m` and `90m` as 90.
  The candidate's refusal of the replacement upload holding `1h30m` must fail, and that of `90m` after it.

- Read every unit spelling, as `6cece6d2631c`'s reader does: let `parseStoredTypedAttributeValue` in `packages/envoy/internal/dispatch/pmdoc/schema.go`, before it trims a `minutes` value's one `m`, read the grammar `^(?:([0-9]+)h)?(?:([0-9]+)m)?$` that `6cece6d2631c`'s `parseMinutesAttributeValue` reads.
  The ordinary build's refused parse of a document holding `size="1h30m"` must fail, and that of `2h` after it.

- Refuse the stored form on read: let `parseStoredTypedAttributeValue` trim no `m`, so it reads a `minutes` value as `parseTypedAttributeValue` does.
  The read of `stored-plan.md`, which version 16 stored with `size="90m"`, must fail.

- Return size in the API as a string: let `BlockAttributeValue.MarshalJSON` in `packages/envoy/internal/dispatch/blockwire/blockwire.go` write every value as the JSON string `Value` holds, the count its producer gave (`Minutes`) aside.
  The first JSON-number assertion, in the read of `stored-plan.md`, must fail.

- Make size creatable at version 16, below the reader's 18:
  set `creatable_since` of `plan_task.size` to 16 in `packages/envoy/internal/dispatch/pmdoc/schema/blocks.json` and in `packages/envoy/internal/dispatch/store/migrations/20261212000635_graph_supertags_plan_task_size_creatable_19.up.sql`, both the node's attributes and its tuple, since the server installs the schema from the store's nodes.
  Keep the build versions at 18 and 19, as in the recipe.
  Neither build version comes from the mutated creation threshold.
  The reader then creates `size` and writes it as the count alone, which `6cece6d2631c`'s `parseMinutesAttributeValue` does not read.
  The text of the reader's edit that adds `size` 90, which must hold `size="90m"`, must fail: it holds `size="90"`.

- Put back the request for a size: add to `packages/daemon/internal/prompts/roles/architect.md` the request for a `size` that `6cece6d2631c`'s texts held, with its `size="2h"` example.
  Use the pre-raise commit `5f78b9230e73f6ed6b69ea8005b5a9de1c1ab252`, where neither prompt asks for this attribute, not a checkout whose prompts require whole-minute sizes.
  The read, not the driver, must find the request after that mutation: ``git grep -n -e 'size="' -e 'Use `size`' -e 'Give the block `size`' -e 'as its `size`' -- packages/daemon/internal/prompts/roles/architect.md packages/daemon/internal/prompts/roles/planner.md``.

- Apply the bound of 1 to 10000 on read: let `heldMinutesValue` in `packages/envoy/internal/dispatch/pmdoc/schema_minutes.go` hold only 1 to `contracts.MinutesAttributeMax`.
  The read of `stored-zero.md`, which version 16 stored with `size="0m"`, must fail, and that of `stored-big.md` after it.

- Write an unchanged stored size as the integer before the raise: let `encodeTypedAttribute` in `packages/envoy/internal/dispatch/pmdoc/schema.go` write a `minutes` value with no `m` where this build cannot create the attribute.
  The unrelated edit of `stored-plan.md`, which must keep `size="90m"`, must fail.

- Write a size that a Yjs update brings as the integer before the raise: in `encodeTypedAttribute` in the same file, write a `minutes` value with no `m` where it is an `int64`, the type a Yjs update's integer reads as (lib0's tag 125), and keep the `m` for every other value.
  The text of the page's update, which must hold `size="45m"`, must fail.
  The control before it writes every value with no `m` and fails first at the unrelated edit; this one keeps the stored form for every value a markdown write or the server's own Yjs write holds, a `float64`, or a `float32` read back from the store, so the driver reaches the page's update.

- Decode value as a string in the daemon's plan read, as `main` did before the daemon's decoder: in `packages/daemon/internal/dispatch/wire.go`, make `versionBlockAnswer`'s attribute `Value` a `string`.
  The daemon's plan read of `stored-plan.md`'s version 1, which holds the stored size 90, must fail.

- Refuse a size the document a write starts from lacks, as the element check refuses each other element this build reads but cannot create yet: in `refuseUncreatableIn` in `packages/envoy/internal/dispatch/pmdoc/manifest.go`, drop `!manifest.minutesAttribute(element)` from the test of each element a write makes, so that check judges `size` too.
  The ordinary build's edit that adds `size` 90 to a task of a document that holds none, which must be taken, must fail: the build refuses it 400 with `INVALID_OP`, saying it reads `size` but cannot write it yet.

- Judge the scratch copy of a whole-document upload against an empty document instead of the tree it writes: in `ReplaceText` in `packages/envoy/internal/dispatch/docs/mutation.go`, write the target into the scratch document with `pmdoc.Update(txn, scratchFragment, target)` in place of `writeJudged(txn, scratchFragment, target)`.
  The first upload of `stored-anchored.md` over its open comment, repeating `a`'s size as `90m`, must fail; no write before it writes a scratch copy, since none is a whole-document upload over an open anchor.

- Refuse the change in the markdown write alone: in `packages/proof-editor/src/typed-block-commands.ts`, `clientAttributes`, drop the refusal of an attribute value the editor cannot create yet, so the editor's update of a typed block's attribute refuses no size and only the parse of a markdown write does.
  This control is the editor's test, not the driver: `bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline tests/manifest-schema.test.ts` in `packages/proof-editor`, after `bun install --frozen-lockfile` at the root, must fail at the test named above, whose editor no longer throws on `setBlockAttributes("task", { size: 90 })`.

- Refuse a size-only change in the running-task comparison: let `compareVersion` in `packages/daemon/internal/workflow/plan_given.go` refuse a later version that changes no task (`plan.ChangedTasks` empty) while a task of the plan runs, with `intake.PlanRefused`.
  The daemon's plan reads no size, so a size-only version changes no task, and `plan.RunningChange` alone is never reached for it.
  Version 1's registration must still pass and version 2's acceptance assertion must fail.

Each control of the driver uses the same real database/process/registration path and its own evidence directory.
There is no committed control branch or control flag.
