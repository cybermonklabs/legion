-- 20261207104632_graph_edges_store_class_under_row_security.up.sql — graph_edges and graph_edge_links with main's store class and lens_block arm in this release's leakproof form, and dispatch_node_visible over main's reasoning kinds (INFRA-6168).
--
-- A database runs each version once, in version order. main's 20261126050002 and 20261126050007
-- gave graph_edges' tuple arm the class `store` (the relations the store holds with no projection
-- row behind them: changed_by_run, has_kind, triggered_by, constrained_by, prevented_by, and a
-- part_of or authored_by out of an interaction, a lens, a risk or a constraint) and added the arm
-- after it that answers the same relations out of a finding of a lens as lens_block. This
-- release's 20261129152640_graph_edges_leakproof_arms sorts after both and states graph_edges, and
-- makes graph_edge_links, from 20261125163554's arm list, which holds neither change; so on every
-- database it left the view without them. This version comes after all three and states both views
-- once more, so every database ends on this definition:
--
--   - graph_edges is 20261129152640's (its two anchored_to arms through
--     dispatch_document_anchored_asks and dispatch_document_anchored_comments, the leakproof
--     starts_with of the two arms over comments.replies_to_block, security_invoker = on) with
--     20261126050007's two changes, word for word: the tuple arm's `projects` case tests the class
--     `store` first, its sub-select's test holds the same condition as one more disjunct, now
--     seven, `case edge.projects` answers `store` with true, and the lens_block arm follows the
--     tuple arm, last. Every other arm, the column list and the order of the arms are
--     20261129152640's.
--
--   - graph_edge_links keeps its six arms, the arms of graph_edges whose edge kind is a column
--     (refs, the four tables of block links and the store's tuples), each word for word the arm of
--     graph_edges over the same table, so its tuple arm takes the class `store` too. The lens_block
--     arm stays out of it: a read keyed at an end of a typed kind (refs.edgesAt, which unions
--     graph_edge_links with the typed arms) reads an artifact's, an ask's, a comment's, a message's
--     or a component's edges, and no lens_block edge ends at any of them - a finding is part_of
--     its lens, authored_by its author, changed_by_run an interaction and constrained_by a
--     constraint - while a read keyed at a finding's own end reads graph_edges itself. api's
--     TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole/
--     graph_edge_links_are_graph_edges_own_arms holds the two views' texts to that.
--
-- dispatch_node_visible (20261128165628_row_security_functions), graph_nodes' rule and through
-- dispatch_tuple_end_visible graph_tuples', answered no viewer for a kind it did not know, and main
-- added five kinds the store holds (graphstore.KindInteraction, KindLens, KindLensKind, KindRisk,
-- KindConstraint), which refs' registry answers (refs/visibility.go nodeRegistry). So while a
-- project was private a request read none of them, of a project its viewer sees included. It is
-- restated with one arm for them, each by the project rule first, as the kinds that carry a
-- project are judged:
--
--   - a lens and a risk by their project, else their parties, else no viewer: every route writes
--     each in its issue's project (graphstore.pointerRules' ownProject);
--   - a constraint by its project, else its parties, else every viewer that is set, as the block
--     schema's own nodes are: a constraint no project holds is one of the lens catalogue's
--     standards (20261123174710), project-visible and of no project;
--   - a lens kind, a node of the catalogue that is always project-visible and holds no project, to
--     every viewer that is set, as the block schema's own nodes are;
--   - an interaction, one run of the command bar, by its project, and one about no project to every
--     viewer that is set: such a run is content of no project, so the project rule has nothing to
--     hold it to, and the registry's predicate, which compares the whole acting credential with the
--     run's author and which every read of the kind binds (refs' credentialAuthoredKind), keeps it
--     to its author, as it does where a project is public.
--
-- A finding of a lens is a node of kind block, which the arm of a document's block judges by its
-- project as before. Every other arm, the signature, the settings and the fast path are
-- 20261128165628's, word for word.
--
-- CREATE OR REPLACE VIEW replaces a view's options with the ones it states, so each states
-- security_invoker = on again. Re-stating a view holds it ACCESS EXCLUSIVE for the migration's
-- short transaction, so a reference read waits behind it; CREATE OR REPLACE FUNCTION writes the
-- function's row of pg_proc alone. Nothing here reads, refuses or rewrites a row. Rollback is an
-- image rollback: the release before this one reads graph_edges as its owner, which answers what
-- 20261126050007 answered, and calls neither graph_edge_links nor dispatch_node_visible.
--
-- It names no role, so it comes before 20261207104634_dispatch_app_role.

create or replace view graph_edge_links (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)
with (security_invoker = on) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq from refs
  union all
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq
  from block_refs
  where (to_types is null or block_ref_listed(to_types, to_id))
    and node_kind is null
  union all
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from message_block_refs r
  join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'ask_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from ask_block_refs r
  join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
  where b.position is not null
  union all
  -- The store's own arm, as graph_edges states it.
  select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           case when tuple.kind = 'in_document' then 'part_of' else tuple.kind end as kind,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.kind as stated,
           tuple.asserted,
           case
             when not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
               and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                    or (tuple.kind in ('part_of', 'authored_by')
                        and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))) then 'store'
             when tuple.from_kind = 'block' and tuple.kind = 'in_document' then 'block'
             when tuple.from_kind = 'block' and tuple.kind <> 'part_of' then 'block_ref'
             when tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by') then 'comment'
             when tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by') then 'ask'
             when tuple.from_kind = 'ask' and tuple.kind = 'followed_by' then 'ask_follower'
             when tuple.from_kind = 'ask' and tuple.kind = 'shaped' then 'block_ref'
           end as projects
    from graph_tuples tuple
    where tuple.to_kind <> 'value'
      and ((not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
            and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                 or (tuple.kind in ('part_of', 'authored_by')
                     and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
           or (tuple.from_kind = 'block' and tuple.kind = 'in_document')
           or (tuple.from_kind = 'block' and tuple.kind <> 'part_of')
           or (tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind = 'followed_by')
           or (tuple.from_kind = 'ask' and tuple.kind = 'shaped'))
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and (edge.projects <> 'block_ref' or edge.stated = 'mentions'
         or block_ref_listed(block_pointer_targets(edge.from_id, edge.stated), edge.to_id))
    and case edge.projects
          when 'store' then true
          when 'block' then exists (
            select 1 from document_blocks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'block_ref' then exists (
            select 1 from block_refs projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and projected.kind = edge.stated and projected.to_kind = edge.to_kind
              and projected.to_id = edge.to_id
            offset 0)
          when 'comment' then exists (
            select 1 from comments projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'ask' then exists (
            select 1 from asks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'ask_follower' then exists (
            select 1 from ask_followers projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and projected.session_id = edge.to_id
            offset 0)
        end;

create or replace view graph_edges (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)
with (security_invoker = on) as
  select from_kind, from_id, kind, to_kind, to_id, created_at, source_seq from refs
  union all
  select 'issue', key, 'child_of', 'issue', parent_key, created_at, null
  from issues where parent_key is not null
  union all
  select 'issue', issue_key, 'blocked_by', 'issue', target_key, created_at, null
  from issue_links where kind = 'blocked_by'
  union all
  select 'artifact', id::text, 'attached_to', 'issue', issue_key, created_at, null
  from artifacts where issue_key is not null
  union all
  select 'ask', k.id::text, 'anchored_to', 'artifact', a.ref_key, k.created_at, null
  from asks k
  cross join lateral (select coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) as id limit all offset 0) anchored
  join (artifacts a cross join lateral public.dispatch_document_anchored_asks(a.id) found)
    on a.id = anchored.id and found.id = k.id
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'anchored_to', 'artifact', a.ref_key, c.created_at, null
  from comments c
  cross join lateral (select (c.anchor->>'artifact_id')::uuid as id limit all offset 0) anchored
  join (artifacts a cross join lateral public.dispatch_document_anchored_comments(a.id) found)
    on a.id = anchored.id and found.id = c.id
  where c.node_kind is null
  union all
  select 'ask', k.id::text, 'owned_by', 'artifact', a.ref_key, k.created_at, null
  from asks k join artifacts a on a.id = k.artifact_id
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'owned_by', 'artifact', a.ref_key, c.created_at, null
  from comments c join artifacts a on a.id = c.artifact_id
  where c.node_kind is null
  union all
  select 'comment', id::text, 'replies_to', 'comment', reply_to::text, created_at, null
  from comments where reply_to is not null
  union all
  select 'comment', id::text, 'answers', 'comment', answers::text, created_at, null
  from comments where answers is not null
  union all
  select 'comment', id::text, 'replies_to', 'ask', ask_id::text, created_at, null
  from comments where ask_id is not null
  union all
  select 'message', id::text, 'replies_to', 'message', in_reply_to::text, created_at, null
  from messages where in_reply_to is not null
  union all
  select 'ask', ask_id::text, 'followed_by', 'session', session_id, since, null
  from ask_followers
  where node_kind is null
  union all
  select 'component', c.project_key || '/' || c.id, 'part_of', 'component', c.project_key || '/' || c.parent, s.imported_at, null
  from components c join architecture_snapshots s on s.id = c.snapshot_id
  where c.parent is not null
  union all
  select 'component', d.project_key || '/' || d.from_id, 'depends_on', 'component', d.project_key || '/' || d.to_id, s.imported_at, null
  from component_depends d
  join components c on c.project_key = d.project_key and c.id = d.from_id
  join architecture_snapshots s on s.id = c.snapshot_id
  union all
  select 'issue', m.issue_key, 'affects', 'component', m.project_key || '/' || m.component_id, c.updated_at, null
  from issue_component_members m join issue_components c using (issue_key)
  union all
  select 'block', from_node, kind, to_kind, to_id, created_at, source_seq
  from block_refs
  where (to_types is null or block_ref_listed(to_types, to_id))
    and node_kind is null
  union all
  select 'block', d.node_id, 'part_of', 'artifact', a.ref_key, d.created_at, null
  from document_blocks d join artifacts a on a.id = d.artifact_id
  where d.node_kind is null
  union all
  select 'comment_block', b.node_id, 'part_of', 'comment', b.comment_id::text, b.created_at, null
  from comment_blocks b where b.position is not null
  union all
  select 'message_block', b.node_id, 'part_of', 'message', b.message_id::text, b.created_at, null
  from message_blocks b where b.position is not null
  union all
  select 'ask_block', b.node_id, 'part_of', 'ask', b.ask_id::text, b.created_at, null
  from ask_blocks b where b.position is not null
  union all
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from message_block_refs r
  join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'ask_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from ask_block_refs r
  join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
  where b.position is not null
  union all
  select 'comment', c.id::text, 'replies_to', 'comment_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and not starts_with(c.replies_to_block, 'ask/')
  union all
  select 'comment', c.id::text, 'replies_to', 'ask_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and starts_with(c.replies_to_block, 'ask/')
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null
  from messages m where m.replies_to_block is not null
  union all
  -- The store's own arm. Its sub-select keeps only the kinds the arm renders, the test that
  -- `projects` is not null spelled over the tuple's own from_kind, from_id and kind, before the
  -- `distinct on` sorts the tuples: all three are columns of the `distinct on` key, so the test
  -- keeps or drops whole groups and changes no row the arm answers, and a read keyed on one end of
  -- an edge sorts only that node's tuples of those kinds.
  select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           case when tuple.kind = 'in_document' then 'part_of' else tuple.kind end as kind,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.kind as stated,
           tuple.asserted,
           case
             when not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
               and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                    or (tuple.kind in ('part_of', 'authored_by')
                        and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))) then 'store'
             when tuple.from_kind = 'block' and tuple.kind = 'in_document' then 'block'
             when tuple.from_kind = 'block' and tuple.kind <> 'part_of' then 'block_ref'
             when tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by') then 'comment'
             when tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by') then 'ask'
             when tuple.from_kind = 'ask' and tuple.kind = 'followed_by' then 'ask_follower'
             when tuple.from_kind = 'ask' and tuple.kind = 'shaped' then 'block_ref'
           end as projects
    from graph_tuples tuple
    where tuple.to_kind <> 'value'
      and ((not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
            and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                 or (tuple.kind in ('part_of', 'authored_by')
                     and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
           or (tuple.from_kind = 'block' and tuple.kind = 'in_document')
           or (tuple.from_kind = 'block' and tuple.kind <> 'part_of')
           or (tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind = 'followed_by')
           or (tuple.from_kind = 'ask' and tuple.kind = 'shaped'))
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and (edge.projects <> 'block_ref' or edge.stated = 'mentions'
         or block_ref_listed(block_pointer_targets(edge.from_id, edge.stated), edge.to_id))
    and case edge.projects
          when 'store' then true
          when 'block' then exists (
            select 1 from document_blocks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'block_ref' then exists (
            select 1 from block_refs projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and projected.kind = edge.stated and projected.to_kind = edge.to_kind
              and projected.to_id = edge.to_id
            offset 0)
          when 'comment' then exists (
            select 1 from comments projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'ask' then exists (
            select 1 from asks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'ask_follower' then exists (
            select 1 from ask_followers projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and projected.session_id = edge.to_id
            offset 0)
        end
  union all
  select 'lens_block', finding.from_id, finding.kind, finding.to_kind, finding.to_id, finding.created_at, finding.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.kind,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.from_kind = 'block' and tuple.from_id like 'lens/%'
      and tuple.kind in ('part_of', 'authored_by', 'changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
      and tuple.to_kind <> 'value'
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) finding
  join graph_nodes node on node.kind = finding.from_kind and node.id = finding.from_id
  where finding.asserted and node.state <> 'gone';

create or replace function public.dispatch_node_visible(node_kind text, node_id text, node_project text, node_parties text[]) returns boolean
language plpgsql stable cost 10000 security definer set search_path = pg_catalog, public
as $$
declare
	owner_found boolean;
	owner_project text;
	owner_parties text[];
	viewer jsonb;
begin
	if public.dispatch_viewer_open() and not public.dispatch_viewer_private() then
		return true;
	end if;
	case node_kind
	when 'issue', 'artifact', 'ask', 'comment', 'message', 'block' then
		return coalesce(case when node_project is not null then public.dispatch_sees_project(node_project)
			when node_parties is not null then public.dispatch_party_visible(node_parties)
			else false end, false);
	when 'ask_block', 'comment_block', 'message_block' then
		select true, owner_item.project_key, owner_item.parties into owner_found, owner_project, owner_parties
		from public.graph_nodes owner_item
		where owner_item.kind = split_part(split_part(node_id, '#', 1), '/', 1) and owner_item.id = split_part(split_part(node_id, '#', 1), '/', 2);
		return coalesce(owner_found and case when owner_project is not null then public.dispatch_sees_project(owner_project)
			when owner_parties is not null then public.dispatch_party_visible(owner_parties)
			else false end, false);
	when 'component' then
		return coalesce(public.dispatch_sees_project(split_part(node_id, '/', 1)), false);
	when 'person' then
		viewer := public.dispatch_viewer();
		return /* project access: PersonClause */ coalesce((coalesce((viewer->>'all')::boolean, false) or coalesce((viewer->>'open')::boolean, false) or (node_id) = viewer->>'person'
				or exists (
					select 1 from jsonb_array_elements_text(viewer->'sees') as sees (key)
					join public.projects seen on seen.key = sees.key
					where /* project access: PersonSeesProjectSQL */ (seen.owner = (node_id)
				or exists (
					select 1 from public.project_access listed
					where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = (node_id)
					offset 0)
				or exists (
					select 1
					from public.project_access listed
					join public.access_group_members member on member.group_name = listed.principal
					where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = (node_id)
					offset 0)
				or (seen.visibility = 'public' and (select person_kind.member_kind from public.people person_kind where person_kind.email = (node_id)) = 'full'))
					offset 0)), false);
	when 'session' then
		return coalesce(public.dispatch_session_visible(node_id), false);
	when 'role' then
		return coalesce(public.dispatch_role_visible(node_id), false);
	when 'page' then
		return coalesce(case split_part(node_id, '/', 1)
			when 'session' then public.dispatch_session_visible(substr(node_id, 9))
			when 'role' then public.dispatch_role_visible(substr(node_id, 6))
			else false end, false);
	when 'supertag', 'attribute', 'lens_kind' then
		return coalesce(public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
			or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0, false);
	when 'lens', 'risk', 'constraint', 'interaction' then
		return coalesce(case when node_project is not null then public.dispatch_sees_project(node_project)
			when node_parties is not null and node_kind <> 'interaction' then public.dispatch_party_visible(node_parties)
			when node_kind in ('constraint', 'interaction') then public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
				or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0
			else false end, false);
	else
		return false;
	end case;
end;
$$;
