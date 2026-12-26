---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
---

# Asking well

Ask for the decision or act the person must provide, with enough context to answer from their inbox.
They triage many issues and may remember none of this one's context.

**Done when:** a fresh reader understood the question, its facts and consequences without other reading.

## 1. Decide whether a question is needed

Research what the code, commands, approved request and established practice can settle.
Use your own access before asking for an act you can do yourself.
Do not ask again a question a person answered while its underlying facts and factors remain unchanged.
Their answer settles only that question: cite it as `skill://using-dispatch` says, and never call their words a rule unless they did.
Read `skill://using-dispatch` to find existing work and answers.

Make routine implementation choices within the approved request yourself.
A function's return type is usually an engineering choice, not a person's decision.
When the default is clear, take it and record what you did.
Ask when the remaining question needs the person's authority, taste, risk judgment or something only they can provide.

## 2. Draft an answerable question

- **Keep it short.** Ask for one decision or act in a few sentences. For a standalone ask, use at most three short sentences of context and one question. Keep that text at or below 1,000 UTF-16 code units, counting raw Markdown and line breaks but not options.
- **Put facts before the question.** Start with the decision and the facts it rests on: the outcome, cost or risk the person controls. Keep enough facts in the ask to answer without opening a link. Link to examples and evidence that the reader does not need inline.
- **Check the facts.** State only findings and unknowns that affect the decision. Link to searches and evidence instead of recounting them. Measure claims that need measurements. Do not call an approach unavailable without evidence that its precondition fails.
- **Link each record you name** with words that describe it, as `skill://plain-words` explains. Attach a link to the words it supports instead of adding a sentence just for the link.
- **Make each real choice selectable.** Give each offered answer its own option. Put what happens and what it costs in the option, not again in the question. Do not invent options. Use no fixed count unless your role prompt requires one. Give an open-ended question no options. For a request for one act, you may offer `Done` and `Can't` as completion responses, not alternative decisions.

- **Keep real stock and no-new-write options.**
  In an authority ask, include the real stock-tool or no-new-write choice.
  An agent-approved design does not exclude it.
  Write each option as `<Choice>: <what it delivers>. <What it omits or leaves unmet>.`
  State any unmet person-approved requirement and any guarantee that only an agent proposed.
  Listing an option neither approves a requirement change nor authorizes execution.
  Design approval does not replace the exact person approval required by the existing public-write policy.
  Ordinary implementation choices within approved outcomes still need no ask.

- **Explain a requested act.** Say what only the person can do, its effect and how to do it. For example: “The test account cannot publish reports. Can you enable report publishing for it under Settings → Permissions?” Leave the options empty or offer `Done` and `Can't`.
- **Make recommendations useful.** Say which trade-off makes an option preferable. Do not recommend approval merely because you wrote the document. A recommendation is optional unless your role prompt requires one.

## 3. Get a fresh reading of the draft

1. Apply `skill://asd-ste100` in strict mode.
2. Give a fresh subagent the draft and its inline content, without your working context.
3. Ask it to name the decision or act and check the draft against step 2. Have it cut what the reader does not need. The edited ask must still be answerable without opening a link and must not introduce the writer.
4. Ask it to check claims against the cited sources and confirm that each named record has a working link.
5. Read its answer with `wait`. Fix each valid finding, such as missing context or an unsupported claim.

## 4. Put the checked draft where the person can answer

Put a spec question in an ask block at the relevant decision in that spec.
Put facts the reader needs in prose inside the block. Put supporting lists of facts next to it or behind a link. Reserve the final bullet list inside the block for real options only; omit it when there are none.

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.

- Label A: consequence of the first choice.
- Label B: consequence of the second choice.
:::
```

For a question with no relevant document, use a standalone ask.
Use `dispatch ask` and repeat `--option 'Label: consequence'` for each real choice, for example `--option 'Keep: no downtime' --option 'Replace: one restart'`. Do not list the choices in the question instead of setting options.
An answered ask stays fixed. A new decision needs a new ask.
Read the command's help for editing, approval and reply operations.

An ask reaches its asked-of person first.
Without one, it reaches the issue's assignee, then the project's default assignee.
A project document with no issue uses that project default.
A person's name in prose does not retarget the ask.
Read the write's answer to confirm the person it waits on.
When an answer's text and selected option disagree, follow the text.
