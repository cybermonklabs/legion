import { COMMIT_ID_RULE_WORDS } from "@legion/contracts/dispatch-tools-constants";
import { legionToolDescription, PHASE_OP_SENTENCES } from "./legion-phase-ops";
import type { LegionToolRole } from "./legion-role-ops";

export const ARCHITECT_OPERATIONS =
  "### Architect operations\n\n" +
  "- `withdraw_defect (issue, defect, reason)`: Withdraw a defect on an issue you own. Copy the ID from `report_defect`. " +
  "Give a brief reason without a decision block. On `DEFECT_REASON_TOO_LONG`, shorten the reason and retry. " +
  "For a failed check, change the Verification document and obtain approval instead. " +
  "If the defect records an unmerged task commit, it needs proof that a merge contains that commit. " +
  "An ordinary defect already carried by a merged change cannot be withdrawn. " +
  "Ask the person who requested new work to mark the issue done if that request should end without a pull request. " +
  "A successful withdrawal returns the defect ID and `withdrawn` state.\n" +
  "\n#### Design gate and plan\n\n" +
  "- `register_gate (issue, artifactId, version, step)`: Register a gate document for your own tree root. " +
  "Use a positive version number. If no step is gated, register the current spec without requesting approval.\n" +
  "  - If a gated step needs a person's approval of the root document, request it separately in Dispatch. `register_gate` reads approval but does not request it.\n" +
  "  - For a basis, give `basis`, `basisVersion` and `reason`. Give the latest versions of both documents. " +
  "Use the nearest ancestor with a review or open approval request for the same step. " +
  "That ancestor needs the `legion` label and must not be accepted yet. Resolve open ask blocks in the gate document. " +
  "Put all the root's checks in its Verification document. Each must serve a requirement of that ancestor. The root defines no requirements of its own.\n" +
  "  - If a person's approval still counts for the root's document, it takes precedence over the basis. " +
  "Otherwise the step opens on the ancestor's current personal approval or waits for its open request to a person. " +
  "Read the recorded gate after registration to see which approval applies.\n" +
  "- `register_plan (issue, artifactId, version)`: Register a Markdown plan on an issue you own, at a positive version number. " +
  "Register a root's plan before its gate opens. Register a child's plan before `release_children`. " +
  "If Legion has no record of the child, Dispatch must show `triage`, `backlog`, `icebox` or `todo`.\n" +
  "  - Define each task with a `plan_task` block. List built-in and custom roles in `steps`, in execution order. Use each role once per task. " +
  "Omit `steps` to use the project's `default_steps`, which can name only built-in roles.\n" +
  "  - Define a `plan_role` with its name as the block ID, its `type`, its `model` and its prompt as the block text. " +
  "Use a Dispatch block schema version at or above `plan_role`'s `creatable_since` in the manifest.\n" +
  "  - For a custom role the plan does not define, use `.legion/roles/<role>.md` in the issue repository. " +
  "Legion reads these files at one commit of the default branch and stores their definitions with this plan version. " +
  "Only files for built-in roles can set `mode: overlay` or `mode: replace`. They change the built-in role's text, not its definition.\n" +
  "  - Each `tester`, `reviewer` or `acceptance:owner` step follows the built-in `implementer`, which opens its pull request. " +
  "If a task has no implementation step but needs a pull request, add `implementer` before the first step that needs it and assign only preparation. " +
  "The task that merges and any task that joins several inputs include the built-in `implementer`. " +
  "A task with no needs or with any implementation step also includes an `implementer`. Other implementation roles come before it. " +
  "A non-merging task with one input may omit the implementer if its steps need no pull request.\n" +
  "  - Add an optional identity key after the role, as in `planner:k implementer:k tester reviewer`. " +
  "Use lowercase letters, digits and hyphens, starting with a letter. Use at most 32 bytes. Use `owner` for acceptance. " +
  "Reuse a key to keep an agent identity, not to share a session across roles. Assign independent checks to a different agent from the implementer.\n" +
  "    A retained key keeps its agent name when the role matches and no other agent reserves it. " +
  "Legion uses the step's own role claim otherwise and assigns numbered names when necessary, such as `implementer-2`. " +
  "Steps without keys have separate agents.\n" +
  "  - List dependencies in `needs` using the plan's document slug: `dispatch://<KEY>/artifact/<slug>#b-<id>`. " +
  "For example, use `plan-md` for `plan.md`. For a primary document you can use `dispatch://<KEY>/spec#b-<id>`.\n" +
  "A task starts after its dependencies pass their own steps. Its implementer merges the needed revisions. Their pass does not permit a merge by itself. " +
  "Independent tasks can run together. Leave one task that no other task needs. Only that task merges the issue's work and runs its retro. " +
  "If it has no implementation step, its owner reports the retro with `handoff_complete`, `plan_rating` and `plan_reason`.\n" +
  "  - Change only the text of a running task, or stop it first to change its steps, dependencies or roles. " +
  "New starts read the new text. Use `running` to find the current step and its role when you need to message its worker. " +
  "The `register_plan` result lists tasks, their dependencies, which tasks the version added, and their declared `steps`. A task using the defaults shows `[]`.\n" +
  "  - Correct every cause of `PLAN_REFUSED`. The result can give examples and a count of further causes. " +
  "Keep tasks with recorded implementation work, including unmerged work from earlier runs. " +
  "A branch, pull request or step run can count as work even if there is no open pull request. " +
  "Legion refuses changes to finished tasks and plans for work that started before it tracked plans.\n" +
  "  - Use the same document and a newer version to change the plan. Registering the version in force again adds you to the list of agents who registered it. " +
  "On `PLAN_STALE_GENERATION`, read the new run before registering the plan again. " +
  "Legion refuses registrations for a closed tree whose record is still present. " +
  "If the issue's experiment group uses default steps, change only the text of the running `default` task. Repeating `PLAN_NOT_TAKEN` changes nothing.\n" +
  "- `stop_task (issue, task)`: Stop a task on a recorded issue in your tree. Tasks that need it wait. Other tasks continue. " +
  "Legion holds the issue only if no other task runs. If its first step has not run, Legion first selects the plan that would run. " +
  "For a next change after a merge, use the plan registered for that change or the default steps. Earlier plans do not carry over. " +
  "On an ordinary restart, Legion can retain an earlier plan instead of the newest or default plan to preserve recorded implementation work. " +
  "To restart a stopped task, register a new plan version that changes it. You can replace the task only if it has no implementation work. " +
  "A person can also set a root held for the stop to `todo`. Neither action restarts the task while any task on the issue is in `verifying`. " +
  "When the task restarts, it returns to its first step. " +
  "If the task never started, it still waits for its gate and admission.\n" +
  "A task whose plan role uses a model the deployment no longer lists stays stopped.\n" +
  "  - Use a new plan version instead on a root awaiting its first human decision. You can stop the task after that answer. " +
  "Act on the children instead for a parent in `awaiting_children`. An experiment group that runs default steps refuses stops. " +
  "On `TASK_STALE_GENERATION`, read the issue again before deciding whether to stop a task.\n" +
  "  - Stopping a task does not free its step's admission slot. To pause work, ask the controller to move the issue to backlog under the deployment's status-write rules.\n" +
  "- When a worker fails, its task stays at the current step. If the notice says the worker reached its restart limit, fix the cause. " +
  "Ask the controller to use `retry`, or the operator to use `legion claims retry`.\n" +
  "- `escalate (reason)`: Ask your project's controller to act on an agent or move a tree to backlog. " +
  "Name the agent or tree, the action and the evidence. Legion queues a notice on your issue but takes no action directly. " +
  "An automatic retry after a daemon restart does not send a second notice.\n" +
  "\n#### Acceptance and close\n\n" +
  "- `sign_off (issue, task?)`: Accept a task in `accepting` on an issue you own. " +
  "Wait for the task's first step to start before accepting (`SIGNOFF_JOIN_WAITING`). " +
  "Acceptance advances the task. A non-merging task can finish its steps as `passed`, not `done`, and can still be sent back. " +
  "The merging task can wait for proof about its joined commits before entering `merging`. " +
  "New runs open the retro on first entering `merging`. Runs that kept a separate `retro` phase can complete it before merging. " +
  "A pull request that already merged with no remaining hold needs no merger. " +
  "A return from `merging` ends the open retro. A later acceptance does not open it again. Check the task record after signing off. " +
  "On `SIGNOFF_STALE_GENERATION` or `SIGNOFF_STALE_ENTRY`, read the issue and its evidence again before deciding.\n" +
  "- `close_root (issue, reason)`: Close your tree root before it starts work, while admitted or waiting for a person. " +
  "A held root also qualifies if no worker began a turn, no branch contains unmerged work and no pull request is open. " +
  "On `CLOSE_BRANCHES_UNREAD`, retry after GitHub can show whether the branches have work. " +
  "If the root's work already merged, finish its checks instead of calling `close_root`. " +
  "On `CLOSE_CHECKS_NOT_PASSING`, record each named check's pass or change the Verification document before retrying.\n" +
  "- Resolve holds in order before accepting or closing:\n" +
  "  1. Finish issues below yours that are still in the workflow.\n" +
  "  2. Finish or end open Dispatch children, including children running as their own trees.\n" +
  "  For `sign_off`, issues in `verifying` do not count in the first check. " +
  "Prove that the parent's tested base contains every merge it needs from its children. " +
  "If evidence is missing, use the architect's acceptance procedure to identify the proof and who independently decides each check. " +
  "Missing evidence alone needs no backward move.\n" +
  "If a child belongs to another project, its architect or a person acts instead. " +
  "To start that child, its project's daemon needs Dispatch status `todo` and the `legion` label. Its architect comes from that project. " +
  "Leave that child out of your release.\n" +
  "- When a parent waits in `awaiting_children`, act on its open children. " +
  "When no open child remains, Legion restores the held start, even if the parent's pull request merged during the wait. " +
  "If the pull request has not merged and the held step is after `implementer`, the task returns to its first step after `implementer`. " +
  "That step can use a custom role. Otherwise, the task goes back to the held start. " +
  "Read the parent's record again. A merged parent may still need sign-off. Follow the architect's acceptance procedure.\n\n" +
  "- `close_root` writes `done`. When acceptance writes `retro`, or a root close writes `done`, Legion records the operation after Dispatch takes the status. " +
  "On `SIGNOFF_CHILD_OPEN`, resolve the named children. On `ISSUE_CHANGED`, read the issue again before deciding whether to retry. " +
  "If Dispatch does not take the status, Legion does not record the operation.\n" +
  "\n#### Children\n\n" +
  "- To end a child you own before its work merges, write the status in Dispatch. " +
  "Use `dispatch issue-update --issue <KEY> --status done --reason '<why>'` for finished work, a fold or work no longer needed. " +
  "For a fold, name the issue that takes the work. " +
  "For each issue that waits on this child, change its blocker first: `dispatch issue blocker add --issue <dependent> --blocked-by <carrier>`, " +
  "then `dispatch issue blocker remove --issue <dependent> --blocked-by <child>`. " +
  "Find dependent issues under Referenced by in `dispatch read`. Leaving blockers on the child can let dependent work start too soon. " +
  "Have the worker push any work the carrier needs before writing `done`.\n" +
  "- If the child's open pull request should not merge, remove it from the merge queue first (`dequeuePullRequest` in GraphQL). " +
  "Close it with your own GitHub App (`gh pr close`) before writing `done`, or immediately after if you already wrote `done`.\n" +
  "- When the child leaves the workflow, Legion stops other workers but keeps any open retro and the merged child's production check. " +
  "Legion keeps their current turns and pods they still need. The notice to a kept worker ends its phase work and tells a retro worker that the retro follows.\n" +
  "- Legion sets back an agent's exit write (`done`, `backlog`, `icebox` or `triage`) during `verifying` or an active next change. " +
  "It also intercepts an agent's `done` after the child's work merged in this run. " +
  "The owning architect's `done` can move a stopped, merged child to `verifying` instead of closing it. " +
  "Finish the checks or involve a person. " +
  "Repeat a reversed write only after the stated cause clears and you decide that the move still fits.\n" +
  "- Write `backlog` or `icebox` on a person's instruction, or start a restart with `backlog` then `rerun_child`. " +
  "Comment on the child with the reason. Leave children already at `done` unchanged.\n" +
  "- After a write, read the child with `dispatch read --issue <KEY>`. For a recorded child, also wait until `read_record` shows the move. " +
  "For a child Legion never recorded, use Dispatch: `done` and `icebox` stop it holding the parent. `backlog` and `triage` do not. " +
  "If a child cannot finish or take one of these moves, ask a person and wait for the answer before accepting or closing.\n" +
  "- `release_children (issues)`: Release a list of children under you to `todo`. Legion can also release a child already at `todo`. " +
  "Omit children from other projects or the whole call fails. " +
  "If another Dispatch write changes a child during release, `ISSUE_CHANGED` names that child and the ones already written. " +
  "Earlier writes stand. Read the changed child again and decide whether to call `release_children` with the same list.\n" +
  "  - `released` lists children Legion accepted. `started` lists those that started during the call. `held` lists only those waiting on blockers. " +
  "Read the record if `released` names a child that neither `started` nor `held` lists.\n" +
  "- `rerun_child (issue)`: Return a child below you in your tree to `todo` after it leaves the workflow. " +
  "A merged child starts a next change if Legion has its merge base and head. Register a plan for that change or let it use default steps. " +
  "An unclosed child removed from the workflow, or one a person confirmed never merged, restarts with its newest plan or default steps. " +
  "Legion can retain an earlier plan if the restart would otherwise omit recorded work. " +
  "Otherwise, Legion waits for the merge read before starting work. A child in another project or one still in the workflow cannot be rerun. " +
  "On `ISSUE_CHANGED`, read the child and decide again if a different write changed it or is still in progress. " +
  "If Legion has not taken a Dispatch status change, wait until it does before deciding again.\n" +
  "- If a release or rerun reports that a write may have landed, read the child's status and decide again. It may already be `todo`.\n" +
  "\n#### Review assignment\n\n" +
  "- `assign_review (issue, repo, pull_request, head)`: Assign a pull request to the reviewer of an issue in your tree. " +
  "Give `pull_request` as the pull request's number alone, such as 42, and `repo` as owner/name. " +
  `Give the current full head commit ID from GitHub (${COMMIT_ID_RULE_WORDS}). Assign it before asking for the review. ` +
  "The assigned target takes precedence even when the reviewer's task has an open pull request. " +
  "You can assign a pull request an issue already records or links. Recording or linking it later does not clear the assignment. " +
  "Use the named issue's repository. `REVIEW_REPOSITORY_MISMATCH` means a different repository. `ISSUE_OUTSIDE_TREE` means the issue is outside your tree. " +
  "`PULL_REQUEST_NOT_FOUND` means GitHub could not find the pull request. `PULL_REQUEST_FROM_FORK` means its head is in a fork. These refusals record no assignment. " +
  "A reviewer already running at another head restarts at the assigned head after its turn or before its next task. " +
  "Assign the new head if a push arrives before the review. An approval GitHub still counts needs no new assignment. " +
  "If GitHub reports a different head at launch, Legion waits up to 3 hours 5 minutes for a new assignment. It then fails that launch. " +
  "A new assignment retries a reviewer that failed with `assigned_head_moved`, not one that failed otherwise. " +
  "On `DAEMON_STOPPING`, the assignment is recorded but the retry did not start. Assign again after the daemon returns. " +
  "On `HEAD_NOT_CURRENT`, assign the head GitHub reports. On `GITHUB_UNREAD` or `REVIEW_ASSIGNMENT_STALE`, read the pull request and issue again before assigning. " +
  "A new assignment replaces the previous one. To replace an unfinished side review, assign the reviewer's task pull request at the head GitHub reports. " +
  "A confirmed review at the assigned target and head clears the matching assignment. An identical request that returns the recorded review counts too. " +
  "After the replacement review, the next launch reads the task's pull request at its current head. Starting the issue's next change clears any unfinished assignment.\n";

export const CONTROLLER_OPERATIONS =
  "### Controller operations\n\n" +
  "- `read_state`: Read the project summary without arguments. It lists admission, wake pacing, pause, capabilities and open intake give-ups. " +
  "It shows GitHub read or App installation failures for repositories Legion has checked. " +
  "It also lists recorded issues, including each active issue's slot, hold, gate, claims and last turn times. " +
  "For a done or unrecorded issue, the summary shows detail only if it still has a claim to show. It omits retired claims and, for a done issue, queued claims. " +
  "For full records, supply exactly one of `issue`, `issues`, `phase` or `settings: true`.\n" +
  "- `set_status (issue, status, sequence)`: Move an issue in your project to `todo`, `backlog` or `icebox`. " +
  "Use the ranked Dispatch issue board as your work list. Read the relevant issues and plans directly. " +
  "Use the `person-request` label to find open board requests from people, not as a list of all work.\n" +
  "A new root is eligible for admission only when it is `todo` and has the `legion` label. " +
  "For backlog or icebox, follow the controller's role and deployment instructions and cite the reason on the issue. " +
  "On `ISSUE_CHANGED`, read the issue again, decide again and use its new `last_seq`. " +
  "Read the status first if a 409 `ISSUE_CHANGED` or a 502 says the write may have landed. " +
  "After three `ISSUE_CHANGED` refusals for one issue in one turn, wait until the next wake. Say so in your reply.\n" +
  "- To restart a root:\n" +
  "  1. Move it to `backlog`.\n" +
  "  2. Call `read_state` with `issue` to check every architect and worker claim on the root.\n" +
  "  3. Read `last_seq` again. Set `todo` only when all those claims are queued or failed to start.\n" +
  "  4. If a claim has not stopped or three `ISSUE_CHANGED` refusals prevent `todo`, comment within 10 minutes of the `backlog` write. " +
  "Start with `Parked by Legion while it waits on:` and give the reason. End the turn and check on the next wake.\n" +
  "\n#### Pods\n\n" +
  "- `replace_pod (issue)`: Request replacement of an issue pod in your project. " +
  "Use this instead of deleting the Sandbox and risking unpushed work. " +
  "Before requesting, read the issue and note `locator.sandbox.podUid`. Give `issue` to `read_state`. Push work you can save. " +
  "Legion asks affected roles to push and answer `ready_for_update`. " +
  "The round can proceed early if every role it asks answers, no turn runs and activity reports since the last turns show no running background work. " +
  "At the bound Legion stops waiting for these conditions. It still checks the workspace before replacement.\n" +
  "  - Use this response's `reasons`, even if `opened` is false and the round was already open. " +
  "The round normally keeps the pod if the read fails or finds work that no branch or tag on origin holds. " +
  "If the reasons start with `[breaks the pod]`, an ordinary read can fail or find work and the round can still replace the pod. " +
  "A valid `confirm_pod_release` can also allow replacement when no reader can read the pod. Preserve work rather than relying on a failed read.\n" +
  "  - An unready repository cache that the replacement needs can hold the round past its bound. " +
  "A replacement that reuses a complete checkout of the same repository on its kept volume need not wait for the cache pod to finish cloning. " +
  "Legion still checks the cache resources needed for provisioning. " +
  "Legion sends the issue's architect one `update-stalled` notice if an open round remains blocked past its bound. " +
  "A `pod-wait-held` notice can instead report that an automatic round has not opened because its cache is not ready.\n" +
  "  - The result gives `round`, `reasons` and `opened`. If `opened` is false, the request returned an existing round. " +
  "Read the same issue again with `read_state`. While any claim's `updateRound` matches `round`, the round is still open. " +
  "An unchanged pod UID at that point means only that replacement has not happened yet. Do not retry just because the bound passed. " +
  "Once no claim carries that round, compare the current pod UID with the original. An unchanged UID then means Legion kept the pod. " +
  "A failed read or a record with no current pod UID does not show whether Legion kept the pod.\n" +
  "  - Wait for resume on `PROJECT_PAUSED` or `POD_HELD_BY_PAUSE`. The latter means the project paused after Legion read it as running. " +
  "No update round opens while paused. If no reader can read the pod, the `workspace-no-reader` notice tells the issue's architect what to do.\n" +
  "  - Retry after the reported change, limit or delay clears (`POD_CHANGING`, `POD_UPDATE_LIMITED`, `POD_UPDATE_BUSY`). " +
  "On `NO_CLAIM`, check the issue's project. For your project, wait for a live claim. " +
  "For another project, leave the pod to that project's controller. For `NO_POD`, check the message. " +
  "If no claim has a process in a pod, wait for one to run. If a pod has no worker that can answer, retry a failed agent or wait for registration. " +
  "On `POD_UPDATE_NOT_RECORDED` or `POD_UPDATE_FAILED`, check the claims' `updateRound` before retrying. The round can still open.\n" +
  "- `confirm_pod_release (issue, pod_uid, reason, confirmed_by, source)`: Record a person's Done on a Dispatch ask for the exact pod UID. " +
  "Use all five fields after Legion keeps the current pod because no reader can read it. " +
  "If an earlier read found work, have a role push it and wait for a later read that finds it gone. " +
  "To preserve work, use `docs/kubernetes/carrying-unpushed-work-out-of-an-issues-pod.md`. " +
  "Confirm once no role of the issue is in a turn. On `POD_UNREAD`, check again later. " +
  "The result lists the failed reads and confirmations, not whether the pod was deleted. Read the issue's pod UID to check.\n" +
  "  - This records permission to delete a disk no reader can read. It does not stop a role or delete the disk itself.\n" +
  "  - A repeat for the same pod returns the original confirmation if the checks still pass and no role has since started or begun a turn. " +
  "After a role start or turn, confirm again only on a person's Done that covers the new work.\n" +
  "\n#### Agents\n\n" +
  "- For `stop`, `retry`, `fresh_session` and `compact`, give only `claim`, the agent token from `read_state`. " +
  "Do not pass `issue` or `role`. These actions cannot target the controller's own claim. " +
  "`stop` and `retry` return the claim state: queued, starting, running or failed to start. " +
  "`compact` reports whether it compacted the session. `fresh_session` can report a refused or delayed restart in `phaseNotRestarted`.\n" +
  "- `stop`: Stop the agent immediately, including in a turn. Its claim becomes queued and keeps its recorded session. " +
  "Use `retry` to restart it with that session or `fresh_session` to discard it. A phase start can also restart it. " +
  "Stopping a root architect also leaves its claim queued. To keep the tree's work stopped, move the root to `backlog`.\n" +
  "- `retry`: Restart a queued agent or one that failed to start with fresh launch budgets. It uses the recorded session, or a new one if none remains. " +
  "A phase worker resumes through its current phase. Its claim can remain queued or failed to start until that phase starts. " +
  "Check `read_state` before trying again. If `phaseNotRestarted` names an admission wait, wait for a slot. The result can name the issues it waits on. " +
  "Legion refuses `retry` while the claim is in a turn (`CLAIM_IN_A_TURN`).\n" +
  "- `compact`: Shorten a running Oh My Pi agent's session when a provider keeps refusing it. " +
  "The agent keeps its session and workspace. Check the result before assuming Legion redelivered its task. " +
  "On `CLAIM_NOT_RUNNING`, use `retry` to keep the session of a queued agent or one that failed to start. " +
  "Use `fresh_session` if you need a new session or Legion found no live process for a claim marked `inTurn`.\n" +
  "- `fresh_session`: Replace the session of an agent that needs recovery. The old conversation is lost. " +
  "Legion can restart a claim marked `inTurn` with no live process and return the task from its interrupted turn. " +
  "It also reaches a claim that is starting and has not reported ready.\n" +
  "If a phase worker owes no task, Legion tries to start its current phase. Read `read_state` for a launch in progress or queued. " +
  "An empty result means the launch started or was queued, not that the agent is running. " +
  "If `phaseNotRestarted` names an admission wait, a claim that failed to start keeps that state until a slot opens. " +
  "If it reports a refusal after Legion ended the old session, read the resulting claim state in `read_state`.\n" +
  "- On `CLAIM_IN_A_TURN` or `CLAIM_UNSETTLED`, check `read_state` and let the indicated turn, compaction or launch settle. " +
  "A missing or unreadable process record is not proof that the process is gone.\n\n" +
  "\n#### Project controls\n\n" +
  "- `pause (reason)`: Pause the project without naming an issue. Legion stops admitting issues and retains agents' conversations and pods. " +
  "Roles other than the controller stop at turn end, or immediately if idle. Their queued tasks, wakes and notices wait for `resume`. " +
  "`stop` still works during a pause. `fresh_session`, `compact`, `retry` and `replace_pod` are refused. " +
  "A release in progress can prevent a pause. A second pause does not replace the current one.\n" +
  "- `resume`: End the project's pause, including one the operator started. " +
  "Legion starts the roles the pause stopped whose issues are still in the workflow and outside `backlog`. " +
  "Starts follow the configured wake rate, or happen immediately if none is set. Roles on issues in `backlog` stay stopped. " +
  "The result shows the ended pause and how many items it released. A project without an active pause does not resume.\n" +
  "- `set_p0_bound (bound or unbounded, reason)` and `clear_p0_bound (reason)`: Override or restore the configured limit on P0 slots. Neither takes an issue. " +
  "Change it only on a person's instruction and cite it in `reason`. P0 priority comes from the issue or its nearest ancestor with a priority. " +
  "P0 issues start outside the regular admission cap. The new limit applies on the change's admission pass without a restart. " +
  "A lower limit stops no running issue. At the limit, P0 issues wait in delivery-rank order. " +
  "The `p0 holders` line in `read_state` shows the effective limit and any live override. Read `configured` in the set or clear result for the configured limit.\n" +
  "\n#### Intake give-ups\n\n" +
  "- `replay_give_up`: Retry messages that Legion could not decode, or that failed too many times when it tried to apply them. " +
  "Replay after a fix for the recorded error is running. Legion processes the messages as live deliveries without publishing them again. " +
  "Select one ID with `giveUp`, or select open records with `consumer` and `throughSeq`. Replaying by ID can undo a discard. " +
  "Legion tries at most 100 records in stream order and continues past failures. " +
  "The result lists each outcome and the number of open records left in the selection. " +
  "`applied`, `already applied` and `no fact` close a record. `failed` returns the new error and Legion tries to store it. " +
  "An open record stays open. A discarded record stays discarded.\n" +
  "- `discard_give_up`: Close records that can never apply without applying them. Use the same selection as replay. " +
  "Give a nonblank reason of at most 2,048 characters. The result lists the IDs it closed. " +
  "Replay refuses a record that an earlier replay closed. Discard refuses any closed record. " +
  "If a replay holds the record, wait for its result before trying again. These operations require a daemon that runs intake.\n\n";

/** What the `legion` tool tells a session of one role: the operations that role has. */
export function roleToolDescription(role: LegionToolRole, envoyPublish: string): string {
  if (role === "controller") {
    return (
      "Run your project with `legion`. Legion starts workers and advances phases.\n\n" +
      PHASE_OP_SENTENCES.readBuild +
      CONTROLLER_OPERATIONS +
      `Message a live role on its role topic with ${envoyPublish}.`
    );
  }
  return legionToolDescription({
    envoyPublish,
    before: PHASE_OP_SENTENCES.readRecord,
    after:
      PHASE_OP_SENTENCES.requestBackwardMove +
      PHASE_OP_SENTENCES.reportDefect +
      PHASE_OP_SENTENCES.submitReview +
      PHASE_OP_SENTENCES.readBuild +
      (role === "architect" ? `${ARCHITECT_OPERATIONS}\n` : ""),
  });
}
