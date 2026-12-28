
create table public.spec_guard_display_keys (
    xid xid8 not null,
    kind text not null,
    id text not null,
    primary key(xid,kind,id)
);
create table public.spec_guard_display_updates (issue_key text primary key, xid xid8 not null);
create function public.spec_guard_changed_display() returns trigger language plpgsql as $$
declare
    prior jsonb;
    next_row jsonb;
    item jsonb;
    source_kind text;
    source_id text;
begin
    if tg_op <> 'INSERT' then prior:=to_jsonb(old); end if;
    if tg_op <> 'DELETE' then next_row:=to_jsonb(new); end if;
    if prior = next_row then return null; end if;
    for item in select distinct q from unnest(array[prior,next_row]) q where q is not null loop
        source_kind := tg_argv[0];
        source_id := item->>'id';
        case tg_table_name
        when 'graph_nodes' then source_kind:=item->>'kind';
        when 'graph_tuples' then
            source_kind:=item->>'from_kind';source_id:=item->>'from_id';
            if item->>'kind'='shaped' and item->>'to_kind'='requirement' then
                insert into public.spec_guard_display_keys values(pg_current_xact_id(),'member',item->>'to_id') on conflict do nothing;
            end if;
        when 'document_blocks' then source_id:=item->>'node_id';
        when 'document_block_texts' then
            select node_id into source_id from public.document_blocks where artifact_id=(item->>'artifact_id')::uuid and block_id=item->>'block_id';
        when 'check_results' then
            if item->>'check_artifact_id' is not null then continue; end if;
            source_id:=item->>'check_issue_key';
        when 'check_result_retractions' then
            select check_issue_key into source_id from public.check_results where id=(item->>'result_id')::uuid and check_artifact_id is null;
        else null;
        end case;
        if source_id is not null then
            insert into public.spec_guard_display_keys values(pg_current_xact_id(),source_kind,source_id) on conflict do nothing;
        end if;
    end loop;
    return null;
end $$;
create function public.spec_guard_refresh_display() returns trigger language plpgsql as $$
begin
    if not exists(select from public.spec_guard_display_keys where xid=new.xid) then return null; end if;
    perform singleton from public.spec_query_guard_epoch for share;
    if not found then raise exception using errcode='40001', message='display transaction predates guard';end if;
    with changed as (
        delete from public.spec_guard_display_keys where xid=new.xid returning kind,id
    ), member as (
        select t.from_kind as kind,t.from_id as id from changed c
        cross join lateral (
            select distinct on (g.from_kind,g.from_id,g.kind) g.from_kind,g.from_id,g.kind,g.asserted
            from public.graph_tuples g where g.to_kind=c.kind and g.to_id=c.id and g.kind in ('part_of','serves')
              and g.from_kind in ('requirement','check') order by g.from_kind,g.from_id,g.kind,g.seq desc
        ) t where t.asserted
        union select 'requirement',id from changed where kind='member'
        union select 'requirement',t.to_id from changed c cross join lateral (
            select distinct on (g.to_id) g.to_id,g.asserted from public.graph_tuples g
            where g.from_kind=c.kind and g.from_id=c.id and g.kind='shaped' and g.to_kind='requirement'
            order by g.to_id,g.seq desc
        ) t where t.asserted
    ), affected as (
        select id issue_key from changed where kind='result'
        union select t.to_id from member m cross join lateral (
            select distinct on (g.to_id) g.to_id,g.asserted from public.graph_tuples g
            where g.from_kind=m.kind and g.from_id=m.id and g.kind='of_issue' and g.to_kind='issue'
            order by g.to_id,g.seq desc
        ) t where t.asserted
        union select s.issue_key from changed c join public.spec_query_requirement_sources s on s.requirement_id=c.id where c.kind='requirement'
    ), held as materialized (
        select h.issue_key from public.spec_query_heads h join affected a using(issue_key)
        where h.xmin is distinct from pg_current_xact_id()::xid order by h.issue_key collate "C" for update of h
    ), moved as (
        update public.spec_query_heads h set revision=h.revision+1 from held l where h.issue_key=l.issue_key returning h.issue_key
    ) insert into public.spec_guard_display_updates select issue_key,pg_current_xact_id() from moved
        on conflict(issue_key) do update set xid=excluded.xid;
    return null;
end $$;
create constraint trigger spec_guard_refresh after insert on public.spec_guard_display_keys
    deferrable initially deferred for each row execute function public.spec_guard_refresh_display();
alter table public.spec_guard_display_keys enable always trigger spec_guard_refresh;
create trigger spec_display_asks after update or delete on public.asks for each row  execute function public.spec_guard_changed_display('ask');
alter table public.asks enable always trigger spec_display_asks;
create trigger spec_display_check_result_retractions after insert or update or delete on public.check_result_retractions for each row  execute function public.spec_guard_changed_display('result');
alter table public.check_result_retractions enable always trigger spec_display_check_result_retractions;
create trigger spec_display_check_results after insert or update or delete on public.check_results for each row  execute function public.spec_guard_changed_display('result');
alter table public.check_results enable always trigger spec_display_check_results;
create trigger spec_display_comments after update or delete on public.comments for each row  execute function public.spec_guard_changed_display('comment');
alter table public.comments enable always trigger spec_display_comments;
create trigger spec_display_document_block_texts after insert or update or delete on public.document_block_texts for each row  execute function public.spec_guard_changed_display('block');
alter table public.document_block_texts enable always trigger spec_display_document_block_texts;
create trigger spec_display_document_blocks after update or delete on public.document_blocks for each row  execute function public.spec_guard_changed_display('block');
alter table public.document_blocks enable always trigger spec_display_document_blocks;
create trigger spec_display_graph_nodes after update or delete on public.graph_nodes for each row when (old.kind in ('requirement','check','block','ask','comment','message')) execute function public.spec_guard_changed_display('node');
alter table public.graph_nodes enable always trigger spec_display_graph_nodes;
create trigger spec_display_graph_tuples after update or delete on public.graph_tuples for each row when (old.from_kind in ('requirement','check','block','ask')) execute function public.spec_guard_changed_display('tuple');
alter table public.graph_tuples enable always trigger spec_display_graph_tuples;
create trigger spec_display_messages after update or delete on public.messages for each row  execute function public.spec_guard_changed_display('message');
alter table public.messages enable always trigger spec_display_messages;
