-- Stored ask counts stay private; request reads receive only usable adjusted counts.

alter function public.backlink_mark_links(text[], text[]) security definer;
alter function public.backlink_mark_links(text[], text[]) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_links(text[], text[]) from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_pending(text, text[]) security definer;
alter function public.backlink_mark_pending(text, text[]) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_pending(text, text[]) from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_truncate() security definer;
alter function public.backlink_mark_truncate() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_truncate() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_artifacts() security definer;
alter function public.backlink_mark_artifacts() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_artifacts() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_ask_block_refs() security definer;
alter function public.backlink_mark_ask_block_refs() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_ask_block_refs() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_ask_blocks() security definer;
alter function public.backlink_mark_ask_blocks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_ask_blocks() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_block_refs() security definer;
alter function public.backlink_mark_block_refs() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_block_refs() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_comment_block_refs() security definer;
alter function public.backlink_mark_comment_block_refs() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_comment_block_refs() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_comment_blocks() security definer;
alter function public.backlink_mark_comment_blocks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_comment_blocks() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_document_blocks() security definer;
alter function public.backlink_mark_document_blocks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_document_blocks() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_graph_nodes() security definer;
alter function public.backlink_mark_graph_nodes() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_graph_nodes() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_graph_tuples() security definer;
alter function public.backlink_mark_graph_tuples() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_graph_tuples() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_message_block_refs() security definer;
alter function public.backlink_mark_message_block_refs() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_message_block_refs() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_message_blocks() security definer;
alter function public.backlink_mark_message_blocks() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_message_blocks() from public, dispatch_app, dispatch_row_limited;
alter function public.backlink_mark_refs() security definer;
alter function public.backlink_mark_refs() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.backlink_mark_refs() from public, dispatch_app, dispatch_row_limited;

create or replace function public.dispatch_kept_count_source_changed() returns trigger
language plpgsql security definer
set search_path = pg_catalog, public, pg_temp
as $source$
begin
  if tg_table_name in ('refs', 'graph_tuples', 'block_refs', 'ask_block_refs', 'comment_block_refs', 'message_block_refs') then
    if tg_op <> 'INSERT' and old.to_kind in ('ask', 'ask_block') and old.kind not in ('part_of', 'replies_to', 'in_document') then
      perform public.backlink_mark_links(array[old.to_kind], array[old.to_id]);
    end if;
    if tg_op <> 'DELETE' and new.to_kind in ('ask', 'ask_block') and new.kind not in ('part_of', 'replies_to', 'in_document') then
      perform public.backlink_mark_links(array[new.to_kind], array[new.to_id]);
    end if;
  elsif tg_table_name = 'asks' then
    if tg_op <> 'INSERT' then
      perform public.backlink_mark_pending('graph_node', array['ask:' || old.id::text]);
    end if;
    if tg_op <> 'DELETE' then
      perform public.backlink_mark_pending('graph_node', array['ask:' || new.id::text]);
    end if;
  elsif tg_table_name = 'comments' then
    if tg_op <> 'INSERT' then
      perform public.backlink_mark_pending('graph_node', array['comment:' || old.id::text]);
    end if;
    if tg_op <> 'DELETE' then
      perform public.backlink_mark_pending('graph_node', array['comment:' || new.id::text]);
    end if;
  elsif tg_table_name = 'messages' then
    if tg_op <> 'INSERT' then
      perform public.backlink_mark_pending('graph_node', array['message:' || old.id::text]);
    end if;
    if tg_op <> 'DELETE' then
      perform public.backlink_mark_pending('graph_node', array['message:' || new.id::text]);
    end if;
  elsif tg_table_name in ('ask_blocks', 'comment_blocks', 'message_blocks') then
    perform public.backlink_mark_pending('graph_node', array[
      case tg_table_name when 'ask_blocks' then 'ask_block' when 'comment_blocks' then 'comment_block' else 'message_block' end || ':' || old.node_id,
      case tg_table_name when 'ask_blocks' then 'ask_block' when 'comment_blocks' then 'comment_block' else 'message_block' end || ':' || new.node_id
    ]);
    if tg_table_name = 'ask_blocks' then
      perform public.backlink_mark_links(array['ask_block', 'ask_block'], array[old.node_id, new.node_id]);
    end if;
  elsif tg_table_name = 'graph_nodes' then
    if tg_op <> 'INSERT' then
      perform public.backlink_mark_pending('graph_node', array[old.kind || ':' || old.id]);
      if old.kind in ('ask', 'ask_block') then
        perform public.backlink_mark_links(array[old.kind], array[old.id]);
      end if;
    end if;
    if tg_op <> 'DELETE' then
      perform public.backlink_mark_pending('graph_node', array[new.kind || ':' || new.id]);
      if new.kind in ('ask', 'ask_block') then
        perform public.backlink_mark_links(array[new.kind], array[new.id]);
      end if;
    end if;
  end if;
  return null;
end
$source$;
revoke all on function public.dispatch_kept_count_source_changed() from public, dispatch_app, dispatch_row_limited;
create trigger dispatch_kept_source_asks_update after update on public.asks
  for each row when (old.reader_person is distinct from new.reader_person) execute function public.dispatch_kept_count_source_changed();
alter table public.asks enable always trigger dispatch_kept_source_asks_update;
create trigger dispatch_kept_source_asks_delete after delete on public.asks
  for each row execute function public.dispatch_kept_count_source_changed();
alter table public.asks enable always trigger dispatch_kept_source_asks_delete;
create trigger dispatch_kept_source_comments_update after update on public.comments
  for each row when (old.reader_person is distinct from new.reader_person or old.copied_owner_required is distinct from new.copied_owner_required) execute function public.dispatch_kept_count_source_changed();
alter table public.comments enable always trigger dispatch_kept_source_comments_update;
create trigger dispatch_kept_source_comments_delete after delete on public.comments
  for each row execute function public.dispatch_kept_count_source_changed();
alter table public.comments enable always trigger dispatch_kept_source_comments_delete;
create trigger dispatch_kept_source_messages_update after update on public.messages
  for each row when (old.copied_owner_required is distinct from new.copied_owner_required) execute function public.dispatch_kept_count_source_changed();
alter table public.messages enable always trigger dispatch_kept_source_messages_update;
create trigger dispatch_kept_source_messages_delete after delete on public.messages
  for each row execute function public.dispatch_kept_count_source_changed();
alter table public.messages enable always trigger dispatch_kept_source_messages_delete;
create trigger dispatch_kept_source_ask_blocks_update after update on public.ask_blocks
  for each row when (old.reader_person is distinct from new.reader_person) execute function public.dispatch_kept_count_source_changed();
alter table public.ask_blocks enable always trigger dispatch_kept_source_ask_blocks_update;
create trigger dispatch_kept_source_comment_blocks_update after update on public.comment_blocks
  for each row when (old.reader_person is distinct from new.reader_person or old.copied_owner_required is distinct from new.copied_owner_required) execute function public.dispatch_kept_count_source_changed();
alter table public.comment_blocks enable always trigger dispatch_kept_source_comment_blocks_update;
create trigger dispatch_kept_source_message_blocks_update after update on public.message_blocks
  for each row when (old.copied_owner_required is distinct from new.copied_owner_required) execute function public.dispatch_kept_count_source_changed();
alter table public.message_blocks enable always trigger dispatch_kept_source_message_blocks_update;
create trigger dispatch_kept_source_graph_nodes_insert after insert on public.graph_nodes
  for each row when ((new.kind in ('artifact', 'ask', 'ask_block', 'block', 'comment', 'comment_block', 'interaction', 'message', 'message_block') and (new.reader_person is not null or coalesce(new.copied_owner_required, false) or coalesce(cardinality(new.target_project_keys), 0) > 0 or (new.kind in ('ask', 'ask_block') and new.visibility = 'author')))) execute function public.dispatch_kept_count_source_changed();
alter table public.graph_nodes enable always trigger dispatch_kept_source_graph_nodes_insert;
create trigger dispatch_kept_source_graph_nodes_update after update on public.graph_nodes
  for each row when ((old.kind in ('artifact', 'ask', 'ask_block', 'block', 'comment', 'comment_block', 'interaction', 'message', 'message_block') or new.kind in ('artifact', 'ask', 'ask_block', 'block', 'comment', 'comment_block', 'interaction', 'message', 'message_block')) and (old.reader_person is distinct from new.reader_person or coalesce(old.copied_owner_required, false) is distinct from coalesce(new.copied_owner_required, false) or coalesce(old.target_project_keys, '{}') is distinct from coalesce(new.target_project_keys, '{}') or ((old.kind is distinct from new.kind or old.id is distinct from new.id) and ((old.kind in ('artifact', 'ask', 'ask_block', 'block', 'comment', 'comment_block', 'interaction', 'message', 'message_block') and (old.reader_person is not null or coalesce(old.copied_owner_required, false) or coalesce(cardinality(old.target_project_keys), 0) > 0 or (old.kind in ('ask', 'ask_block') and old.visibility = 'author'))) or (new.kind in ('artifact', 'ask', 'ask_block', 'block', 'comment', 'comment_block', 'interaction', 'message', 'message_block') and (new.reader_person is not null or coalesce(new.copied_owner_required, false) or coalesce(cardinality(new.target_project_keys), 0) > 0 or (new.kind in ('ask', 'ask_block') and new.visibility = 'author'))))) or ((old.kind in ('ask', 'ask_block') or new.kind in ('ask', 'ask_block')) and (old.visibility = 'author' or new.visibility = 'author') and (old.visibility is distinct from new.visibility or old.made_by is distinct from new.made_by)))) execute function public.dispatch_kept_count_source_changed();
alter table public.graph_nodes enable always trigger dispatch_kept_source_graph_nodes_update;
create trigger dispatch_kept_source_graph_nodes_delete after delete on public.graph_nodes
  for each row when ((old.kind in ('artifact', 'ask', 'ask_block', 'block', 'comment', 'comment_block', 'interaction', 'message', 'message_block') and (old.reader_person is not null or coalesce(old.copied_owner_required, false) or coalesce(cardinality(old.target_project_keys), 0) > 0 or (old.kind in ('ask', 'ask_block') and old.visibility = 'author')))) execute function public.dispatch_kept_count_source_changed();
alter table public.graph_nodes enable always trigger dispatch_kept_source_graph_nodes_delete;
create trigger dispatch_kept_source_refs_update after update on public.refs
  for each row when ((old.to_kind in ('ask', 'ask_block') or new.to_kind in ('ask', 'ask_block')) and (old.reader_person is distinct from new.reader_person or old.copied_owner_required is distinct from new.copied_owner_required)) execute function public.dispatch_kept_count_source_changed();
alter table public.refs enable always trigger dispatch_kept_source_refs_update;
create trigger dispatch_kept_source_graph_tuples_update after update on public.graph_tuples
  for each row when ((old.to_kind in ('ask', 'ask_block') or new.to_kind in ('ask', 'ask_block')) and (old.reader_person is distinct from new.reader_person or old.copied_owner_required is distinct from new.copied_owner_required)) execute function public.dispatch_kept_count_source_changed();
alter table public.graph_tuples enable always trigger dispatch_kept_source_graph_tuples_update;
create trigger dispatch_kept_source_block_refs_update after update on public.block_refs
  for each row when ((old.to_kind in ('ask', 'ask_block') or new.to_kind in ('ask', 'ask_block')) and (old.reader_person is distinct from new.reader_person or old.copied_owner_required is distinct from new.copied_owner_required)) execute function public.dispatch_kept_count_source_changed();
alter table public.block_refs enable always trigger dispatch_kept_source_block_refs_update;
create trigger dispatch_kept_source_ask_block_refs_update after update on public.ask_block_refs
  for each row when ((old.to_kind in ('ask', 'ask_block') or new.to_kind in ('ask', 'ask_block')) and (old.reader_person is distinct from new.reader_person or old.copied_owner_required is distinct from new.copied_owner_required)) execute function public.dispatch_kept_count_source_changed();
alter table public.ask_block_refs enable always trigger dispatch_kept_source_ask_block_refs_update;
create trigger dispatch_kept_source_comment_block_refs_update after update on public.comment_block_refs
  for each row when ((old.to_kind in ('ask', 'ask_block') or new.to_kind in ('ask', 'ask_block')) and (old.reader_person is distinct from new.reader_person or old.copied_owner_required is distinct from new.copied_owner_required)) execute function public.dispatch_kept_count_source_changed();
alter table public.comment_block_refs enable always trigger dispatch_kept_source_comment_block_refs_update;
create trigger dispatch_kept_source_message_block_refs_update after update on public.message_block_refs
  for each row when ((old.to_kind in ('ask', 'ask_block') or new.to_kind in ('ask', 'ask_block')) and (old.reader_person is distinct from new.reader_person or old.copied_owner_required is distinct from new.copied_owner_required)) execute function public.dispatch_kept_count_source_changed();
alter table public.message_block_refs enable always trigger dispatch_kept_source_message_block_refs_update;

create or replace function public.dispatch_kept_ask_counts_v1(text[], text, jsonb)
returns table (ask_id text, kept_count integer)
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $kept$
with pending_rows as materialized (
		select p.kind, p.key from backlink_pending p limit 1001
	), pending_taken (kind, key) as (
			select p.kind, p.key from pending_rows p
			where (select count(*) from pending_rows) <= 1000
		), pending_node (kind, id) as (
			select split_part(t.key, ':', 1), substr(t.key, strpos(t.key, ':') + 1) from pending_taken t where t.kind = 'graph_node'
		), pending_item (kind, item, block) as (
			select t.kind, split_part(t.key, '/', 1), substr(t.key, strpos(t.key, '/') + 1) from pending_taken t where t.kind like '%_block_row'
		), pending_linked (to_kind, to_id) as (
			select r.to_kind, r.to_id from pending_node n join refs r on r.from_kind = n.kind and r.from_id = n.id
			union all
			select r.to_kind, r.to_id from pending_node n join refs r on n.kind = 'block' and r.from_kind = 'lens_block' and r.from_id = n.id
			union all
			select r.to_kind, r.to_id from pending_node n join artifacts a on n.kind = 'artifact' and a.ref_key = n.id
			join refs r on r.from_kind = 'artifact' and r.from_id = a.id::text
			union all
			select b.to_kind, b.to_id from pending_node n join block_refs b on n.kind = 'block' and b.from_node = n.id
			union all
			select g.to_kind, g.to_id from pending_node n join graph_tuples g on n.kind = 'block' and g.from_kind = 'block' and g.from_id = n.id
			union all
			select 'ask_block', t.key from pending_taken t where t.kind = 'ask_block_target'
			union all
			select g.to_kind, g.to_id from pending_taken t join graph_tuples g on t.kind = 'document_block' and g.from_kind = 'block' and g.from_id = t.key
			union all
			select g.to_kind, g.to_id from pending_taken t join graph_tuples g on t.kind = 'document_block'
			and g.to_kind in ('ask', 'ask_block') and g.to_id = t.key
			union all
			select b.to_kind, b.to_id from pending_taken t join block_refs b on t.kind = 'document_block'
			and b.to_kind in ('ask', 'ask_block') and b.to_id = t.key and b.to_types is not null
			union all
			select r.to_kind, r.to_id from pending_taken t join refs r on t.kind = 'artifact' and r.from_kind = 'artifact' and r.from_id = t.key
			union all
			select r.to_kind, r.to_id from pending_node n join comment_block_refs r on n.kind = 'comment_block' and r.from_node = n.id
			union all
			select r.to_kind, r.to_id from pending_node n join comment_block_refs r on n.kind = 'comment'
				and r.comment_id = (case when pg_input_is_valid(n.id, 'uuid') then (n.id)::uuid end)
			union all
			select r.to_kind, r.to_id from pending_item i join comment_block_refs r on i.kind = 'comment_block_row'
				and r.comment_id = i.item::uuid and r.block_id = i.block
			union all
			select r.to_kind, r.to_id from pending_node n join message_block_refs r on n.kind = 'message_block' and r.from_node = n.id
			union all
			select r.to_kind, r.to_id from pending_node n join message_block_refs r on n.kind = 'message'
				and r.message_id = (case when pg_input_is_valid(n.id, 'uuid') then (n.id)::uuid end)
			union all
			select r.to_kind, r.to_id from pending_item i join message_block_refs r on i.kind = 'message_block_row'
				and r.message_id = i.item::uuid and r.block_id = i.block
			union all
			select r.to_kind, r.to_id from pending_node n join ask_block_refs r on n.kind = 'ask_block' and r.from_node = n.id
			union all
			select r.to_kind, r.to_id from pending_node n join ask_block_refs r on n.kind = 'ask'
				and r.ask_id = (case when pg_input_is_valid(n.id, 'uuid') then (n.id)::uuid end)
			union all
			select r.to_kind, r.to_id from pending_item i join ask_block_refs r on i.kind = 'ask_block_row'
				and r.ask_id = i.item::uuid and r.block_id = i.block
		), pending_reached (ask) as materialized (
			select distinct named.ask from (
				select case when l.to_kind = 'ask' then l.to_id else backlink_ask_of_part(l.to_id) end as ask
				from pending_linked l where l.to_kind in ('ask', 'ask_block')
				union all
				select p.ask_id::text from pending_linked l join ask_blocks p on p.node_id = l.to_id where l.to_kind = 'ask_block'
			) named
			where named.ask is not null and exists (select 1 from pending_taken)
		)
	select c.target_id, (c.count + coalesce(c.deltas[array_position(c.keys, 'a' || (jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end))::text)], 0) + coalesce(c.deltas[array_position(c.keys, 'c' || (($3::jsonb - 'author'::text - 'person_scope'::text))::text)], 0))::integer
	from backlink_counts c
	where c.target_kind = 'ask'
		and c.target_id = any($1::text[])
		and (not (select public.dispatch_request_role()) or ((select public.dispatch_viewer_sees_every_project()) and not c.source_restricted))
		and c.definition = $2::text
		and c.storage = coalesce((
	select case when count(part) = 113 then md5(string_agg(part, ',' order by part)) end
	from (
		select case when c.relfilenode = pg_relation_filenode(c.oid) and c.relpersistence = 'p'
			then concat_ws(' ', 'table', c.relname, c.oid, c.relfilenode) end as part
		from unnest(array['artifacts', 'ask_block_refs', 'ask_blocks', 'asks', 'backlink_count_epochs', 'backlink_counts', 'backlink_marks', 'backlink_pending', 'block_refs', 'check_results', 'comment_block_refs', 'comment_blocks', 'comments', 'components', 'document_blocks', 'graph_nodes', 'graph_tuples', 'handoffs', 'issues', 'message_block_refs', 'message_blocks', 'messages', 'project_privacy_preparations', 'projects', 'refs']) as kept(name)
		join pg_class c on c.oid = to_regclass(kept.name)
		union all
		select concat_ws(' ', 'trigger', t.tgname, t.oid, t.xmin, p.oid, p.xmin)
		from (values ('backlink_marks', 'backlink_marks_guard'), ('backlink_pending', 'backlink_pending_guard'), ('backlink_counts', 'backlink_counts_guard'), ('backlink_count_epochs', 'backlink_count_epochs_guard'), ('backlink_count_epochs', 'backlink_count_epochs_rise'), ('artifacts', 'backlink_mark_artifacts_insert'), ('artifacts', 'backlink_mark_artifacts_update'), ('artifacts', 'backlink_mark_artifacts_delete'), ('artifacts', 'backlink_mark_artifacts_truncate'), ('ask_block_refs', 'backlink_mark_ask_block_refs_insert'), ('ask_block_refs', 'backlink_mark_ask_block_refs_update'), ('ask_block_refs', 'backlink_mark_ask_block_refs_delete'), ('ask_block_refs', 'backlink_mark_ask_block_refs_truncate'), ('ask_blocks', 'backlink_mark_ask_blocks_insert'), ('ask_blocks', 'backlink_mark_ask_blocks_update'), ('ask_blocks', 'backlink_mark_ask_blocks_delete'), ('ask_blocks', 'backlink_mark_ask_blocks_truncate'), ('block_refs', 'backlink_mark_block_refs_insert'), ('block_refs', 'backlink_mark_block_refs_update'), ('block_refs', 'backlink_mark_block_refs_delete'), ('block_refs', 'backlink_mark_block_refs_truncate'), ('comment_block_refs', 'backlink_mark_comment_block_refs_insert'), ('comment_block_refs', 'backlink_mark_comment_block_refs_update'), ('comment_block_refs', 'backlink_mark_comment_block_refs_delete'), ('comment_block_refs', 'backlink_mark_comment_block_refs_truncate'), ('comment_blocks', 'backlink_mark_comment_blocks_insert'), ('comment_blocks', 'backlink_mark_comment_blocks_update'), ('comment_blocks', 'backlink_mark_comment_blocks_delete'), ('comment_blocks', 'backlink_mark_comment_blocks_truncate'), ('document_blocks', 'backlink_mark_document_blocks_insert'), ('document_blocks', 'backlink_mark_document_blocks_update'), ('document_blocks', 'backlink_mark_document_blocks_delete'), ('document_blocks', 'backlink_mark_document_blocks_truncate'), ('graph_nodes', 'backlink_mark_graph_nodes_insert'), ('graph_nodes', 'backlink_mark_graph_nodes_update'), ('graph_nodes', 'backlink_mark_graph_nodes_delete'), ('graph_nodes', 'backlink_mark_graph_nodes_truncate'), ('graph_tuples', 'backlink_mark_graph_tuples_insert'), ('graph_tuples', 'backlink_mark_graph_tuples_update'), ('graph_tuples', 'backlink_mark_graph_tuples_delete'), ('graph_tuples', 'backlink_mark_graph_tuples_truncate'), ('message_block_refs', 'backlink_mark_message_block_refs_insert'), ('message_block_refs', 'backlink_mark_message_block_refs_update'), ('message_block_refs', 'backlink_mark_message_block_refs_delete'), ('message_block_refs', 'backlink_mark_message_block_refs_truncate'), ('message_blocks', 'backlink_mark_message_blocks_insert'), ('message_blocks', 'backlink_mark_message_blocks_update'), ('message_blocks', 'backlink_mark_message_blocks_delete'), ('message_blocks', 'backlink_mark_message_blocks_truncate'), ('refs', 'backlink_mark_refs_insert'), ('refs', 'backlink_mark_refs_update'), ('refs', 'backlink_mark_refs_delete'), ('refs', 'backlink_mark_refs_truncate'), ('asks', 'dispatch_backlink_ask_source_reader_changed'), ('comments', 'dispatch_backlink_comment_source_reader_changed'), ('asks', 'dispatch_kept_source_asks_update'), ('asks', 'dispatch_kept_source_asks_delete'), ('comments', 'dispatch_kept_source_comments_update'), ('comments', 'dispatch_kept_source_comments_delete'), ('messages', 'dispatch_kept_source_messages_update'), ('messages', 'dispatch_kept_source_messages_delete'), ('ask_blocks', 'dispatch_kept_source_ask_blocks_update'), ('comment_blocks', 'dispatch_kept_source_comment_blocks_update'), ('message_blocks', 'dispatch_kept_source_message_blocks_update'), ('graph_nodes', 'dispatch_kept_source_graph_nodes_insert'), ('graph_nodes', 'dispatch_kept_source_graph_nodes_update'), ('graph_nodes', 'dispatch_kept_source_graph_nodes_delete'), ('refs', 'dispatch_kept_source_refs_update'), ('graph_tuples', 'dispatch_kept_source_graph_tuples_update'), ('block_refs', 'dispatch_kept_source_block_refs_update'), ('ask_block_refs', 'dispatch_kept_source_ask_block_refs_update'), ('comment_block_refs', 'dispatch_kept_source_comment_block_refs_update'), ('message_block_refs', 'dispatch_kept_source_message_block_refs_update')) as kept(rel, name)
		join pg_trigger t on t.tgrelid = to_regclass(kept.rel) and t.tgname = kept.name and t.tgenabled = 'A'
		join pg_proc p on p.oid = t.tgfoid
		union all
		select concat_ws(' ', 'function', p.proname, p.oid, p.xmin)
		from unnest(array['backlink_ask_of_part(text)', 'backlink_mark_links(text[], text[])', 'backlink_mark_pending(text, text[])']) as kept(signature)
		join pg_proc p on p.oid = to_regprocedure(kept.signature)
		union all
		select concat_ws(' ', 'definition', p.proname, p.oid, p.xmin, md5(pg_get_functiondef(p.oid)))
		from unnest(array['block_pointer_targets(text, text)', 'block_ref_listed(text[], text)', 'user_threads_login(text)', 'dispatch_graph_node_recorded(text, text)', 'dispatch_privacy_active()', 'dispatch_viewer_open()', 'dispatch_viewer_parties()', 'dispatch_viewer_person()', 'dispatch_viewer_projects()']) as kept(signature)
		join pg_proc p on p.oid = to_regprocedure(kept.signature)
		union all
		select concat_ws(' ', 'epoch', epochs.epoch) from backlink_count_epochs epochs
		union all
		select concat_ws(' ', 'columns', string_agg(concat_ws(':', a.attrelid, a.attnum, a.attname, a.atttypid, a.xmin), ',' order by a.attrelid, a.attnum))
			from pg_attribute a where a.attrelid = any(array[to_regclass('artifacts'), to_regclass('ask_block_refs'), to_regclass('ask_blocks'), to_regclass('block_refs'), to_regclass('comment_block_refs'), to_regclass('comment_blocks'), to_regclass('document_blocks'), to_regclass('graph_nodes'), to_regclass('graph_tuples'), to_regclass('message_block_refs'), to_regclass('message_blocks'), to_regclass('refs')]) and a.attnum > 0
		union all
		select 'no child tables' where not exists (select 1 from pg_inherits i where i.inhparent = any(array[to_regclass('artifacts'), to_regclass('ask_block_refs'), to_regclass('ask_blocks'), to_regclass('block_refs'), to_regclass('comment_block_refs'), to_regclass('comment_blocks'), to_regclass('document_blocks'), to_regclass('graph_nodes'), to_regclass('graph_tuples'), to_regclass('message_block_refs'), to_regclass('message_blocks'), to_regclass('refs')]))
	) as storage
), '')
		and not exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = c.target_id)
		and (select count(*) from pending_rows) <= 1000
		and not exists (select 1 from pending_rows p where p.kind = 'everything')
		and not exists (select 1 from pending_reached r where r.ask = c.target_id)
$kept$;
revoke all on function public.dispatch_kept_ask_counts_v1(text[], text, jsonb) from public, dispatch_row_limited;
grant execute on function public.dispatch_kept_ask_counts_v1(text[], text, jsonb) to dispatch_app;

insert into public.backlink_pending (kind, key) values ('everything', '');
