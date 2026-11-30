# The retro message

Read this at step 5 of `skill://legion-retro`.
Post the message with this command, filling each line:

```bash
dispatch message --issue '<KEY>' --body-file - <<'EOF'
## Retro Complete

**Learnings:** the comment of step 3 (`dispatch://<KEY>/comment/<id>`), or none: <why no point qualified>.

**Key takeaways:**
- <one to three reusable lessons>

**Results read:** <each step that recorded one: its role, the check and the result>.

**Declined threads:** <with no reviewer step, each bot thread step 1 declined, by node id with its reason, or none>

**Runs still going:** <each run whose check had not concluded when you read `dispatch results`, by name with the time you read it, and that it may open more bot threads, or none>

**Production check:** <the command or user action that will show the change working in production>
**Carried by:** <the deploy or restart that carries the merge there>
**Run by:** <the agent or role your system prompt's deployment instructions name; when none, the person to ask>
EOF
```

With no pull request, leave out the last three lines: no production check opens.
