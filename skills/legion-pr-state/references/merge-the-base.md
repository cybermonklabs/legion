# Merge the base

Read it when you make a merge of the base for a trigger of `skill://legion-pr-state` part 4.

1. **Preserve the issue's work before the merge.**
   Keep unpublished commits and inherited working-copy edits.
   Use the issue's bookmark, never `@`, as a merge parent.
2. **Fetch the issue branch and the base by exact name:**
   `jj -R "$LEGION_WORKSPACE" git fetch --remote origin --branch 'exact:legion/<issue>' --branch 'exact:<base>'`.
   Compare the local and fetched issue heads and every current parent of `@`.
   Select the sole newest comparable issue head.
   If histories diverge or a parent holds work that selection would omit, stop before committing or merging.
   Report the command's output, both issue heads and every current parent to the architect.
   Never automatically merge competing issue histories or force a push.
   Read the fetched base's guide with `git show 'refs/remotes/origin/<base>:AGENTS.md'`, or `CLAUDE.md` where needed.
3. **Follow the forward-merge procedure that guide names,** including any procedure for a structural move.
   Do not replace a failed repository procedure with a plain merge.
   Where it names none, make the plain merge from the sole issue head and the base:
   `jj -R "$LEGION_WORKSPACE" new 'exactly(heads(bookmarks(exact:"legion/<issue>") | remote_bookmarks(exact:"legion/<issue>", exact:"origin")), 1)' '"<base>"@origin' -m '<message>'`.
   Use the repository's commit convention for the message.
   A refused operation stops this procedure: report its output and the heads, not a fallback.
4. **Resolve in the merge commit.** Keep the intent of both sides. Where the base changed code that the change uses, make the change fit it, also where no text conflict shows. Restore a generated file from the base, and run the repository's generator on the merged source.
5. **Check the merged tree, not each side.**
   Read incoming files with `git diff --stat <merge>^1 <merge>` and the resolution with `git show --remerge-diff <merge>`.
   A check reached by either runs again.
   A check the merge was made to enable has no earlier pass to carry.
   Build with each build tag that CI uses.
   Run by name each test that the base added and each test of the files that the merge changed.
   Read each reader of a record or schema that either side changed.
   Compare the resolution with git's own merge of the two parents (`git merge-tree`).
   Each line that your resolution drops or restores is on purpose.
6. **Post a comment, then push the checked merge.** The comment names the conflict's files, the two reads or the check, and the base's SHA.
7. **Record the results at the new head yourself,** under section 5 of `skill://legion-pr-state`.
   Record each run of step 5 at the merge commit it checked.
   Run only affected checks that step 5 did not run.
   Record unaffected qualifying passes as carries, with the earlier head, impact reason and exact original `negative_control`.
   Read CI's checks from CI.
   Ask no other role for a result or a new round.
