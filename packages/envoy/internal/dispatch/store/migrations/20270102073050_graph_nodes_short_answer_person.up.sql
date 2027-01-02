-- pgmigrate:non-transactional
-- Find a newer short answer of one person without a read of the live answers of all others.
--
-- While an answer is written, the server asks again and again whether its person has asked a newer one
-- (shortCardStopQuery). The first key is the expression that the view going_request_nodes gives as card_person. Postgres
-- uses the index only while the two are the same. The condition is the one of graph_nodes_interaction_live, so an answer
-- leaves both indexes when it is gone.
create index concurrently if not exists graph_nodes_short_answer_person
    on public.graph_nodes ((
        coalesce(lower(btrim(case when made_by ->> 'kind' = 'user' then made_by ->> 'id' else made_by ->> 'owner' end,
            E' \t\n\x0b\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000') collate "C"),
            coalesce(made_by ->> 'kind', '') || ':' || coalesce(made_by ->> 'id', ''))),
        made_at)
    where kind = 'interaction' and state <> 'gone' and attributes ->> 'source' = 'going_requests';
