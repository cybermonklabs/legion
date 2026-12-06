# CI results live push probe — results

To record a live run of `scripts/e2e/ci-results-push.sh --project <KEY> <scenario>`:

1. Copy each `row:` line into the table below.

2. Below the table, name the scenario and run.

3. Copy each `read: refused, <code>: <reason>`, `step summary:` and `deep-pass corpus restore:` line below that heading.

The table contains refusal codes but not their reasons.
The copied lines retain the complete reasons, summary observations and restored corpus size.
The models command writes identical Markdown to the job log and step summary (`tools/models/internal/report/report.go`, `Run.WriteSummary`).
The driver reads the log copy because GitHub provides no step-summary API.

| scenario | run | attempt | conclusion | Dispatch's read | results | log check |
| --- | --- | --- | --- | --- | --- | --- |
| leak-planted | 47647671254 | 1 | success | refused, CALLER_SHAPE_REFUSED | none | control: 3 of 3 planted hits in the log, 3 of 3 in its archive, 1 of 1 planted step among its jobs' steps |

## leak-planted: run 47647671254

[GitHub run](https://github.com/cybermonklabs/legion/actions/runs/47647671254), probe commit `61593894f9ad7ad1e4ed66b58c1af7a8f0a8c9a9`, driver revision `d34d24d2`.
The later remote-target and cleanup fixes do not change the log check or refusal expectations.

```text
read: refused, CALLER_SHAPE_REFUSED: .github/workflows/ci-results-push.yaml of cybermonklabs/legion at 61593894f9ad7ad1e4ed66b58c1af7a8f0a8c9a9, the caller push run 47647671254 ran, holds 2 jobs ("ci-results", "leak-planted"). Dispatch requires one job with permissions: {contents: read}, uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main and optionally with: {depth: ci | deep}, with no other keys.
scenario leak-planted: PASS
```
