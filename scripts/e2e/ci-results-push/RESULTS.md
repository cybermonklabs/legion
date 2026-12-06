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
