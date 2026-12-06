# CI results live push probe — results

Each row is a `row:` line a live run of `scripts/e2e/ci-results-push.sh --project <KEY> <scenario>` printed, and below the table stand the code and the reason of each read Dispatch refused.
The `step summary:` lines of `deep-fail` and `deep-pass` come from the job's log: the models command writes the same Markdown to the job's log and to the step summary (`tools/models/internal/report/report.go`, `Run.WriteSummary`), and GitHub serves no step summary through its API.

| scenario | run | attempt | conclusion | Dispatch's read | results | log check |
| --- | --- | --- | --- | --- | --- | --- |
