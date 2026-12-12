-- 20261206023412_decision_actor_relations.up.sql
-- The graph's canonical author, shared by graphstore.AuthorIsSQL and the owner lookup below.
-- This is graphstore.provedAuthor's order: owner, user, proved own id, then workload. Only a
-- person's id is canonicalized. The request pool supplies the authenticated viewer credential,
-- including verified session proof; the lookup accepts no author/credential parameter.
create function public.dispatch_graph_author(actor jsonb) returns jsonb
language sql immutable parallel safe
as $$
    select case
        when coalesce($1->>'owner', '') <> '' then
            jsonb_build_object('kind', 'person', 'id', public.user_threads_login($1->>'owner'))
        when $1->>'kind' = 'user' and coalesce($1->>'id', '') <> '' then
            jsonb_build_object('kind', 'person', 'id', public.user_threads_login($1->>'id'))
        when coalesce($1->>'id', '') <> '' and
            (coalesce($1->>'kind', '') <> 'session' or coalesce(($1->>'proven')::boolean, false)) then
            jsonb_build_object('kind', coalesce($1->>'kind', ''), 'id',
                case when $1->>'kind' = 'person' then public.user_threads_login($1->>'id') else $1->>'id' end)
        when coalesce($1->>'service', '') <> '' then
            jsonb_build_object('kind', 'service', 'id', $1->>'service')
    end
$$;

-- A visible decision or reading keeps its actor's opaque kind and id even when that session's
-- node is hidden. GT's ordinary two-end policy stays unchanged. This read-only owner lookup
-- admits only decided_by/authored_by out of block/ask nodes. It checks the source's project/party
-- rule AND its author reservation using the request viewer, never an author supplied for lookup.
-- Newest-per-far-end rows are selected before retractions are discarded, then the newest standing
-- actor wins, as decisionread's decider and the reading's author select by seq. The output is
-- only actor kind/id: no target-node read, session title, origin, host, liveness, or arbitrary
-- relation. Both callers stay in the existing request-role statement; no extra statement is sent.
-- Inside SECURITY DEFINER, current_user names the function owner. Identify the request caller
-- by current_setting('role', true), as dispatch_caller_reads_every_row does. Only non-request
-- callers bypass source eligibility; the all-public path still checks author reservation.
-- PUBLIC gains no owner-write path. The functions change only the catalog and roll beside old
-- builds; a rollback leaves them unused.
create function public.dispatch_decision_actor_relations(node_kind text, node_id text, relation text)
returns table (kind text, id text)
language sql stable rows 1 security definer set search_path = pg_catalog, public
as $$
    select held.to_kind, held.to_id
    from (
        select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.seq, t.asserted
        from public.graph_tuples t
        where $1 in ('block', 'ask') and $3 in ('decided_by', 'authored_by')
            and t.from_kind = $1 and t.from_id = $2 and t.kind = $3
            and t.to_kind in ('session', 'person')
            and exists (select 1 from public.graph_nodes n
                where n.kind = $1 and n.id = $2
                    and ((select current_setting('role', true) is distinct from 'dispatch_app')
                        or (public.dispatch_node_visible(n.kind, n.id, n.project_key, n.parties)
                            and (n.visibility <> 'author' or coalesce(
                                public.dispatch_graph_author(n.made_by) =
                                public.dispatch_graph_author(public.dispatch_viewer_credential()), false)))))
        order by t.to_kind, t.to_id, t.seq desc
    ) held
    where held.asserted
    order by held.seq desc limit 1
$$;
