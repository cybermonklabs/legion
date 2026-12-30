-- PUBLIC gets EXECUTE back. Run it only after the down file of each later migration that makes one of these functions
-- run as its owner: any role that has a table could then run code with the owner's rights through it.
grant execute on function public.backlink_mark_comments() to public;
grant execute on function public.comment_block_state_owner() to public;
grant execute on function public.delete_message_of_comment() to public;
grant execute on function public.name_question_comment_of_message() to public;
grant execute on function public.search_items_comment_owner() to public;
grant execute on function public.search_items_no_message() to public;
grant execute on function public.user_agent_comment_thread_dismissed_clear() to public;
grant execute on function public.write_comment_attempt_of_message() to public;
grant execute on function public.write_comment_dismissal_of_message() to public;
grant execute on function public.write_comment_history_of_message() to public;
grant execute on function public.write_comment_of_message() to public;
grant execute on function public.write_comment_person_of_message() to public;
grant execute on function public.write_comment_send_key_of_message() to public;
grant execute on function public.write_comment_source_of_message() to public;
grant execute on function public.write_message_attempt_of_comment() to public;
