# Merge the base

Read it when you make a merge of the base for a trigger of `skill://legion-pr-state` part 4.

1. **Use the issue's bookmark, not `@`,** which may hold another role's edits.
2. **Follow the repository's own procedure** where one applies, such as one across a structural move. Else fetch only the pull request's base branch, by its exact name. Make the merge with `jj new` from the issue's bookmark and the base at `origin`. Quote the base's name as a string in the revset. Write the merge's message in the repository's commit convention.
3. **Resolve in the merge commit.** Keep the intent of both sides. Where the base changed code that the change uses, make the change fit it, also where no text conflict shows. Restore a generated file from the base, and run the repository's generator on the merged source.
4. **Check the merged tree, not each side.** Build with each build tag that CI uses. Run by name each test that the base added and each test of the files that the merge changed. Read each reader of a record or schema that either side changed. Compare your resolution with git's own merge of the two parents (`git merge-tree`). Each line that your resolution drops or restores is on purpose.
5. **Post a comment, then push the checked merge.** The comment names the conflict's files, the two reads or the check, and the base's SHA.
6. **Record the results at the new head yourself.** Run again each check that the merge can reach. Record each other check again with the old head, why the merge cannot reach it, and its earlier negative control. Read CI's checks from CI. Ask no other role for a result or a round.
