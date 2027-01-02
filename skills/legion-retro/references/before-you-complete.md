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
3. **Check the shared workspace.** This command must succeed and print nothing:

   ```sh
   jj -R "<copy>" log -r '((change_id(<recorded change ID>) ~ divergent()) | (::@ ~ empty())) ~ ::(remote_bookmarks() | commit_id(<revision>) | commit_id(<recorded commit ID>))' --no-graph -T 'commit_id ++ "\n"'
   ```

   It prints the recorded change if anything changed it, also only its description, and each commit in or under `@` that holds an edit.
   It leaves out what is pushed and what was in or under `@` when you recorded it.
   So it passes where the merger or Legion moved `@` and left no unpushed edit there or in the recorded change. An empty commit, such as a clean base merge, holds no edit.

4. **Confirm stability.** If there is a pull request, read its head again and require it to equal `<revision>`.
