-- 20270102062300_agreements_old_places_cut.up.sql: nothing keeps the old places of an agreement in step with agreements any more.
--
-- legion-envoy-v102.7.0 and the releases after it read and write agreements alone. For the release before it, triggers kept
-- the row of decision_keeps, its links and its values as agreements has them, and a view showed the answers under the name
-- answer_agreements. This file takes those triggers, their functions and the view away. 20270102062301_drop_decision_keeps then
-- drops the table, and 20270102062302_graph_tuples_old_agreements deletes the links and the values.
--
-- It stops where the two do not say the same, because a row of decision_keeps that no agreement explains would be lost. The
-- row of a decision is its newest agreement with the words of that row.
--
-- It takes its locks at once and waits for none. A transaction that has written an agreement holds its table until the
-- triggers have run, so none of them is left without its row.
set local lock_timeout = '1s';
lock table agreements, decision_keeps, answer_agreements in access exclusive mode nowait;

do $$ declare apart bigint; begin
  select count(*) into apart
  from (select artifact_id, block_id from decision_keeps union select artifact_id, block_id from agreements where artifact_id is not null) thing
  left join decision_keeps k on k.artifact_id = thing.artifact_id and k.block_id = thing.block_id
  left join lateral (
    select g.text_sha256, g.changed_version, g.login, g.agreed_at from agreements g
    where g.artifact_id = thing.artifact_id and g.block_id = thing.block_id
    order by (g.text_sha256 is not distinct from k.text_sha256) desc, g.agreed_at desc, g.id desc limit 1) newest on true
  where (k.text_sha256, k.changed_version, k.kept_by, k.kept_at) is distinct from (newest.text_sha256, newest.changed_version, newest.login, newest.agreed_at);
  if apart > 0 then
    raise 'decision_keeps and agreements differ for % decisions. Find out what wrote them apart, and do not run this again before both say the same', apart;
  end if;
end $$;

drop trigger agreements_state_old_decision_written on agreements;
drop trigger agreements_state_old_decision_removed on agreements;
drop trigger decision_keeps_make_agreement on decision_keeps;
drop trigger zz_row_security_stamp on decision_keeps;
drop trigger if exists zz_row_security_stamp_unfilled on decision_keeps;
-- squawk-ignore ban-drop-view
drop view answer_agreements;

-- The triggers above were the only callers of these four.
-- squawk-ignore ban-drop-function
drop function agreements_state_old_decision();
-- squawk-ignore ban-drop-function
drop function decision_keeps_make_agreement();
-- squawk-ignore ban-drop-function
drop function agreement_actor(agreements);
-- squawk-ignore ban-drop-function
drop function decision_keeps_row_security_stamp();

-- A server ends the row of a table that it knows, and no other. An operator who begins the key fill again after a restore opens
-- every row, and it would never end while these two are there.
delete from key_fills where table_name in ('answer_agreements', 'decision_keeps');
