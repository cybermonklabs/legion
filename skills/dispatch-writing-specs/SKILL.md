---
name: dispatch-writing-specs
description: "Use when writing or changing a spec (including its verification) or its implementation plan in a session with Dispatch."
---

# Writing specs

Agree on the design in Dispatch. Use as little of the person's time as possible.
This skill covers the Dispatch document. Brainstorming covers the design.
Your role's guidance says who handles approval and planning.

**Done when:** The spec states the agreed outcomes and limits, and `verification.md` names the evidence and failures for them.
When the work needs approval, request it after the checks in [Approval](#approval).
When you write or change the plan, put the tasks and their links in the issue's `plan.md`.

## The conversation

1. **Read the sources.** Read the issue, the code and what the person wrote.

2. **Resolve the open questions.** Send the person your findings and a few open questions at a time before writing or revising the design.
   See [Questions](#questions) before asking a person.

3. **Write from the answers.** Write each part only after the answers it rests on.

4. **Correct the request first.** If a premise is wrong or the request has changed, record the corrected request on the issue before changing the spec.

### Questions

Read `skill://asking-well` before asking a person.

## The outline

Find the issue's project with `dispatch projects` or `dispatch search`, not the environment.
Write the spec's `##` parts in this order.
For a small change, write a few sentences per part, without a matrix.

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
  Use a `:::check` block with `serves`, `surface`, `run`, `when` and `negative_control`.
  Use `browser`, `cli` or `api` for `surface`. Use `when` to say when to run the check.
  In `negative_control`, state what to break and what failure the check must show.
  When `run` names tests, name specific tests or files.
  One model run is no check.
  Do not derive checks sentence by sentence or negative controls clause by clause.

- **Keep `ci_check` job-specific.**
  Put one pull-request job name in `ci_check`, not `ci-ok`. Omit `run` because CI runs the check.
  Define no check for a whole suite or all of CI.
  The merge group or train tests every target the change reaches before it merges.

- **Link blocks.**
  In `serves`, link the requirements the block covers. In `needs`, link the tasks it depends on.
  Use block references on this issue or an ancestor, such as `dispatch://KEY/spec#b-<id>` for a requirement.
  From the blocks alone, another agent must be able to tell what to deliver and what failure each check shows.

- **Keep children few and independent.**
  Before keeping a proposed child, argue why it should not exist.
  Keep it only for work the root's goal needs.

- **Outcomes in the spec, steps in the plan.**
  A spec states the outcomes the person cares about and their limits, not the steps to reach them.

- **Give each delivery a finish line.**
  Do not add recurring duties to a delivery in progress.
  After approval, treat a person's request to change the deliverable as a proposed requirement change to this spec.
  Open a new issue only for work a person must see or decide separately.
  Resolve circular release conditions with a recorded decision.
  If a release condition follows from a person's decision, get that person's decision before changing it.

## Rules for the text

- Write the spec in `skill://asd-ste100`'s strict mode.

- Describe the current design, not the person or how people reached it.
  Keep their words out of quotes and uploads.
  Link to what the person wrote, not to a spec's or proxy's retelling of it.
  With no link, state the design.

- Treat a stated preference as evidence of taste.
  Follow a person's answer for the question it answered while its underlying facts and factors remain unchanged.
  Call their words a rule only if they did.

- Cite code by file and symbol, not by line number.

- Keep only the text a reader needs to understand, decide, build or check.
  For each issue you cite, say why it matters to this reader (`skill://plain-words`).

## Decisions

- **Record decisions that change a reader's action.**
  Give a choice its own entry in `## Decisions` only if choosing differently would change what the reader does.
  Keep other choices to one spec line each.

- **Keep the choice in the spec.**
  Put the choice first, then the reason and the options weighed.
  Use a `:::decision` block if `decision` appears in the server's block types (`dispatch api --path /api/v1/schema/blocks`).

- **Keep the answered `:::ask` block where it was asked in the spec.**
  The person's answer is their decision.
  An answer from the person's proxy settles that ask's question alone.

## Each version

1. **Rewrite what a person's answer, comment or edit touches.** Reread the problem, replace the affected text and delete what the answer contradicts.
   Address each comment in its own thread. In the reply, do not describe the edit.

2. **Have a fresh reader review each version before you send it to the person.** First, give a fresh subagent the spec, verification and stated intent.
   Ask whether the design matches that intent, where it has gaps and whether its facts hold.
   Use a shell-capable subagent with a read-only assignment for claims that need commands.
   Read its answer with `wait`.
   For a version you will not send, review again only if a requirement, check or scope changes.
   For a repeat review, give the fresh reader only the changes since the last pass.

3. **Name the version.** Use `dispatch doc-edit --summary`.
   Notify workers only of changed requirements, verification or assigned work.

## Old specs

- **Update only the parts a change touches.**
  An out-of-outline spec needs no version for form alone.
  Rewrite the affected parts in the outline and move their ask blocks with `doc-edit`'s `move`.

## Approval

- **Review under The Spec.** `dispatch spec-form --issue KEY` reports whether the spec is under a root of The Spec.
  If it is, have a fresh reviewer run `skill://spec-statement-review` before the request.
  Fix each finding or record it in the spec.

- **Request approval.** Request approval of the spec and `verification.md` with `dispatch request-approval --include-verification`.
  Send it once every ask block in the documents has an answer or waiver and you have checked each claim.
  An unrun check never delays the request.

- **Renew approval for changed requirements or checks.** Additions and removals count as changes. Stronger and weaker checks both need approval.
  A new version number alone does not warrant renewed approval.

- **After approval.** Read `skill://dispatch-writing-specs/references/approved-specs.md` before deciding where or whether to record a change to the spec or `verification.md`.

## The plan

1. **Write tasks on the issue.** Use the issue's `plan.md`, not a repository file.
   Give each task a `:::plan_task` block with `serves` and `needs`.
   Put order, staging and test procedure in the plan. These plan edits need neither a spec version nor approval.

2. **Use the role's plan review.** The planner reviews its finished plan if its role requires it.
   No person approves a plan. The architect does not send plan changes back for review.
