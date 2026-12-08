# Merge the base

Read the merge procedure only for a trigger of `skill://legion-pr-state` part 4.
The workspace procedures also apply before a role's first commit and when a reviewer pushes cleanup.

## Before the first commit

1. **Read both issue heads and the existing edits.**
   In the shared workspace, fetch the issue branch before your turn's first commit:

   ```sh
   jj -R "$LEGION_WORKSPACE" git fetch --remote origin --branch 'exact:legion/<issue>'
   jj -R "$LEGION_WORKSPACE" log -r 'bookmarks(exact:"legion/<issue>") | remote_bookmarks(exact:"legion/<issue>", exact:"origin") | @-'
   jj -R "$LEGION_WORKSPACE" log -r @ --no-graph -T 'empty'
   ```

   Replace `<issue>` with `LEGION_ISSUE`.
   Account for the local issue bookmark, GitHub's issue head and every parent of `@`.
   The local head can contain a commit whose push failed.
   If `@` is not empty, read `jj -R "$LEGION_WORKSPACE" diff -r @`.

2. **Choose the containing head when the heads are comparable by ancestry.**
   Keep both issue heads in its history, including local unpushed commits.
   Also preserve the commits beneath the existing `@`.
   If the heads diverge, make no commit or merge.
   Tell the architect both issue heads and the parents of `@`.
   Wait for its decision about the unpushed work.

3. **Preserve the edits at the turn's start.**
   Call the containing revision `<start>`.
   If `@` is empty, run `jj -R "$LEGION_WORKSPACE" new '<start>'`.
   If you wrote every edit in `@`, use these steps:

   ```sh
   jj -R "$LEGION_WORKSPACE" rebase -r @ -d '<start>'
   jj -R "$LEGION_WORKSPACE" new
   jj -R "$LEGION_WORKSPACE" squash --from @- --into @
   ```

   Resolve each conflict that the rebase leaves.
   Otherwise, or if ownership is uncertain, run `jj -R "$LEGION_WORKSPACE" new '<start>'`.
   This leaves the existing edits in their original change.
   Never describe or split the working-copy commit that you found at the turn's start.
   Make path-scoped commits of your own work.
   The reviewer uses `@-` as `<start>` in its private clone, without the shared-workspace fetch.

## Merge the base

1. **Use both issue heads, not `@`.**
   Fetch the exact issue branch and base branch:

   ```sh
   jj -R "$LEGION_WORKSPACE" git fetch --remote origin --branch 'exact:legion/<issue>' --branch 'exact:<base>'
   jj -R "$LEGION_WORKSPACE" log -r 'heads(bookmarks(exact:"legion/<issue>") | remote_bookmarks(exact:"legion/<issue>", exact:"origin"))'
   ```

   Choose the containing issue head.
   If the local and GitHub issue heads diverge, stop before the merge.
   Tell the architect both heads and the command's output.
   Preserve the local unpushed commit and existing `@` edits until its decision.

2. **Read the fetched base's own agent guide.**
   Use `git show 'refs/remotes/origin/<base>:AGENTS.md'`, or `CLAUDE.md` where the base has no `AGENTS.md`.
   Read no older checkout copy.

3. **Follow the forward-merge procedure that the guide names,** such as one across a structural move.
   Where it names none, make the plain merge:

   ```sh
   jj -R "$LEGION_WORKSPACE" new 'exactly(heads(bookmarks(exact:"legion/<issue>") | remote_bookmarks(exact:"legion/<issue>", exact:"origin")), 1)' '"<base>"@origin' -m '<message>'
   ```

   Quote the base's name as a string in the revset.
   Use the repository's commit convention for `<message>`.
   If the command refuses, report its output to the architect.

4. **Resolve in the merge commit.**
   Keep the intent of both sides.
   Adapt the change to base changes that it uses, even without a text conflict.
   Restore generated files from the base.
   Run the repository's generator on the merged source.

5. **Check the merged tree, not each side.**
   Build with each build tag that CI uses.
   Run by name each test that the base added and each test of files that the merge changed.
   Read each reader of a record or schema that either side changed.
   Compare the resolution with git's merge of the two parents (`git merge-tree`).
   Account for each line that the resolution drops or restores.

6. **Post a comment, then push the checked merge.**
   The comment names the conflict's files, the two reads or the check, and the base's SHA.

7. **Record the results at the new head yourself** under `skill://legion-pr-state` part 5.
   Record each run of step 5 at the merge commit that it checked.
   Decide run or carry for the other applicable checks.
   Preserve qualifying evidence and its earlier negative control for each carry.
   Read CI's checks from CI.
   Ask no other role for a result or a round.

## Reviewer pushes

1. **Push to GitHub, not your clone's `origin`.**
   `origin` is the issue's shared clone.
   `github` is the repository on GitHub.
   After your path-scoped split, use the normal transport:

   ```sh
   jj -R "$LEGION_WORKSPACE" git fetch --remote github --branch 'exact:legion/<issue>'
   jj -R "$LEGION_WORKSPACE" bookmark track 'legion/<issue>@github'
   jj -R "$LEGION_WORKSPACE" bookmark set 'legion/<issue>' -r @-
   jj -R "$LEGION_WORKSPACE" git push --remote github --bookmark 'legion/<issue>'
   ```

2. **Report refused movement to the architect** with its output.
   Never force the bookmark or push.

3. **Verify the pull request's head before you pass it:**
   `gh pr view <n> --repo <owner>/<repo> --json headRefOid --jq .headRefOid`.
   Pass only the pushed head whose diff and evidence you reviewed.
