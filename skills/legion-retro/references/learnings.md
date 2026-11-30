# Writing a retro learning

Use this at steps 3 and 5 of `skill://legion-retro`.
The skill librarian reads the learning comment and decides which instruction to change.

## What a point must carry

| Part | Content |
| --- | --- |
| Rule | A few present-tense imperatives about reusable work, not this pull request |
| Evidence | File and symbol, or quoted text, plus what failed before the rule |
| Where it belongs | The skill, prompt or guide a reader would consult |
| What it replaces | The incorrect instruction and its path, when one exists |

Cite the committed head. If it no longer supports the statement, quote the text and identify the commit read.
Use symbols or quotes, not line numbers that later edits move.
Drop points without evidence from this pull request or that repeat existing guidance.

## Find what already covers the topic

1. Search Dispatch with two or three topic words.
2. Search `docs/solutions/` case-insensitively for an existing or conflicting rule.
3. Read relevant skills and prompts under `skills/` and `packages/daemon/internal/prompts/`.

## The comment

Post one `dispatch comment` on the issue. Give each retained point this form:

```markdown
## Retro learnings

### <rule>

<a few imperative lines>

Evidence: <file and symbol, or quote, and what went wrong>.
Belongs in: <skill, prompt or guide>.
Replaces: <instruction and path>, or nothing.
```

Post no learning comment when no point qualifies.

## The message

Post one `dispatch message` on the issue after updating the pull request body.
Use this form:

```markdown
## Retro Complete

**Learnings:** dispatch://<KEY>/comment/<id>, or none: <why no point qualified>.

**Key takeaways:**
- <one to three reusable lessons>

**Results read:** implementer <check and result>, tester <check and result, when the task has a tester>.

**Declined threads:** <without a reviewer, each declined bot thread's node id and reason, or none>

**Runs still going:** <each unfinished run, its name, the time read, and that it may open more bot threads, or none>

**Production check:** <command or user action that proves the change in production>
**Carried by:** <deploy or restart that carries the merge there>
**Run by:** <agent or role named by deployment instructions, otherwise the person to ask>
```

Read the clock for each reported time. Add no Legion footer to either Dispatch record.
