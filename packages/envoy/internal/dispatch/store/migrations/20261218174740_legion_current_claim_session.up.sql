-- pgmigrate:non-transactional
-- 20261218174740_legion_current_claim_session.up.sql
--
-- The index of the sessions the Legion daemons' claims name, as Dispatch last observed them
-- (legion_current's `claim_session.<role>` rows, legion.ClaimSessionFieldPrefix): the key is the
-- session id the row's value holds, and the predicate the claim-session fields, so it holds one
-- entry for each claim that names a session and none for any other field. legion.SessionProjects
-- reads it, once for each message to a session that a writer who does not see every project
-- sends, to tell which projects' agent the session is; the primary key (project, issue_key, field)
-- serves no read by value.
--
-- It is built `concurrently`, outside the runner's transaction, because legion_current is written
-- by every Legion read and state event (store/README.md, "An index on a large table can be built
-- concurrently"). A failed build leaves an INVALID index of this name on legion_current, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on its next attempt or boot.
create index concurrently if not exists legion_current_claim_session on legion_current ((value #>> '{}'))
    where field like 'claim\_session.%';
