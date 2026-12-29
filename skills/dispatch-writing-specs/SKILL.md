---
name: dispatch-writing-specs
description: "Use when writing or changing a spec (including its verification) or its implementation plan in a session with Dispatch."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Writing specs

Agree on the design in Dispatch.
Brainstorming covers the design.

**Done when:** The spec states the agreed outcomes and limits, and `verification.md` names the evidence and failures for them.

## The conversation

1. **Read the sources.** Read the issue, the code and what the person wrote.
   Read `skill://dispatch-writing-specs/references/anti-patterns.md` before the first draft, and again before you request approval.

2. **Resolve the open questions.** Send the person your findings and a few open questions at a time before writing or revising the design.
   Read `skill://asking-well` before asking a person.

3. **Write from the answers.** Write each part only after the answers it rests on.

4. **Correct the request first.** If a premise is wrong or the request has changed, record the corrected request on the issue before changing the spec.

## The outline

Find the issue's project with `dispatch projects` or `dispatch search`, not the environment.
Write the spec's `##` parts in this order.

Part | Content
--- | ---
`Summary` | The change in the reader's terms, at most 100 words
`Problem` | What goes wrong, for whom, with counts
`Goals and non-goals` | What is in and out of scope
`Requirements` | One `:::requirement` block per outcome, with its limits and `From:` source. Number the requirements from `**R1.**`.
`Verification` | Point to the issue's `verification.md` for observable failures and evidence for the outcomes.
`Design` | How it meets them; a value and its reason for each limit, size and time
`Decisions` | The choices the spec rests on (Decisions below)

- **Write checks that can show a real failure.**
  Use a `:::check` block with `serves`, `surface`, `run` and `when`.
  Use `browser`, `cli` or `api` for `surface`.
  When `run` names tests, name specific tests or files.
  One model run is no check.

- **A check that runs code is a test that ran red.**
  Write it with `skill://test-driven-development`: the test fails before the code exists, and that run is its control.
  The check's text says nothing about a planted fault, and the block needs no `negative_control`.

- **A check that observes the world says how a blind reading looks.**
  This is a read of production, a census over repositories, a log query, or a run whose filter can match nothing. It cannot run red first.
  Give it a `negative_control` that states the reading an empty, missing or unreadable result gives, and that the check fails on that reading.
  Dispatch refuses a `ci_check` block and a recorded pass that carry no `negative_control`.

- When an issue has several pull requests, set `branches="<owner>/<repo>:<branch>"` on every `before_merge` check in one version.
  Within its repository scope, a check without `branches` applies to each pull request whose branch no check names, and if any check names a branch, the merge bot requires a pass at each of those pull requests' heads.

- **Keep `ci_check` job-specific.**
  Put one pull-request job name in `ci_check`, not `ci-ok`. Omit `run`.
  Define no check for a whole suite or all of CI.

- **Link blocks.**
  In `serves`, link the requirements the block covers. In `needs`, link the tasks it depends on.
  Use block references on this issue or an ancestor, such as `dispatch://KEY/spec#b-<id>` for a requirement.

- **Keep children few and independent.**
  Before keeping a proposed child, argue why it should not exist.
  Keep it only for work the root's goal needs.

- **Outcomes in the spec, steps in the plan.**
  A spec states the outcomes the person cares about and their limits, not the steps to reach them.

- **Label what an agent added.**
  In `From:`, link the person's words that ask for the outcome. A child's spec links the parent's approved requirement, an exception to the link rule below.
  Where no source asks for an outcome, or a guarantee is stronger than its source supports, give it a requirement block of its own with `From: agent-added proposal (not approved)`. It keeps that label in a child's spec.
  Only the person's approval through the root route makes it a requirement. Then link that approval in place of the label.
  A parent architect's approval does not make it one, and neither does the same text in another child's spec.
  Without the person's approval, remove the proposal alone. Keep each requirement that the person approved.
  An engineering choice that keeps the approved outcomes and adds no outcome or stronger guarantee needs no label. Put it in `Design` or the plan.

- **Price what costs time.**
  A requirement or check that names a wait of hours or days, a soak, a recurring job or alert, a production re-read of what a `before_merge` check proved, or a dependency on another change merging first states in its own text what it costs and what is lost without it.
  Delete it where nothing is lost.

- **Give each delivery a finish line.**
  Do not add recurring duties to a delivery in progress.
  After approval, treat a person's request to change the deliverable as a proposed requirement change to this spec.
  A new issue is only for work a person must see or decide separately.
  Resolve circular release conditions with a recorded decision.
  If a release condition follows from a person's decision, get that person's decision before changing it.

## Rules for the text

- Write the spec in `skill://asd-ste100`'s strict mode.

- Describe the current design, not the person or how people reached it.
  Keep their words out of quotes and uploads.
  Link to what the person wrote, not to a spec's or proxy's retelling of it.

- Call their words a rule only if they did.

- Cite code by file and symbol, not by line number.

- For each issue you cite, say why it matters to this reader (`skill://plain-words`).

## Decisions

- Give a choice its own entry in `## Decisions` only if choosing differently would change what the reader does.

- Put the choice first, then the reason and the options weighed.
  Use a `:::decision` block if `decision` appears in the server's block types (`dispatch api --path /api/v1/schema/blocks`).

- **Keep the answered `:::ask` block where it was asked in the spec.**

## Each version

1. **Rewrite what a person's answer, comment or edit touches.** Reread the problem, replace the affected text and delete what the answer contradicts.
   Address each comment in its own thread. In the reply, do not describe the edit.

2. **Review the spec before you send it to the person.** Follow your role's review procedure.
   If the role has none, give a fresh subagent the whole first draft, its Verification document and the person's stated intent.
   Ask whether the design matches that intent, where it has gaps and whether its facts hold.
   On repeats, give the reader the diff since its last review and the open findings.
   Read its answer with `wait`.

3. **Name the version.** Use `dispatch doc-edit --summary`.
   Notify workers only of changed requirements, verification or assigned work.

## Old specs

An out-of-outline spec needs no version for form alone.
Rewrite the affected parts in the outline and move their ask blocks with `doc-edit`'s `move`.

## Approval

- **Review under The Spec.** `dispatch spec-form --issue KEY` reports whether the spec is under a root of The Spec.
  If it is, have a fresh reviewer run `skill://spec-statement-review` before the request.
  Fix each finding or record it in the spec.

- **Request approval.** Request approval of the spec and `verification.md` with `dispatch request-approval --include-verification`.
  Send it once every ask block in the documents has an answer or waiver and you have checked each claim.
  An unrun check never delays the request.

- **Renew approval for changed requirements or checks.** Stronger and weaker checks both need approval.
  A new version number alone does not warrant renewed approval.

- **After approval.** Read `skill://dispatch-writing-specs/references/approved-specs.md` before deciding where or whether to record a change to the spec or `verification.md`.

## The plan

1. **Write tasks on the issue.** Use the issue's `plan.md`.
   Give each task a `:::plan_task` block with `serves` and `needs`.
   Put order, staging and test procedure in the plan. These plan edits need neither a spec version nor approval.

2. **Use the role's plan review.** The planner reviews its finished plan if its role requires it.
   No person approves a plan. The architect does not send plan changes back for review.
