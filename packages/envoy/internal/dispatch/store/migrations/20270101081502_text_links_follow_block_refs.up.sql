-- 20270101081502_text_links_follow_block_refs.up.sql — text_links follows each write of block_refs.
--
-- At the commit, text_links_follow makes the rows of each text right whose links in block_refs changed.
-- text_links_changed forgets before each statement which texts were followed, so a write after the
-- first follow of a transaction counts again. Both fire in a session with
-- session_replication_role = replica too, such as a restore.
--
-- Each names the columns that a row of text_links is made from, so a write of the keys alone fires
-- neither.
--
-- The triggers change no answer, and the release before writes block_refs under them as before, so a
-- rollback is an image rollback.
set local lock_timeout = '500ms';

create trigger text_links_changed
  before insert or delete or update of
    artifact_id, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, node_kind,
    node_address
  on public.block_refs for each statement execute function public.text_links_changed();
create constraint trigger text_links_follow
  after insert or delete or update of
    artifact_id, block_id, kind, to_kind, to_id, created_at, created_version, source_seq, node_kind,
    node_address
  on public.block_refs deferrable initially deferred for each row execute function public.text_links_follow_row();
alter table public.block_refs
  enable always trigger text_links_changed,
  enable always trigger text_links_follow;
