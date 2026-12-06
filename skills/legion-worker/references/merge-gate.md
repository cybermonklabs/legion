# The merge gate: review and the production check

Read this for review, approval or production checks of merged issues.
The role prompt holds submission, footer, thread and CI rules.
Read the merger's steps in its role prompt.

## The reviewer

1. Read CI on GitHub and `dispatch results --issue <issue>`, never a handoff.

2. For runtime diffs, run `task(agent="thermonuclear-deep-review")` and `task(agent="thermonuclear-code-quality")` once at the reviewed head.
   Give each agent only the round's diff.
   Name its commit, head and whole change or `git diff <sha> <head>` in each task.
   For a base merge, supply its resolution (`git show --remerge-diff <merge>`) and this change's own commits since that commit.
   Read the daemon's final `Last reviewed commit: <sha>.` and `Review entry: <n>.` sentences as your role prompt says.
   `wait` for both jobs.

3. Treat a missing report or a pointer elsewhere as a failed run.
   Run that agent again, or read its transcript.
   Neither your diff reading nor a bare-verdict rubric answer replaces its report.
   If neither remedy is possible, tell the architect that half of the round has no review.
   Wait unapproved for the architect's answer, with a `WAITING` line naming what you await.

4. Answer every `CHANGES` finding with `REQUEST_CHANGES` or a reason it does not stand.
   For runtime diffs, require both halves at the reviewed head before `APPROVE`.
   For non-runtime diffs, require both `Thermo` rows to read `not run`, or no `Thermo` line for docs-only changes.

### What the base requires

`merge-window` arrives after approval.
Exclude it from required checks and review, test, acceptance or fix decisions.

Read the base's required checks with its name escaped in the same command.
A raw `#` or `%` reads another branch.

```bash
base=$(gh pr view <n> -R <o>/<r> --json baseRefName -q .baseRefName) && \
  base_path=$(jq -rn --arg b "$base" '$b | split("/") | map(@uri) | join("/")') && \
  echo rulesets: && gh api --paginate "repos/<o>/<r>/rules/branches/$base_path" --jq '.[] | select(.type=="required_status_checks") | .parameters.required_status_checks[].context' && \
  echo protection: && gh api "repos/<o>/<r>/branches/$base_path" --jq '.protection.required_status_checks.checks[].context' && \
  echo code_scanning: && gh api --paginate "repos/<o>/<r>/rules/branches/$base_path" --jq '.[] | select(.type=="code_scanning") | .parameters'
```

A `code_scanning` rule requires an analysis that no status-check list names.
A refused GitHub read leaves the required set unknown.
Tell the architect.
Do not approve.
Wait with a `WAITING` line naming the read.

### The head's checks

- Read the check runs and, every page, the commit statuses:
  `gh api --paginate 'repos/<o>/<r>/commits/<headRefOid>/status?per_page=100' --jq '.statuses[] | [.context, .state] | @tsv'`.
  Read the list, never the endpoint's top-level `state`, which reads `pending` for a head with no status.

- Use the latest `started_at` per run name and newest status per context.
  Choose across all pages because `--paginate` runs `--jq` per page.

- Wait unapproved for CI settlement for required runs `queued`, `requested`, `waiting`, `pending` or `in_progress`, or statuses `pending`.
  Never poll.
  Environment approval, another App's check run and a status left `pending` have no bound.
  After usual CI time, tell the architect and wait.

- Non-required checks hold no approval, but report breakage from their red logs as findings.
  Name other red checks in the review body.

- `mergeWait`'s `checkRuns` counts only runs a settlement applied.
  Read GitHub before acting.

### A required item with no run at the head

Never approve while a required item has no run.
Sort these cases in order.
If case 2, 3, 4 or 6 applies, tell the architect.
For those cases, wait unapproved with a `WAITING` line naming what you await.

1. Read `gh pr view <n> --repo <o>/<r> --json mergeable,mergeStateStatus` first.
   `DIRTY` needs a forward merge by the implementer before `merging`, or the merger during it.
   The daemon requests it and names the new head.
   For `UNKNOWN`, read each minute for up to five minutes, then report it to the architect as a refused read.

2. A fork head whose runs stand `action_required` waits on a maintainer.
   Never close and reopen it.

3. A check only a commit status reports, or a workflow another repository defines: nothing here starts it.
   Never close and reopen it.

4. If the required base workflow's `paths` or `paths-ignore` skips every changed file, a reopen sends the same event.
   The head or workflow must change.

5. Use the remedy only for a non-fork `BLOCKED` head (`--json isCrossRepository`) with no `action_required` run.
   Both lists must lack the item's run.
   The merge commit's `.github/workflows/` must define a job that reports the item.
   Its workflow must run on `pull_request` with no `types` excluding `reopened`.
   No `branches` filter may exclude the base.
   No path filter may skip the whole change.
   A job reports its `name:` or key, with ` (<matrix values>)` for matrices or `<calling job> / <job>` for reusable workflows.
   For `code_scanning`, analysis jobs use their own names.
   The code-scanning App reports `CodeQL`.
   Tell the architect why.
   Follow the repository's documented timing for the close and reopen.
   Close and reopen the pull request at the same head.
   Approve only once the item's run concluded green.
   One close/reopen covers every head item.
   Name the others in that message to the architect.
   Apply no remedy to a head with a case 2 or 3 item.
   Never reopen an item still without a run after the reopen's runs conclude.

6. Anything else.

### The issue's checks

Follow `skill://legion-worker/references/findings.md#delivery-parts-and-independent-repairs` for these three approval cases:

| Pull request | Required evidence |
| --- | --- |
| Delivery head | Every required `before_merge` check, except for a qualifying staged part. |
| Qualifying staged part | Clean exact-head technical review, green required repository checks and its own red-on-`main`, green-at-head tests. |
| Independent repair | Its own defect proof, clean exact-head technical review and green required repository checks, not the issue's final checks. |

Keep delivery heads and parts attributed.
Independent repairs deliver none of the issue's requirements and must not be its delivery heads.
Part and repair reviews complete neither issue review nor acceptance.
Gate the completing head and acceptance on every required check at that head.
Missing or failed required evidence cannot remove delivery gates through relabelling.

Apply `skill://legion-worker/references/ci-checks.md` to each applicable `ci_check`.
With no earlier tester step, read the implementer's evidence.
For a whole-suite `run` with no standing pass, report the finding to the architect.
Wait for its rewrite.
Request no changes for it.

### A merge of the base is reviewed for what it changed

After a forward merge, read it and this change's own commits since your last submitted review's footer `head` (`skill://legion-worker/references/conflicts-and-rewrites.md#reading-a-merge-of-the-base` lists your reviews).

## The production check after the merge

- `projects.<KEY>.production_check` in `legion.yaml` is `tester` (default) or `off`, which opens no check after merge.
  Only the role that opened a check may report it (`CHECK_ROLE_MISMATCH`).

- Reach the deploy as its deployment instructions say.
  Notify a named agent or role with `envoy_publish`, the merge commit and `expects_reply: false`, without awaiting a reply.
  Ask with `dispatch ask` only when the instructions name nobody, leaving the look `pending`.

- Do not count staging as production because staging may lack resources production runs.

- Report each look's verdict as your role prompt says.
  For a `fail`, follow `skill://legion-worker/references/findings.md` without filing an issue.
