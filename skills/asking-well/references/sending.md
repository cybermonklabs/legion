# Send an ask

## Spec ask block

Insert the block at the decision it concerns in a document that records it.
Dispatch shows the block when the person selects the ask in their Inbox.
Put the facts and item descriptions before the question, all in paragraphs inside the block.
Use the final bullet list only for selectable options.
Write each option as `- Label: consequence`.
Omit that list when there are no options.
Keep the parsed question and option labels and descriptions within 32,000 UTF-16 code units combined.

```md
:::ask{urgency="med"}
The facts the decision rests on, then the question, in one or more paragraphs.
:::
```

## Standalone ask

Write one question.
Use at most three short sentences of context when they can hold all the facts the person needs.
Keep the context and question together at or below 1,000 UTF-16 code units, counting their raw Markdown and line breaks.
If the context and question exceed that limit, use a [spec ask block](#spec-ask-block).

Use `dispatch ask` and repeat `--option 'Label: consequence'` for each real choice.
For example, use `--option 'Keep: no downtime' --option 'Replace: one restart'`.

## Recipient

Dispatch asks the person explicitly assigned to answer, if any.
Otherwise, it asks the issue's assignee. If the issue has no assignee, it asks the project's default assignee.
A project document with no issue uses the project default when no person is assigned to answer.
A person's name in the prose does not affect routing.
