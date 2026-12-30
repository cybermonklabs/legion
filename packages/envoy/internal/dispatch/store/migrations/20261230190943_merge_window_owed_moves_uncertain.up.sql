-- An owed base move is a branch move from a push event that the window could not record. Most of
-- them name a known move: the push said it was forced, or it created or deleted the branch. The
-- repair pass then drops the branch's file lists as a confirmed rewrite, which the regular file step
-- reads again. Only a move whose push named no force flag is uncertain, and only uncertain lists
-- wait for the catch-up allowance (merge_window_file_bootstrap_budget).
--
-- A row from a build before this one, which writes no value, stays uncertain, as that build would
-- have marked it. A plain add with a constant default is a catalog change that rewrites no row.
alter table merge_window_base_moves_owed add column uncertain boolean not null default true;

-- The read role reads it with the move's other columns.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (uncertain) on public.merge_window_base_moves_owed to dispatch_reader;
  end if;
end
$$;
