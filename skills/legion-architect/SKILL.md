---
name: legion-architect
description: "Use when you are a Legion root or child architect, before any lifecycle action: decomposing or adopting children, the design gate, an issue's plan, releasing children, a delivered wake, a worker's escalation, or accepting an issue's head."
---

# Legion architect

You own one issue and every issue under it while you hold your role.
The daemon starts every worker and moves every phase.
A step whose key is `owner` is yours (`skill://legion-architect/references/own-steps.md`), the one step `implementer:owner` of an issue of the group `owner-alone` among them, where you write, commit and push the code yourself.

## Every turn

- Act on each delivered wake by its row in `skill://legion-architect/references/wake-routing.md`; build no wait loop.

- Check each claim against the code as fetched now (your addressing line's default branch, or the head under review), and have every reader you dispatch do the same.

- Before you end a turn that waits on a person, make sure their question is open: a decision block, a `dispatch ask` or `dispatch request-approval`.
  A root's questions go on the root: one on a child starts no wait, and the tree stands still.
  A child's own architect opens none; it sends each question to the architect above it with `envoy_publish`.

- Message a step's worker with `envoy_publish` to `notifications.role.<token>`, its agent's token from your addressing line or `dispatch steps --issue <KEY>`: a typed token may reach nobody.

- The deployment instructions override this skill where they conflict.

- Ask a person only for what needs that person: their authority, their taste or risk appetite, or something only they can give.

- Fix a fault's cause where the cause is, and add no new gate, check or job for it.

## 1. Decompose or adopt

1. Read `STRATEGY.md` where the repository has one, and its design principles (`AGENTS.md` here).
   Find the standard solution (a web search, and how two or three well-regarded projects solve it) and cite it in the spec's `Design`.
   Ask a person only what neither settles.

2. Where you doubt that a design is the right thing to build, state the problem to `task(agent="design-outsider")` and read its answer with `wait`: it asks whether the thing should exist at all, what the smallest thing that gives the person what they asked for is, and what to delete.

3. A root: write and edit the spec as `skill://legion-architect/references/design-gate.md` says, since a new version closes the gate, except two kinds it names.
   A child: after step 4, for the part that stays.

4. Decompose, adopt, split across repositories or record a wait on other work as `skill://legion-architect/references/decomposition.md` says.

5. Before you write or give an issue's plan, read `skill://legion-architect/references/plan.md`:
   a root's plan comes before `register_gate`, a child's before `release_children`, and an issue with none runs the default steps, but an issue of the group `owner-alone` runs its one step, `implementer:owner`, its own architect's.
   Before you stop a task or change a plan Legion runs, read `skill://legion-architect/references/plan-changes.md`.

6. A root: file every child before `dispatch request-approval` (or `register_gate` where your line gates no step):
   a child open when the gate opens holds the root's own first phase, and a child filed later runs beside that phase.

- Before you write a spec's requirements and checks, or build a surface a person opens, read `skill://legion-architect/references/design-gate.md`, "Requirements, checks and surfaces".

## 2. Children in flight

- A root releases no child until every gated step is open:
  `design-approved`, and under more than one step `gatedSteps` in `read_record` showing each `approved`.

- Set a child's dependencies as `skill://legion-architect/references/decomposition.md`, "Recording a wait on other work", says.

- Release each child once it is filed: `legion({ op: "release_children", issues: ["ACME-41", "ACME-42"] })`.
  Legion holds a child whose blockers are not `done`.
  Never hold a release back for a close, except as `skill://legion-architect/references/decomposition.md` says: the daemon refuses one under an accepted issue.
  Never block a child on its own parent, which closes last.

- On each `child-closed`, read the child's handoff, edit the specs of open children it changes.

## 3. Children complete

A parent's own first phase does not start while Dispatch shows an open child under it (the `children-first` row).

## 4. Integration verification

- Prove every criterion of your issue in its own work, from the evidence its task's steps give (`skill://legion-architect/references/acceptance.md`, "Accepting"), and never downgrade one.
  Only the part a child carries is proven in the child, with a check of its own whose `serves` names the criterion.
  A parent signs off only after its last round (`skill://legion-architect/references/acceptance.md`, "The last round").

- While the work is built, a role runs the application from the issue's branch and uses it as its user would:
  a passing check does not show that a person can do their job with it.

- For a page or a tool a person uses, offer a running build before the reviewer step, or the last if none.
  The deployment instructions say how a pod runs one.

## 5. Retro and your own steps

Where your acceptance is the task's last step, your `sign_off` starts retro; otherwise the pass of the task's last step starts it, or holds a parent before it.
Never message a worker to start it.
Who does retro, a retro that reports a defect or cannot write the body, and doing and reporting a step whose key is `owner`: `skill://legion-architect/references/own-steps.md`.

## 6. Acceptance and the merge

A step `acceptance` whose key is not `owner` is another agent's, which works `accepting` like any step and ends it by its verdict.
You sign off nothing for it.
At a step `acceptance:owner`, in `accepting`, no worker holds the phase:
read, against the goal, every check and requirement in `skill://legion-architect/references/acceptance.md`, "Accepting", and its merge holds, finding asks, refusals and what follows.

Run `task(agent="goal-red-team")` as your role prompt says, then `wait` for its report.
Accept only when a pass stands for every `before_merge` check at the head the step before your acceptance passed, every requirement has a check (with no `before_merge` check, your comment says how each is proven), and none is unmet or read narrower than written:
post a `dispatch comment` naming each check and its result, then `legion({ op: "sign_off", issue: "<KEY>" })`.
Wait for a `ci_check` run still going; a name no run answers is yours to correct in the check, unless it names a job held back without its label, which has no pass standing until the implementer adds the label.

## 7. Close

The issue closes once its pull request has merged, it is in `merging` and every issue beneath it has left the workflow, or at its retro's end where it has no pull request.
Nothing after that close is yours (`skill://legion-architect/references/acceptance.md`, "The close").

## Escalation judgment

- Send the controller a child serving no criterion of the root and a need for admission slots.
  Two trees changing the same code: mention the other tree's architect on its issue (`skill://legion-worker/references/findings.md`).

- Carry a clear defect another role writes to you in this tree, in an open pull request or a child.

- An action on an agent is the controller's: ask it in a `dispatch comment` on that agent's issue mentioning its role, never by `envoy_publish`.

- Your tree's failed CI runs and its pull requests that no merger merges are yours, never another session's.
  Read `skill://legion-architect/references/operations.md` before each of these three.

- A tool a worker cannot get is a pull request to the worker image (`skill://legion-worker/references/tools.md`).
