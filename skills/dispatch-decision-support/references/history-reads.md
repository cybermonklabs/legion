# History read commands

| Read | Parameters |
| --- | --- |
| Answers or reviews in a project | `dispatch api --path '/api/v2/me/answers?project=<PROJECT>&to=<CUT>&limit=50&offset=0'`; replace `answers` with `reviews` for reviews |
| Same issue tree | Replace `project=<PROJECT>` with `root=<ROOT-KEY>` |
| All projects | Omit `project` and `root` |
| Direct or token answers | Add `through_token=false`, `through_token=true`, or `token_name=<token-name>`; keep the provenance when using any of them |
| Time window | Use `to=<RFC3339>` as the fixed cut; add `from=<RFC3339>` only for supplementary reads. `from` is inclusive and `to` is exclusive |

## Complete the ledger before listing

Use the complete-ledger steps when `whoami` acts for the person. Otherwise follow SKILL.md's other-person search branch, never substitute your own `/me` history, and log that their complete ledger was unavailable.

1. **Fix one upper time bound.** For a historical question, use its supplied cut; without one, use the instant of first creation, which `to` leaves out. Otherwise read the clock at the start, for example with `date -u +%Y-%m-%dT%H:%M:%SZ`. Use that full RFC 3339 instant as `<CUT>` on every page.
2. **Read the entire project answer ledger, newest first.** Start at offset 0 with the project and `to` filters, no `from` or token filter. Responses have `items`, `total` and `offset`. Advance by `len(items)` until `total` is covered. Read every tool continuation of every page. Check offsets, total and unique answer/reply identities; log coverage. A failed read, absent pagination metadata, early empty page or changing total leaves coverage incomplete, not negative.
3. **Match locally across all rows.** Compare each earlier question and answer with the present choice and its parts, including different wording and implementations. Retain candidate links, dates, selected labels, written words and provenance. Do not use search terms to remove ledger rows before comparing them.
4. **Read the issue tree.** Page its answer ledger with `root=<ROOT-KEY>` and the same cut to the end. Read the issue's spec, plan, answered asks, relevant comments, parent chain and relevant children. Open each candidate's original question, options and full reply thread before deciding its scope; a ledger row or search excerpt can omit a qualification.
5. **Add the other sources.** Page the project's and tree's reviews to the end with the same cut and coverage checks. Then use searches and all-project history for similar items. Search supplements the complete project ledger; neither a successful search nor enough candidates replaces that read. For historical questions, use only dated search and historical original records, never today's search as evidence.
6. **Account for candidates before returning.** Include every verified candidate that bears on the question, whether marked same-question or not. Exclude a candidate only when its original record is unavailable, unverified, lacks a verified full timestamp or does not bear on the choice. Try the native record for a full timestamp before excluding a date-only excerpt. Record incomplete coverage and read failures in the tool log, not extra JSON fields.

## Provenance and historical cuts

- **Use the answer's actor.** Use `answer.act` (or `actor.act` for a review), not the question's author or a mention of a token.
- **Distinguish direct and token answers.** An answer is direct when its row has no `through_token` and no `answer.act`; a review is direct when it has no `actor.act`. A reply's row names no token: `through_token=true` lists the replies made through one. Identify an acting token in `context`, not as a new direct statement by the person.
- **Keep conflicting words.** Keep selected option labels and written words as recorded. If they point to different choices, show both and note the conflict; do not pick one for the person.
- **Keep conflicting answers.** List conflicting earlier answers rather than choosing by recency. If the person's own words name an earlier answer and say the later one replaces it, note that explicit replacement without deleting the earlier evidence.
- **Respect historical cuts.** For a historical question, every source must precede its first creation, not its answer or a later edit. Use the supplied dated packet or historical reads, not today's documents or search results.
- **Read dates and keep the read log.** Read dates from records or version control; log read locations, filters, coverage and failures. Leave out undated or unverified material.
- **Check the list by hand without command execution.** Check every date for a full RFC 3339 timestamp with seconds and timezone, then compare every adjacent pair as instants, newest first. Date-only values and relevance-ordered lists are invalid. Reformat dates without changing their instant or precision; never invent midnight.

## Compare choices before marking

1. **Locate the open choice, not every topic in the question.** Read what the person is now asked to decide and the offered choices. Separate background facts, goals, constraints and mechanisms from the choice now submitted for decision. Do not exclude an explicitly re-asked part merely because it is reported as already settled. A sentence explaining why an ask exists is not itself a choice being asked again.
2. **Write the comparison in `context` before setting true.** Include a short quotation identifying the current open choice or sub-choice, the person's earlier deciding words, and how their own scope covers it. Compare the choices, not merely words they share. Saying that evidence is relevant, supplies a requirement or overlaps a design is not that comparison.
3. **Keep neighbouring decisions as related evidence.** A requirement to build something does not by itself decide whether a particular build is ready. A review requirement does not decide who may post an approval. A credential route does not grant a particular use of it. Do not invent an open sub-choice from such background to justify a true mark.
4. **Respect the source's object and version scope.** When the earlier question and answer bind a verdict to a particular draft, build, head, release, permission or other object, do not silently extend that verdict to another. Do not invent those limits either: a general direction can cover new objects and different implementations. Changed facts or a later version alone do not erase an earlier answer.
5. **Use the person's decision, not an agent's added scope.** A request for evidence, deferral or undecided suggestion decides no choice. An agent's account of what an approval implies is not the person's answer. For an approval, use the actual question and approved text to establish the choice covered; do not carry an unverified interpretation through linked plans as if the person stated it.
6. **Preserve genuine partial repeats.** If an earlier answer decided a part of the choice now asked, mark true for that named part and leave the rest open. Do not turn that into approval of the whole proposal or a new act. Keep stated conditions, conflicts and supersession in `context`; none disqualifies an earlier decision.
7. **Leave an unestablished comparison unmarked.** If the verified material does not establish that the earlier decision covers the current choice, keep bearing evidence in the list with false and explain the scope gap. Do not omit relevant evidence to make the marks look more precise. This check applies the shared repeat definition; it neither replaces it nor chooses the person's answer.
