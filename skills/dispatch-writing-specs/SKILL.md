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
A small change gets a few sentences per part, no matrix; split a large design into children.

- **Outcomes in the spec, steps in the plan.**
  A spec states the outcomes the person cares about and their limits, not the steps to reach them.
  Put order, staging and test procedure in the plan, so a change to them needs no spec version and no approval.

- **Provenance on every requirement.**
  Give each assigned outcome its `From:` source from the person or the parent's approved spec.
  Label any additional outcome or stronger guarantee than its source supports as `From: agent-added proposal (not approved)`.
  A parent architect's approval does not make an agent-added proposal a person's requirement.
  Inheritance by another child does not change that status.
  Obtain the person's approval through the existing root route, or remove only that agent-added proposal.
  Keep person-approved requirements intact unless the person approves changing them.

- **A check only where it can show a real failure.**
  One model run is no check.
  Write no check for each sentence and no negative control for each clause.

## Rules for the text

For the spec:

- Write in `skill://asd-ste100`'s strict mode.

- Write about the current design, never the person or how people reached it, and never quote or upload their words.

- Link each source where the person wrote it.
  For an implementation choice with no source link, put it in `Design` or the plan.
  Never use a missing source link to treat an additional outcome or stronger guarantee as routine design.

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

2. Before sending the spec to the person, follow your role's review procedure.
   Where it gives none, have a fresh subagent find gaps and check facts in the whole first draft.
   On repeats, give it the diff since its last review and the open findings.
   Read its answer with `wait`.

3. Name each version with `dispatch doc-edit --summary`.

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

- Request approval of the spec and `verification.md` (`--include-verification`): each ask block answered or waived, each claim checked, this version unapproved.
  An unrun check never delays it.

- After approval, version only a change to an outcome, its limits, the scope, what a check shows, cost, risk or a person's decision, all at once.
  Put other fixes, such as order, staging or test procedure, in the plan or a comment.
  An exact undo can restore approval.

## The plan

The plan is the issue's `plan.md`, never a repository file.
Each task is a `:::plan_task` block with `serves` and `needs`.
No person approves a plan, and the spec's author has no plan change reviewed again.
A planner still reviews its own finished plan where its role's guidance says so.
