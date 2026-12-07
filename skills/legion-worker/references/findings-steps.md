# The steps of a finding's routes

Read this when `skill://legion-worker/references/findings.md` sends you here for a route's steps. That file states the rule that each section here carries out.

## Write by a mention

1. Find the issue: the issue of an open pull request on a `legion/<KEY>` branch that changes that code.
   Or take the open issue that `dispatch search` finds for it.
   Read the open pull requests' files as `skill://legion-worker/references/github-reads.md` says, never one `gh` call each.
2. Walk its `child_of` links up to the top of the tree that holds it.
   Stop before the first parent of another project.
   `dispatch read` names each parent under `Links:`.
3. Post the evidence on that issue, and mention the architect of that tree.
   Its role is `role:legion-<project>-<key of that tree, lower case>-architect`.
   The tree's key is the last issue that the walk reached.
   `<project>` is the Legion project that runs the tree.
   For your own project, it is the word after `legion-` in your role token.
   The comment's form is in `skill://legion-worker/references/findings.md#write-by-a-mention`.

## Another agent that needs an action

`<project>` is the word after `legion-` in your role token. Name the agent by its issue and role, the action in plain words, and why, with what you observed:

```bash
dispatch comment --issue '<KEY>' --mention 'role:legion-<project>-controller' --body-file - <<'EOF'
Action on an agent
The <role> for the issue that <what it delivers> (dispatch://<KEY>) needs this action: <stop, retry, suspend, resume the agent, compact, or start it in a fresh session>. <What you observed, with the numbers and when.>
EOF
```

## What the ask says

Post the evidence, then the ask that cites it:

```bash
dispatch comment --issue '<ASK KEY>' --body-file - <<'EOF'
<the evidence: commands, output with its time, file:line, links>
EOF
# Keep `File it for Legion` only when both role GitHub Apps are installed on the repository where the fix belongs.
dispatch ask --issue '<ASK KEY>' --ref 'dispatch://<ASK KEY>/comment/<id>' --question-file - \
  --option 'File an issue: <what it would track, and who would work it>' \
  --option 'File it for Legion: Legion works it once it is filed' \
  --option 'Do not file: <what stays as it is, and what that costs>' <<'EOF'
Finding from <your role token>
<what went wrong, where and to whom, with the issue in plain words followed by its link (dispatch://<KEY>) and the numbers; where the fix belongs; what each option does to whom>
The evidence is in <what the comment holds, in plain words> (dispatch://<ASK KEY>/comment/<id>).
EOF
```
