-- 20261230194436_merge_window_owed_moves_uncertain.up.sql
--
-- Whether the push event that owes a branch move, parked because the window could not record it,
-- was a move the window cannot judge: one whose event names no force flag and that neither creates
-- nor deletes the branch. The repair pass marks the move as that push would have, so a parked force
-- push drops the branch's file lists as a confirmed rewrite, which the regular file step reads
-- again. When parked moves of one branch merge, a confirmed one wins: the repair pass then reads
-- every list of the branch through the regular file step, as a force push applied at once does.
--
-- Additive: a constant default is a catalog change that rewrites no row. The release before inserts
-- no value, so its rows stay uncertain, as that release marks them; it also marks every owed move
-- it repairs as uncertain, so during a roll an older replica can still send a parked force push's
-- lists to the catch-up allowance. Rollback is the image alone. The catalog change holds
-- merge_window_base_moves_owed ACCESS EXCLUSIVE for its catalog write, and its wait for that lock
-- stops at 3 s, so the table's reads and writes queue behind it no longer than that.

set local lock_timeout = '3s';
alter table merge_window_base_moves_owed add column uncertain boolean not null default true;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (uncertain) on merge_window_base_moves_owed to dispatch_reader;
  end if;
end
$$;
