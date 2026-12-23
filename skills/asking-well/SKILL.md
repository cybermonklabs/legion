---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
---

# Asking well

Ask for the decision or act only the person can provide.
Give them enough context to answer from their inbox.
They triage many issues and may not remember this one.

**Done when:** A fresh reader can state the question, the facts it rests on and what the answer changes without other reading. You have fixed each valid finding.
If you send the ask, confirm that Dispatch expects the intended person to answer.

## 1. Decide whether a question is needed

Read `skill://using-dispatch` to find existing work and answers.
Settle what you can from the code, commands, approved request and established practice.
Use your own access for acts you can do yourself.

Reuse an earlier answer if the facts and reasons for it still hold.
The answer settles only that question: cite it as `skill://using-dispatch` says, and call the person's words a rule only if they did.

Make routine implementation choices within the approved request yourself.
A function's return type is usually an engineering choice, not a person's decision.
When the default is clear, use it. Record the choice with the work as `skill://using-dispatch` describes.
Ask when the remaining question needs the person's authority, taste, risk judgment or something only they can provide.

## 2. Draft an answerable question

- **Decision.** Ask for one decision or act in a few sentences.
  First state the outcome, cost or risk the person controls. Give the facts they need before asking the question.
  For a standalone ask, read the text limits in `skill://asking-well/references/sending.md#standalone-ask` before drafting.

- **Facts.** State only findings and unknowns that affect the decision.
  Include enough facts to answer without opening a link.
  Measure claims that need measurements.
  Call an approach unavailable only when evidence shows that its precondition fails.

- **Links.** Link searches and evidence instead of recounting them.
  Link to examples and evidence the reader does not need inline.
  Link each record you name with words that describe it, as `skill://plain-words` explains.
  Attach a link to the words it supports, not to a separate sentence.

- **Choices.** Give each real choice its own option, with its consequence and cost there rather than in the question.
  Offer only real choices.
  Use no fixed count unless your role prompt requires one.
  Leave options empty for an open-ended question.

- **Requested act.** Say what only the person can do, its effect and how to do it.
  For example: “The test account cannot publish reports. Can you enable report publishing for it under Settings → Permissions?”
  Leave the options empty or offer `Done` and `Can't` as completion responses, not alternative decisions.

- **Recommendation.** When you recommend an option, say which trade-off makes it preferable.
  Authorship alone is not a reason to recommend approval.
  A recommendation is optional unless your role prompt requires one.

## 3. Get a fresh reading of the draft

1. **Apply the language check.** Use `skill://asd-ste100` in strict mode.

2. **Give the draft to a fresh subagent.** Give it what the recipient will see, including any inline material. Leave out your working context.

3. **Check what the person can answer.** Ask the reader to name the decision or act, check the draft against step 2 and cut what the reader does not need.
   Keep the edited ask answerable without opening a link. Omit any introduction of yourself.

4. **Check the sources.** Ask the reader to check claims against the cited sources and confirm that each named record has a working link.

5. **Fix valid findings.** Read the review with the `wait` tool.
   Fix each valid finding, such as missing context or an unsupported claim.

## 4. Put the checked draft where the person can answer

- **Recipient.** Read `skill://asking-well/references/sending.md#recipient` for whom Dispatch asks.
  After sending, check the response for the person Dispatch expects to answer. If it does not name that person, read the ask's `asked of` person in `dispatch open-asks`. Confirm this is the intended person.

- **Decision in a document.** Read `skill://asking-well/references/sending.md#spec-ask-block` for where to put the block and how to lay out facts and options.

- **No relevant document.** Read `skill://asking-well/references/sending.md#standalone-ask` for `dispatch ask` and its options.

- **Ask operations.** Read `dispatch ask --help` for editing, approval and reply operations on an ask.

- **Answer.** Leave the original ask unchanged once it has an answer. Use a new ask for a new decision.
  When an answer's text and selected option disagree, follow the text.
