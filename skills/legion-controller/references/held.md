# `admission.held`: what nothing starts

Read this when you need to know what an `admission.held` word means, or what ends it.
The other lists of admission: `skill://legion-controller/references/admission.md`.

`admission.held` holds every issue the record holds in the workflow that is in neither `admission.active` nor `admission.waiting`, with one word for why nothing of it runs and `heldBy`, the issues that hold it.
The `tick` wake carries it as `held`, and a held issue's record (`read_state` with `issue`) gives its word's sentence in `why`.
Each waits for what ends it, in the table's last column.
Name them in the day's report and take nothing for them.

| Word | Meaning | What ends it |
|---|---|---|
| `tree_closed` | Its tree's root is `done`, or still lingering after it left the workflow, or waiting in the line, its design gate open, for the promotion that opens its tree again | An architect's `release_children` of the live tree its Dispatch parent reaches, where that release is accepted, the end of the root's linger, a `todo` on the root, or the root's promotion from the waiting line |
| `tree_parked` | Its tree was parked and the linger ran out | A `todo` on the root; your own hold, the parked-root walk decides |
| `label_off` | A root whose `legion` label is off | A person's label |
| `ancestry` | Its Dispatch chain reaches another live root: that tree's unreleased work | That tree's architect releasing it or its parent, or the chain leaving that tree |
| `root_awaiting_person` | Its root waits on a person | The root's resume |
| `awaiting_children` | A parent in the phase `awaiting_children`: an open Dispatch child holds the start of its phase, and no role of it works | No open child left: the daemon starts the held phase, or for a held testing, reviewing or acceptance the first step after the implementer's |
| `design_gate` | Its root's design gate is not open at every step that holds the tree: each gated step, and `criteria` where the root registered it | A person's approval of each step's document |
| `dispatch_blocker` | A `blocked_by` issue is not `done` | Each blocker `done`, or the link taken off |
| `children_first` | An open child under it | The last open child leaving the workflow |
| `accepted_ancestor` | The daemon has accepted the head an ancestor's last step passed | That ancestor standing in neither `retro` nor `merging` (a `held` ancestor stands in the phase it was held from) |
| `children_before_retro` | A parent whose task's last step is not `acceptance:owner` is held before its merge and retro while an issue beneath it is in the workflow and not in `verifying`, a root still in the workflow rests on its approval, or a Dispatch child of it is open | The last `heldBy` issue leaves the workflow or, for an issue beneath it, waits in `verifying`; then it goes on |
| `task_stopped` | A task is stopped and no step of it runs | A later `register_plan` version that changes the task, a root's `todo`, or a child's restart (`backlog`, then `rerun_child`) starts its first step, and an issue whose experiment's group runs the project's default steps takes no later version |
| `close_waits` | Its pull request merged and its close waits, in `verifying` on no slot: for a check of its goal, its production check, a reported defect, an open next change, or an issue beneath it | The close itself, once that wait ends |
| `at_work` | In `accepting`, `retro` or `merging`, not `held`, on no slot | Its sign-off, merge and retro |
| `unclassified` | None of the above | Nothing of yours: name it with its `phase` and `status` |
