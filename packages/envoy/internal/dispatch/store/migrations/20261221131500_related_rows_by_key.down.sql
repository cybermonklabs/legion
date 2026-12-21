-- 20261221131500_related_rows_by_key.down.sql
--
-- Drops the related-item check's reads by key. Only the release that ships with them calls them, so
-- roll the image back past that release first.
drop function if exists public.related_issues_by_key(text[]);
drop function if exists public.related_messages_by_id(uuid[]);
drop function if exists public.related_asks_by_id(uuid[]);
drop function if exists public.related_comments_by_id(uuid[]);
