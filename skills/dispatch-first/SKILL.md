---
name: dispatch-first
description: "Use when a session has the dispatch command."
---

# Dispatch first

## Search before you act

- Before you plan, file an issue, ask, post a finding or start work, run `dispatch search`.
- Any query word may match, and holding more of the words, or rarer ones, raises an item's keyword score. Use two or three: the thing and what is wrong. Never paste a draft.
- A `"quoted phrase"`, a `-word` or `OR` makes a search keep only what Postgres's `websearch_to_tsquery` of the query matches, by keyword and by meaning alike (at a past time, by keyword alone): adjacent words are then ANDed within each side of an `OR`, and either side can match.

```bash
dispatch search --query 'broadcast send order'
dispatch search --query '"merge window" stuck -done'
```

- No hits: the keyword half of a plain-word search of the present already matches any one of its words, so dropping a word widens nothing there; try other words, or drop a `"phrase"`, a `-word` or a filter. At a past time the words are ANDed, so dropping one can widen it. Try two or three wordings before deciding nothing exists.
- Search fails on Dispatch's side or gets no answer (`SEARCH_BUSY`, `SEARCH_TIMEOUT`, `SEARCH_ITEMS_NOT_FILLED`, `INTERNAL`, another 5xx, a timeout): the result is unknown. Do not run this search again or reword it now. Go on without it: `dispatch issue` and `dispatch ask` check for related items on their own. If that check says its search did not answer or failed, do not run the search it offers now either. A refusal of your input (exit 2, or a code that names your input, such as `INVALID_QUERY`) is yours to fix and run again.
- Open each hit that can be yours with `dispatch read --issue KEY`, then its parent (`child_of` under `Links:`, or a document's `Issue:`), with its status and recent events.

## What to do with what you find

`dispatch issue` and `dispatch ask` also search. Open each `advice.suggestions` hit too.

- **Work already tracked:** put the finding on that issue. It is no reason to wait: fix what stops you, in any repository your credentials reach, and say there what you did. Your issue may have as many pull requests as its work needs, and a fix in another repository can be one of them, linked on your issue (`dispatch issue-update --issue KEY --external-link <url>`). Your issue's work ends when none of its pull requests is open. Wait only on a claimed, `in_progress` issue whose holder said on Envoy it works on it now: tell them what you need by when, and fix it yourself after that time. If your fix touches files of another tree's open pull request, tell its architect in a comment and go on, waiting for no answer. File a new issue only when no hit covers the work, and cite the nearest one you ruled out (`dispatch://KEY`).
- **Question already decided:** cite the answered ask (`dispatch://KEY/ask/<id>`) and never ask again.
- **Duplicate found, or a likely duplicate a create names:** fold it only when it is the same work. Keep the issue with the spec, copy to it what only the duplicate has, and close the duplicate (`--status done --reason 'Duplicate of dispatch://KEY.'`). When it has the `legion` label or another holder's claim, comment the kept issue's name on it instead.

## Research before you ask

- Research when a file, command or document can show the answer.
- Ask a person only for what their authority, taste or risk appetite settles. Where a file records the decision, cite it (`file:line`) and follow it; ask again only when the facts it rested on changed.
- Say what you searched: each part you found with its source, and each part you did not, with the queries you ran.

## Reach a person only through Dispatch

- The moment a person blocks your work, open an ask: an ask block for a design question its document records, else `dispatch ask`. A blocker that is not an open ask does not exist for them. A Legion phase worker sends decisions to its architect instead. Before you say you wait on a person, run `dispatch open-asks`. A secret request that waits for a person is already in their Inbox, so it gets no ask (`skill://agent-secrets`).
- Once a person answers an ask, whoever opened it, write in its thread only an answer to what a person asked there, in the answer or a later reply (a "why" that corrects you, and a status update they asked for, included), your own question to them, a disagreement, a correction, a fact they need to decide or act, or a record line whose form a skill fixes for a program to read, with any mention that form names. Each write there puts the thread back in the Inbox of each person who asked, answered or replied in it, so post no acknowledgement ("Understood.", "Recorded.", "Done.") and no status update nobody asked for there.
- Write to another agent by Envoy, never in an answered ask's thread: a status request, your answer to one, and what it must know. A request there whose author is a session is an agent's, even when it says to reply in the thread: answer it by Envoy.
- A result a person asked for ends its document with an ask block asking their next step, else `dispatch ask`.
- Record each request you accept in Dispatch before you start it. Your issue's work is a task, or a task's new text, in its plan. Other work is an issue or an ask. Before you end a turn, read the plan, your issues and open asks: each item is done, in progress, or an open ask. Never drop one.

## Which skill to read

| Before you | Read |
| --- | --- |
| run your first `dispatch` command in this session | `skill://dispatch` |
| write or change a spec, ask, comment or message a person reads | `skill://dispatch-writing-specs` |
| plan work whose spec a person approved | superpowers' `writing-plans` (`skill://dispatch-writing-specs`, "The plan") |
| write a Legion architect's own spec | `skill://legion-architect` too |
