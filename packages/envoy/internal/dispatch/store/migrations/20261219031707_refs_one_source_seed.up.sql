-- 20261219031707_refs_one_source_seed.up.sql
-- Owes an index by the rule that gives each mention one source (20261219031705) to every text
-- already stored whose edges that rule can change. No build that stored them read it, so each
-- keeps the edges of the rule before until this release indexes it again, with no command run:
--   - every ask a document block holds (block_id): the release before indexed its question and
--     its options as the ask's own edges beside the document's, and this release indexes only its
--     answer (refs.AskIndexedText);
--   - every document whose latest version holds `:::` and a `selected=` or an `answer=`: an ask
--     block's opener written while a build kept an answered ask's words in it, whose mentions this
--     release does not read (refs.DocumentIndexed). These are the two tests that reader makes
--     before it scans any block, so the rows the seed reads hold every opener it drops a mention
--     of;
--   - every comment, ask, issue message and document whose text holds a code marker: a backtick
--     (a code span, or a backtick fence), `~~~` (a tilde fence), four spaces in a row or a tab
--     (indented code, whose four columns stand after the markers of the quote or the list item
--     holding them, and a tab reaches the next four-column stop). This release indexes no key and
--     no `#id` written bare in code (text.Indexed), and the release before indexed each. An ask's
--     options and answer are read as the JSON text of their columns, where a tab is written `\t`.
-- Each test is a superset of the texts whose edges move: the drain indexes a text again by the
-- rule this release reads, and a text whose edges that rule does not change is written as it was.
-- A document is read at its latest markdown version, the version the drain indexes
-- (docs.Service.latestDocumentVersion), so the markdown of the versions before it is not read.
--
-- It writes refs_one_source_seed_owed, the bootstrap queue, and no other table: the live queue,
-- refs_one_source_owed, is the one 20261219031706's relay writes for the release before, and the
-- two share no key. The seed is one statement that inserts a row for every text it owes and holds
-- them uncommitted until it commits, so a seed into the live queue would make every writer of the
-- release before wait for it, each one whose settle the relay copies there, and a writer that
-- relayed two sources in the reverse of the seed's order would deadlock with it (40P01), which the
-- migration runner does not retry (20261126040600's reason). Nothing but this statement inserts
-- into the bootstrap queue, so it waits for no writer and no writer waits for it. A write that
-- lands while it runs is owed by the relay, in the live queue, and a source in both is indexed
-- once: a complete index clears its row of each (refs.settleRelayedFormsStatement).
-- It runs after the relay, so no write is between a seed that has read it and a relay that has
-- not begun, and in a migration of its own: it holds no lock beyond ACCESS SHARE on comments, asks,
-- messages and artifact_versions, which it reads, and ROW EXCLUSIVE on the table it writes, and
-- the relay's migration, which takes refs_forms_owed's trigger lock, commits before it begins, so
-- no writer of refs_forms_owed waits for this statement.
-- The queue holds rows only from this statement, so a drain that finds it empty is finished and
-- stops reading it (docs.formsDrain).
-- kept for one release: one-source-ref-repair
insert into refs_one_source_seed_owed (kind, id)
select 'ask', k.id from asks k
where k.block_id is not null
   or k.question ~ '[`\t]|~~~| {4}'
   or (coalesce(k.options::text, '') || coalesce(k.answer::text, '')) ~ '[`\t]|~~~| {4}|\\t'
union all
select 'comment', c.id from comments c
where c.body ~ '[`\t]|~~~| {4}'
union all
select 'message', m.id from messages m
where m.issue_key is not null and m.body ~ '[`\t]|~~~| {4}'
union all
select 'artifact', v.artifact_id
from (
  select artifact_id, max(number) as number from artifact_versions
  where markdown is not null
  group by artifact_id
) latest
join artifact_versions v on v.artifact_id = latest.artifact_id and v.number = latest.number
where v.markdown ~ '[`\t]|~~~| {4}'
   or (strpos(v.markdown, ':::') > 0 and (strpos(v.markdown, 'selected=') > 0 or strpos(v.markdown, 'answer=') > 0))
on conflict (kind, id) do nothing;
