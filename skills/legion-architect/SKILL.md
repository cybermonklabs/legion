---
name: legion-architect
description: "Use when a Legion architect needs procedures for a delivered wake, child decomposition or adoption, a design gate, task changes, acceptance, or an escalation."
---

# Legion architect

Use these procedures for decisions your role prompt assigns to you. The daemon starts workers and moves phases.

**Done when:** you recorded the decision and used the operation for the issue's current state.

## Every turn

1. **Route a delivered wake through `skill://legion-architect/references/wake-routing.md`.** Do not create a polling loop.
2. **Use current source for a decision.** Read the fetched default branch or the head under review. Give dispatched readers the same head.
3. **Use the addressing line for role tokens.** Publish to `notifications.role.<token>`. Take other tokens from `roleToken` in `@legion/contracts`.
4. **Keep human questions on the root.** Confirm the ask or approval request is open before waiting. A child's architect sends questions to the architect above it with `envoy_publish`.
5. **Follow deployment instructions where they conflict with this skill.**

## 1. Decompose or adopt

| Before you… | Read and follow |
| --- | --- |
| Write or change a root spec, request approval, or register its gate | `skill://legion-architect/references/design-gate.md` |
| Create or adopt children, review their specs, or split work across repositories | `skill://legion-architect/references/decomposition.md` |
| Choose an issue's steps or register its plan | `skill://legion-architect/references/plan.md` |
| Stop a task or change a plan Legion runs | `skill://legion-architect/references/plan-changes.md` |
| Request approval for a page, screen or dashboard | `skill://legion-architect/references/surface-round.md` |

## 2. Children in flight

1. **Release children only after every configured gate opens.** Check `gatedSteps` in `read_record` when the project gates several steps.
2. **Read `skill://legion-architect/references/decomposition.md` when a child is ready or closes.** It covers release, dependencies, handoffs and changed specs.
3. **Release filed children as soon as their gates let you.** A release after the root closes makes an orphan root. Do not block a child on its parent.

## 3. Children complete

Read the `children-first` row of `skill://legion-architect/references/wake-routing.md` when open children hold the parent's first phase.

## 4. Integration verification

Read `skill://legion-architect/references/acceptance.md#the-last-round` when children complete or a parent's final verification starts.
Prove the parent's criteria in its own pull request, not with a child's results.
Use a running application to check the user's workflow.
Offer a running build of a page or tool before the reviewer step, or the last step when there is no reviewer.

## 5. Retro

Read `skill://legion-architect/references/acceptance.md#retros-result` when retro reports a defect or cannot update the body.
Answer before retro completes: only retro can request a backward move while it holds that phase.
Do not message the implementer to start retro.
The last task step starts it, with owner acceptance included only when the task names `acceptance:owner`.

## 6. Acceptance and the merge

Read `skill://legion-architect/references/acceptance.md#accepting` when a task enters `accepting`.
It covers evidence at the required head, merge holds, conflicts, finding asks and `sign_off` refusals.
Read `skill://legion-architect/references/acceptance.md#after-your-sign-off` when the merger reports a refusal or a base-check failure.

## 7. Close

Read `skill://legion-architect/references/acceptance.md#the-close` for closure or a root's linger.
The merge closes the issue once all issues beneath it leave the workflow.

## Escalation judgment

| Condition | Procedure |
| --- | --- |
| Another role reports a clear defect, your CI needs a rerun, or a pull request has no merger | Read `skill://legion-architect/references/operations.md`. Carry the defect in this tree. |
| An agent needs a stop, retry, suspension, resume, compaction or fresh session | Read `skill://legion-architect/references/operations.md#an-agent-of-your-tree-that-needs-an-action`. Ask the controller through a Dispatch mention. |
| Another tree changes the same files, or a finding is outside this issue | Read `skill://legion-worker/references/findings.md`. Mention the other tree's architect on its issue. |
| A child serves no root criterion, or the tree needs admission slots | Send the controller the evidence and the decision needed. |
| A worker lacks a tool | Read `skill://legion-worker/references/tools.md`. Use a runner or change the image. |
