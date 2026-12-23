# Send an ask

## Spec ask block

Insert the block at the decision it concerns in the document that records the design.
Put the facts the reader needs in prose inside the block.
Put supporting lists of facts next to the block or behind a link.
Use the final bullet list only for selectable options. For a request for one act, `Done` and `Can't` may be options that report completion, not alternative decisions.
Omit that list when there are no options.

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.

- Label A: consequence of the first choice.
- Label B: consequence of the second choice.
:::
```

## Standalone ask

Use a standalone ask when there is no document the decision belongs in.
Write at most three short sentences of context and one question.
Keep that text at or below 1,000 UTF-16 code units, counting raw Markdown and line breaks but not options.

Use `dispatch ask` and repeat `--option 'Label: consequence'` for each real choice.
For example, use `--option 'Keep: no downtime' --option 'Replace: one restart'`.
Put the choices in options, not in the question.

## Recipient

Dispatch asks the person explicitly assigned to answer, if any.
Otherwise, it asks the issue's assignee. If the issue has no assignee, it asks the project's default assignee.
A project document with no issue uses the project default when no person is assigned to answer.
A person's name in the prose does not affect routing.
