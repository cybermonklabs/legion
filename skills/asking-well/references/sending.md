# Send an ask

## Spec ask block

Insert the block at the relevant decision in the spec.
Put the facts the reader needs in prose inside the block.
Put supporting lists of facts next to the block or behind a link.
Reserve the final bullet list inside the block for real options only.
Omit that list when there are no options.

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.

- Label A: consequence of the first choice.
- Label B: consequence of the second choice.
:::
```

## Standalone ask

Use a standalone ask when no relevant document exists.
Write at most three short sentences of context and one question.
Keep that text at or below 1,000 UTF-16 code units, counting raw Markdown and line breaks but not options.

Use `dispatch ask` and repeat `--option 'Label: consequence'` for each real choice.
For example, use `--option 'Keep: no downtime' --option 'Replace: one restart'`.
Put the choices in options, not in the question.

## Recipient

Dispatch sends the ask to its asked-of person first.
Without one, it uses the issue's assignee, then the project's default assignee.
A project document with no issue uses that project default.
A person's name in the prose does not change who receives the ask.
