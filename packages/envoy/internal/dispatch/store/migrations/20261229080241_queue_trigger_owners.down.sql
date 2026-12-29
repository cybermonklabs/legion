-- Run by hand. A login that has no right on the tables that these functions write can then no longer make the writes
-- that fire them.
alter function public.refs_forms_owe() security invoker;
alter function public.refs_forms_owe() reset search_path;
grant execute on function public.refs_forms_owe() to public;
alter function public.refs_forms_owe_version() security invoker;
alter function public.refs_forms_owe_version() reset search_path;
grant execute on function public.refs_forms_owe_version() to public;
alter function public.refs_forms_owe_deleted() security invoker;
alter function public.refs_forms_owe_deleted() reset search_path;
grant execute on function public.refs_forms_owe_deleted() to public;
alter function public.refs_grammar_owe() security invoker;
alter function public.refs_grammar_owe() reset search_path;
grant execute on function public.refs_grammar_owe() to public;
alter function public.refs_grammar_owe_version() security invoker;
alter function public.refs_grammar_owe_version() reset search_path;
grant execute on function public.refs_grammar_owe_version() to public;
alter function public.refs_grammar_owe_ask_scope() security invoker;
alter function public.refs_grammar_owe_ask_scope() reset search_path;
grant execute on function public.refs_grammar_owe_ask_scope() to public;
alter function public.refs_decisions_forms_owe_inserted_block_refs() security invoker;
alter function public.refs_decisions_forms_owe_inserted_block_refs() reset search_path;
grant execute on function public.refs_decisions_forms_owe_inserted_block_refs() to public;
alter function public.refs_decisions_forms_owe_inserted_comment_block_refs() security invoker;
alter function public.refs_decisions_forms_owe_inserted_comment_block_refs() reset search_path;
grant execute on function public.refs_decisions_forms_owe_inserted_comment_block_refs() to public;
alter function public.refs_decisions_forms_owe_inserted_ask_block_refs() security invoker;
alter function public.refs_decisions_forms_owe_inserted_ask_block_refs() reset search_path;
grant execute on function public.refs_decisions_forms_owe_inserted_ask_block_refs() to public;
