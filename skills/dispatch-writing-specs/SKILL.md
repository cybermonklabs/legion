---
name: dispatch-writing-specs
description: "Use when writing or changing a spec or its implementation plan in a session with Dispatch."
---

# Writing specs

## The conversation

Reach shared understanding at the least cost of the person's time.
Use this skill for the Dispatch document.
It complements brainstorming, which develops the design.
A role's own guidance supplies its approval and planning responsibilities.

1. Read the issue, the code and what the person wrote.

2. Send what you found and the questions it leaves open, a few at a time, before the spec states a design.

3. Write each part only after the answers it rests on.

4. A wrong premise or a changed request changes the request first.

## The outline

Find the issue's project with `dispatch projects` or `search`, never the environment.
The spec's `##` parts, in order:

Part | Content
--- | ---
`Summary` | The change in the reader's terms, at most 100 words
`Problem` | What goes wrong, for whom, with counts
`Goals and non-goals` | What is in and out of scope
`Requirements` | Each outcome the person cares about and its limits: a `:::requirement` block each, `**R1.**` on, its source (`From:`)
`Verification` | Observable failures and evidence for outcomes, in the issue's `verification.md`
`Design` | How it meets them; a value and its reason for each limit, size and time
`Decisions` | The choices the spec rests on (Decisions below)

Use a `:::check` block only where it can show a real failure.
Its fields are `serves`, `surface`, `run`, `when` and `negative_control`, the failure it shows.
A `run` that names tests names specific tests or files.
A `ci_check` names only a job, other than `ci-ok`, that runs on the pull request; such a check takes no `run`, and belongs to CI.
A whole suite or all of CI gets no check: the merge group or train tests every target that the change reaches before it lands.

`serves` and `needs` name a block of this issue or an ancestor.
Another agent can tell from these alone what to deliver and what failure each check shows.
A small change gets a few sentences per part, no matrix.
Keep children few and independent, and only for work the root's goal needs.
Argue that each proposed child should not exist before keeping it.

- **Outcomes in the spec, steps in the plan.**
  A spec states the outcomes the person cares about and their limits, not the steps to reach them.
  Put order, staging and test procedure in the plan, so a change to them needs no spec version and no approval.

- **A finite approved outcome.**
  Give each delivery a finish line.
  Add no recurring duty to a running delivery.
  A person's request after approval that changes what the issue must deliver is a changed requirement of this spec; it goes to a new issue only when it is work that a person must see or decide on its own, created or asked for as `skill://using-dispatch` says.
  Resolve circular release conditions with a recorded decision.
  A condition based on a person's decision needs that person's decision to change.

- **A check only where it can show a real failure.**
  One model run is no check.
  Write no check for each sentence and no negative control for each clause.

## Rules for the text

For the spec:

- Write in `skill://asd-ste100`'s strict mode.

- Write about the current design, never the person or how people reached it, and never quote or upload their words.

- Link each source where the person wrote it.
  With no link, state the design.

- Treat a stated preference as evidence of taste.
  Follow a person's answer, on the question it answered and no other, while its underlying facts and factors remain unchanged.
  Cite the person's own words for what they say, never a spec's or a proxy's restatement of them.
  Never call their words a rule unless they did.

- In a spec, cite code by file and symbol, never a line number.

- Keep only text a reader needs to understand, decide, build or check, and say what each issue you name does for them (`skill://plain-words`).

## Questions

Read `skill://asking-well` before asking a person.

## Each version

1. After a person's answer, comment or edit, reread the problem and rewrite what the answer touches, deleting what it contradicts.
   Answer each comment in its thread.
   Never narrate an edit.

2. Before the first approval request, give the spec, verification and stated intent to a fresh subagent.
   Ask whether the design matches that intent, and ask it to find gaps and verify facts.
   Use a shell-capable subagent for claims that need commands, with a read-only assignment.
   Read its answer with `wait`.
   Repeat readers only when a requirement, check or scope changes.
   Give them only that change since the last reader's pass.

3. Name each version with `dispatch doc-edit --summary`.
   Notify workers only of changed requirements, verification or assigned work, not an unchanged version.

## Decisions

A choice earns an entry in the spec's `## Decisions` part only if a disagreeing reader would act differently; keep others to one spec line each.
Write it in the spec, never in a separate document:
the choice first, then the reason and the options weighed, as a `:::decision` block once the server's block types include `decision`.
A person's answered ask is their decision: it stays in the spec where it was asked.
An answer the person's proxy gives on an ask settles that ask's question and no other.

## Old specs

A spec outside the outline needs no version for its form alone.
When a change touches it, rewrite in the outline the parts the change touches, their ask blocks moved with `doc-edit`'s `move`.

## Approval

- For a spec under a root of The Spec, before the request, have a fresh reviewer run `skill://spec-statement-review` on it, then fix or record in the spec each finding.

- Request approval of the spec and `verification.md` (`--include-verification`) after each ask block is answered or waived and each claim checked.
  Request renewed approval for a new or changed requirement or check, a stronger check as well as a weaker one, never for a version number alone.
  An unrun check never delays the request.

- After approval, version only a change to an outcome, its limits, the scope, what a check shows, cost, risk or a person's decision, all at once.
  Put other fixes, such as order, staging or test procedure, in the plan or a comment.
  An exact undo can restore approval.
  A new or changed requirement or check needs the person's decision, a stronger check as well as a weaker one.
  Any other version still makes the approval stale, and a Legion design gate that records the document then holds each issue's first phase and each merger that has not started until approval returns.
  So make such a version only when it cannot wait, and say in its request that it changes no requirement and no check.

## The plan

The plan is the issue's `plan.md`, never a repository file.
Each task is a `:::plan_task` block with `serves` and `needs`.
No person approves a plan, and the spec's author has no plan change reviewed again.
A planner still reviews its own finished plan where its role's guidance says so.
