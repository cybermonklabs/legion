# Before you complete

Report each defect. Confirm that you posted the comment or explained in your summary why you had nothing to record.
If any check below fails or evidence is missing, follow “When the retro stops” in `skill://legion-retro`.
Never move the checkout.

1. **Identify the revision.** Without a pull request, set `<revision>` to `<head>` and go to step 3.
   Otherwise read the current pull request head from GitHub as `<revision>`.
   If it equals `<head>`, go to step 3.
2. **Verify each update.** Stop unless your task says “the merger merges its pull request beside this retro”.
   - Trace every push from `<head>` to `<revision>` using the assigned merger's records or direct confirmation from that merger.
     Match the task, pull request, previous head, new head, base branch and base tip at each push.
   - Require exactly two parents per update: the previous head first and that base tip second.
     Run `git show --remerge-diff --format= --no-ext-diff --no-textconv <new-head>` in the backing Git repository for each update.
     Require success with no diff.
   - Name `<head>` and `<revision>` in the summary.
     Keep the assessment, checks and plan rating on `<head>`. Never transfer a pass to the integration commit.
3. **Check the shared workspace.** Run the command from before step 1 of `skill://legion-retro` again.
   If it prints the recorded commit ID, this step passes.
   Otherwise the merger may have moved `@`, or Legion may have made the workspace again.
   Then all three commands must succeed and print only what their comments allow:

   ```sh
   # Nothing, or the recorded commit ID: the recorded commit has no unpushed change.
   jj -R "<copy>" log -r 'present(<recorded change ID>) ~ ::(remote_bookmarks() | present(<revision>))' --no-graph -T 'commit_id ++ "\n"'
   # Nothing: `@` holds no edit.
   jj -R "<copy>" diff -r @ --name-only
   # Nothing: no local commit with an edit is under `@`. Empty commits, such as a clean base merge, hold no edit.
   jj -R "<copy>" log -r '::@- ~ empty() ~ ::(remote_bookmarks() | present(<revision>))' --no-graph -T 'commit_id ++ "\n"'
   ```

4. **Confirm stability.** If there is a pull request, read its head again and require it to equal `<revision>`.
