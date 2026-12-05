# A capped pull request

Part of `skill://legion-architect/references/wake-routing.md`: read it on a `pr-blocked` wake.

A `pr-blocked` notice names `cap`, the rounds counted (`counted`) and the conflict rounds not counted (`conflict_rounds`): judge the cap by `counted`.
On an issue with plan rows, `task` names the task whose rounds reached the cap, and the counts are that task's.
With `children`, open Dispatch children hold the implementing round (`awaiting-children` comes too).
Only requests for changes count: no tester's fail, no move back.
Read what every counted round found, choose one, act on it, and post the rounds you read and the choice as a `dispatch comment`:

- **Narrow**: the change is sound but each round finds more around it.
  Tell the implementer, and a reviewer step where there is one, which checks the next round answers, dropping no requirement.
  A correctness finding or a clear fix in a touched file stays in this pull request.

- **Split**: part of the work cannot settle here.
  On a child, it becomes a child of this issue's parent (a child's own architect sends it up with `envoy_publish`);
  that parent's architect files it with `--blocked-by <this issue>` and releases it at once.
  On the root, open a `dispatch ask`; the part stays a requirement until the person says otherwise.

- **Accept the rounds**: each round found less than the one before, and the last found no defect in the change itself.
  A later notice accepts again only when its round found less.

A finding that changes what the spec requires or a check proves is also a spec change, never instead of the choice.
