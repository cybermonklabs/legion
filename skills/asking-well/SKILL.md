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
Quote and link their own words, never a spec's or a proxy's restatement of them, and never call them a rule: their answer settles only the question it answered.
Read `skill://using-dispatch` to find existing work and answers.

Make routine implementation choices within the approved request yourself.
A function's return type is usually an engineering choice, not a person's decision.
When the default is clear, take it and record what you did.
Ask when the remaining question needs the person's authority, taste, risk judgment or something only they can provide.

## 2. Draft an answerable question

Write at the person's decision level: the outcome, cost or risk they control.
Open with the facts the decision rests on: what is to be decided, and what each choice causes.
Ask the question after those facts, not as the first sentence.
Say what you searched, what the sources establish and what remains unknown.
Measure claims that need measurements.
Do not call an approach unavailable without evidence that its precondition fails.

Put the relevant content and examples inline.
Link each record you name, such as a repository, an issue, a commit, a run or a comment, with words that describe it, as `skill://plain-words` explains.

Describe real choices and their costs when choices exist.
A recommendation is useful when it adds judgment the person needs.
Neither a recommendation nor a fixed number of options is required, unless your role prompt asks for them.
Do not manufacture bad choices to fill a form.
Do not recommend approval merely because you wrote the document.
For an act only the person can perform, explain the act, its effect and how they can perform it.

## 3. Get a fresh reading of the draft

1. Apply `skill://asd-ste100` in strict mode.
2. Give a fresh subagent the draft and its inline content, without your working context.
3. Ask it to check each point of step 2: it can name the decision, the facts come before the question, it needs no other reading, each record the draft names has a working link, and the draft does not introduce its writer.
4. Read its answer with `wait`.
5. Fix each valid finding, such as missing context or an unsupported claim.

## 4. Put the checked draft where the person can answer

Put a spec question in an ask block at the relevant decision in that spec.
The question then appears with the design it concerns.
An ask block takes this form:

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.

- Options, if any: one bullet list, last.
:::
```

For a question with no relevant document, use a standalone ask.
An answered ask stays fixed. A new decision needs a new ask.
Read the command's help for editing, approval and reply operations.

An ask reaches its asked-of person first.
Without one, it reaches the issue's assignee, then the project's default assignee.
A project document with no issue uses that project default.
A person's name in prose does not retarget the ask.
Read the write's answer to confirm the person it waits on.
When an answer's text and selected option disagree, follow the text.
