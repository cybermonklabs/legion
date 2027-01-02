# Wait in a shell script

Wait for a pull request head's checks or for one GitHub event from a shell script, with no GitHub read.

**Done when:** the script has the result, or reports it unknown.

| Wait for | Run |
| --- | --- |
| A pull request head's checks | `legion gh wait-ci --repo OWNER/REPO --pr NUMBER --sha FULL_SHA --timeout DURATION` |
| One GitHub event | `legion events wait --subject SUBJECT --since RFC3339_TIME --match FIELD=VALUE --deadline DURATION` |

Each command's `--help` lists its exit codes.

## Read the answer of `legion gh wait-ci`

1. **Spell the repository as GitHub does.** Pass `--repo` in GitHub's own spelling of the owner and name.
2. **Read the result from the answer.** Exit 0 means the checks settled, failed ones included. Exit 3 prints the settlement of cancelled checks.
3. **Report an unknown result.** A deadline (exit 4), an expired Envoy credential or a delivery error (exit 1) leaves the result unknown.
4. **Read a merged answer as partial.** `merged: true` means the answer combines the evidence of more than one settlement.
   It leaves out `check_run_details`, `run_counts` and `superseded_run_ids`, so its run-level result is unknown, and a `check_runs` entry without `conclusion` gives no result.
   `base_settlement` holds the selected base settlement's `generation` and `snapshot`.
   A merged answer carries no `generation` or `snapshot` of its own: order only published settlements, as `skill://envoy/references/check-settlement.md` says.

## Wait for a workflow run or its retry

1. **Name the run's subject.** For a run that lists pull request `<n>`, wait on `notifications.github.<owner>.<repo>.pr_workflow.<n>.<file>.completed`.
   For a run that lists none, as a fork's pull request's run, wait on `notifications.github.<owner>.<repo>.workflow.<file>.completed`.
   Spell `<owner>`, `<repo>` and `<file>`, the workflow file's name, as GitHub does, with each `.`, `*`, `>`, white space or control character as `_`, as `ci_yaml`.
   A run that lists more than two pull requests has no `pr_workflow` event for the third and later ones: read the store at the deadline instead.
2. **Match the attempt.** Pass `--match run_id=<id> --match run_attempt=<n>`: a retry keeps `run_id` and raises `run_attempt`.
3. **Start before the run.** Set `--since` a few seconds before you start or retry the run.
4. **Read the store once at the deadline.** With no event by the deadline for a public repository, read `events.ci_runs_public` once by lowercase `repository`, `run_id` and `run_attempt`.
   Take the row with the highest `action_rank` and, among equal ranks, the latest `received_at`. Use its `conclusion` only when its `action` is `completed`.
   A missing or unfinished row leaves the result unknown.
