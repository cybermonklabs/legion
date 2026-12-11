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
Any other write your `gh` cannot make is a finding (`skill://legion-worker/references/findings.md`).

Pass `-f owner=<owner>` to `gh api graphql`, even for node-ID-only mutations.
A node ID or an owner inside the query text does not select credentials.
Checkout remotes take precedence over `GH_CONFIG_DIR`.
The extra `owner` field works without declaring `$owner`.

- Report a permission refusal with the call, GitHub's answer, and any retained working directory.
  Verify the routed owner and capability before diagnosing a missing auth-shim grant.
  Try no alternate endpoint or credential.

- Any other 4xx is final.
  After a 5xx, retry once on a later wake, never otherwise.
  Name a refusal or second failure in your summary.

## A pull request no merger merges

An issue's merger merges the pull request its issue records, and no other.
Merge or enqueue only a tree pull request (`<root key, lower case>/…` or `legion/<KEY>` of an issue of your tree) that no issue's `read_record` names as `pullRequest`.
Require current-head approval and no `skill://legion-architect/references/merge-window.md` hold.
The controller holds no merge or enqueue: it writes its request, or a person's in their words, by mention.

1. `gh pr view <n> -R <owner>/<repo> --json id,title,state,author,baseRefName,headRefName,headRefOid,mergeable,mergeStateStatus,autoMergeRequest`.
   `headRefOid` is `<head sha>`.
   Any `state` other than `OPEN` ends the procedure.
   If `autoMergeRequest` is non-null, disarm it (step 7) and begin again.

2. `gh api --paginate 'repos/<owner>/<repo>/pulls/<n>/reviews?per_page=100'`:
   require a current, non-dismissed `APPROVED` review from someone other than `author`.
   Its Legion footer names `<head sha>`, or, with no footer, its `commit_id` does (`skill://legion-worker/references/merge-gate.md`).
   Else merge or enqueue nothing.

3. Read escaped base rules, classic protection, and all pages of head check runs and commit statuses (100/page) per `skill://legion-worker/references/merge-gate.md`.
   Read `allow_squash_merge` and `squash_merge_commit_message` (`gh api repos/<owner>/<repo>`).
   On a `merge_queue` base with `COMMIT_MESSAGES`, enqueue nothing and open a root `dispatch ask`: only a person changes it.
   On a non-queue base, wait on a wake for pending, missing or failed required checks or unmet rules.
   Never poll and never arm auto-merge while waiting.

4. Re-read the head and `skill://legion-architect/references/merge-window.md` before either operation.
   A changed head restarts step 1.
   A held or unread window permits neither merge nor enqueue.

5. On a merge-queue base, post `enqueuePullRequest(input:{pullRequestId, expectedHeadOid: <head sha>})` with `gh api graphql -f owner=<owner>`.
   Otherwise, require `MERGEABLE` and `allow_squash_merge: true`.
   Post `mergePullRequest(input:{pullRequestId, expectedHeadOid: <head sha>, mergeMethod: SQUASH, commitHeadline: "<title> (#<n>)", commitBody: ""})` with `gh api graphql -f owner=<owner>`.
   Use a key-free title without issue keys or session trailers, never GitHub's default.
   Never run `gh pr merge` or arm auto-merge, whatever `autoMergeAllowed` says.
   An `errors` array is a refusal, handled as "Your GitHub writes" says.
   Ask for a repository setting only when the permitted route requires it.

6. Read again (`state`, `mergedAt`, `headRefOid`, `mergeQueueEntry`, `autoMergeRequest`).
   `MERGED` ends the procedure.
   A changed head takes step 7.
   Else read an open pull request again on a later wake.

7. Cancel any queue entry (`dequeuePullRequest`) or auto-merge (`disablePullRequestAutoMerge`) with `gh api graphql -f owner=<owner>`, then begin again at step 1.

## A re-run of your tree's CI run

A run on the head of a pull request of your tree is yours to re-run.
Use the rules and reads of `skill://legion-controller/references/operations.md#a-re-run-of-a-ci-run`, with your own `gh`, for your own tree's runs alone.
A run that cannot be re-run is a 4xx.
