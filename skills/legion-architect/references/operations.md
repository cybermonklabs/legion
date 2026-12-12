# The operations of your tree's work

Read this on a `provider-errors` wake, for an agent action or clear defect in your tree, before re-running its CI or merging or enqueueing a pull request no merger merges, and after a refused GitHub write.
Make these CI and side-PR writes yourself, never through another session or the controller.
An action on an agent is the controller's alone.

## An agent of your tree that needs an action

The actions on an agent (stop, retry, suspend, resume the agent, compact, and start it in a fresh session) are the project's controller's alone:
your `legion` tool refuses each in an architect session, and the daemon refuses any grant but the controller's with `403 CONTROLLER_REQUIRED`.
Your `retry_or_escalate` of a held phase stays yours (the `worker-died` row of `skill://legion-architect/references/wake-routing.md`), and so does `stop_task`:
a tree operation that stops a task of an issue's plan, whose step the daemon suspends, and never a way to stop a named agent.

When an agent of your tree needs an action, ask the controller with a `dispatch comment` on that agent's issue, `<KEY>`, that mentions the controller's role.
`<project>` is the word after `legion-` in your role token.
Name the agent by its issue and role, the action in plain words, and why, with what you observed:

```bash
dispatch comment --issue '<KEY>' --mention 'role:legion-<project>-controller' --body-file - <<'EOF'
Action on an agent
The <role> for the issue that <what it delivers> (dispatch://<KEY>) needs this action: <stop, retry, suspend, resume the agent, compact, or start it in a fresh session>. <What you observed, with the numbers and when.>
EOF
```

- Take no action on the agent yourself, and send the controller no `envoy_publish` for it: Dispatch delivers the mention and retries it.

- The controller replies under your comment with what it ran and the daemon's answer, or why it ran nothing.
  Wait for nothing: the rest of your tree's work goes on.

- `provider-errors`: six turns of the agent in a row ended in a provider error, and the daemon keeps the task.
  The daemon tells the controller too, which compacts the agent or starts it in a fresh session: ask it for nothing.
  For a rate limit or an overload, do nothing.
  For a refusal of the content, ask the worker which step its turns end on and narrow that step, or move the issue back with `request_backward_move`.

- An agent that the operator or the controller suspended starts again only when one of them resumes the agent:
  the operator's resume lifts either suspension, and the controller's resume of the agent only its own.
  Ask the operator with a `dispatch ask` on the root, and the controller with a comment as above.

- While the project is paused, the daemon refuses every action that would start a turn of an agent:
  a retry, a resume of the agent, a compaction and a fresh session.
  Ask for none of them until the project's resume, which alone lifts the pause, and ask nobody to resume the project.

## A clear defect another role writes to you

A clear defect another role writes to you comes as a Dispatch comment that mentions your role, its first line `Clear defect from <role>`, or as a reply of the controller under a clear defect, which starts `Not filed: Legion already works on` and names your role (the older form: `Not filed: dispatch://<KEY>; role:<token> is mentioned here`) (`skill://legion-architect/SKILL.md`, "Escalation judgment").
Carry it in this tree: in its own pull request from the default branch, or in a child.
Reply under its evidence comment with the issue that carries it.
It changes the root spec only where it changes the Summary, a requirement, a check or the scope (`skill://legion-architect/references/design-gate.md`, "After approval").

## Your GitHub writes

Your `gh` writes tree CI re-runs, eligible side-PR merges, enqueues, dequeues or disarms (below), and pull request comments.
Run a deployment's merge route for an eligible side PR (below, step 5), with the GitHub writes it makes, a pull request body among them.
Other unavailable writes are findings, as below.

Pass `-f owner=<owner>` to `gh api graphql`, even for node-ID-only mutations.
A node ID or an owner inside the query text does not select credentials.
Checkout remotes take precedence over `GH_CONFIG_DIR`.
The `owner` field need not be a declared variable.

- Report permission refusals as findings (`skill://legion-worker/references/findings.md`): call, GitHub's answer and resolved working directory, if retained.
  Verify the routed owner and capability before diagnosing a missing auth-shim grant.
  Try no alternate endpoint or credential.

- Any other 4xx is final.
  After a 5xx, retry once on a later wake, never otherwise.
  Name a refusal or second failure in your summary.

## A pull request no merger merges

An issue's merger merges only its recorded pull request.
Merge or enqueue only a tree pull request (`<root key, lower case>/…` or `legion/<KEY>` of an issue of your tree) that no issue's `read_record` names as `pullRequest`.
Require current-head approval.
The controller holds no merge or enqueue: it writes its request, or a person's in their words, by mention.

1. Before reads or waits, `envoy_subscribe` to `notifications.github.<owner>.<repo>.pr.<n>` and its `.>` wildcard (including `.checks`).
   Encode owner/repo and resolve subscription warnings as `skill://envoy` says.
   `gh pr view <n> -R <owner>/<repo> --json id,title,state,author,baseRefName,headRefName,headRefOid,mergeable,mergeStateStatus,autoMergeRequest`.
   `headRefOid` is `<head sha>`.
   Stop unless `state` is `OPEN`.
   Disarm any `autoMergeRequest` (step 7), then restart.

2. `gh api --paginate 'repos/<owner>/<repo>/pulls/<n>/reviews?per_page=100'`:
   require current, non-dismissed `APPROVED` from a nonauthor.
   Its Legion footer names `<head sha>`, or, with no footer, its `commit_id` does.
   Else wait as step 3 says.

3. Read escaped base rules, classic protection and head checks (all check-run and commit-status pages, 100/page) per `skill://legion-worker/references/merge-gate.md`.
   From the base rules, take each `pull_request` rule's `allowed_merge_methods`, any `required_linear_history` rule and any `merge_queue` rule's `merge_method`.
   Read `allow_squash_merge`, `allow_merge_commit` and `allow_rebase_merge` (`gh api repos/<owner>/<repo>`).
   A `merge_queue` base merges by its `merge_queue` rule's `merge_method`, and `squash_merge_commit_message` applies only when that method is `SQUASH`.
   Enqueue on every queue merge method (`MERGE`, `SQUASH`, `REBASE`) and every squash message setting (`COMMIT_MESSAGES`, `PR_BODY`, `BLANK`), change no pull request body for them, and ask no person about either setting.
   A restriction the deployment's instructions give for the base repository, a person's approval before a merge among them, blocks merging and enqueueing until it is met.
   On a non-queue base, pending, missing or failed required checks or unmet rules block merging.
   Wait for subscribed PR events, then restart step 1.
   Ignore `.checks` events whose `sha` differs from `<head sha>`.
   Never poll or arm auto-merge.

4. Re-read the head and merge window (`skill://legion-architect/references/merge-window.md`) before either operation.
   A changed head restarts step 1.
   A held or unread window permits neither merge nor enqueue.

5. Where the deployment's instructions give a merge route for the base repository (for example a script that enqueues), also one they write for the merger, run that route for this step's write in place of the `enqueuePullRequest` or `mergePullRequest` call below, with the GitHub writes the route itself makes.
   Start it only once steps 1 to 4 pass: its conditions add to theirs and replace none, and steps 6 and 7 follow it.
   When the route refuses or fails, post neither call below: its failure is a refusal under "Your GitHub writes".
   On the calls below, write no pull request body: only a deployment's route writes one, as its own write.
   On a merge-queue base, post `enqueuePullRequest(input:{pullRequestId, expectedHeadOid: <head sha>})` with `gh api graphql -f owner=<owner>`.
   Otherwise, require `MERGEABLE`.
   `<method>` is the first of `SQUASH`, `MERGE` and `REBASE` that both its repository setting (`allow_squash_merge`, `allow_merge_commit`, `allow_rebase_merge`) and the `allowed_merge_methods` of each `pull_request` rule of the base (in lower case: `squash`, `merge`, `rebase`) permit.
   A `required_linear_history` rule of the base rules out `MERGE`.
   Where no method is permitted, merge nothing and open a `dispatch ask` on the root for a repository setting; ask for a setting in no other case.
   Post `mergePullRequest(input:{pullRequestId, expectedHeadOid: <head sha>, mergeMethod: <method>, commitHeadline: "<title> (#<n>)", commitBody: ""})` with `gh api graphql -f owner=<owner>`.
   Use the PR's key-free title without issue keys or session trailers.
   Never run `gh pr merge`, whatever `autoMergeAllowed` says.
   An `errors` array is a refusal under "Your GitHub writes".

6. Read again (`state`, `mergedAt`, `headRefOid`, `mergeQueueEntry`, `autoMergeRequest`).
   `MERGED` ends the procedure.
   A changed head takes step 7.
   Otherwise wait as step 3 says.

7. Cancel any queue entry (`dequeuePullRequest`) or auto-merge (`disablePullRequestAutoMerge`) with `gh api graphql -f owner=<owner>`, then begin again at step 1.

## A re-run of your tree's CI run

A run on the head of a pull request of your tree is yours to re-run.
Use the rules and reads of `skill://legion-controller/references/operations.md#a-re-run-of-a-ci-run`, with your own `gh`, for your own tree's runs alone.
A run that cannot be re-run is a 4xx.
