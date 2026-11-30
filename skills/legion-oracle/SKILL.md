---
name: legion-oracle
description: "Use when researching a Legion repository's patterns, conventions or technical approach before asking a person a question the code or docs/solutions/ may answer."
---

# Legion oracle

Answer technical questions from repository evidence before asking a person. Use `skill://dispatch-first` to distinguish research from human decisions.

**Done when:** each answer has a source, and each unresolved part names the searches that did not answer it.

## 1. Use the deployment's research role

If deployment instructions name a research role, send it the question first:
`envoy_publish(topic="notifications.role.<name>", expects_reply="required")`.
End the turn. Its reply starts the next turn.
If Envoy only kept the message because no session holds that role, report that answer and research immediately.

## 2. Search the repository

Use read-only tools: `read`, `grep`, `web_search`, `envoy_publish`, and `task` with `scout` or `oracle`.
Use `wait` for every task result. Answer from the returned evidence.

1. **Search learnings.** Search `docs/solutions/` tags, then bodies. Use the question's module, file, symbol or error, then two or three problem words.
2. **Check replacements.** Before relying on a hit, search `docs/solutions/` for its path. Use the file whose `supersedes:` names it. Read both when another file says `Extends docs/solutions/<hit path>`.
3. **Search code patterns.** Give `task(agent="scout")` a read-only question: how the named module handles the topic. Use `task(agent="oracle")` when the answer spans modules or reveals conflicting patterns.

## 3. Research what remains unanswered

| Missing source | Action |
| --- | --- |
| A named library's behavior | Search for its official documentation. Read the relevant page. |
| General practice | Search for the tool or standard maintainer's guidance. Read it and give its URL. |

Run external research only for parts the repository searches did not answer with a `file:line` source.

## 4. Report the answer

Name the `docs/solutions/` searches and codebase queries, including unanswered parts, as `skill://dispatch-first` requires.
For finding routes, use `skill://legion-worker/references/findings.md` over older solution pages.
For a pull request no merger merges, use `skill://legion-architect/references/operations.md`.
The tree fixes accessible defects. Its architect, not the controller, queues such pull requests.
