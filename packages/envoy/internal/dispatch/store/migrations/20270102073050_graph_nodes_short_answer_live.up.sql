-- pgmigrate:non-transactional
-- Find the live short answers by time, and those of one person, without a read of any other node.
--
-- While an answer is written, the server asks again and again whether its person has asked a newer one
-- (shortCardStopQuery), and the sweep lists the live answers in each pass. The condition names no kind, and the reads
-- name none either (graphstore.LiveRunsSQL). A read that names the kind also fits graph_nodes_pkey, and with statistics
-- from a time of few answers Postgres then reads every interaction. The second key is the expression of
-- graphstore.CardPersonSQL: Postgres tests the person in the index only while the two are the same.
create index concurrently if not exists graph_nodes_short_answer_live
    on graph_nodes (made_at, (coalesce(lower(btrim(case when made_by ->> 'kind' = 'user' then made_by ->> 'id' else made_by ->> 'owner' end,
        E' \t\n\x0b\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000') collate "C"),
        coalesce(made_by ->> 'kind', '') || ':' || coalesce(made_by ->> 'id', ''))))
    where attributes->>'source' = 'going_requests' and state <> 'gone';
