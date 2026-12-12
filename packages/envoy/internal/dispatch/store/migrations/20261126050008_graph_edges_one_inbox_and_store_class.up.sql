-- 20261126050008_graph_edges_one_inbox_and_store_class.up.sql
--
-- `graph_edges` restated once more, last, with every arm and every test of the two restatements a
-- database could otherwise end on. A database runs each version once, in version order, and each
-- `create or replace view` replaces the whole view, so the view it ends with is the last
-- restatement's alone. Two lines of migrations each ended on a restatement written from an arm
-- list without the other line's changes, so whichever of the two ran last would leave the view
-- without the other's:
--
--   20261126045005_graph_edges_identity_and_tuple_arm_filter (cybermonklabs/legion#4182):
--   20261126045004's arms - the marker test of every arm over a kind that line moved into the
--   store, the tuple arm's four further `when` arms of 20261126045001, 20261126045002 and
--   20261126045003, its ranges that leave out every far end that is a person, a session or a role
--   but a decided_by's or a followed_by's, its leaving out the tuples out of an item's block, the
--   identity arm of the mentions of a person, a session or a role, the three reply arms and the
--   item block arm - with 20261120122700's filter of the tuple arm spelled over its ten `when`
--   arms. That migration and 20261126045004 give the reason for each.
--
--   20261126050007_graph_edges_store_class_last (cybermonklabs/legion#4193): 20261125163554's arms
--   with 20261126050002's two changes: the tuple arm's class `store`, which consults no projection
--   row and is tested before every other class, and one arm after the tuple arm that answers the
--   relations of that class out of a finding of a lens as `lens_block`. 20261126050002 gives the
--   reason for each.
--
-- From empty a database runs 20261126045005, then 20261126050002, which states the view from
-- 20261125163553's arm list, and 20261126050007, which states it from 20261125163554's, and so
-- drop every arm and test 20261126045001 to
-- 20261126045005 added. A database that ran the second line first meets 20261126045001 to
-- 20261126045005 as pending migrations, which the runner applies whatever their number, in
-- version order, and ends on 20261126045005's view, which holds neither the class `store` nor the
-- `lens_block` arm. Each runs this version after all of them, so every database ends on this
-- definition.
--
-- The definition is 20261126045005's with 20261126050002's two changes, as 20261126050007 makes
-- them: the tuple arm's `projects` case tests the class `store` first, its sub-select's kind
-- filter holds the same condition as its first disjunct, now eleven, and `case edge.projects`
-- answers `store` with true; and the `lens_block` arm follows the tuple arm directly, before
-- 20261126045005's identity arm, its three reply arms and its item block arm. Every other arm,
-- the column list and the order of the other arms are 20261126045005's, and
-- `block_pointer_targets` is as 20261109215947 created it.
--
-- One test more joins the tuple arm's ranges: an `authored_by` out of an interaction, a lens, a
-- risk or a constraint, whose far end is the person or the session who wrote it. The ranges leave
-- out every far end that is a person, a session or a role but a decided_by's or a followed_by's,
-- so that a read of a person's list binds its search into graph_tuples to those kinds and never
-- reads every delivered_to of their mail; the class `store` answers such an `authored_by`
-- (20261126050002), which the ranges alone would drop. The test names the four node kinds as well
-- as the kind, so the tuple arm answers a person's authored_by out of those four kinds alone, and
-- never out of a comment, a message or an ask they wrote. graph_tuples_as_of_in leads with
-- (to_kind, to_id, kind) and holds no from_kind, so a search into a person under this test keyed
-- by the person reads every authored_by into them, one for each item they wrote, and keeps those
-- out of the four kinds; the planner may instead key it by the four kinds on graph_tuples_current,
-- whose first key is from_kind, and read the current authored_by out of those kinds. Either way
-- the read of a person's list costs that search's count, where the ranges bind every other kind
-- of tuple into a person to the kinds the view answers. The `lens_block` arm, as
-- 20261126050007 states it, needs no such test, since its own kind list holds no delivery; that
-- list names authored_by, and its from_kind is a filter too, so its search into a person reads
-- their authored_by count as well (refs' TestAPersonsListKeysEveryReadOfTheStoreOnThePerson
-- holds both searches to it).
--
-- It changes no row either restatement answered but where the other answered it. Beside
-- 20261126045005's view it answers the rows of the class `store` and the relations out of a
-- finding, which 20261126050007 answered and 20261126045005 never did: 20261126045005 classes a
-- block's tuple of the class as `block_ref`, which only a block_refs row of that kind answers,
-- and no writer projects those kinds into block_refs, and leaves every other one unclassed. Every
-- tuple 20261126045005 answers keeps its class here: the class `store` holds no `in_document`,
-- and out of a comment, a message or an ask it holds only a changed_by_run, which no class of
-- 20261126045005 holds. Beside 20261126050007's view it answers each row 20261126045005 answers
-- in place of the old arm that answered it there, as 20261126045005 argues for 20261125163554's:
-- a row whose marker names a node is answered from the store's newest tuple, and a row that
-- names none from its old arm. A tuple of the class out of an item's block is no row of either
-- line's view: 20261126050007's line writes no item's block as a node, and the tuple arm leaves
-- those blocks to the item block arm, which answers a link of one only while its row of the link
-- names it.
--
-- The three arms over asks and ask_followers, and the tuple arm's three joins to those rows, stay
-- for one release, as 20261125163553 keeps them: the root's own pull request deletes them.
-- kept for one release: asks-arms
--
-- Every probe ends in `offset 0`, as the ones before it do, for the reason 20261109215947 gives.
-- This is a new migration rather than an edit of either restatement, because a database that ran
-- one of them keeps the definition it wrote until a later version restates it; it must stay the
-- last migration that restates the view, which docs'
-- TestGraphEdgesAnswersEveryRowEachRestatementOfItAnswered and store's
-- TestGraphEdgesEndsOnOneDefinitionWhateverOrderItsRestatementsRan hold.
--
-- Re-stating the view holds `graph_edges` ACCESS EXCLUSIVE for the migration's short transaction,
-- so a reference read waits behind it. Nothing here reads, refuses or rewrites a row.

create or replace view graph_edges (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq) as
  select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from refs r
  where not exists (select 1 from ref_tuples_stored rts
                    where rts.from_kind = r.from_kind and rts.from_id = r.from_id
                      and rts.to_kind = r.to_kind and rts.to_id = r.to_id)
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
  from asks k join artifacts a on a.id = coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid)
  where k.node_kind is null
  union all
  select 'comment', c.id::text, 'anchored_to', 'artifact', a.ref_key, c.created_at, null
  from comments c join artifacts a on a.id = (c.anchor->>'artifact_id')::uuid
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
  select 'comment', c.id::text, 'replies_to', 'comment', c.reply_to::text, c.created_at, null
  from comments c where c.reply_to is not null
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'comment', c.id::text, 'answers', 'comment', c.answers::text, c.created_at, null
  from comments c where c.answers is not null
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'comment', c.id::text, 'replies_to', 'ask', c.ask_id::text, c.created_at, null
  from comments c where c.ask_id is not null
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'message', m.id::text, 'replies_to', 'message', m.in_reply_to::text, m.created_at, null
  from messages m where m.in_reply_to is not null
    and not exists (select 1 from message_nodes mn where mn.message_id = m.id and mn.node_kind is not null)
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
  from comment_blocks b
  where b.position is not null
    and not exists (select 1 from comment_block_nodes bn where bn.comment_id = b.comment_id and bn.block_id = b.block_id)
  union all
  select 'message_block', b.node_id, 'part_of', 'message', b.message_id::text, b.created_at, null
  from message_blocks b
  where b.position is not null
    and not exists (select 1 from message_block_nodes bn where bn.message_id = b.message_id and bn.block_id = b.block_id)
  union all
  select 'ask_block', b.node_id, 'part_of', 'ask', b.ask_id::text, b.created_at, null
  from ask_blocks b
  where b.position is not null
    and not exists (select 1 from ask_block_nodes bn where bn.ask_id = b.ask_id and bn.block_id = b.block_id)
  union all
  select 'comment_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from comment_block_refs r
  join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id
  where b.position is not null
    and not exists (select 1 from comment_block_ref_nodes rn
                    where rn.comment_id = r.comment_id and rn.block_id = r.block_id
                      and rn.to_kind = r.to_kind and rn.to_id = r.to_id and rn.kind = r.kind)
  union all
  select 'message_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from message_block_refs r
  join message_blocks b on b.message_id = r.message_id and b.block_id = r.block_id
  where b.position is not null
    and not exists (select 1 from message_block_ref_nodes rn
                    where rn.message_id = r.message_id and rn.block_id = r.block_id
                      and rn.to_kind = r.to_kind and rn.to_id = r.to_id and rn.kind = r.kind)
  union all
  select 'ask_block', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
  from ask_block_refs r
  join ask_blocks b on b.ask_id = r.ask_id and b.block_id = r.block_id
  where b.position is not null
    and not exists (select 1 from ask_block_ref_nodes rn
                    where rn.ask_id = r.ask_id and rn.block_id = r.block_id
                      and rn.to_kind = r.to_kind and rn.to_id = r.to_id and rn.kind = r.kind)
  union all
  select 'comment', c.id::text, 'replies_to', 'comment_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and c.replies_to_block not like 'ask/%'
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'comment', c.id::text, 'replies_to', 'ask_block', c.replies_to_block, c.created_at, null
  from comments c where c.replies_to_block is not null and c.replies_to_block like 'ask/%'
    and not exists (select 1 from comment_tuples_stored cts where cts.comment_id = c.id and cts.tuples_stored)
  union all
  select 'message', m.id::text, 'replies_to', 'message_block', m.replies_to_block, m.created_at, null
  from messages m where m.replies_to_block is not null
    and not exists (select 1 from message_nodes mn where mn.message_id = m.id and mn.node_kind is not null)
  union all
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
             when tuple.from_kind = 'comment' and tuple.kind = 'replies_to' and tuple.to_kind in ('comment', 'ask') then 'comment_pointer'
             when tuple.from_kind = 'comment' and tuple.kind = 'answers' and tuple.to_kind = 'comment' then 'comment_pointer'
             when tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by') then 'ask'
             when tuple.from_kind = 'ask' and tuple.kind = 'followed_by' then 'ask_follower'
             when tuple.from_kind = 'ask' and tuple.kind = 'shaped' then 'block_ref'
             when tuple.from_kind = 'message' and tuple.kind = 'replies_to' and tuple.to_kind = 'message' then 'message'
             when tuple.from_kind in ('comment', 'message', 'ask') and tuple.kind = 'mentions' then 'citation'
           end as projects
    from graph_tuples tuple
    where tuple.to_kind <> 'value'
      -- The kinds the arm renders: each `when` of the `projects` case above, in its order.
      and ((not (tuple.from_kind = 'block' and tuple.from_id like 'lens/%')
            and (tuple.kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                 or (tuple.kind in ('part_of', 'authored_by')
                     and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
           or (tuple.from_kind = 'block' and tuple.kind = 'in_document')
           or (tuple.from_kind = 'block' and tuple.kind <> 'part_of')
           or (tuple.from_kind = 'comment' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'comment' and tuple.kind = 'replies_to' and tuple.to_kind in ('comment', 'ask'))
           or (tuple.from_kind = 'comment' and tuple.kind = 'answers' and tuple.to_kind = 'comment')
           or (tuple.from_kind = 'ask' and tuple.kind in ('anchored_to', 'owned_by'))
           or (tuple.from_kind = 'ask' and tuple.kind = 'followed_by')
           or (tuple.from_kind = 'ask' and tuple.kind = 'shaped')
           or (tuple.from_kind = 'message' and tuple.kind = 'replies_to' and tuple.to_kind = 'message')
           or (tuple.from_kind in ('comment', 'message', 'ask') and tuple.kind = 'mentions'))
      -- No far end the identity arm answers, nor any other person, session or role but a
      -- decided_by's, a followed_by's or the class `store`'s authored_by: ranges a search into one
      -- binds.
      and (tuple.to_kind < 'person' or (tuple.to_kind > 'person' and tuple.to_kind < 'role')
           or (tuple.to_kind > 'role' and tuple.to_kind < 'session') or tuple.to_kind > 'session'
           or tuple.kind in ('decided_by', 'followed_by')
           or (tuple.kind = 'authored_by' and tuple.from_kind in ('interaction', 'lens', 'risk', 'constraint')))
      and not (tuple.from_kind = 'block'
               and (tuple.from_id like 'comment/%' or tuple.from_id like 'message/%' or tuple.from_id like 'ask/%'))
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
          when 'comment_pointer' then exists (
            select 1 from comments projected
            join comment_tuples_stored cts on cts.comment_id = projected.id
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and cts.tuples_stored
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
          when 'message' then exists (
            select 1 from message_nodes projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'citation' then exists (
            select 1 from refs projected
            join ref_tuples_stored rts on rts.from_kind = projected.from_kind
              and rts.from_id = projected.from_id and rts.to_kind = projected.to_kind
              and rts.to_id = projected.to_id
            where projected.from_kind = edge.from_kind and projected.from_id = edge.from_id
              and projected.to_kind = edge.to_kind and projected.to_id = edge.to_id
              and projected.kind = edge.stated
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
  where finding.asserted and node.state <> 'gone'
  union all
  select edge.from_kind, edge.from_id, 'mentions'::text, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.from_kind, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.kind = 'mentions' and tuple.to_kind in ('person', 'session', 'role')
    order by tuple.to_kind, tuple.to_id, tuple.from_kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and case edge.from_kind
          when 'comment' then exists (
            select 1 from comments projected
            join comment_tuples_stored cts on cts.comment_id = projected.id
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
              and cts.tuples_stored
            offset 0)
          when 'message' then exists (
            select 1 from message_nodes projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
          when 'block' then exists (
            select 1 from document_blocks projected
            where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
            offset 0)
        end
  union all
  select edge.from_kind, edge.from_id, 'replies_to'::text, 'message_block'::text, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_id, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.to_kind = 'block' and tuple.kind = 'replies_to' and tuple.from_kind = 'message'
    order by tuple.to_id, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and exists (
      select 1 from message_nodes projected
      where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
      offset 0)
  union all
  select edge.from_kind, edge.from_id, 'replies_to'::text, 'comment_block'::text, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_id, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.to_kind = 'block' and tuple.kind = 'replies_to' and tuple.from_kind = 'comment'
      and tuple.to_id not like 'ask/%'
    order by tuple.to_id, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and exists (
      select 1 from comments projected
      join comment_tuples_stored cts on cts.comment_id = projected.id
      where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
        and cts.tuples_stored
      offset 0)
  union all
  select edge.from_kind, edge.from_id, 'replies_to'::text, 'ask_block'::text, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_id, tuple.from_id)
           tuple.from_kind,
           tuple.from_id,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.to_kind = 'block' and tuple.kind = 'replies_to' and tuple.from_kind = 'comment'
      and tuple.to_id like 'ask/%'
    order by tuple.to_id, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = edge.from_kind and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and exists (
      select 1 from comments projected
      join comment_tuples_stored cts on cts.comment_id = projected.id
      where projected.node_kind = edge.from_kind and projected.node_address = edge.from_id
        and cts.tuples_stored
      offset 0)
  union all
  select edge.from_kind, edge.from_id, edge.kind, edge.to_kind, edge.to_id, edge.created_at, edge.source_seq
  from (
    select distinct on (tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_id)
           case
             when tuple.from_id like 'comment/%' then 'comment_block'
             when tuple.from_id like 'message/%' then 'message_block'
             when tuple.from_id like 'ask/%' then 'ask_block'
           end as from_kind,
           tuple.from_id,
           tuple.kind,
           tuple.to_kind,
           tuple.to_id,
           tuple.at as created_at,
           tuple.legacy_source_seq as source_seq,
           tuple.asserted
    from graph_tuples tuple
    where tuple.from_kind = 'block' and tuple.to_kind <> 'value'
      and (tuple.from_id like 'comment/%' or tuple.from_id like 'message/%' or tuple.from_id like 'ask/%')
      -- No block states a delivery: the literal proves graph_tuples_current's partial predicate.
      and tuple.kind <> 'delivered_to'
      -- No item's block states a tuple into a person, a session or a role (refs.TargetOf names no
      -- party): the tuple arm's ranges, so a read of one's list drops this arm's search.
      and (tuple.to_kind < 'person' or (tuple.to_kind > 'person' and tuple.to_kind < 'role')
           or (tuple.to_kind > 'role' and tuple.to_kind < 'session') or tuple.to_kind > 'session')
    order by tuple.to_kind, tuple.to_id, tuple.kind, tuple.from_id, tuple.seq desc
  ) edge
  join graph_nodes node on node.kind = 'block' and node.id = edge.from_id
  where edge.asserted and node.state <> 'gone'
    and case edge.from_kind
          when 'comment_block' then case
            when edge.kind = 'part_of' then edge.to_kind = 'comment' and exists (
              select 1 from comment_block_nodes projected
              join comment_blocks held on held.comment_id = projected.comment_id and held.block_id = projected.block_id
              where projected.node_kind = 'block' and projected.node_address = edge.from_id
                and held.position is not null
              offset 0)
            else exists (
              select 1 from comment_block_ref_nodes projected
              join comment_blocks held on held.comment_id = projected.comment_id and held.block_id = projected.block_id
              where projected.node_kind = 'block' and projected.node_address = edge.from_id
                and projected.kind = edge.kind and projected.to_kind = edge.to_kind
                and projected.to_id = edge.to_id and held.position is not null
              offset 0)
          end
          when 'message_block' then case
            when edge.kind = 'part_of' then edge.to_kind = 'message' and exists (
              select 1 from message_block_nodes projected
              join message_blocks held on held.message_id = projected.message_id and held.block_id = projected.block_id
              where projected.node_kind = 'block' and projected.node_address = edge.from_id
                and held.position is not null
              offset 0)
            else exists (
              select 1 from message_block_ref_nodes projected
              join message_blocks held on held.message_id = projected.message_id and held.block_id = projected.block_id
              where projected.node_kind = 'block' and projected.node_address = edge.from_id
                and projected.kind = edge.kind and projected.to_kind = edge.to_kind
                and projected.to_id = edge.to_id and held.position is not null
              offset 0)
          end
          when 'ask_block' then case
            when edge.kind = 'part_of' then edge.to_kind = 'ask' and exists (
              select 1 from ask_block_nodes projected
              join ask_blocks held on held.ask_id = projected.ask_id and held.block_id = projected.block_id
              where projected.node_kind = 'block' and projected.node_address = edge.from_id
                and held.position is not null
              offset 0)
            else exists (
              select 1 from ask_block_ref_nodes projected
              join ask_blocks held on held.ask_id = projected.ask_id and held.block_id = projected.block_id
              where projected.node_kind = 'block' and projected.node_address = edge.from_id
                and projected.kind = edge.kind and projected.to_kind = edge.to_kind
                and projected.to_id = edge.to_id and held.position is not null
              offset 0)
          end
        end;

-- replaces: 20261126050008_graph_edges_one_inbox_and_store_class.up.sql sha256:8c488b6e9341451d473196be2e8834ba13104094482aa61db2b6b08eeb6e5366
-- replaces: 20261126050008_graph_edges_one_inbox_and_store_class.up.sql sha256:d03a852d0893cbd5603eabd0eb2343b763a2ca41a378b5dd0a1e3423afaa9f0d
-- replaces: 20261126050008_graph_edges_one_inbox_and_store_class.up.sql sha256:92ffab826550ba091459909e5e2ed2353bfa7a6e7e5b3e8b95a0a914d7cd3ba8
-- replaces: 20261126050008_graph_edges_one_inbox_and_store_class.up.sql sha256:90413c554986e77f05b1031a34057194a516cf6598c6c0c4c200e7067824ce61
