# Reading admission

Read this when you need to know where an issue stands in admission or which trees are live, and before you move an issue to `todo`.
An issue's `phase` alone does not say it: read its key against the `admission` lists and the root its `tree` names.
The `read_state` summary prints `admission.active`, `admission.waiting`, `admission.blocked` and `admission.trees` as its `active`, `waiting`, `blocked` and `trees` lines, and each entry of `admission.held` as a `held` line.
The rules behind them: [Admission and the `legion` label](https://cybermonklabs.github.io/legion/legion/concepts/#admission-and-the-legion-label).

## The lists

- `admission.active`: every issue holding a slot, a root or a child, with runnable work, held work included.
  Every holder counts once, whatever its priority, in every working phase through accepting, retro and merging.
  A new run receives a persistent permit when ordinary admission or Force start starts it.
  A run keeps its permission until it is done, leaves the workflow or starts a new generation.
  A person, prerequisite or open-child wait gives the row back and reserves no capacity.
  When the wait ends, the same run takes its row back in that pass, even above `admission.cap`.
  The ceiling and admission signals stop only new runs, never a continuation.
  No priority level bypasses them; priority still places new work in Dispatch's delivery order.
  A post-review `blocked_by` link in accepting, retro or merging is not a wait and releases no row.
  A Force start run counts like an ordinary run, even when the count exceeds `admission.cap`.
  For the scoped operation, read `skill://dispatch`, "Force start".

- The live trees: a root is a record whose `tree` is its own key (`read_state` with `issues`).
  Its tree is live while the root stands in `admission.active` or `admission.waiting`, waits on a person, stands past `admitted` and not `done`, or waits under live work above it, and never while its record carries `lingerUntil`.
  Use this, not `admission.active`, for which trees run.

- `admission.waiting`: the line, in order.
  Dispatch decides the order of the line.
  In each band, returned work stands first, oldest first, then new starts in Dispatch's order.
  Under board rank alone there is one band.
  An unread Dispatch decision stops ordinary new runs, not permitted continuations.
  Read `admission.rank.unread` for the reason.
  `issues.<KEY>.priority` is the issue's own priority and `resolvedPriority` is what Dispatch resolves.
  `waitingLine.priority` gives the decision's band under priority first.
  `issues.<KEY>.waitingLine` says where one stands (`priority`, `part`, `kind`, `holdsSlot`, `reason`): quote its `reason` before you call an order wrong.

- `admission.blocked`: issues waiting on an unfinished `blocked_by` issue, or a parent waiting for its open children.
  A started run keeps its permit while it waits.
  Capacity alone never holds its continuation.

- `phase: awaiting_person` with `waitingOn`: the root's person or design-approval wait reserves no slot.
  Its run permit remains valid while it waits.
  `waitingOn.answeredAt` lets its permitted run resume and take its row back in the same pass.

- `phase: admitted`, in no list, under a parent of its own project: an unstarted child.
  Leave it to its tree.

- `phase: admitted`, `status: todo`, in no list, no parent or one of another project: a person unlabelled it.
  Nothing to do.

- `phase: done` while `status` is `in_progress`, `testing`, `needs_review` or `retro`:
  someone else moved a waiting root, or a foreign claim ended the root's resumability, and the daemon took it out of the workflow.
  No wake tells you of it.
  Re-admit nothing.

Holding no slot is no fault by itself.

## `admission.held`

Every issue the record holds in the workflow that is in neither `admission.active` nor `admission.waiting`, with one word for why nothing of it runs and `heldBy`, the issues that hold it.
Each word, what it means and what ends it: `skill://legion-controller/references/held.md`.

## Free slots

A slot is one runnable issue, a root or a child.
Available capacity for new runs is `admission.cap` minus the length of `admission.active`, never below zero.
Reserve that capacity for new runs already waiting and ready to start before moving more roots to `todo`.
Count Force start runs in the same way as ordinary runs.
Do not subtract P0 holders or count a permitted continuation as a new admission.

## Your moves to `todo`

Every move to `todo` you make is one of these:

- a root you labelled at a person's request, or filed for a clear defect;

- an issue a person asks you to start, a parked one included;

- a root in the workflow whose architect failed, once you found no cause or checked that its cause is gone; one that is held, once you checked that its cause is gone; one whose architect retired, once a person's decision gives its work a next step and you found no cause or checked that its cause is gone;

- a tree you parked with the mark `Parked by Legion while it waits on:`, once its cause is gone or its event happened (comment the mark and what you checked), or a person's later decision gives it a next step;

- stopped-session work a person's directive in the weekly plan moves to Legion.
