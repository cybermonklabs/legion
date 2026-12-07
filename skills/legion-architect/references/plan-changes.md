# Stopped tasks, later plans and their notices

Part of `skill://legion-architect`, section 1.
Read it before you stop a task or give a later version of a plan Legion runs, and on a `task-stopped`, `retro-held` or `plan-not-taken` notice.
Read it also before you decide something for an agent of a task.
A plan's text, its steps and when to give it first: `skill://legion-architect/references/plan.md`.

## Stopping and changing a task

Your role prompt says what `stop_task` does, what holds a stopped task and what starts it again, and what each refusal of `stop_task` or of a plan's version means.

- After `VERSION_NOT_IN_DISPATCH`, upload that version to Dispatch first.

- A later version that changes only the text or the `size` of a running task is taken, and the task goes on at its step.
  Any other change of a running task needs `stop_task` first.

- Legion refuses a later version (`PLAN_REFUSED`, its reason naming the task) that keeps the block of a running task but moves the base of that task's pull request, or that makes another task need the running task that no task needs, which would move the merge away from it.
  Stop that task with `stop_task` first.

- A later version may add tasks, and change or remove a task that waits or is stopped.
  A version that removes a task another of its tasks still needs is refused, since that need names no task.

- A later version keeps the key rules of `skill://legion-architect/references/plan-task-fields.md`: as in `implementer:a tester reviewer`, a key in this release names the agent of its step, and this release refuses a key whose steps in one task are of two or more roles (`PLAN_REFUSED`, with a reason that ends `This release of Legion does not carry it out yet.`).
  A tester or reviewer step that reads the work of a task gets a key that no implementation step of that task holds.
  This release stores each key and the name of its agent.
  In a plan of several tasks it runs each step on the claim of the agent its plan names.
  In a plan of one task a step runs on its stored name where that name belongs to its role, including a numbered name, and otherwise on its role's own claim.

- A key keeps the name it held in an earlier version, and any other agent takes the name of its first step's role.
  An agent whose role's name another agent of the version took or a key held takes that name with a number, as `implementer-2`, so a name a key held stays that key's: over `implementer tester:a reviewer`, the version `implementer:a tester reviewer` keeps `tester` for key `a` and names its fresh tester `tester-2`.

### A role under a running or done task

- A later version that changes the type, the model or the prompt of a role block that a step of a running task names is refused (`task <id> is running, so a later version can change only its text. …`).
  Stop that task with `stop_task` first, then give the version.
  A change of a role block that no step names changes no task.

- A later version that changes the type, the model or the prompt of a role block that a step of a done task names changes that task, so it is refused (`TASK_DONE`).
  To give other tasks a changed role, add a role block of a new name for them and keep the old block as it is.

- A later version that takes away a role block that a step still names is refused whether the task runs or not (`… which neither the deployment nor the plan defines.`), and stopping the task does not help.
  Keep the block, or change the task's steps too, and then the rule above for a running task applies.

- Once an operator adds a role of the deployment with your role's name, your issue keeps its plan's role, but Legion refuses every later version that keeps a role of that name (`… which the deployment or Legion defines already; …`).
  A version that gives the role a new name changes each task whose steps name it, so Legion refuses it while such a task runs:
  stop that task with `stop_task` first, then give a version whose role has a new name.

## A decision for an agent

Your role prompt holds the rules for a decision for an agent: where the decision goes, when you also send it by message, which block holds the text of the task `default`, and when a comment and a message take the place of the text.
Follow them there.
This reference does not repeat them.

## The notices

- **`task-stopped`:** Legion stopped the task and holds it, and holds the issue with it only where no other task of the issue runs.
  The tasks that need the stopped task wait for it, and each other task goes on.
  Either a step failed and no earlier step of the type implementation can take the work back, and the reason names the task and the step: read the failed step's report.
  Or another architect of your tree stopped it with `stop_task`, and the reason names that architect and the notice carries `stoppedBy`: no step failed.
  That reason also names each task that needs the stopped task and waits for it.
  A stop you make yourself sends you no notice: the 200 answer of `stop_task` is the record.
  Then give a later version that changes the task, or end the work: for a child under your own issue, your own status write in Dispatch, by the rules for ending a child in your role prompt; `dispatch ask` on the root for a root.
  When the stopped task is your own issue's, as a child's architect, send the end of that work to the architect above you with `envoy_publish`: the daemon sets back your status write on your own issue.
  On an issue whose experiment's group runs the project's default steps, Legion takes no later version (`PLAN_NOT_TAKEN`).
  To run such a child under your own issue again, restart it (`backlog`, then `rerun_child`): it starts the default steps at their first step.

- **`retro-held`:** the task of a parent that no task needs passed its last step, which is not your `acceptance:owner` step, while issues beneath it are still in the workflow and not in `verifying`.
  Legion holds it before its merge and its retro, so that it merges after them, and starts the merger and the retro together when the last one leaves the workflow or waits in `verifying`.
  A run that started before this release keeps the retro before the merge: Legion holds it before its retro alone, and the end of the hold starts that retro.
  Run each issue it names to done, or end it by your own status write in Dispatch, by the same rules.
  `retry_or_escalate` refuses that hold, a retry and an escalation alike: while issues beneath it are in the workflow and not in `verifying`, `409 HELD_FOR_CHILDREN` names each of them; with none left, the answer says that its tree lingers or that its root waits in the admission line.
  A `todo` on the root leaves it held.

- **`plan-not-taken`:** Legion did not take a plan at the issue's first step, in one of two cases.
  In the first, an earlier owner of the issue gave the plan.
  Its reason names the version, who gave it, and the plan the first step runs: yours or the default steps.
  To run the earlier plan, `stop_task` the task that runs now, then give the earlier plan again with `register_plan` as your own.
  In the second, the reason names the issue's group, whose issues run the project's default steps.
  Start nothing for it: that issue takes no plan (`skill://legion-architect/references/plan.md`, "What Legion refuses").
