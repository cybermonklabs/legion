-- The check-in of a comment's report is a check-in: its row goes with the check-in's row.
--
-- The foreign key is added `not valid`, so it reads no stored row, and no stored row names a
-- check-in. It takes SHARE ROW EXCLUSIVE on comments and on check_ins until commit: the writes of
-- both wait, and their reads do not. A report holds its check-in's row while it writes comments, so
-- the file takes both at once or neither, and the runner tries it again.
set local lock_timeout = '500ms';
lock table "public"."comments", "public"."check_ins" in share row exclusive mode nowait;

alter table public.comments
  add constraint comments_check_in_id_fkey foreign key (check_in_id)
    references public.check_ins (id) on delete cascade not valid;
