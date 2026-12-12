# plan-task-size.sh

`bash scripts/e2e/plan-task-size.sh` runs `TestPlanTaskSizeLive`, a focused real-process proof of a plan task's `size`, a whole number of minutes from 1 to 10000, and of a size-only change of a running plan.
It uses `ownerStepsRig`: real Dispatch subprocesses, real HTTP registration, the whole daemon and the claimant worker stream.
GitHub, Envoy's listener and the worker runtime are the rig's stand-ins; no model, Docker, user namespace or external service account is used.
The project uses `config.Project{}`, with no experiment override.

## Inputs

- `TMPDIR`: a scratch directory for every database fixture's files, process home and build overlay.

- `LEGION_TEST_PG_DSN`: a loopback PostgreSQL server with pgvector and permission to create and drop databases.
  The harness creates disposable Dispatch and daemon databases; it does not use the named database as the application database.

- `LEGION_E2E_SIZE_READER_BINARY`: the absolute path of the ordinary Dispatch build, from the source as it is.

- `LEGION_E2E_SIZE_WRITER_BINARY`: the absolute path of the candidate writer: Dispatch built from the same source, with only the embedded manifest's `version` raised to `size.creatable_since`, 18.

- `LEGION_E2E_SIZE_DISPATCH_CLI`: an optional absolute path of an executable `dispatch` command of the pi-envoy release Legion's pods run when the check runs, such as a wrapper that runs that release's `dist/dispatch.js` with bun.
  The driver runs it as an omp session's shell runs the CLI (`cliShell`, `internal/daemon/handoff_records_live_test.go`): its home, configuration, state and `TMPDIR` under a directory of its own, `DISPATCH_HOST=omp`, a session of its own, and `DISPATCH_URL` and `DISPATCH_TOKEN` naming the candidate's Dispatch and its agent token.
  Unset, the driver logs that it did not run that read.

- `LEGION_E2E_NATS_BIN`: an optional native nats-server executable.
  The shared wrapper otherwise installs its pinned nats-server into its own scratch directory.

- `LEGION_E2E_SIZE_DRIVER`: an optional absolute path of a prebuilt daemon test binary, built with `-tags e2e`.
  Without it, the shared wrapper builds that driver.

- `PLAN_TASK_SIZE_EVIDENCE_DIR`: an optional directory for the transcript and the Dispatch, daemon and driver logs.

The shared wrapper checks for Go, awk and python3, and its loopback guard requires libpq.
Whole-daemon boot also needs git and jj 0.38 or later.
The wrapper owns a native JetStream broker and passes `LEGION_E2E_NATS_URL`; it does not fall back to Docker.
A direct test invocation must also supply a broker through `LEGION_E2E_NATS_URL`.
The package test harness's own NATS pool requires both `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` when those inputs select an existing server.

## Candidate build

Build outside the shared issue pod.
Keep the source manifest unchanged and use a local Go overlay, following `packages/envoy/cmd/dispatch/older_build_test.go`.
The overlay raises only the manifest's `version`, to `size.creatable_since` (18), the version that creates `size`.
For example, from the repository root, with `TMPDIR` already set and `jq` available:

```bash
scratch=$(mktemp -d "$TMPDIR/plan-task-size-build.XXXXXXXX")
manifest="$PWD/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"
jq '.version = (.types[] | select(.name == "plan_task") | .attributes.size.creatable_since)' "$manifest" > "$scratch/blocks.json"
jq -n --arg source "$manifest" --arg replacement "$scratch/blocks.json" \
  '{Replace: {($source): $replacement}}' > "$scratch/overlay.json"
go -C packages/envoy build -o "$scratch/reader" ./cmd/dispatch
go -C packages/envoy build -overlay "$scratch/overlay.json" -o "$scratch/writer" ./cmd/dispatch
go -C packages/daemon test -c -tags e2e -o "$scratch/size.test" ./internal/daemon
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  LEGION_E2E_SIZE_READER_BINARY="$scratch/reader" \
  LEGION_E2E_SIZE_WRITER_BINARY="$scratch/writer" \
  LEGION_E2E_SIZE_DRIVER="$scratch/size.test" \
  bash scripts/e2e/plan-task-size.sh     # → "plan task size e2e: PASS in <n>s", exit 0
```

To read the document with the deployed command too, add `LEGION_E2E_SIZE_DISPATCH_CLI=<wrapper>` to the run, where `<wrapper>` is an executable script holding `exec bun <the release's dist/dispatch.js> "$@"`.

The driver first boots the ordinary build on a disposable store, which that build migrates, at its own schema version, 16.
It then stops that process, raises the disposable store's block-type versions to 18 and starts the candidate on the same database.
It asserts that the candidate actually serves 18: an embedded-only raise is insufficient because `pmdoc.Install` reads the store schema.
No creation bypass, test-only production setting or mutation control is part of the driver.

## Observations

`c-size-document` records the ordinary build's schema: `plan_task.size` of kind `minutes`, with no default, `since` 16 and `creatable_since` 18, above the version the build serves.
The ordinary build refuses an edit that adds `size="90"` to a task that holds none, and the creation of a document that holds one, saying it reads the attribute but cannot write it yet; the edited document and the issue's documents stay as they were.
It reads `size="90"` in the parse an upload makes of a text alone (`POST /api/v2/markdown-round-trips`), and refuses `size="90m"`, the form a version-16 build of the duration grammar writes, in that parse and in the creation of a document, saying a size must be a whole number of minutes from 1 to 10000.
The driver records each refusal's status and body.

The candidate creates `size="90"`, changes it to 45, removes it, and writes 120, 1 and 10000 through the edit route, one version each.
Each version is read as the live text with its token and version (`GET /api/v1/artifacts/{id}/text?blocks=true`), as `/api/v2`'s document read with `include=text,blocks`, as `GET /api/v1/artifacts/{id}/blocks`, as the stored version (`GET /api/v1/artifacts/{id}/versions/{n}?blocks=true`), as the stored version rows, and as the daemon client's typed plan read.
Each text holds the plan document's `size="<n>"`, each attribute list gives `size` of kind `minutes` as the JSON number `<n>`, the daemon's plan read holds its decimal text, and a removed size is absent from all of them.
Right after the candidate creates the first version, holding `size="90"`, and where `LEGION_E2E_SIZE_DISPATCH_CLI` names a command, the driver runs `<command> doc-read --issue <issue> --artifact size-values.md --blocks` against the candidate.
It records the command, its exit status and its whole stdout and stderr, and requires exit 0 and, for each block `GET /api/v1/artifacts/{id}/blocks` lists, a printed line whose first word is that block's id.
Where no command is named, it logs one line saying that read was not run and stays a person's record, and goes on.
The driver then attempts each refused value on the candidate in a replacement upload of the document's text, in an edit and in the creation of another document:

- `1h30m`, `90m`, `0`, `-1`, `+5`, `10001`, `1.5` and `30s`.

Each attempt must be refused 400 with a code, naming `size` and saying it must be a whole number of minutes from 1 to 10000.
Refused replacements and edits must leave the live text, its token and version, the stored version rows and every read's attributes unchanged; refused creations must leave no document.
The ordinary build then reads every version the candidate stored, and the live document, at its own version over the raised store, each read giving the same text and the same JSON numbers.

`c-size-plan` creates a separate plan with `size="45"`, registers version 1, opens its gate and holds the implementer working without completing it.
It publishes version 2, changing only the task's size to 90 through the edit route, and registers it through the daemon's HTTP route.
It asserts version advancement, that version 2 reads `size="90"` and that every attribute list gives the JSON number 90, and compares task state/counts, plan-step rows, the phase-entry row, worker claim, session, locator, working state, step-start records and Spawn/Resume counts before and after registration and the settle interval (`liveSettle`).
It also refuses any new task sent to that implementer and records both registration responses and the identity observations.
Nothing calls `stop_task`, finishes the task or replaces its worker, and no production issue is used.

The wrapper requires the driver's own PASS line; a skip or an unmatched test name is not a successful proof.
The evidence records observations, not a production deployment result.
The read of the three texts that no longer ask for a `size` and production's `/healthz` are a person's records outside this driver, and so is the deployed `dispatch doc-read --blocks` read when `LEGION_E2E_SIZE_DISPATCH_CLI` names no command.

## External controls

Run each mutation alone in a disposable source overlay and keep it out of the delivered code.
Build the reader and the writer from the mutated source as above, and the driver too where the mutation is the daemon's.

- Accept the unit form in a write: let `minutesAttributeValue` in `packages/envoy/internal/dispatch/pmdoc/schema.go`, which checks the value an edit gives, take a string in the unit form as its minutes.
  The ordinary build's checks still pass; the candidate's refusal of the edit giving the first unit-form value must fail, and that of `90m` with it.

- Keep the unit-form reader: let `parseTypedAttributeValue` in the same file read a `minutes` value that `strconv.ParseUint` refuses with the duration grammar `6cece6d2631c` has (`git show 6cece6d2631c:packages/envoy/internal/dispatch/pmdoc/schema.go`, `parseMinutesAttributeValue`).
  The ordinary build's refused parse of `size="90m"` must fail.

- Return size in the API as a string: let `BlockAttributeValue.MarshalJSON` in `packages/envoy/internal/dispatch/model/model.go` write a `minutes` value as the JSON string it writes for every other kind.
  The ordinary build's checks still pass; the candidate's first read of the plan it created must fail its JSON-number assertion.

- Make size creatable at 16, as `20261210181500` made it: set `creatable_since` of `plan_task.size` to 16 in `packages/envoy/internal/dispatch/pmdoc/schema/blocks.json` and in `packages/envoy/internal/dispatch/store/migrations/20261212000635_graph_supertags_plan_task_size_creatable_18.up.sql`, both the node's attributes and its tuple, since the server installs the schema from the store's nodes.
  The ordinary build's refusal of the edit that adds a size must fail.

- Restore the three texts of `6cece6d2631c`: check out `6cece6d2631c`'s `packages/daemon/internal/prompts/go/architect-common.md`, `packages/daemon/internal/prompts/roles/planner.md` and `skills/legion-architect/references/plan.md`.
  This control is a read of those three files, not the driver: ``git grep -n -e 'size="' -e 'Use `size`' -e 'Give the block `size`' -- <the three files>`` must find that commit's request for a size and its example in each of them, and finds nothing in this change's three.

- Refuse a size-only change in the running-task comparison: let `compareVersion` in `packages/daemon/internal/workflow/plan_given.go` refuse a later version that changes no task (`plan.ChangedTasks` empty) while a task of the plan runs, with `intake.PlanRefused`.
  The daemon's plan reads no size, so a size-only version changes no task, and `plan.RunningChange` alone is never reached for it.
  Version 1's registration must still pass and version 2's acceptance assertion must fail.

Each control uses the same real database/process/registration path and its own evidence directory.
There is no committed control branch or control flag.
