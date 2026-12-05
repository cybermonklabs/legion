# The merge window before an enqueue

Read it before you enqueue a pull request no merger merges, or turn its auto-merge on (`skill://legion-architect/references/operations.md`, "A pull request no merger merges").

Read the head's newest `merge-window` check run, as the merger does.
The read counts only the runs of the App that the base's rules require for `merge-window` (the `integration_id` of its entry in a `required_status_checks` rule), or of any App while the rules require none:

```bash
(
  set -o pipefail
  base=$(gh pr view <n> -R <owner>/<repo> --json baseRefName -q .baseRefName) &&
    base_path=$(jq -rn --arg b "$base" '$b | split("/") | map(@uri) | join("/")') &&
    apps=$(gh api --paginate --slurp "repos/<owner>/<repo>/rules/branches/$base_path" |
      jq -ec '[.[][] | select(.type == "required_status_checks") | .parameters.required_status_checks[]? | select(.context == "merge-window") | .integration_id | values]') &&
    gh api --paginate --slurp 'repos/<owner>/<repo>/commits/<head sha>/check-runs?check_name=merge-window&per_page=100' |
      jq -ec --argjson apps "$apps" '[.[].check_runs[] | select($apps == [] or (.app.id | IN($apps[])))] | max_by(.id) | {status, conclusion, title: .output.title}'
)
```

- A `success`, or no run at the head (`{"status":null,"conclusion":null,"title":null}`): the enqueue goes on.
  A `success` whose title starts `Could not judge, holds nothing: ` is such a success.
  The window gives way and holds no head when the last completed repository read's start time is more than 15 minutes old.
  Before any complete read, it measures from persistent `merge_window_passes.watched_at` instead.
  Partial reads do not renew the time.

- A `failure` whose title starts `Held by ` or `Not judged: ` holds the head: enqueue nothing, turn no auto-merge on, name the title in your summary, and read the window again on each wake before you enqueue.

- A read that fails (the command exits other than 0), or any other run, decides nothing: enqueue nothing, turn no auto-merge on, name the failed read, or the run as the read printed it, in your summary, and read the window again on a later wake.
