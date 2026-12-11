# Writing a retro learning

Read this at step 3 of `skill://legion-retro`.
The learnings are one `dispatch comment` on the issue.
Its reader is the daily learnings reader.
Each day it takes the comments written since its last run.
A point whose `Belongs in:` names a file by its path becomes one change of method, sent to that file's owner, with duplicates merged into one.
A point that names no file is not sent.

## What a point must carry

- **The rule**, in a few imperative lines, in the present tense, about the work and never about
  this pull request.

- **The evidence** below the rule: the file and symbol, or text quoted from the file, read at the head you commit, and what went wrong before the rule.
  Never a line number: the next edit above it moves it.
  Where the head no longer shows what your sentence says, quote the text and name the commit you read it at.

- **Where it belongs**: the path of the file the rule belongs in: a skill, a role prompt or a repository guide.
  The daily learnings reader sends the point to that file's owner.

- **What it replaces**, when an instruction the repository carries is wrong: quote it and its path.

Drop a point that cites no file, symbol, quoted text or commit of this pull request, and a point
that only restates what a skill already says.

## Find what already covers the topic

1. `dispatch search --query '<two or three words naming the topic>'`.

2. The `grep` tool, case-insensitive, over `docs/solutions/`: an older rule may say it already, or
   say the opposite, which is itself the point to report.

3. The skills and role prompts the point would change (`skills/` and `packages/daemon/internal/prompts/` of cybermonklabs/legion).
   A rule one of them states is no learning.

## The comment

One comment holds every kept point, each under its own `###` heading:

```bash
dispatch comment --issue '<KEY>' --body-file - <<'EOF'
## Retro learnings

### <the rule, in one line>

<the rule, a few imperative lines>

Evidence: <file and symbol, or text quoted from it, of this pull request, and what went wrong>.
Belongs in: <the path of the file: a skill, a role prompt or a repository guide>.
Replaces: <the instruction and its path>, or nothing.
EOF
```
