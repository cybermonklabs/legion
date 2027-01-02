-- Drops what 20270102085126_comments_check_in_report_check_in.up.sql adds.
set local lock_timeout = '500ms';
lock table "public"."comments", "public"."check_ins" in share row exclusive mode nowait;

-- squawk-ignore ban-drop-constraint
alter table public.comments drop constraint if exists comments_check_in_id_fkey;
