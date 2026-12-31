-- 20261229080241_queue_trigger_owners.up.sql - the triggers that queue texts to be read again run as their owner.
--
-- They write rows that belong to the server: queues that its workers empty. With the rights of the login whose write
-- fires them, that login needs a right on each of these tables. As their owner's, they write the same rows for every
-- writer, so the tables can be closed to requests. No body changes and none reads a table that has a
-- project's content. Each has a fixed search_path and is closed to PUBLIC, so only its trigger calls it.
--
-- The file changes functions alone and locks no table. A server of the release before writes as the owner, so its
-- writes store the same rows as before.

-- refs_forms_owed: the texts whose references are read again by the current rules.
-- When a comment, an ask or a message is written:
alter function public.refs_forms_owe() security definer;
alter function public.refs_forms_owe() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_forms_owe() from public;
-- When a document gets a new version:
alter function public.refs_forms_owe_version() security definer;
alter function public.refs_forms_owe_version() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_forms_owe_version() from public;
-- When stored references are deleted:
alter function public.refs_forms_owe_deleted() security definer;
alter function public.refs_forms_owe_deleted() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_forms_owe_deleted() from public;

-- refs_grammar_owed: the texts whose block references are read again, and the documents that give them their scope.
-- When a comment, an ask or a message is written:
alter function public.refs_grammar_owe() security definer;
alter function public.refs_grammar_owe() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_grammar_owe() from public;
-- When a document gets a new version:
alter function public.refs_grammar_owe_version() security definer;
alter function public.refs_grammar_owe_version() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_grammar_owe_version() from public;
-- When an ask moves to another block or document:
alter function public.refs_grammar_owe_ask_scope() security definer;
alter function public.refs_grammar_owe_ask_scope() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_grammar_owe_ask_scope() from public;

-- refs_decisions_forms_owed: the texts that link to a decisions document.
-- When a document's block gets such a link:
alter function public.refs_decisions_forms_owe_inserted_block_refs() security definer;
alter function public.refs_decisions_forms_owe_inserted_block_refs() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_decisions_forms_owe_inserted_block_refs() from public;
-- When a comment's block gets one:
alter function public.refs_decisions_forms_owe_inserted_comment_block_refs() security definer;
alter function public.refs_decisions_forms_owe_inserted_comment_block_refs() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_decisions_forms_owe_inserted_comment_block_refs() from public;
-- When an ask's block gets one:
alter function public.refs_decisions_forms_owe_inserted_ask_block_refs() security definer;
alter function public.refs_decisions_forms_owe_inserted_ask_block_refs() set search_path = pg_catalog, public, pg_temp;
revoke execute on function public.refs_decisions_forms_owe_inserted_ask_block_refs() from public;
