# Send an ask

## Spec ask block

Insert the block at the decision it concerns in the document that records the design.
Use the final bullet list only for selectable options.
Omit that list when there are no options.

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.
:::
```

## Standalone ask

Keep all the `--question` text, with its facts, at or below 1,000 UTF-16 code units, counting raw Markdown and line breaks but not options.

Use `dispatch ask` with `--question`, and repeat `--option 'Label: The choice has this consequence.'` for each real choice.
For example, use `--question 'What do we do with the old server?' --option 'Keep: Customers see no downtime.' --option 'Replace: The server restarts one time.'`.

## Recipient

Dispatch asks the person explicitly assigned to answer, if any.
Otherwise, it asks the issue's assignee. If the issue has no assignee, it asks the project's default assignee.
A project document with no issue uses the project default when no person is assigned to answer.
A person's name in the prose does not affect routing.
