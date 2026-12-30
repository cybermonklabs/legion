-- 20261230090000_moved_post_trigger_functions_closed.up.sql: PUBLIC can bind no trigger function of comments and of moved messages.
--
-- PostgreSQL asks for EXECUTE on a trigger's function when the trigger is made, not when it fires. A role that may
-- execute one of these functions can bind it to a table of its own, whose column types bring that role's casts, and
-- those then run with the rights of the function. 20261229060000_trigger_functions_closed took PUBLIC execution from
-- the trigger functions there were when it was written; these came in the release beside it.
--
-- Only the rights of functions change. That locks no table, and an image rollback needs nothing.

revoke execute on function public.backlink_mark_comments() from public;
revoke execute on function public.comment_block_state_owner() from public;
revoke execute on function public.delete_message_of_comment() from public;
revoke execute on function public.name_question_comment_of_message() from public;
revoke execute on function public.search_items_comment_owner() from public;
revoke execute on function public.search_items_no_message() from public;
revoke execute on function public.user_agent_comment_thread_dismissed_clear() from public;
revoke execute on function public.write_comment_attempt_of_message() from public;
revoke execute on function public.write_comment_dismissal_of_message() from public;
revoke execute on function public.write_comment_history_of_message() from public;
revoke execute on function public.write_comment_of_message() from public;
revoke execute on function public.write_comment_person_of_message() from public;
revoke execute on function public.write_comment_send_key_of_message() from public;
revoke execute on function public.write_comment_source_of_message() from public;
revoke execute on function public.write_message_attempt_of_comment() from public;
