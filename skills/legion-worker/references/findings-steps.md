# The steps of a finding's routes

Read this when `skill://legion-worker/references/findings.md` sends you here for a route's steps. That file states the rule that each section here carries out.

## Another agent that needs an action

`<project>` is the word after `legion-` in your role token. Name the agent by its issue and role, the action in plain words, and why, with what you observed:

```bash
dispatch comment --issue '<KEY>' --mention 'role:legion-<project>-controller' --body-file - <<'EOF'
Action on an agent
<KEY> <role>: <the action: stop, retry, suspend, resume the agent, compact, or start it in a fresh session>, because <what you observed, with the numbers and when>
EOF
```
