---
name: dispatch-writing-specs
description: "Use when writing or changing a spec (including its verification) or its implementation plan in a session with Dispatch."
---

# Writing specs

Reach shared understanding of the design in the Dispatch document with as little of the person's time as possible.
Use brainstorming to develop the design and your role's guidance for approval and planning responsibilities.

**Done when:** The spec states the agreed outcomes and limits, and `verification.md` names the evidence and failures for them.
When the work needs approval, request it after the checks in [Approval](#approval).
When you write or change the plan, put the tasks and their links in the issue's `plan.md`.

## The conversation

1. **Read the sources.** Read the issue, the code and what the person wrote.

2. **Resolve the open questions.** Send what you found and the questions it leaves open, a few at a time, before the spec states a design.
   See [Questions](#questions) before asking a person.

3. **Write from the answers.** Write each part only after the answers it rests on.

4. **Correct the request first.** If a premise is wrong or the request has changed, change the request before changing the spec.

### Questions

Read `skill://asking-well` before asking a person.

## The outline

Find the issue's project with `dispatch projects` or `search`, not the environment.
Write the spec's `##` parts in this order.
For a small change, write a few sentences per part, without a matrix.

Part | Content
--- | ---
`Summary` | The change in the reader's terms, at most 100 words
`Problem` | What goes wrong, for whom, with counts
`Goals and non-goals` | What is in and out of scope
`Requirements` | Each outcome the person cares about and its limits: a `:::requirement` block each, `**R1.**` on, its source (`From:`)
`Verification` | Observable failures and evidence for outcomes, in the issue's `verification.md`
`Design` | How it meets them; a value and its reason for each limit, size and time
`Decisions` | The choices the spec rests on (Decisions below)

- **Write checks that can show a real failure.**
  Use a `:::check` block with `serves`, `surface`, `run`, `when` and `negative_control` (the failure it shows).
  When `run` names tests, name specific tests or files.
  One model run is no check.
  Write neither a check for each sentence nor a negative control for each clause.

- **Keep `ci_check` job-specific.**
  A check with `ci_check` belongs to CI. Name one job that runs on the pull request, other than `ci-ok`, and omit `run`.
  Define no check for a whole suite or all of CI.
  The merge group or train tests every target the change reaches before it merges.

- **Link blocks.**
  Point `serves` and `needs` at a block on this issue or an ancestor.
  From the blocks alone, another agent must be able to tell what to deliver and what failure each check shows.

- **Keep children few and independent.**
  Before keeping a proposed child, argue why it should not exist.
  Keep it only for work the root's goal needs.

- **Outcomes in the spec, steps in the plan.**
  A spec states the outcomes the person cares about and their limits, not the steps to reach them.

- **Give each delivery a finish line.**
  Keep recurring duties out of a running delivery.
  A person's request after approval that changes what the issue must deliver changes a requirement of this spec.
  Record it as a new issue only when a person must see or decide that work on its own.
  Resolve circular release conditions with a recorded decision.
  To change a condition based on a person's decision, get that person's decision.

## Rules for the text

- Write the spec in `skill://asd-ste100`'s strict mode.

- Describe the current design, not the person or how people reached it.
  Keep their words out of quotes and uploads.
  Link each source where the person wrote it, not to a spec's or proxy's restatement.
  With no link, state the design.

- Treat a stated preference as evidence of taste.
  Follow a person's answer for the question it answered while its underlying facts and factors remain unchanged.
  Call their words a rule only if they did.

- Cite code by file and symbol, not by line number.

- Keep only the text a reader needs to understand, decide, build or check.
  For each issue you name, say what it does for the reader (`skill://plain-words`).

## Decisions

- **Record decisions that change a reader's action.**
  Give a choice its own entry in `## Decisions` only if a disagreeing reader would act differently.
  Keep other choices to one spec line each.

- **Keep the choice in the spec.**
  Put the choice first, then the reason and the options weighed.
  Use a `:::decision` block once the server's block types include `decision`.

- **Keep an answered ask where it was asked in the spec.**
  The person's answer is their decision.
  An answer from the person's proxy settles that ask's question alone.

## Each version

1. **Rewrite what a person's answer, comment or edit touches.** Reread the problem, replace the affected text and delete what the answer contradicts.
   Answer each comment in its thread.
   Do not narrate an edit.

2. **Check the draft with a fresh reader before the first approval request.** Give a fresh subagent the spec, verification and stated intent.
   Ask whether the design matches that intent, where it has gaps and whether its facts hold.
   Use a shell-capable subagent with a read-only assignment for claims that need commands.
   Read its answer with `wait`.
   Repeat the review only when a requirement, check or scope changes.
   Give readers only the change since the last reader's pass.

3. **Name the version.** Use `dispatch doc-edit --summary`.
   Notify workers only of changed requirements, verification or assigned work.

## Old specs

- **Update only the parts a change touches.**
  An out-of-outline spec needs no version for form alone.
  Rewrite the affected parts in the outline and move their ask blocks with `doc-edit`'s `move`.

## Approval

- **Review under The Spec.** For a spec under a root of The Spec, have a fresh reviewer run `skill://spec-statement-review` before the request.
  Fix each finding or record it in the spec.

- **Request approval.** Use `--include-verification` to request approval of both the spec and `verification.md`.
  Request it once every ask block is answered or waived and each claim is checked.
  An unrun check never delays the request.

- **Renew approval for a changed requirement or check.** Request it for additions and changes, whether a check gets stronger or weaker.
  A new version number alone does not warrant renewed approval.

- **After approval.** Read `skill://dispatch-writing-specs/references/approved-specs.md` before deciding where or whether to record a change to the spec or `verification.md`.

## The plan

1. **Write tasks on the issue.** Use the issue's `plan.md`, not a repository file.
   Give each task a `:::plan_task` block with `serves` and `needs`.
   Changes to order, staging and test procedure need neither a spec version nor approval.

2. **Use the role's plan review.** A planner reviews its own finished plan where its role's guidance says so.
   No person approves a plan, and the spec's author has no plan change reviewed again.
