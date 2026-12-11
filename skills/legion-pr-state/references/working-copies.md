# Working copies and pushes

Read this before your turn's first commit, a cleanup push, or work in a task-specific directory.

## Assigned directory and branch

Use the directory and branch on the task's `Working copy:` line for repository commands and subagent briefs.
Substitute them for generic `$LEGION_WORKSPACE` and `legion/<issue>` examples below when the runtime assigns another task copy.
Do not infer the copy from the shell's current directory or the number of tasks.
Only an assigned fix can use the fix-copy exception of `skill://legion-pr-state/references/fix-work.md`.
Fix mode remains off until separately enabled.

After parallel-task enablement, each task has its own copy and branch in the issue's clone.
The issue-branch task uses `legion/<KEY>`. Another task uses `legion/<KEY>.<part>`.
Roles of one task share its copy except roles the runtime assigns a private clone.
Currently that exception is the built-in reviewer.
After review-role clone support is enabled, a non-committing deployment role uses its own `<issue>_<role>` clone at the task head.
A pod without the `ReviewRoles` capability must complete its update round before that role starts.
Do not use shared-workspace fallback while it waits.
Another task's commits do not appear there automatically.
One task's step can run while another task's step runs.
Between assignments, read but do not write a task copy, except for an assigned base merge.
A released or replaced pod reconstructs each copy from its own pushed branch.
Unpushed work is not preserved merely because the session survives.

## Before the first commit

Preserve both issue heads and inherited edits.
The shared copy's `origin` uses the deployment's configured repository route.
A runtime-assigned private clone skips the shared fetch/comparison below and uses `@-` as `<start>`.

1. Fetch the exact assigned branch:
   `jj -R "$LEGION_WORKSPACE" git fetch --remote origin --branch 'exact:legion/<issue>'`.
   `<issue>` is `LEGION_ISSUE` unless the task names another branch.
2. Compare the local bookmark, fetched head and every parent of `@`.
   Use `exactly(heads(@- | bookmarks(exact:"legion/<issue>") | remote_bookmarks(exact:"legion/<issue>", exact:"origin")), 1)` for `<start>`.
   It selects the sole newest comparable head, retaining local commits when they are ahead.
   A fetch or selection refusal stops commits and merges.
   Tell the architect the output, both heads and every parent of `@`.
   Preserve unpushed commits and edits until that decision. Never automatically merge competing histories or force a push.
3. Inspect the inherited change with `jj -R "$LEGION_WORKSPACE" log -r @ --no-graph -T 'empty'`.
   If it prints `true`, start a new change with `jj -R "$LEGION_WORKSPACE" new '<start>'`.
4. If it prints `false`, read `jj -R "$LEGION_WORKSPACE" diff -r @`.
   If every edit is yours, use these commands:

   ```sh
   jj -R "$LEGION_WORKSPACE" rebase -r @ -d '<start>'
   jj -R "$LEGION_WORKSPACE" new
   jj -R "$LEGION_WORKSPACE" squash --from @- --into @
   ```

   Resolve any conflicts in the new `@`. Reposition only this unpublished work, never pushed commits.
5. Otherwise, or if authorship is uncertain, run `jj -R "$LEGION_WORKSPACE" new '<start>'`.
   This sets inherited edits aside. Never describe or split that inherited commit.
   Commit only your own paths from the new change.

## Reviewer guides and range

Keep nothing in an old review clone that must outlive the turn.
Before reading base guides, fetch from GitHub into the local base ref:
`git -C "$LEGION_WORKSPACE" fetch --no-tags github 'refs/heads/<base>:refs/remotes/origin/<base>'`.
A failed fetch permits no approval. Tell the architect its output.
Read guides with `git show 'refs/remotes/origin/<base>:<path>'`.
Name the reviewed range in the review body.
List applied guides on one line: `Applied from origin/<base>: <path>, <path>`.
Use only this agent's task baseline, never another agent's review.
Unless `GIT_NO_LAZY_FETCH=1 git merge-base --is-ancestor <commit> <head>` exits 0, read the whole change.
This includes a missing baseline or `none`. Never permit lazy fetching for that ancestry test.

## Reviewer cleanup transport

Review in the private clone at the assigned head, using SHA-based `git` reads.
For read-only `jj` inspection, use `--ignore-working-copy` to avoid snapshotting concurrent work.
That read rule does not prohibit the explicitly permitted neutral-cleanup mutations below.
Qualify cleanup through `skill://legion-pr-state/references/check-results.md` before deciding its head.

`origin` is the local shared clone. Push cleanup to `github`, the remote for GitHub.
Its default fetch refspec holds only the default branch.
After the path-scoped cleanup commit, use the actual task branch in this sequence:

```sh
jj -R "$LEGION_WORKSPACE" git fetch --remote github --branch 'exact:legion/<issue>'
jj -R "$LEGION_WORKSPACE" bookmark track legion/<issue>@github
jj -R "$LEGION_WORKSPACE" bookmark set legion/<issue> -r @-
jj -R "$LEGION_WORKSPACE" git push --remote github --bookmark legion/<issue>
```

A bookmark or push refusal stops the push. Report the output. Never force it.
Compare GitHub's `headRefOid` with the pushed branch's full commit id before reporting that head.
Follow the existing handoff-refusal procedure if GitHub still names an older head.
Any needed empty PR-carrier commit uses `github` too.
Carry unchanged evidence and original controls to that head. Run no non-CI check merely for the empty commit.
Read CI there. Review and report the actual PR head.

## Other pushes and completion

Push only the branch assigned by the task, or the explicit fix/beside branch while that assignment stands.
Fix mode remains off until separately enabled.
A normal implementation handoff names the pushed `@-`, not an unpushed working-copy commit.
Completion selects that task's pull request, not an assumed issue-wide pull request.
If `HANDOFF_PULL_REQUEST_BASE` names the wrong base, set the requested base with `gh pr edit` before reporting again.
A pushed commit and a matching pull-request head are separate observations.
Use the existing mismatch recovery, preserving both heads and refusing silent loss of local work.
Do not create a carrier commit when no pull request exists.
