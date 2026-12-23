---
name: asking-well
description: "Use when preparing a question, approval request or required action for a person in Dispatch, or deciding whether their answer is needed."
---

# Asking well

Ask for the decision or act the person must provide, with enough context to answer from their inbox.
They triage many issues and may remember none of this one's context.

**Done when:** a fresh reader understood the question, its facts and consequences from the ask alone, in about 20 seconds.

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

The question and all its options take about 20 seconds to read.
Aim at about 60 visible words.
At 238 words a minute, 20 seconds is about 79 words, and technical text and options need a second look.
This is reading time, not time to review linked records or decide.

1. **Start from the decision.**
   Write the question, then one option for each real choice.
   An option is its label and a description of 15 words or fewer: a value, such as "$70 a month", and the sentences that say what that choice costs or risks.
   Name each result, such as a cost or a delay, and what it takes from other work, such as staff time.
   An open-ended question has no selectable options.

2. **Add only the facts that change the answer.**
   Add a fact only when, without it, the person could pick another option or miss what a choice costs or risks.
   These facts are a threshold that the options are compared with, a current value that the comparison needs, each deciding condition with the time when it must hold, the expected date of pending evidence with the question it will settle, and each statement of uncertainty.
   Keep each condition whole, with every part that must be true.
   Keep the source's strength: "likely, not confirmed" stays uncertain, and evidence that "will show whether" something happened does not "confirm" it.
   Add each fact once: in the one option it concerns, or before the question when it holds for two or more options.
   An option does not restate what a threshold in the question already shows.
   Write at most three sentences before the question, each of 15 words or fewer.
   Put two or more thresholds in one sentence, such as "The build needs 32 GB, and the tests need 48 GB."
   Give each of three or more conditions, such as cost bands, a short paragraph of its own before the question, also in an open-ended question.
   Write each one as briefly as an option: the condition and its value, such as "Under 1 hour: $120 a month more."
   Use paragraphs, not a numbered list: an ask block holds only paragraphs and one final bullet list, which is its options.
   Stop when no missing fact would change the answer.
   The linked records hold the background: where a thing lives, how a choice is carried out, how a number was found, when past events happened and how many parts are involved.

3. **Attach the evidence.**
   Put each link on words already in the ask, so the link adds no words.
   Those words say what the record holds or name the fact it supports, such as "the load test" or "fails above 32 GB", never only the name of the record's author, such as "the vendor".
   `skill://plain-words` says more about link words.
   Open each link.
   Where the person cannot open the source, link a readable record with the same evidence.
   Where access is unknown, keep each needed fact inline.

4. **Count and cut.**
   Count the actual visible words in the question, every option label, every option description and every link label.
   A hidden address adds no word.
   A bare displayed address counts as one word.
   Count sentence by sentence, and add the totals.
   Above about 60 words, cut background, then each fact that appears twice, then words that the reader can infer.
   A cut leaves each remaining sentence complete: "The log will show whether the job finished", not "The log will show whether".
   Above about 80 words, also move each fact about one option into that option, merge the thresholds, and count again.
   Go above about 80 words only when that draft still needs the words for deciding facts, and keep those facts together in one ask.
   Each cut preserves the conditions, risks and uncertainty.

5. **Apply strict STE.**
   Use `skill://asd-ste100` in strict mode for the question, every option label and description, and each approval summary.
   Give every sentence a subject and a verb, in the question and in each option: write "The server restarts once", not "Restarts once".
   Only a value, such as "$70 a month", can stand without a verb.
   Use a verb, not a noun made from a verb: write "before the job deletes the file", not "before file deletion".
   Define a needed technical term once, in a short phrase.

6. **Check the draft before the fresh reading.**
   Point to the words that carry each choice, cost, risk, condition, statement of uncertainty, changed limit and new safeguard.
   Add back each one that a cut removed.
   Read each phrase for its own verb: write "the files that nobody backed up", not "the files not backed up".
   Count the words again.

The standalone question also stays below the command's ceiling of 1,000 UTF-16 code units, including raw Markdown and line breaks.
That ceiling excludes options and does not replace the reading target.

This ask has 54 visible words.
It states the memory threshold once, and its linked quotes hold the vendors, the machine types and how each price was found:

```sh
dispatch ask --issue ACME-1 \
  --question 'The nightly build needs 32 GB of memory. A failed build delays the morning release. Which of the [machine quotes](dispatch://ACME-1/artifact/machine-quotes-md) do we take?' \
  --option '16 GB: $40 a month. The build fails each night.' \
  --option '32 GB: $80 a month. The build has no spare memory.' \
  --option '64 GB: $150 a month.' \
  --option '128 GB: $280 a month.'
```

**An approval summary** describes what the person approves, in one to three sentences.
Use the same steps for `dispatch request-approval --summary`.
The command adds the approval question.
After an earlier approval, write one descriptive sentence of 25 words or fewer about the changes that affect the answer, and count its words.
State the earlier approved value and its replacement, each changed limit, and each new safeguard, each by its result rather than by how it works.
The approval card shows the earlier approval and a diff, so other details stay in the diff.
For example: "Version 2 replaces the three-hour outage with a ten-minute outage, and the team backs up the data before it moves them."

- **Check the facts.** State only findings and unknowns that affect the decision. Link to searches and evidence instead of recounting them. Measure claims that need measurements. Do not call an approach unavailable without evidence that its precondition fails.
- **Offer only real choices.** Do not invent options. Use no fixed count unless your role prompt requires one. Give an open-ended question no options. For a request for one act, you may offer `Done` and `Can't` as completion responses, not alternative decisions.
- **Explain a requested act.** Say what only the person can do, its effect and how to do it. For example: “The test account cannot publish reports. Can you enable report publishing for it under Settings → Permissions?” Leave the options empty or offer `Done` and `Can't`.
- **Make recommendations useful.** Say which trade-off makes an option preferable. Do not recommend approval merely because you wrote the document. A recommendation is optional unless your role prompt requires one.

## 3. Get a fresh reading of the draft

1. Give a fresh subagent the draft and its inline content, without your working context.

2. Ask it to state the decision or act and the current state from the draft alone.
   Have it check section 2 before it cuts background.
   The edited ask must still be answerable without opening a link and must not introduce the writer.

3. Ask it to count the visible words as section 2 says, and to say whether a person reads the ask in about 20 seconds.

4. Ask it to open each link and compare the draft with the records for unsupported claims or missing deciding facts.
   Ask it to confirm that the person can open each record.

5. Read its answer with `wait`. Fix each valid finding, such as missing context or an unsupported claim.

## 4. Put the checked draft where the person can answer

Put a spec question in an ask block at the relevant decision in that spec.
Put facts the reader needs in paragraphs inside the block.
Put supporting lists of facts next to it or behind a link.
Reserve the final bullet list inside the block for real options only.
Omit that list when there are no options.

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.

- Label A: The first choice has this consequence.
- Label B: The second choice has this consequence.
:::
```

For a question with no relevant document, use a standalone ask.
Use `dispatch ask --question '...'` and repeat `--option 'Label: The choice has this consequence.'` for each real choice.
For example, use `--option 'Keep: The service stays online.' --option 'Replace: The service restarts once.'`.
Do not list the choices in the question instead of setting options.
An answered ask stays fixed. A new decision needs a new ask.
Read the command's help for editing, approval and reply operations.

An ask reaches its asked-of person first.
Without one, it reaches the issue's assignee, then the project's default assignee.
A project document with no issue uses that project default.
A person's name in prose does not retarget the ask.
Read the write's answer to confirm the person it waits on.
When an answer's text and selected option disagree, follow the text.
