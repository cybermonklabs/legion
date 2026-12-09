# A base that is another issue's branch

Read this before accepting, merging or enqueuing work stacked on another issue's branch.

A pull request whose base is the recorded head of another Legion issue's pull request, in this project and repository, merges only into the default branch.
This holds whatever the state of that other pull request.
Any other base merges as the repository's rules say.

1. List the pull requests on the base: `gh pr list --repo <o>/<r> --head <base> --state all --json number,body`.

2. Take a candidate issue key from your task or from a listed pull request's `Dispatch: <KEY>` line.
   With none, resolve the pull request with `dispatch read --issue '<o>/<r>#<number>'`.

3. Read that issue with the `legion` tool's `read_record`.
   The rule holds only where its recorded `pullRequest` is that repository and number, for another issue of this project.
   Never infer an issue from a branch's name or from a body alone.

4. While the rule holds, merge and enqueue nothing, complete nothing and move no work back.
   Tell the architect once, with the pull request and its base, and end each turn with a `WAITING` line that names the base.
   Merge only once the base's change is on the default branch and the pull request targets the default branch.
   A deleted base can retarget the pull request there.

## Acceptance of stacked work

Wait for `base-merged` and for the pull request to target the default branch.
Read its diff from the prerequisite's merge commit.
These acceptance conditions create no unconditional base-merge trigger.
Use `skill://legion-pr-state/references/merge-the-base.md` for needed-code integration and resulting evidence.
