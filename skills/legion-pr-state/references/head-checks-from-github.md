# A head's checks from Dispatch's copy, then GitHub

Read it where the CI settlement's list does not answer, as `skill://legion-pr-state` part 2 says.

1. **Read Dispatch's copy first** for the head's check runs: run `legion ci-head --repo <o>/<r> --sha <headRefOid>`.
   - exit 0: its lines are the runs of Dispatch's settled, complete copy of that head. Read them in place of GitHub's check runs.
   - exit 4: the head has not settled yet, and its settlement brings the next CI wake. Read nothing again: wait for that wake.
   - any other exit: read GitHub's check runs once, as below. A settled head whose copy is not complete, or holds an unresolved run, exits 3: no further CI wake may come for it.

   A run's log or `.output`, and each required commit status, come from GitHub whatever `legion ci-head` answers.

2. **Read GitHub.**

- Read every page of the head's check runs and commit statuses.
  The newest run of a name decides. A skipped check ran nothing.
  A commit status's list is `repos/<o>/<r>/commits/<headRefOid>/statuses`, newest first: the first entry of each context decides.
  Read the lists, not the combined `state`, which reads `pending` for a head with no status at all.

- A job's log: for a GitHub Actions run, whose check-run id is its job id, `gh run view --job <run id> --log-failed -R <o>/<r>`.

- For `merge-window`, select the newest run in this order:
  1. Read every page of `repos/<o>/<r>/commits/<headRefOid>/check-runs?check_name=merge-window&filter=all&per_page=100`.
  2. Keep runs whose `.app.id` matches a required `merge-window` `integration_id` in the base's `required_status_checks` rules. Without a required App, keep all Apps.
  3. Select the greatest check-run id (`max_by(.id)`) across the retained runs from all pages. Read its `status`, `conclusion` and `.output.title`.
