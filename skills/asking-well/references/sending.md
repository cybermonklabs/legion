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

Write at most three short sentences of context and one question.
Keep that text at or below 1,000 UTF-16 code units, counting raw Markdown and line breaks but not options.

Use `dispatch ask` and repeat `--option 'Label: consequence'` for each real choice.
For example, use `--option 'Keep: no downtime' --option 'Replace: one restart'`.

### A refused ask

`dispatch ask` first compares the question with earlier answers.
`Not asked:` means that a person may already have answered it: nothing was created, and the command shows those answers and exits 1.

1. Act on an answer that settles the question, and ask nothing.
   An earlier approval allows only what it named.

2. If none settles it, say in the question what is different, and run the same command with `--force --refusal <id>`, as the refusal prints it.

Send no `--force` before a refusal, because Dispatch then compares nothing.

## Recipient

Dispatch asks the person explicitly assigned to answer, if any.
Otherwise, it asks the issue's assignee. If the issue has no assignee, it asks the project's default assignee.
A project document with no issue uses the project default when no person is assigned to answer.
A person's name in the prose does not affect routing.
