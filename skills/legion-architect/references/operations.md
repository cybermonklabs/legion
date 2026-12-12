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

You write tree CI re-runs, PR comments, and eligible side-PR merges, enqueues, dequeues, disarms and merge-route writes; other unavailable writes are findings.

Post every GraphQL call, node-ID-only ones too, with `gh api graphql -f owner=<owner>`, even if the query lacks `$owner`: its text selects no credential, and checkout remotes outrank `GH_CONFIG_DIR`.

- A permission refusal is a finding (`skill://legion-worker/references/findings.md`): the call, GitHub's answer and any retained resolved working directory.
  Verify the routed owner and capability before diagnosing a missing auth-shim grant; try no other endpoint or credential.

- Any other 4xx is final; retry a 5xx once on a later wake; name a refusal or second failure in your summary.

## A pull request no merger merges

Merge or enqueue only a tree PR (`<root key, lower case>/…` or `legion/<KEY>` of a tree issue) that no `read_record` names as `pullRequest`.
The controller merges and enqueues nothing; it mentions you with its request or a person's words.

1. First `envoy_subscribe` to `notifications.github.<owner>.<repo>.pr.<n>` and its `.>`, encoding and warnings as `skill://envoy` says.
   `gh pr view <n> -R <owner>/<repo> --json id,title,state,author,baseRefName,headRefName,headRefOid,mergeable,mergeStateStatus,autoMergeRequest`: `headRefOid` is `<head sha>`.
   Stop unless `state` is `OPEN`; with an `autoMergeRequest`, take step 7.

2. Require in `gh api --paginate 'repos/<owner>/<repo>/pulls/<n>/reviews?per_page=100'` a current, non-dismissed nonauthor `APPROVED` whose Legion footer, or with none its `commit_id`, names `<head sha>`; else wait (step 3).

3. Per `skill://legion-worker/references/merge-gate.md`, read escaped base rules, classic protection and all head check-run and status pages, 100/page.
   The queue merges by its `merge_method`, using `squash_merge_commit_message` only for `SQUASH`: enqueue under any values, asking no person.
   A deployment's restriction for the repository, a person's required approval included, blocks merge and enqueue until met.
   On a non-queue base, pending, missing or failed required checks or unmet rules block merging.
   Wait for subscribed events, ignoring `.checks` not for `<head sha>`, then restart step 1; never poll or arm auto-merge.

4. Before either operation, re-read the head and merge window (`skill://legion-architect/references/merge-window.md`): a changed head restarts step 1; a held or unread window blocks both.

5. A deployment's merge route for the repository, even the merger's, replaces your call below with all its writes, a PR body included; your calls write none.
   Run it only once steps 1 to 4 pass; its conditions add to theirs, replacing none; steps 6 and 7 follow.
   If it refuses or fails, make neither call.
   On a merge-queue base, post `enqueuePullRequest(input:{pullRequestId,expectedHeadOid:<head sha>})`.
   Otherwise require `MERGEABLE`; `<method>` is the first of `SQUASH`, `MERGE`, `REBASE` that its `allow_*` flag in `gh api repos/<owner>/<repo>` and each `pull_request` rule's lower-case `allowed_merge_methods` permit, never `MERGE` under `required_linear_history`.
   With none permitted, merge nothing and open a root `dispatch ask` for a repository setting, the only case to ask for one.
   Post `mergePullRequest(input:{pullRequestId,expectedHeadOid:<head sha>,mergeMethod:<method>,commitHeadline:"<title> (#<n>)",commitBody:""})`, `<title>` without issue keys or session trailers.
   Never run `gh pr merge`, whatever `autoMergeAllowed` says.
   A route's refusal or failure, like an `errors` array, is a refusal under "Your GitHub writes".

6. Re-read `state,mergedAt,headRefOid,mergeQueueEntry,autoMergeRequest`: `MERGED` ends, a changed head takes step 7, else wait (step 3).

7. Cancel any queue entry (`dequeuePullRequest`) or auto-merge (`disablePullRequestAutoMerge`), then restart step 1.

## A re-run of your tree's CI run

A run on the head of a pull request of your tree is yours to re-run.
Use the rules and reads of `skill://legion-controller/references/operations.md#a-re-run-of-a-ci-run`, with your own `gh`, for your own tree's runs alone.
A run that cannot be re-run is a 4xx.
