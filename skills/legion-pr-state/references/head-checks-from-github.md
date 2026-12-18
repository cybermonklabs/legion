# A head's checks from GitHub

Read a head's check runs from GitHub only where the CI settlement's list does not answer, as `skill://legion-pr-state` part 2 says, and its commit statuses always.

- Read every page of the head's check runs and commit statuses.
  The newest run of a name decides. A skipped check ran nothing.
  A commit status's list is `repos/<o>/<r>/commits/<headRefOid>/statuses`, newest first: the first entry of each context decides.
  Read the lists, not the combined `state`, which reads `pending` for a head with no status at all.

- A job's log: for a GitHub Actions run, whose check-run id is its job id, `gh run view --job <run id> --log-failed -R <o>/<r>`.

- For `merge-window`, select the newest run in this order:
  1. Read every page of `repos/<o>/<r>/commits/<headRefOid>/check-runs?check_name=merge-window&filter=all&per_page=100`.
  2. Keep runs whose `.app.id` matches a required `merge-window` `integration_id` in the base's `required_status_checks` rules. Without a required App, keep all Apps.
  3. Select the greatest check-run id (`max_by(.id)`) across the retained runs from all pages. Read its `status`, `conclusion` and `.output.title`. Read `skill://legion-pr-state/references/person-order.md` on a hold.
