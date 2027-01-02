---
name: dispatch-writing-specs
description: "Use when writing or changing a spec (including its verification) or its implementation plan in a session with Dispatch."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Writing specs

Agree on the design in Dispatch; brainstorming covers it.

A **conversation spec** is the spec of an issue with no parent where a person has written in its conversation tree and no document holds a `:::requirement` or `:::check` block.
For one, follow `skill://dispatch-writing-specs/references/conversation-tree.md`.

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
`Problem` | What goes wrong, for whom, with counts, at most 150 words
`Goals and non-goals` | What is in and out of scope
`Statements` | One statement per outcome, with its limits and `From:` source, at most two sentences, no procedure. Write each statement as a `:::requirement` block, and number them from `**R1.**`.
`Verification` | Point to the issue's `verification.md`.
`Design` | The current choices and reasons; each material limit's value and source, with the measurement where one sets it; no history
`Decisions` | The choices the spec rests on (Decisions below)

- **Write checks that can show a real failure.**
  Use a `:::check` block with `serves`, `surface` (`browser`, `cli` or `api`), `when`, and `ci_check` or `run`.
  Name who acts: an agent, a role or a test person the run creates, never a real person.
  One model run is no check.

- **Let CI prove each `before_merge` check it can.**
  Give it `ci_check` and `negative_control`, the fault that makes it fail, and omit `run`.
  Keep `run` where no job or target runs the exact check, and on `after_merge` and `default_branch` checks.
  `skill://dispatch-writing-specs/references/anti-patterns.md` says what `ci_check` names and how CI runs a check after delivery.

- **Give `--negative-control` on each new `--issue` pass recorded from a run.**
  A check that runs code is a test written with `skill://test-driven-development`: cite its red run.

- **Link blocks.**
  In `serves`, link the statements the block covers. In `needs`, link the tasks that must finish first.
  Use block references on this issue or an ancestor, such as `dispatch://KEY/spec#b-<id>` for a statement.

- **Keep children few and independent.**
  Before keeping a proposed child, argue why it should not exist.
  Keep it only for work the root's goal needs.

- **Label what an agent added.**
  In `From:`, link the person's words that ask for the outcome. Open the question that those words answer. If it was about another case, they are no source for this statement. A child's spec links the parent's approved statement instead.
  Where no source asks for an outcome, or a guarantee is stronger than its source supports, give it a statement of its own with `From: agent-added proposal (not approved)`. It keeps that label in a child's spec.
  Only the person's approval through the root route makes it an approved statement, not a parent architect's approval or the same text in another child's spec. Then link that approval in place of the label.
  Without it, remove the proposal alone and keep each statement the person approved.
  An engineering choice that adds no outcome or stronger guarantee needs no label: put it in `Design` or the plan.

- **Give each delivery a finish line.**
  Do not add recurring duties to a delivery in progress.
  A new issue is only for work a person must see or decide separately.
  Resolve circular release conditions with a recorded decision.
  Change a release condition that a person decided only with that person's decision.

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
  Use a `:::decision` block if `decision` appears in the server's block types (`dispatch api --path /api/v2/block-schema`).

- **Keep the answered `:::ask` block where it was asked in the spec.**

## Each version

1. **Rewrite what a person's answer, comment or edit touches.** Reread the problem, replace the affected text and delete what the answer contradicts.
   Address each comment in its own thread. In the reply, do not describe the edit.

2. **Review the spec before you send it to the person.** Follow your role's review procedure.
   If the role has none, give a fresh subagent the whole draft, its Verification document and the person's stated intent.
   Ask whether the design matches that intent, where it has gaps and whether its facts hold.
   On repeats, give the reader the diff since its last review and open findings.
   Read its answer with `wait`.

3. **Name the version.** Use `dispatch doc-edit --summary`.
   Notify workers only of changed statements, verification or assigned work.

## Old specs

An out-of-outline spec needs no version for form alone.
Rewrite the affected parts in the outline and move their ask blocks with `doc-edit`'s `move`.

## Approval

- **Review under The Spec.** `dispatch spec-form --issue KEY` reports whether the spec is under a root of The Spec.
  If it is, have a fresh reviewer run `skill://spec-statement-review` before the request.
  Fix each finding or record it in the spec.

- **Request approval.** Request approval of the spec and `verification.md` with `dispatch request-approval --include-verification`.
  Send it once every ask block has an answer or waiver and each claim is checked.
  An unrun check never delays the request.

- **Renew approval only when the wording of a statement changes or a check gets weaker.** A check moved to a smaller place that still catches its fault is not weaker.

- **After approval.** Read `skill://dispatch-writing-specs/references/approved-specs.md` before deciding where or whether to record a change to the spec or `verification.md`.

## The plan

1. **Write tasks on the issue.** Use the issue's `plan.md`.
   Give each task a `:::plan_task` block with `serves` and `needs`.
   Write each task so its owner can act on it alone: outcome, files, design, inputs, the specific tests or command, and the expected observation.
   Test at the smallest place the fault can show; use staging only for what exists nowhere else.
   Size a plan by what its steps need, not by the spec.
   Plan edits need neither a spec version nor approval.

2. **Use the role's plan review.** The planner reviews its finished plan if its role requires it.
   No person approves a plan. The architect does not send plan changes back for review.
