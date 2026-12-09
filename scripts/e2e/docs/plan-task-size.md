# plan-task-size.sh

`bash scripts/e2e/plan-task-size.sh` runs `TestPlanTaskSizeLive`, a focused real-process proof of staged task sizes and size-only registration of a running plan.
It uses the existing `ownerStepsRig`: real Dispatch subprocesses, real HTTP registration, the whole daemon and the claimant worker stream.
GitHub, Envoy's listener and the worker runtime are the rig's stand-ins; no model, Docker, user namespace or external service account is used.
The project uses `config.Project{}`, with no experiment override.

## Inputs

- `TMPDIR`: a scratch directory for every database fixture's files, process home and build overlay.

- `LEGION_TEST_PG_DSN`: a loopback PostgreSQL server with pgvector and permission to create and drop databases.
  The harness creates disposable Dispatch and daemon databases; it does not use the named database as the application database.

- `LEGION_E2E_SIZE_READER_BINARY`: the absolute path of Dispatch built from the ordinary reader source.

- `LEGION_E2E_SIZE_WRITER_BINARY`: the absolute path of Dispatch built from the same source, with only the embedded manifest's `version` raised to `size.creatable_since`.

- `LEGION_E2E_NATS_BIN`: an optional native nats-server executable.
  The shared wrapper otherwise installs its pinned nats-server into its own scratch directory.

- `LEGION_E2E_SIZE_DRIVER`: an optional absolute path of a prebuilt daemon test binary, built with `-tags e2e`.
  Without it, the shared wrapper builds that driver.

- `PLAN_TASK_SIZE_EVIDENCE_DIR`: an optional directory for the transcript and the Dispatch, daemon and driver logs.

The shared wrapper checks for Go, awk and python3, and its loopback guard requires libpq.
Whole-daemon boot also needs git and jj 0.38 or later.
The wrapper owns a native JetStream broker and passes `LEGION_E2E_NATS_URL`; it does not fall back to Docker.
A direct test invocation must also supply `LEGION_E2E_REPO_ROOT` and a broker through `LEGION_E2E_NATS_URL`.
The package test harness's own NATS pool requires both `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` when those inputs select an existing server.

## Candidate build

Build outside the shared issue pod.
Keep the source manifest unchanged and use a local Go overlay, following `packages/envoy/cmd/dispatch/older_build_test.go`.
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
LEGION_E2E_SIZE_READER_BINARY="$scratch/reader" \
  LEGION_E2E_SIZE_WRITER_BINARY="$scratch/writer" \
  LEGION_E2E_SIZE_DRIVER="$scratch/size.test" \
  bash scripts/e2e/plan-task-size.sh
```

The driver first boots the reader on a disposable store at its ordinary schema version.
It then stops that process, raises the disposable store's block-type versions and starts the candidate on the same database.
It asserts that the candidate actually serves the raised version: an embedded-only raise is insufficient because `pmdoc.Install` reads the store schema.
No creation bypass, test-only production setting or mutation control is part of the driver.

## Observations

`c-size-document` records the ordinary schema and exact refusals of reader introductions, then the candidate's actual schema version.
It creates `1h30m`, changes it to `45m`, removes it, and exercises accepted boundaries and spellings (`2h`, `1m`, `10000m`, zero components, minute components above 59 and leading zeroes).
Each transition reads canonical live text, its token and version, the saved version's text and typed attributes, the persisted version rows and the daemon client's typed version read.
Invalid creates and edits record their HTTP status and exact refusal body.
Refused edits must leave live text, token, version, stored version rows and typed attributes unchanged; refused creates must leave no artifact.
The ordinary reader then reads the candidate's stored versions and live text without normalizing them.

`c-size-plan` creates a separate plan with `45m`, registers version 1, opens its gate and holds the implementer working without completing it.
It publishes version 2 changing only the authored size to `1h30m` and registers it through the daemon's HTTP route.
It asserts version advancement and compares task state/counts, plan-step rows, the phase-entry row, worker claim, claim token, session, locator, working state, step-start records and Spawn/Resume counts before and after registration and the existing settle interval.
It also refuses any new task sent to that implementer and records both registration responses and the identity observations.
Nothing calls `stop_task`, finishes the task or replaces its worker.

The wrapper requires the driver's own PASS line; a skip or an unmatched test name is not a successful proof.
The evidence records observations, not a production deployment result.

## External controls

Run each mutation alone in a disposable source overlay and keep it out of the delivered code:

- Bypass only the server's size-value validation, leaving schema staging intact.
  The reader introduction remains refused; the candidate's first invalid-value assertion must fail.

- Make size creatable in the reader's schema version, leaving validation intact.
  The reader's introduction-refusal assertion must fail.

- Refuse the later registration in the running-task comparison's `compareVersion` path.
  Version 1 registration must still pass and version 2's acceptance assertion must fail.
  Changing `RunningChange` alone does not reach this size-only path because metadata produces no `ChangedTasks` entry.

Each control uses the same real database/process/registration path and its own evidence directory.
There is no committed control branch or control flag.
