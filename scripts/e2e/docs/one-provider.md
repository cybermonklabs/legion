# one-provider.sh

```sh
export LEGION_OMP_PATH=/opt/omp/bin/omp LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable
evidence=$(mktemp -d "${TMPDIR:-/tmp}/one-provider-evidence.XXXXXXXX")
ONE_PROVIDER_EVIDENCE_DIR="$evidence/check" bash scripts/e2e/one-provider.sh
ONE_PROVIDER_EVIDENCE_DIR="$evidence/prompt-family-rule" bash scripts/e2e/one-provider.sh --control prompt-family-rule
ONE_PROVIDER_EVIDENCE_DIR="$evidence/code-family-refusal" bash scripts/e2e/one-provider.sh --control code-family-refusal
```

The search and default-model-role part of `c-one-provider`.
The driver is `TestOneProviderSearchAndDefaultRolesLive` (`internal/daemon/one_provider_live_test.go`), whose header says what each step reads.
The search reads the packed pi-legion's `dist/skills` and canonical `agents/`, plus the skills and agents of each bundled community package.
A regex names each line that speaks of a family, a provider or a cross-check, kept in `audit-text-lines.json`.
The daemon's Go source is searched too, with each flagged line and its context kept in `audit-code-lines.json`.
The driver also reads the shipped default model roles and holds each cross-check role to another vendor family (Claude's anthropic, GPT's openai, Gemini's google, whatever the version) than each role that writes; a model of no family it knows fails the step; `report.json` keeps the roles, their families and the search counts.
No real model or model reader runs.

`prompt-family-rule` plants a line in the reviewer's prompt that requires another family; `code-family-refusal` plants a reachable path in `RefusesRound` that refuses a review by the author's family.
Each control searches a scratch copy carrying its mutation (`scripts/e2e/scratch-world/mutate.mjs`), keeping the same files as the unmodified run beside it.
Each run ends with `CAPTURED (<arm>)` and exits 0 when the search completed and the default-role comparison passed, not when the text or code search was judged.
The person or agent who runs `c-one-provider` reads the kept lines in the three directories; neither the capture result nor the rig's own capture-run `PASS` is a verdict on those lines.
[`lib/scratch-world.sh`](./lib/scratch-world.md#libscratch-worldsh) runs the arm.
`ONE_PROVIDER_PREBUILT` (or `LIVE_RIG_PREBUILT`) names a build Job's directory of `driver`, `legion`, `dispatch`, `envoy-listener` and `grants.json`, and `driver-<control>` for each mutating control.
