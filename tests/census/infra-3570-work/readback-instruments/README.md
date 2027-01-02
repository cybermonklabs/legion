# Dispatch event read-back fixtures

The comparison fixtures first ran on proposal `3cd5468c82196a32093ac3630ea4f3526bc9b8ee`. The protected Close repeat ran at `19b7414702f83d647905d8bde90e523691921a7b`. The [case map](case-map.tsv) gives the named selector and its first failed assertion or fixture error. Rows with `absent` have no qualifying execution. For C39, the first failed assertion comes from the protected repeat.

## Run C07

Use a Legion checkout configured for `scripts/e2e/daemon-go-job.sh`. Set `CHECKOUT` to that checkout and `FIXTURES` to this directory. Make the proposal commit and its Git objects available in that checkout. Use the repository's Build Job settings for your environment.

```bash
set -euo pipefail
cd "${CHECKOUT:?}"
test -d "${FIXTURES:?}"
scratch=$(mktemp -d)
TMPDIR="$scratch" bash scripts/e2e/daemon-go-job.sh \
  --ref 3cd5468c82196a32093ac3630ea4f3526bc9b8ee \
  --patch "$FIXTURES/patches/c07-retry.patch" \
  --no-nats \
  --step script:scripts/e2e/readback-payload-c07-retry-go-job.sh \
  --out "$scratch/out"
```

The runner starts an isolated JetStream server and uses the Job's PostgreSQL database. It checks the commit, parents and tree and runs only `TestReadbackUsesTheStoredIssueSequenceAndStatusOnTheBus`. The historical C07 run failed. Inspect the named terminal event in the evidence archive at `readback-evidence/C07/test.jsonl`. Retain the corresponding `manifest.json`, binary digests and the Job runner's `run.json`.

For a new revision, copy the overlay into scratch and set the runner's expected commit, parents and tree from the fetched revision. Adapt fixture routes to the tested client's API. Leave the selected assertion intact. To select one case from a multi-case runner, keep the corresponding `run_case` line and list only that case in the script's `scripts/e2e/docs/` page. Use a separate Git index at the tested revision to check the patch with `git apply --cached --check` before submitting.

The historical C39 observer matched the v1 route. The protected client used v2. The historic C18 fixture added a diagnostic log after a root entered the queue. Both fixture limitations are recorded in the case map and the archived driver sources.

## Run the corrected Close observer

Use protected main `399f783af661eb4ec9d5489793411b889cd3bcde` and a fresh output directory for each invocation.

- Apply [close-main.patch](patches/close-main.patch) and select `script:scripts/e2e/readback-close-main-go-job.sh` for the two real Close runs.
- Apply the same patch and select `script:scripts/e2e/readback-close-observer-go-job.sh` for the route control. The pinned HTTP client must issue the exact v2 GET, which the observer counts once.
- Apply [close-main-observer-v1-only.patch](patches/close-main-observer-v1-only.patch) to the clean pin and select the route control again. Expect the assertion that reports zero exact v2 reads. [close-observer-v1-only.patch](patches/close-observer-v1-only.patch) applies the same one-line change after `close-main.patch`.

[Control observations](controls.tsv) · [Patch and driver digests](manifest.tsv)
