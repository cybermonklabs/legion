---
name: dispatch-decision-support
description: "Use when an agent is about to ask a person a question in Dispatch, or the owner proxy needs earlier answers and repository principles for an item. Not for choosing an answer or acting for the person."
metadata:
  plugins: pi-dispatch pi-envoy claude-code-dispatch claude-envoy codex-dispatch codex-envoy
---

# Dispatch decision support

Find earlier answers, reviews and principle lines that bear on a question. Return evidence, never an answer for the person.

**Done when:** a fresh reader returns checked, linked quotations newest first with dates and same-question marks, or `[]`.

## 1. Start a fresh reader

1. **Caller: pass only the question and issue key.** Start a new subagent with this skill, not your preferred option or argument.
   Wait for its result with `wait`.
   If the harness has no subagents, start a fresh headless session with those same two inputs.
2. **Reader: keep the task read-only.** Read `skill://using-dispatch` before using Dispatch.
   Do not open an ask, choose an option, write a decision, approve anything or act for the person.

## 2. Read the evidence

1. **Find the person and scope.** Run `dispatch read --issue <KEY>`.
   Read its spec and plan, answered asks and relevant comments, its parent chain and relevant children in its tree.
   Find whom the question waits on: its asked-of person, else issue assignee, else project default assignee.
   Read `dispatch whoami` and compare that person with the caller's owner.
2. **Read both principle files.** Find the named repository and checkout root.
   Read the root `ARCHITECTURE.md` and the component's own `ARCHITECTURE.md`, located from the repository paths the issue and its documents name.
   Read the revision and its date with the repository's version control: `jj log -r @ --no-graph -T 'commit_id ++ " " ++ committer.timestamp()'` for jj, or `git show -s --format='%H %cI' HEAD` for Git.
   Link the file relative to the checkout root with its line; give that revision in `context`, not a read-tool snapshot tag.
   If the file differs from that revision, identify a working-copy source and read its modification date; do not claim the commit holds its words.
   Record an absent file as absent in the read log; do not invent principles or substitute an agent guide.
3. **Read the person's history newest first; complete the project answer ledger before listing.** If `whoami` acts for that person, read both `/api/v1/me/answers` and `/api/v1/me/reviews` with `dispatch api --path`.
   Read `skill://dispatch-decision-support/references/history-reads.md` now and follow its complete-ledger procedure.
   Read the same project first, then the same issue tree, then all projects for similar items. Match the complete project ledger locally, not only search hits.
   Page with `limit` and `offset`; an empty page, unavailable route or failed query does not prove no earlier answer exists.
   When acting for someone else, search their answered asks, reviews and comments instead of using your own `/me` history as theirs; broaden from the project and tree to other projects.
4. **Search and open the records.** Run `dispatch search --project <PROJECT> --query '<two or three words>'`, then an alternative wording.
   Open relevant hits and their parents, including the issue's own answers and full reply threads.
   Search has no tree flag: check each hit's issue and parent chain against the tree.
   Verify who gave each answer; a search excerpt is not the original record.
5. **Keep provenance and dates.** Read the provenance rules in `skill://dispatch-decision-support/references/history-reads.md` for every source.

## 3. Return the list

1. **Find evidence that bears on the question.** Include an earlier answer, review or principle whose words address a fact, constraint or part of the choice, even when they do not answer the whole question.
   In `context`, say what it addresses and its limits. A shared keyword or topic alone is not enough.
   Quote the person's selected labels or own words, or the actual principle line. Do not add an agent's recommendation or supply names, numbers or identities from the question as if the person said them.
2. **Use the shared repeat definition.** Read `skill://dispatch-decision-support/references/repeated-questions.md` before setting `same_question`.
   Apply that definition to the source's actual words and scope. State changed facts and any parts it left open in `context`.
   For each item, identify the choice now asked, the choice the earlier words decided, and the scope connecting them. Mark true only for that shared choice or a named part, not merely a relevant fact or shared objective.
   A new implementation, changed facts or a superseding answer does not erase an earlier decision. Do not add unstated limits. A nearby choice or undecided suggestion is not that decision; preserve a conditional decision's stated conditions in `context`.
   Check approvals against the actual choice stated in their question and approved version; do not treat a bare approval as agreement with unstated details.
   Before each true mark, apply the marking comparison in `references/history-reads.md`.
3. **Return only a JSON list, newest first.** Use `dispatch://` for Dispatch links. Each item has exactly the fields below; each `quotes` member is an exact quotation from that source. Keep separate quotations separate, including a selected label and conflicting prose.
   An answer's `context` identifies the choice its words covered and their limits; identify direct, token or principle provenance and any conflict, condition or explicit replacement.
   For principles, use `same_question: false`; a principle is not a previous answer to an ask.
   Return `[]` when the reads yield no verified item that bears on the question. This means none was returned, not proof none exists.
   Do not add an answer, recommendation, option to choose, preface or Markdown fence. Quoting a historical selected label does not recommend it now.

```json
[
  {
    "kind": "answer",
    "link": "<dispatch:// ask, review or comment link, or checkout-relative file#Lline>",
    "date": "<full RFC 3339 source timestamp, including seconds and Z or numeric offset>",
    "quotes": ["<exact selected label or words that bear on the question>"],
    "same_question": true,
    "context": "<earlier question, object and limits; provenance; file revision if a principle>"
  }
]
```

Use `kind` values `answer`, `review` or `principle`.

4. **Validate the final list before returning it.** Verify quotations and scope first. With command execution, set `SKILL_DIR` to the directory containing this loaded SKILL.md and pipe the JSON to `python3 "$SKILL_DIR/scripts/validate_list.py"`.
   Without command execution, check every date for a full RFC 3339 timestamp with seconds and timezone, then compare every adjacent pair as instants, newest first. Date-only values and relevance-ordered lists are invalid. Reformat dates without changing their instant or precision; never invent midnight.
   Fix errors and repeat validation after any edit. Return only the checked list; the check cannot verify quotations or scope.

## 4. Use the findings

1. **Validate the list.** In this skill's directory, pipe it to `python3 scripts/validate_list.py`.
   If invalid, ask the finder once for a new list. Use it only if it passes validation.
2. **Use settled answers.** If an earlier answer still settles the question, follow it and skip the ask.
3. **Ask only if needed.** Follow `skill://using-dispatch`. Leave the list, its quotations and principle lines out of the ask.
   For a repeat, link that one earlier answer and say what changed, if anything.
4. **Read a refusal of the ask.** `dispatch ask` compares the question with earlier answers itself, and can find one that this list lacks. Follow `skill://asking-well/references/sending.md#a-refused-ask`.
5. **No authority.** It chooses no option, approves no version, grants no access and marks nothing Done.
   Owner proxies use their own judging procedure, not the finder's judgment.
