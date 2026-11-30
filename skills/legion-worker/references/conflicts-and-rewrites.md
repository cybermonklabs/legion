# Conflicts, retargets, and a wrong pushed commit

Use this for a base conflict, merge-forward message, retarget, needed base change, or incorrect pushed commit.

## Reintegrating the base

Merge the base forward only under these conditions:

| Role and stage | Permitted trigger |
| --- | --- |
| Implementer before review | GitHub reports `CONFLICTING`, the daemon requests it, your architect requests it for another tree's conflict, the change needs base-only code, or the pull request was retargeted. |
| Implementer after review | The daemon or merger requests it. |
| Merger at merge | A conflict, or a check broken by newer base code. |

Do not merge merely to refresh CI or copy the default branch.
Do not rebase pushed commits.

1. **Merge the issue bookmark, not `@`.** Create one merge commit with the pull request's base:

   ```bash
   base=$(gh pr view <n> -R <owner>/<repo> --json baseRefName -q '.baseRefName | @json') && \
     jj -R "$LEGION_WORKSPACE" new legion/<KEY> "${base}@origin" -m "<message>"
   ```

   `@json` quotes the base for jj.
   Follow the repository's commit-lint convention, otherwise recent base commits.
   After a split, `@` is undescribed and empty. Pushing it fails.
2. **Resolve conflicts in that commit.** Then run `jj -R "$LEGION_WORKSPACE" new` to move off it.
3. **Push and build the branch.** A clean merge can change signatures used by the branch. Rerun affected checks as below. Record unaffected non-CI checks at the new head as carried passes under `skill://legion-worker/references/results.md#what-a-result-is`. Read `ci_check` runs at the new head. The merger records no results itself. It asks the implementer, and a tester when present, to record theirs.
4. **Post one pull request comment.** Use `forward merge <old-tip-sha> → <new-tip-sha>; <permitted trigger>` with the Legion footer.

After retargeting, merge the new base the same way. Cite the new head's run in the body.
Recover jj mistakes forward with `jj new` or `jj restore <paths>`.
Do not use `jj undo`, `jj abandon` or `jj op restore`.

## Reading a merge of the base

1. **Read the resolution.** Use `git show --remerge-diff <merge>`.
2. **Read imported files.** Use `git diff --stat <merge>^1 <merge>`.
3. **Rerun checks those changes can affect.** A check that required the merge has no pass to carry.

For review, find this session's last reviewed head:

```bash
gh api --paginate repos/<o>/<r>/pulls/<n>/reviews --jq '.[] | {id, state, submitted_at, footer: ([.body // "" | scan("<!-- legion: (\\{.*?\\}) -->")] | last | .[0]? // "" | try fromjson catch {})} | select(.footer.phase == "review" and .footer.session == "<your session id>") | [.id, .state, .submitted_at, (.footer.head // "no head")] | @tsv'
```

Reviews appear oldest first. With no row, or `no head` on the last row, review the whole diff.

## The daemon's ask

The daemon keeps a conflicting issue in its phase.
It requests a merge only after two conflicting GitHub reads at least one minute apart.
The next step must need a mergeable head:

- The issue is `merging`.
- A base-required check has no green result because conflicting heads do not run it.
- The base requires the head to be current.
- The daemon cannot read the base rules.

After the last task step, conflicts in `retro` or `accepting` wait for the merger.

| Message or refusal | Action |
| --- | --- |
| Merge-forward request before `merging` | The implementer merges in `$LEGION_WORKSPACE` and pushes. Write no handoff and complete no merge task. In `implementing`, the existing assignment and completion still stand. |
| Merge-forward request in `merging` | The merger performs the same forward merge. |
| Stop-writing message in `testing` or `reviewing` | Stop workspace writes immediately. Complete nothing at the old head. Keep the turn and its jobs. When the new head arrives, read the merge and continue there. |
| `HANDOFF_HEAD_MERGED_FORWARD` | The requested merge landed above your named head, or you named no head. The refusal moved nothing and is recorded. Read the merge, then complete at the new head with its own handoff. Repeating the old call returns `HANDOFF_ALREADY_RECORDED`. |

## A wrong pushed commit

Add a correction commit above it.
Do not squash into it, redescribe it, move its bookmark backward or force-push it.
A rewrite moves dependent commits and invalidates links, reviews and CI records.
Correct a pushed message in the pull request body.
Fix a frozen stacking base the same way. Record that base in the body's `Chain` line.
