# Merge the base

Read it when you make a merge of the base for a trigger of `skill://legion-pr-state` part 4.

1. **Use the issue's bookmark, not `@`,** which may hold another role's edits.
2. **Fetch the base, then read its own agent guide.** Fetch only the pull request's base branch, by its exact name: `jj git fetch --remote origin --branch 'exact:<base>'`. Read the guide from the fetched base, not from your checkout, which can be older: `git show 'refs/remotes/origin/<base>:AGENTS.md'`, or `CLAUDE.md` where the base has no `AGENTS.md`.
3. **Follow the forward-merge procedure that guide names,** such as one across a structural move. Where it names none, make the plain merge with `jj new` from the issue's bookmark and the base at `origin`. Quote the base's name as a string in the revset. Write the merge's message in the repository's commit convention.
4. **Resolve in the merge commit.** Keep the intent of both sides. Where the base changed code that the change uses, make the change fit it, also where no text conflict shows. Restore a generated file from the base, and run the repository's generator on the merged source.
5. **Check the merged tree, not each side.** Build with each build tag that CI uses. Run by name each test that the base added and each test of the files that the merge changed. Read each reader of a record or schema that either side changed. Compare your resolution with git's own merge of the two parents (`git merge-tree`). Each line that your resolution drops or restores is on purpose.
6. **Post a comment, then push the checked merge.** The comment names the conflict's files, the two reads or the check, and the base's SHA.
7. **Record the results at the new head yourself.** Record there each pass of step 5, since the new head is the merge commit that step 5 checked. Run again only each check that the merge can reach and step 5 did not run. Record each other check again with the old head, why the merge cannot reach it, and its earlier negative control. Read CI's checks from CI. Ask no other role for a result or a round.
