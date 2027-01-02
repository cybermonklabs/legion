-- Dispatch advisory locks at a304f0d2cfb3d7dc86955283c1de62c4102db891.
-- On a fresh database migrated at that commit, run from packages/envoy:
-- psql "$DB" -X -q -A -F '|' -v ON_ERROR_STOP=1 -f internal/dispatch/store/advisorystore/testdata/keys_at_base.sql
-- To capture the new rows alone on a database migrated at the newer head, add
-- -v fixture_base=false. Keep the original captures as they are.
-- Line format: row|take mode|scope|inputs|locktype|classid|objid|objsubid|pg_locks.mode
-- Inputs are semicolon-separated name=value pairs (empty for a constant key).
-- A try names its mode 'tried shared' where it takes its key shared; the last column records the lock it granted.
-- For test-hook, pid is this capture's backend PID, not a fixed key to replay.
-- Source paths are relative to packages/envoy. Where a statement has parameters,
-- the fixed arguments below stand in for the base's pgx bindings.

\pset tuples_only on
\set issue ACME-1
\set artifact 00000000-0000-4000-8000-000000000001
\set project ACME
\set login alice
\set email ' Alice@Example.com '
\set group_name release-reviewers
\set session fixture-session
\set root ACME-2
\set repo example/acme
\set lease ci-reconcile

create temporary view fixture_advisory_locks as
select locktype, classid, objid, objsubid, mode
from pg_locks
where pid = pg_backend_pid() and locktype = 'advisory';

\if :{?fixture_base}
\else
\set fixture_base true
\endif
\if :fixture_base

-- internal/dispatch/store/ownerlock.go:26,78-79,137,177-179,184-185
-- public.owner_lock also takes the owner-lock gate, 0x4F574E47, at that commit; each read leaves it out.
prepare fixture_owner_exclusive as
select locked_key, legacy_fleet from public.owner_lock('exclusive', $1, $2::text[], $3, $4) as owner_lock;
prepare fixture_owner_shared as
select locked_key, legacy_fleet from public.owner_lock('shared', $1, $2::text[], $3, $4) as owner_lock;
prepare fixture_owner_tried as
select locked_key, legacy_fleet from public.owner_lock('try', $1, $2::text[], $3, $4) as owner_lock;

begin;
execute fixture_owner_exclusive(0x4F574E52, array['issue:' || :'issue'], 600, 3600) \g /dev/null
select 'owner-lock/issue', 'exclusive', 'transaction', 'issue=' || :'issue', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

begin;
execute fixture_owner_shared(0x4F574E52, array['issue:' || :'issue'], 600, 3600) \g /dev/null
select 'owner-lock/issue', 'shared', 'transaction', 'issue=' || :'issue', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

begin;
execute fixture_owner_tried(0x4F574E52, array['issue:' || :'issue'], 600, 3600) \g /dev/null
select 'owner-lock/issue', 'tried', 'transaction', 'issue=' || :'issue', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

begin;
execute fixture_owner_exclusive(0x4F574E52, array['artifact:' || :'artifact'], 600, 3600) \g /dev/null
select 'owner-lock/artifact', 'exclusive', 'transaction', 'artifact=' || :'artifact', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

begin;
execute fixture_owner_shared(0x4F574E52, array['artifact:' || :'artifact'], 600, 3600) \g /dev/null
select 'owner-lock/artifact', 'shared', 'transaction', 'artifact=' || :'artifact', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

begin;
execute fixture_owner_tried(0x4F574E52, array['artifact:' || :'artifact'], 600, 3600) \g /dev/null
select 'owner-lock/artifact', 'tried', 'transaction', 'artifact=' || :'artifact', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

begin;
execute fixture_owner_exclusive(0x4F574E52, array['project:' || :'project'], 600, 3600) \g /dev/null
select 'owner-lock/project', 'exclusive', 'transaction', 'project=' || :'project', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

begin;
execute fixture_owner_shared(0x4F574E52, array['project:' || :'project'], 600, 3600) \g /dev/null
select 'owner-lock/project', 'shared', 'transaction', 'project=' || :'project', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

begin;
execute fixture_owner_tried(0x4F574E52, array['project:' || :'project'], 600, 3600) \g /dev/null
select 'owner-lock/project', 'tried', 'transaction', 'project=' || :'project', *
from fixture_advisory_locks where classid <> 0x4F574E47;
rollback;

-- internal/dispatch/store/access_rule.go:50,73,97-100
begin;
select count(pg_advisory_xact_lock(hashtext('dispatch-session-owner'), hashtext(lost.login)))
from (select distinct tied.login from unnest(array[:'login']::text[]) as tied (login)
      order by tied.login offset 0) as lost \g /dev/null
select 'session-owner', 'exclusive', 'transaction', 'login=' || :'login', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/access/store.go:704-715; internal/dispatch/events/broker.go:315,321
begin;
with locked as (
    select pg_advisory_xact_lock_shared(hashtext('dispatch-session-owner'), hashtext(:'login'::text))
), written as (
    insert into session_owners (session_id, login)
    select :'session', :'login' from locked
    where not exists (
        select 1 from session_owners recorded where recorded.session_id = :'session' and recorded.login = :'login')
    returning 1
)
select count(*), (select pg_notify('dispatch_session_access_changed', '') from written limit 1) from written \g /dev/null
select 'session-owner', 'shared', 'transaction', 'login=' || :'login' || ';session=' || :'session', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/store/machine_login_revocations.go:53,62
begin;
select pg_advisory_xact_lock(hashtextextended('machine_login_approvals:' || lower(btrim(:'email')), 0)) \g /dev/null
select 'machine-login-approvals', 'exclusive', 'transaction', 'email=' || :'email', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/store/machine_login_revocations.go:53,107
begin;
select pg_try_advisory_xact_lock(hashtextextended('machine_login_approvals:' || lower(btrim(:'email')), 0)) \g /dev/null
select 'machine-login-approvals', 'tried', 'transaction', 'email=' || :'email', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/access/store.go:101
begin;
select pg_advisory_xact_lock(hashtextextended('access_group:' || :'group_name', 0)) \g /dev/null
select 'access-group-name', 'exclusive', 'transaction', 'name=' || :'group_name', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/access/store.go:399
begin;
select pg_advisory_xact_lock(hashtext('dispatch-slack-channel'), 0) \g /dev/null
select 'slack-channels', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/access/store.go:952
begin;
select pg_advisory_xact_lock(hashtext('dispatch-group-owner'), hashtext(:'login')) \g /dev/null
select 'group-owner', 'exclusive', 'transaction', 'owner=' || :'login', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/api/agent_artifacts.go:82
begin;
select pg_advisory_xact_lock(hashtext('agent-artifacts:' || :'session')) \g /dev/null
select 'agent-artifacts', 'exclusive', 'transaction', 'session=' || :'session', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/api/issue_parent.go:173
begin;
select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext(:'project')) \g /dev/null
select 'project-issue-dependencies', 'exclusive', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/api/issue_parent.go:209
begin;
select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0) \g /dev/null
select 'deployment-issue-dependencies', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/api/issue_rank.go:20
begin;
select pg_advisory_xact_lock(hashtext('issue-rank:' || :'project')) \g /dev/null
select 'issue-rank', 'exclusive', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/api/spec_terms.go:55
begin;
select pg_advisory_xact_lock(hashtext('spec-terms:' || :'root')) \g /dev/null
select 'spec-terms', 'exclusive', 'transaction', 'root=' || :'root', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/api/state.go:654,673
begin;
select pg_advisory_xact_lock(0x4D41524B, hashtext(:'login'::text)) \g /dev/null
select 'person-marks', 'exclusive', 'transaction', 'login=' || :'login', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/api/state.go:654,671
begin;
select pg_advisory_xact_lock_shared(0x4D41524B, hashtext(:'login'::text)) \g /dev/null
select 'person-marks', 'shared', 'transaction', 'login=' || :'login', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/api/test_hooks_fanout.go:56,181-184
select pg_try_advisory_lock(0x484F4F4B, pg_backend_pid()) \g /dev/null
select 'test-hook', 'tried', 'session', 'pid=' || pg_backend_pid(), * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- internal/dispatch/dashboard/dashboard.go:40,123
begin;
select pg_advisory_xact_lock_shared(hashtext('dispatch-dashboard-assets')) \g /dev/null
select 'dashboard-assets', 'shared', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/dashboard/dashboard.go:40,293
begin;
select pg_advisory_xact_lock(hashtext('dispatch-dashboard-assets')) \g /dev/null
select 'dashboard-assets', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/delivery/groups.go:147
begin;
select pg_advisory_xact_lock(hashtext('delivery-session-groups')) \g /dev/null
select 'delivery-session-groups', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/docs/copied_asks.go:238,250,300
begin;
select pg_advisory_xact_lock(0x434F5059, hashtext(:'project')) \g /dev/null
select 'project-copies', 'exclusive', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/docs/new_document.go:78
begin;
select pg_advisory_xact_lock(hashtext('project-artifacts:' || :'project')) \g /dev/null
select 'project-artifacts', 'exclusive', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/docs/persistence.go:331; also docs/service.go:2580 under a lock timeout
begin;
select pg_advisory_xact_lock(hashtext(:'artifact')) \g /dev/null
select 'document-room', 'exclusive', 'transaction', 'room=' || :'artifact', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/docs/persistence.go:944; also docs/room_appends.go:210 in the opening batch
select pg_advisory_lock(hashtext(:'artifact')) \g /dev/null
select 'document-room', 'exclusive', 'session', 'room=' || :'artifact', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- internal/dispatch/docs/persistence.go:949
select pg_try_advisory_lock(hashtext(:'artifact')) \g /dev/null
select 'document-room', 'tried', 'session', 'room=' || :'artifact', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- internal/dispatch/duty/exclusive.go:42,48,318
select pg_try_advisory_lock(0x4C4F4F50, hashtext(:'lease')) \g /dev/null
select 'duty-lease', 'tried', 'session', 'lease=' || :'lease', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- internal/dispatch/embedqueue/counts.go:93,248
begin;
select pg_advisory_xact_lock(hashtext('search-coverage-counts')) \g /dev/null
select 'search-coverage-counts', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/files/backfill.go:32,47
select pg_try_advisory_lock(0x4C4547494F4E3532) \g /dev/null
select 'files-backfill', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- internal/dispatch/prioritystore/rank.go:99
begin;
select pg_advisory_xact_lock(hashtext('priority-rank')) \g /dev/null
select 'priority-rank', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/processes/processes.go:83,362,505
begin;
select pg_advisory_xact_lock(0x4450524F43524547) \g /dev/null
select 'process-registry', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/startup/started.go:81,193,277
begin;
select pg_try_advisory_xact_lock(0x44414E4E4F554E43) \g /dev/null
select 'build-announce', 'tried', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- internal/dispatch/store/store.go:314,347
select pg_try_advisory_lock(8150001) \g /dev/null
select 'migration', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- internal/dispatch/store/migrations/0100_delivery_changes.up.sql:31-38,107
begin;
select delivery_change_log('settings', null, null, null, null, null) \g /dev/null
select 'delivery-change-log', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;
\else

-- fbf8cf6f internal/dispatch/legion/store.go:96
prepare fixture_observations as select pg_advisory_xact_lock($1, 0);
begin;
execute fixture_observations(6901) \g /dev/null
\echo '# captured at fbf8cf6f (internal/dispatch/legion/store.go:96)'
select 'legion-observations', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- fbf8cf6f internal/dispatch/store/search_items.go:362
begin;
select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0) \g /dev/null
\echo '# captured at fbf8cf6f (internal/dispatch/store/search_items.go:362)'
select 'search-items', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- 7481eb71 internal/dispatch/delivery/pull_request_heads.go:311
prepare fixture_link_read as
select pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0)) from (values ($2::bigint)) pr(number);
begin;
execute fixture_link_read(:'repo', 7) \g /dev/null
\echo '# captured at 7481eb71 (internal/dispatch/delivery/pull_request_heads.go:311)'
select 'pull-request-link-read', 'exclusive', 'transaction', 'repo=' || :'repo' || ';number=7', * from fixture_advisory_locks;
rollback;

-- 7481eb71 internal/dispatch/mergewindow/evaluator_state.go:76
prepare fixture_post_budget as select pg_advisory_xact_lock($1,hashtext($2));
\set installation 4711
begin;
execute fixture_post_budget(1297568340, :'installation') \g /dev/null
\echo '# captured at 7481eb71 (internal/dispatch/mergewindow/evaluator_state.go:76)'
select 'merge-window-post-budget', 'exclusive', 'transaction', 'installation=' || :'installation', * from fixture_advisory_locks;
rollback;
-- 3dbd603c internal/dispatch/store/migrations/20261203101732_priority_members.up.sql:76-79, the
-- body of priority_members_lock, which store/priority_members_fill.go and the recompute call
begin;
select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-priority-members'), 0) \g /dev/null
\echo '# captured at 3dbd603c (internal/dispatch/store/migrations/20261203101732_priority_members.up.sql:78)'
select 'priority-members', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- dd5508d2 internal/dispatch/store/migrations/20261206010100_priority_members_fields.up.sql:67-74,
-- the body of priority_members_lock_shared, with dispatch.priority_members_exclusive unset
begin;
select priority_members_lock_shared() \g /dev/null
\echo '# captured at dd5508d2 (internal/dispatch/store/migrations/20261206010100_priority_members_fields.up.sql:72)'
select 'priority-members', 'shared', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- 87ea56b8 internal/dispatch/delivery/deploys.go:78, the deploy lock of one program
\set program renderer
begin;
select pg_advisory_xact_lock(hashtextextended('deploy:' || :'repo' || ':' || :'program', 0)) \g /dev/null
\echo '# captured at 87ea56b8 (internal/dispatch/delivery/deploys.go:78)'
select 'deploy-program', 'exclusive', 'transaction', 'repo=' || :'repo' || ';program=' || :'program', * from fixture_advisory_locks;
rollback;

-- e957641d internal/dispatch/store/storetest/server_template.go:50-51,262,368,513, under
-- storetest's production scheme and a template name of its form
\set build_class 'envoy dispatch storetest template build'
\set hold_class 'envoy dispatch storetest template hold'
\set template dispatch_shared_v1_0123456789abcdef_0123456789ab
select pg_advisory_lock(hashtext(:'build_class'), 0) \g /dev/null
\echo '# captured at e957641d (internal/dispatch/store/storetest/server_template.go:368)'
select 'storetest-template-build', 'exclusive', 'session', 'class=' || :'build_class', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

select pg_advisory_lock_shared(hashtext(:'hold_class'), hashtext(:'template')) \g /dev/null
\echo '# captured at e957641d (internal/dispatch/store/storetest/server_template.go:262)'
select 'storetest-template-hold', 'shared', 'session', 'class=' || :'hold_class' || ';template=' || :'template', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

select pg_try_advisory_lock(hashtext(:'hold_class'), hashtext(:'template')) \g /dev/null
\echo '# captured at e957641d (internal/dispatch/store/storetest/server_template.go:513)'
select 'storetest-template-hold', 'tried', 'session', 'class=' || :'hold_class' || ';template=' || :'template', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 5e25760c internal/dispatch/graphstore/lens_catalogue.go:84
\set lens_kind fixture-kind
begin;
select pg_advisory_xact_lock(hashtext('lens-kind:' || :'lens_kind')) \g /dev/null
\echo '# captured at 5e25760c (internal/dispatch/graphstore/lens_catalogue.go:84)'
select 'lens-kind', 'exclusive', 'transaction', 'id=' || :'lens_kind', * from fixture_advisory_locks;
rollback;

select pg_try_advisory_lock(0x5352434849445842) \g /dev/null
\echo '# captured at 6881c83a (internal/dispatch/store/search_indexes.go:171,252)'
select 'search-index-build', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 297b4489 internal/dispatch/store/migrations/20261212052520_meaning_vectors.up.sql:93, the
-- shared take of meaning_vectors_sync, over an owner's kind and id
\set mv_kind issue
\set mv_id ACME-1
begin;
select pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || :'mv_kind' || '/' || split_part(:'mv_id', '#', 1), 0)) \g /dev/null
\echo '# captured at 297b4489 (internal/dispatch/store/migrations/20261212052520_meaning_vectors.up.sql:93)'
select 'meaning-vectors-owner', 'shared', 'transaction', 'kind=' || :'mv_kind' || ';id=' || :'mv_id', * from fixture_advisory_locks;
rollback;

-- 297b4489 internal/dispatch/store/migrations/20261212052520_meaning_vectors.up.sql:527, the
-- try of meaning_vectors_fill_batch for one owner
begin;
select pg_try_advisory_xact_lock(hashtextextended('meaning_vectors:' || :'mv_kind' || '/' || :'mv_id', 0)) \g /dev/null
\echo '# captured at 297b4489 (internal/dispatch/store/migrations/20261212052520_meaning_vectors.up.sql:527)'
select 'meaning-vectors-owner', 'tried', 'transaction', 'kind=' || :'mv_kind' || ';id=' || :'mv_id', * from fixture_advisory_locks;
rollback;

-- 297b4489 internal/dispatch/store/meaning_vectors_indexes.go:16,56, through
-- internal/dispatch/store/search_indexes.go:225
select pg_try_advisory_lock(0x4d56454349445842) \g /dev/null
\echo '# captured at 297b4489 (internal/dispatch/store/meaning_vectors_indexes.go:16,56)'
select 'meaning-vector-index-build', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 297b4489 internal/dispatch/store/meaning_vectors_partitions.go:11,72
begin;
select pg_try_advisory_xact_lock(0x4d56454350415254) \g /dev/null
\echo '# captured at 297b4489 (internal/dispatch/store/meaning_vectors_partitions.go:72)'
select 'meaning-vector-partition', 'tried', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- d1a34bbd internal/dispatch/store/github_snippets.go:271
begin;
select pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0) \g /dev/null
\echo '# captured at d1a34bbd (internal/dispatch/store/github_snippets.go:271)'
select 'github-snippet-cache', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- 5284aea0 internal/dispatch/mergebot/mergebotstore/staging.go:95
prepare fixture_staging_start as select pg_advisory_xact_lock(hashtextextended($1,0));
begin;
execute fixture_staging_start(:'repo') \g /dev/null
\echo '# captured at 5284aea0 (internal/dispatch/mergebot/mergebotstore/staging.go:95)'
select 'merge-bot-staging-start', 'exclusive', 'transaction', 'repo=' || :'repo', * from fixture_advisory_locks;
rollback;

-- 23442222 internal/dispatch/hnswfreeze/freeze.go:35,140, the try of a freeze pass's work guard
select pg_try_advisory_lock(0x46525A45, 0) \g /dev/null
\echo '# captured at 23442222 (internal/dispatch/hnswfreeze/freeze.go:140)'
select 'hnsw-freeze-work', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 23442222 internal/dispatch/hnswfreeze/freezetest/scenarios.go:666, the fixture's hold of the
-- work guard
select pg_advisory_lock(0x46525A45, 0) \g /dev/null
\echo '# captured at 23442222 (internal/dispatch/hnswfreeze/freezetest/scenarios.go:666)'
select 'hnsw-freeze-work', 'exclusive', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 9f63309e internal/dispatch/boardrank/lock.go:27-37,59, the try of the board rank keys of a set
-- of projects, here of one
prepare fixture_issue_ranks_try as with recursive keys as (
		select min(p) as p, hashtext('issue-rank:' || p)::bigint as k,
			row_number() over (order by hashtext('issue-rank:' || p)::bigint) as n
		from unnest($1::text[]) as p group by k
	), tries as (
		select keys.*, pg_try_advisory_xact_lock(k) as granted from keys where n = 1
		union all
		select keys.*, pg_try_advisory_xact_lock(keys.k)
		from tries join keys on keys.n = tries.n + 1 where tries.granted
	)
	select p, k from tries where not granted;
begin;
execute fixture_issue_ranks_try(array[:'project']) \g /dev/null
\echo '# captured at 9f63309e (internal/dispatch/boardrank/lock.go:59)'
select 'issue-rank', 'tried', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;

-- 055ea888 internal/dispatch/store/clickhouse_key.go:16,29 and store.go:611, the try of the
-- ClickHouse migration runner's key
select pg_try_advisory_lock(0x4348534348454D41) \g /dev/null
\echo '# captured at 055ea888 (internal/dispatch/store/store.go:611)'
select 'clickhouse-migration', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 5318b926 internal/dispatch/store/migration_run_key.go, the shared key of a migration run
select pg_advisory_lock_shared(0x4d49475241544553) \g /dev/null
\echo '# captured at 5318b926 (internal/dispatch/store/migration_run_key.go)'
select 'migration-run', 'shared', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- c610ad92 internal/dispatch/store/retired_indexes.go:98,160 and search_indexes.go:258, the try of
-- the index retirement's key
select pg_try_advisory_lock(0x5245544952454958) \g /dev/null
\echo '# captured at c610ad92 (internal/dispatch/store/search_indexes.go:258)'
select 'index-retirement', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- bcd5cc64 internal/dispatch/store/owed_indexes.go:31,228, the try of the owed index build's key
select pg_try_advisory_lock(0x4F57454449445842) \g /dev/null
\echo '# captured at bcd5cc64 (internal/dispatch/store/owed_indexes.go:228)'
select 'owed-index-build', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 848e8ab9 internal/dispatch/refs/kept_counts_worker.go:197, the kept backlink counts' try of the
-- expansion of the pending rows
begin;
select pg_try_advisory_xact_lock(hashtext('backlink_counts'), 0) \g /dev/null
\echo '# captured at 848e8ab9 (internal/dispatch/refs/kept_counts_worker.go:197)'
select 'backlink-counts-expansion', 'tried', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- 848e8ab9 internal/dispatch/refs/kept_counts_worker.go:253,317, the try of an ask's key in the
-- where of the recount's select, over one marked ask; the fill's try of an ask is the same key
\set ask 00000000-0000-4000-8000-000000000002
begin;
select m.target_id from (values (:'ask')) m (target_id) where pg_try_advisory_xact_lock(hashtext('backlink_counts'), hashtext(m.target_id)) \g /dev/null
\echo '# captured at 848e8ab9 (internal/dispatch/refs/kept_counts_worker.go:253)'
select 'backlink-counts-ask', 'tried', 'transaction', 'ask=' || :'ask', * from fixture_advisory_locks;
rollback;

-- 2823edb399 internal/dispatch/store/text_tree_partitions.go:455, an ensure's take of the display
-- tree partition key for its transaction; and text_tree_partitions.go:483, a repair's try of it
-- for its session. One capture line names both, the commit that added the key.
\echo '# captured at 2823edb399 (internal/dispatch/store/text_tree_partitions.go:455)'
begin;
select pg_advisory_xact_lock(0x5454524550415254) \g /dev/null
select 'text-tree-partition', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;
select pg_try_advisory_lock(0x5454524550415254) \g /dev/null
select 'text-tree-partition', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- f4e9cc8c internal/dispatch/store/pool.go:1063, an installation's GraphQL slot in the bulk lane
select pg_advisory_lock(hashtextextended('dispatch/github/graphql:' || :'installation'::bigint::text || ':' || true::boolean::text, 0)) \g /dev/null
\echo '# captured at f4e9cc8c (internal/dispatch/store/pool.go:1063)'
select 'github-graphql-slot', 'exclusive', 'session', 'installation=' || :'installation' || ';bulk=true', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 676475de internal/dispatch/goingrun/lease.go:19,48,139, a worker instance's lock, and run.go:26-27,103
-- and lease.go:88, a person's runs' lock and its try
\set instance worker
begin;
select pg_advisory_xact_lock(hashtextextended('going_agent:' || :'instance', 0)) \g /dev/null
\echo '# captured at 676475de (internal/dispatch/goingrun/lease.go:48)'
select 'going-agent', 'exclusive', 'transaction', 'instance=' || :'instance', * from fixture_advisory_locks;
rollback;
begin;
select pg_advisory_xact_lock(hashtextextended('going_runs:' || :'login', 0)) \g /dev/null
\echo '# captured at 676475de (internal/dispatch/goingrun/run.go:103)'
select 'going-runs', 'exclusive', 'transaction', 'login=' || :'login', * from fixture_advisory_locks;
rollback;
begin;
select pg_try_advisory_xact_lock(hashtextextended('going_runs:' || :'login', 0)) \g /dev/null
select 'going-runs', 'tried', 'transaction', 'login=' || :'login', * from fixture_advisory_locks;
rollback;

-- 884c8e3b internal/dispatch/api/session_moves.go:216, the lock of one session's moves
begin;
select pg_advisory_xact_lock(hashtextextended('session-moves:' || :'session', 0)) \g /dev/null
\echo '# captured at 884c8e3b (internal/dispatch/api/session_moves.go:216)'
select 'session-moves', 'exclusive', 'transaction', 'session=' || :'session', * from fixture_advisory_locks;
rollback;

-- 27881922 internal/dispatch/cievents/lanestart.go:60, the lock of the CI lane's controls
begin;
select pg_advisory_xact_lock(hashtext('ci_lane_controls')) \g /dev/null
\echo '# captured at 27881922 (internal/dispatch/cievents/lanestart.go:60)'
select 'ci-lane-controls', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- 27881922 internal/dispatch/cievents/repair_receipts.go:193, the lock of one receipt debt
\set receipt 1:fixture-receipt
begin;
select pg_advisory_xact_lock(hashtextextended('ci-loss:' || :'receipt', 0)) \g /dev/null
\echo '# captured at 27881922 (internal/dispatch/cievents/repair_receipts.go:193)'
select 'ci-loss', 'exclusive', 'transaction', 'receipt=' || :'receipt', * from fixture_advisory_locks;
rollback;
begin;
select receipt from (values (:'receipt'::text)) as r(receipt)
where pg_try_advisory_xact_lock(hashtextextended('ci-loss:' || receipt, 0)) \g /dev/null
\echo '# captured at 27881922 (source: internal/dispatch/cievents/repair_receipts.go:193, which waits for the key; standalone SQL capture on an isolated database)'
select 'ci-loss', 'tried', 'transaction', 'receipt=' || :'receipt', * from fixture_advisory_locks;
rollback;

-- d53d2670 internal/dispatch/delivery/window_facts.go:551, the lock of a repository's merge-window base
begin;
select pg_advisory_xact_lock(hashtextextended('merge_window_base:' || :'repo', 0)) \g /dev/null
\echo '# captured at d53d2670 (internal/dispatch/delivery/window_facts.go:551)'
select 'merge-window-base', 'exclusive', 'transaction', 'repo=' || :'repo', * from fixture_advisory_locks;
rollback;

-- 5deaf867 internal/dispatch/push/pushstore/subscriptions.go:24-27, the lock of the push waits,
-- which the sender's comparison (push/deliveries.go:24) and an enrollment (subscriptions.go:40)
-- take first in their transactions
begin;
select pg_advisory_xact_lock(hashtextextended('dispatch:push-waits', 0)) \g /dev/null
\echo '# captured at 5deaf867 (internal/dispatch/push/pushstore/subscriptions.go:25)'
select 'push-waits', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- 26dd3ca8 internal/dispatch/store/storetest/runs.go:62-66,108,182,191, the try of a run's key, its
-- 16 hex read as the 8 bytes of one bigint (runKey), by the binary that claims the run and by a
-- sweep, which lets it go after the run's drops; here a run whose key is negative
\set run fedcba9876543210
select ('x' || :'run')::bit(64)::bigint as run_key \gset
select pg_try_advisory_lock(:run_key) \g /dev/null
\echo '# captured at 26dd3ca8 (internal/dispatch/store/storetest/runs.go:108)'
select 'storetest-run', 'tried', 'session', 'key=' || :run_key, * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null

-- 5a587ea0 internal/dispatch/delivery/window_github_readiness_events.go:116-118, the lock of the
-- recorded readiness check runs of one commit, which a status's write (:134) and a subject's read
-- of its head and merge commit (:156,160) take
\set sha 0123456789abcdef0123456789abcdef01234567
begin;
select pg_advisory_xact_lock(hashtextextended('merge-window-readiness-check:' || :'repo' || ':' || :'sha', 0)) \g /dev/null
\echo '# captured at 5a587ea0 (internal/dispatch/delivery/window_github_readiness_events.go:117)'
select 'merge-window-readiness-check', 'exclusive', 'transaction', 'repo=' || :'repo' || ';sha=' || :'sha', * from fixture_advisory_locks;
rollback;

-- e2000570 internal/dispatch/docs/copied_asks.go:193, the try of a project's copied asks that a
-- settlement makes while it holds the document's room
begin;
select pg_try_advisory_xact_lock(0x434F5059, hashtext(:'project')) \g /dev/null
\echo '# captured at e2000570 (internal/dispatch/docs/copied_asks.go:193)'
select 'project-copies', 'tried', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;

\set plan_run 00000000-0000-4000-8000-000000000003
prepare fixture_going_plan_writes as
select pg_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0));
begin;
execute fixture_going_plan_writes(:'plan_run') \g /dev/null
\echo '# captured at cae6f56f (source: internal/dispatch/api/going_plan_caller.go:37; standalone SQL capture on an isolated database)'
select 'going-plan-writes', 'exclusive', 'transaction', 'run=' || :'plan_run', * from fixture_advisory_locks;
rollback;

-- 3d5945b4 internal/dispatch/api/issue_patch.go:1277, the link lock of one GitHub issue that an
-- import's create and a PATCH of external links take
prepare fixture_external_link as
select pg_advisory_xact_lock(hashtextextended('external-link:' || $1, 0));
begin;
execute fixture_external_link(:'repo' || '#7') \g /dev/null
\echo '# captured at 3d5945b4 (internal/dispatch/api/issue_patch.go:1277)'
select 'external-link', 'exclusive', 'transaction', 'link=' || :'repo' || '#7', * from fixture_advisory_locks;
rollback;

-- f620396c internal/dispatch/duty/transaction_lease.go:10, the duty lease that a unit of a duty
-- tries for its transaction alone
begin;
select pg_try_advisory_xact_lock(0x4C4F4F50, hashtext(:'lease')) \g /dev/null
\echo '# captured at f620396c (internal/dispatch/duty/transaction_lease.go:10)'
select 'duty-lease', 'tried', 'transaction', 'lease=' || :'lease', * from fixture_advisory_locks;
rollback;

-- 2f20b6e8 internal/dispatch/api/project_proven_sessions.go:14,21, the lock of one project's
-- proven-sessions setting, which a write of the setting takes exclusive and an issue's status or
-- parent write takes shared
begin;
select pg_advisory_xact_lock(hashtext('dispatch-proven-sessions'), hashtext(:'project')) \g /dev/null
\echo '# captured at 2f20b6e8 (internal/dispatch/api/project_proven_sessions.go:14)'
select 'proven-sessions', 'exclusive', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;
begin;
select pg_advisory_xact_lock_shared(hashtext('dispatch-proven-sessions'), hashtext(:'project')) \g /dev/null
\echo '# captured at 2f20b6e8 (internal/dispatch/api/project_proven_sessions.go:21)'
select 'proven-sessions', 'shared', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;

-- 288e6a65 internal/dispatch/events/raise_ids.go:30, the lock of the event id raise, which a raise
-- tries until no other raise holds it
begin;
select pg_try_advisory_xact_lock(hashtext('dispatch-event-ids')) \g /dev/null
\echo '# captured at 288e6a65 (internal/dispatch/events/raise_ids.go:30)'
select 'event-ids-raise', 'tried', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- 300595b2 internal/dispatch/docs/persistence.go:826,861, the document room's lock that a room
-- writer that does not wait tries for its transaction alone
begin;
select pg_try_advisory_xact_lock(hashtext(:'artifact')) \g /dev/null
\echo '# captured at 300595b2 (internal/dispatch/docs/persistence.go:826,861)'
select 'document-room', 'tried', 'transaction', 'room=' || :'artifact', * from fixture_advisory_locks;
rollback;

-- 993265ea internal/dispatch/delivery/deploys.go:75,78,89, the lock of a repository's set of deploy
-- programs, which a deploy write takes shared before its program's lock and a close whose check of
-- the live deploy names no program takes exclusive
begin;
select pg_advisory_xact_lock_shared(hashtextextended('deploy-program-set:' || :'repo', 0)) \g /dev/null
\echo '# captured at 993265ea (internal/dispatch/delivery/deploys.go:78)'
select 'deploy-program-set', 'shared', 'transaction', 'repo=' || :'repo', * from fixture_advisory_locks;
rollback;
begin;
select pg_advisory_xact_lock(hashtextextended('deploy-program-set:' || :'repo', 0)) \g /dev/null
\echo '# captured at 993265ea (internal/dispatch/delivery/deploys.go:89)'
select 'deploy-program-set', 'exclusive', 'transaction', 'repo=' || :'repo', * from fixture_advisory_locks;
rollback;

-- 993265ea internal/dispatch/delivery/deploys.go:74,92, the deploy lock of one program, which a close
-- that checks the program's live deploy takes shared
begin;
select pg_advisory_xact_lock_shared(hashtextextended('deploy:' || :'repo' || ':' || :'program', 0)) \g /dev/null
\echo '# captured at 993265ea (internal/dispatch/delivery/deploys.go:92)'
select 'deploy-program', 'shared', 'transaction', 'repo=' || :'repo' || ';program=' || :'program', * from fixture_advisory_locks;
rollback;

-- 993265ea internal/dispatch/delivery/repository_branches.go:141,143-146,190-191, the lock of a
-- repository's default branch, which the writes of its pull requests' heads take shared over their
-- repositories in one statement (and pull_request_heads.go:956-962, one repository's) and a write
-- of the branch takes exclusive
begin;
select pg_advisory_xact_lock_shared(hashtextextended('dispatch.repository-default-branch:' || lower(repo), 0))
from (select distinct lower(repo) as repo from unnest(array[:'repo']::text[]) named(repo) order by 1) locked \g /dev/null
\echo '# captured at 993265ea (internal/dispatch/delivery/repository_branches.go:145)'
select 'repository-default-branch', 'shared', 'transaction', 'repo=' || :'repo', * from fixture_advisory_locks;
rollback;
begin;
select pg_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || lower(repo), 0))
from (values (:'repo'::text)) named(repo) \g /dev/null
\echo '# captured at 993265ea (internal/dispatch/delivery/repository_branches.go:190)'
select 'repository-default-branch', 'exclusive', 'transaction', 'repo=' || :'repo', * from fixture_advisory_locks;
rollback;

-- eca6403d internal/dispatch/access/store.go:735-740, the lock of one session that a proof of it
-- takes after its person's session-owner lock
begin;
select pg_advisory_xact_lock(hashtext('dispatch-session-tie'), hashtext(:'session')) \g /dev/null
\echo '# captured at eca6403d (internal/dispatch/access/store.go:739)'
select 'session-tie', 'exclusive', 'transaction', 'session=' || :'session', * from fixture_advisory_locks;
rollback;
select pg_try_advisory_lock(0x44414E4E4F554E43) \g /dev/null
\echo '# captured at 1baa9b820e920b4a1055433da5def41c98ac07cb (internal/dispatch/startup/started.go:430)'
select 'build-announce', 'tried', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock(0x44414E4E4F554E43) \g /dev/null

-- 4a975a39f108 internal/dispatch/api/core/issue_parent.go:120, the deployment's dependency lock, shared
begin;
select pg_advisory_xact_lock_shared(hashtext('dispatch-issue-dependencies-deployment'), 0) \g /dev/null
\echo '# captured at 4a975a39f108 (source: internal/dispatch/api/core/issue_parent.go:120, which takes the key exclusive; standalone SQL capture on an isolated database)'
select 'deployment-issue-dependencies', 'shared', 'transaction', '', * from fixture_advisory_locks;
rollback;

-- 4a975a39f108, the lock of one issue tree, named by its root, which that commit's code does not take
begin;
select pg_catalog.pg_advisory_xact_lock(0x54524545, pg_catalog.hashtext(:'root')) \g /dev/null
\echo '# captured at 4a975a39f108 (standalone SQL capture on an isolated database)'
select 'dependency-tree', 'exclusive', 'transaction', 'root=' || :'root', * from fixture_advisory_locks;
rollback;
begin;
select pg_catalog.pg_advisory_xact_lock_shared(0x54524545, pg_catalog.hashtext(:'root')) \g /dev/null
select 'dependency-tree', 'shared', 'transaction', 'root=' || :'root', * from fixture_advisory_locks;
rollback;

begin;
select pg_advisory_xact_lock(hashtextextended('issue-create-external:' || :'repo' || '#7', 0)) \g /dev/null
\echo '# captured at e54d6530 (internal/dispatch/api/opening_pull_request.go:60)'
select 'issue-create-external', 'exclusive', 'transaction', 'reference=' || :'repo' || '#7', * from fixture_advisory_locks;
rollback;
begin;
select pg_try_advisory_xact_lock(hashtext('dispatch-recipients-catch-up'), 0) \g /dev/null
\echo '# captured at e54d6530 (internal/dispatch/store/event_recipients_catch_up.go:266)'
select 'recipients-catch-up', 'tried', 'transaction', '', * from fixture_advisory_locks;
rollback;
begin;
select pg_try_advisory_xact_lock_shared(hashtextextended('pull-request-link-read:' || lower(:'repo') || '#7', 0)) \g /dev/null
\echo '# captured at e54d6530 (internal/dispatch/api/workflow_tasks.go:1061)'
select 'pull-request-link-read', 'tried shared', 'transaction', 'repo=' || :'repo' || ';number=7', * from fixture_advisory_locks;
rollback;
-- 3925a28f internal/dispatch/store/meaning_vectors_graph_build.go:39,46, the meaning graph builds'
-- key, which each graph build's connection holds shared for its session
select pg_catalog.pg_advisory_lock_shared(0x4d47524150484244::pg_catalog.int8) \g /dev/null
\echo '# captured at 3925a28f (internal/dispatch/store/meaning_vectors_graph_build.go:39,46)'
select 'meaning-graph-builds', 'shared', 'session', '', * from fixture_advisory_locks;
select pg_advisory_unlock_all() \g /dev/null
-- 3925a28f internal/dispatch/store/migrations/20261222230001_meaning_vectors_readable_copies.up.sql:91,
-- the wait of meaning_vectors_delete_copies for each owner whose copies it deletes
begin;
select pg_advisory_xact_lock(hashtextextended('meaning_vectors:' || :'mv_kind' || '/' || :'mv_id', 0)) \g /dev/null
\echo '# captured at 3925a28f (internal/dispatch/store/migrations/20261222230001_meaning_vectors_readable_copies.up.sql:91)'
select 'meaning-vectors-owner', 'exclusive', 'transaction', 'kind=' || :'mv_kind' || ';id=' || :'mv_id', * from fixture_advisory_locks;
rollback;
-- ac6d4737 internal/dispatch/store/key_fill_turn.go:15,34, the turn of a batch of the key fill
begin;
select pg_try_advisory_xact_lock(8150071::pg_catalog.int8) \g /dev/null
\echo '# captured at ac6d4737 (internal/dispatch/store/key_fill_turn.go:15,34)'
select 'key-fill-batch-turn', 'tried', 'transaction', '', * from fixture_advisory_locks;
rollback;
-- ac6d4737 internal/dispatch/store/key_fill_turn.go:46, the batch's shared try of the migration key
begin;
select pg_try_advisory_xact_lock_shared(8150001::pg_catalog.int8) \g /dev/null
\echo '# captured at ac6d4737 (internal/dispatch/store/key_fill_turn.go:46)'
select 'migration', 'tried shared', 'transaction', '', * from fixture_advisory_locks;
rollback;
-- a5f526c0 internal/dispatch/store/session_use.go:16-18,27, a session's first-use lock
begin;
select pg_advisory_xact_lock(0x53455353, hashtext(:'session'::text)) \g /dev/null
\echo '# captured at a5f526c0 (internal/dispatch/store/session_use.go:16-18,27)'
select 'session-first-use', 'exclusive', 'transaction', 'session=' || :'session', * from fixture_advisory_locks;
rollback;
-- ac6d4737 internal/dispatch/store/session_use.go:32-33, a key fill batch's try of the first-use
-- keys of the sessions it fills
begin;
select coalesce(bool_and(pg_try_advisory_xact_lock(0x53455353, hashtext(named.session))), true)
from (select distinct unnest(array[:'session']::text[]) as session) named \g /dev/null
\echo '# captured at ac6d4737 (internal/dispatch/store/session_use.go:32-33)'
select 'session-first-use', 'tried', 'transaction', 'session=' || :'session', * from fixture_advisory_locks;
rollback;
-- 6a8d472f internal/dispatch/store/migrations/20261230165500_node_changed_event_keys.up.sql:82,
-- events_row_security_stamp's shared take of the first-use key of a session with no row
begin;
select pg_advisory_xact_lock_shared(1397052243, hashtext(:'session'::text)) \g /dev/null
\echo '# captured at 6a8d472f (internal/dispatch/store/migrations/20261230165500_node_changed_event_keys.up.sql:82)'
select 'session-first-use', 'shared', 'transaction', 'session=' || :'session', * from fixture_advisory_locks;
rollback;
-- 969fb0aa internal/dispatch/embedqueue/upkeep_recount.go:128, the search upkeep recount's try
begin;
select pg_try_advisory_xact_lock(hashtext('search-upkeep-recount')) \g /dev/null
\echo '# captured at 969fb0aa (internal/dispatch/embedqueue/upkeep_recount.go:128)'
select 'search-upkeep-recount', 'tried', 'transaction', '', * from fixture_advisory_locks;
rollback;
-- 316a5f91 internal/dispatch/legion/fence.go:54-55,280,339, a raise's shared take of the fence's
-- activation lock
begin;
select pg_advisory_xact_lock_shared(0x46454E41, 0) \g /dev/null
\echo '# captured at 316a5f91 (internal/dispatch/legion/fence.go:54-55,280,339)'
select 'legion-fence-activation', 'shared', 'transaction', '', * from fixture_advisory_locks;
rollback;
-- 316a5f91 internal/dispatch/store/migrations/20261202165325_legion_fences.up.sql:126,
-- legion_fence_activation's exclusive take of the activation lock
begin;
select pg_catalog.pg_advisory_xact_lock(1178947137, 0) \g /dev/null
\echo '# captured at 316a5f91 (internal/dispatch/store/migrations/20261202165325_legion_fences.up.sql:126)'
select 'legion-fence-activation', 'exclusive', 'transaction', '', * from fixture_advisory_locks;
rollback;
-- 316a5f91 internal/dispatch/legion/fence.go:42,281,352, a raise's exclusive take of its project's
-- gate
begin;
select pg_advisory_xact_lock(0x46454E43, hashtext(:'project'::text)) \g /dev/null
\echo '# captured at 316a5f91 (internal/dispatch/legion/fence.go:42,281,352)'
select 'legion-fence-gate', 'exclusive', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;
-- 316a5f91 internal/dispatch/legion/fence.go:42,159, a daemon write's shared take of its project's
-- gate in the step before its commit
begin;
select pg_advisory_xact_lock_shared(0x46454E43, hashtext(:'project'::text)) \g /dev/null
\echo '# captured at 316a5f91 (internal/dispatch/legion/fence.go:42,159)'
select 'legion-fence-gate', 'shared', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;
-- a2ce8e9a internal/dispatch/store/turn.go:716-717,887-898, a turn's opening's shared try of the
-- owners it takes shared (LockOwnersShared)
begin;
select listed.lock_key from pg_catalog.unnest(array['issue:' || :'issue']::text[]) as listed(lock_key)
	where pg_catalog.pg_try_advisory_xact_lock_shared(0x4F574E52, pg_catalog.hashtext(listed.lock_key)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:716-717,887-898)'
select 'owner-lock/issue', 'tried shared', 'transaction', 'issue=' || :'issue', * from fixture_advisory_locks;
rollback;
begin;
select listed.lock_key from pg_catalog.unnest(array['artifact:' || :'artifact']::text[]) as listed(lock_key)
	where pg_catalog.pg_try_advisory_xact_lock_shared(0x4F574E52, pg_catalog.hashtext(listed.lock_key)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:716-717,887-898)'
select 'owner-lock/artifact', 'tried shared', 'transaction', 'artifact=' || :'artifact', * from fixture_advisory_locks;
rollback;
begin;
select listed.lock_key from pg_catalog.unnest(array['project:' || :'project']::text[]) as listed(lock_key)
	where pg_catalog.pg_try_advisory_xact_lock_shared(0x4F574E52, pg_catalog.hashtext(listed.lock_key)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:716-717,887-898)'
select 'owner-lock/project', 'tried shared', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;
-- a2ce8e9a internal/dispatch/store/turn.go:589-600,887-898, a turn's opening's try of the advisory
-- keys it takes (LockAdvisory, LockAdvisories, LockAdvisoriesShared), here of the key of
-- internal/dispatch/api/core/documentkit/agent_artifacts.go:16
begin;
select listed.arg from pg_catalog.unnest(array[:'session']::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(hashtext('agent-artifacts:' || listed.arg)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:589-600,887-898; internal/dispatch/api/core/documentkit/agent_artifacts.go:16)'
select 'agent-artifacts', 'tried', 'transaction', 'session=' || :'session', * from fixture_advisory_locks;
rollback;
-- the key of internal/dispatch/docs/new_document.go:91
begin;
select listed.arg from pg_catalog.unnest(array[:'project']::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(hashtext('project-artifacts:' || listed.arg)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:589-600,887-898; internal/dispatch/docs/new_document.go:91)'
select 'project-artifacts', 'tried', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;
-- the key of internal/dispatch/api/going/going_plan_caller.go:52
\set plan_run 00000000-0000-4000-8000-000000000003
begin;
select listed.arg from pg_catalog.unnest(array[:'plan_run']::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(hashtextextended('going_plan_writes:' || listed.arg, 0)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:589-600,887-898; internal/dispatch/api/going/going_plan_caller.go:52)'
select 'going-plan-writes', 'tried', 'transaction', 'run=' || :'plan_run', * from fixture_advisory_locks;
rollback;
-- the key of internal/dispatch/store/lock_sql.go:16-20,24-26 (delivery/pull_request_heads.go:1050,
-- delivery/stored_attribution.go:563)
begin;
select listed.arg from pg_catalog.unnest(array[lower(:'repo') || '#7']::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower(listed.arg), 0)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:589-600,887-898; internal/dispatch/store/lock_sql.go:20)'
select 'pull-request-link-read', 'tried', 'transaction', 'repo=' || :'repo' || ';number=7', * from fixture_advisory_locks;
rollback;
-- the key of internal/dispatch/delivery/repository_branches.go:181, which the write of the branch
-- takes exclusive (:258) and a head write shared (:192)
begin;
select listed.arg from pg_catalog.unnest(array[lower(:'repo')]::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || lower(listed.arg), 0)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:589-600,887-898; internal/dispatch/delivery/repository_branches.go:181,258)'
select 'repository-default-branch', 'tried', 'transaction', 'repo=' || :'repo', * from fixture_advisory_locks;
rollback;
begin;
select listed.arg from pg_catalog.unnest(array[lower(:'repo')]::text[]) as listed(arg)
	where pg_try_advisory_xact_lock_shared(hashtextextended('dispatch.repository-default-branch:' || lower(listed.arg), 0)) \g /dev/null
\echo '# captured at a2ce8e9a (internal/dispatch/store/turn.go:589-600,887-898; internal/dispatch/delivery/repository_branches.go:181,192)'
select 'repository-default-branch', 'tried shared', 'transaction', 'repo=' || :'repo', * from fixture_advisory_locks;
rollback;

-- 77b6bcfc3ada, the lock of one item of the command bar, which that commit's code does not take
\set item 30000000-0000-4000-8000-000000000001
begin;
select pg_advisory_xact_lock(hashtextextended('interaction:' || :'item', 0)) \g /dev/null
\echo '# captured at 77b6bcfc3ada (standalone SQL capture on an isolated database)'
select 'command-bar-item', 'exclusive', 'transaction', 'item=' || :'item', * from fixture_advisory_locks;
rollback;

-- a5f526c0 internal/dispatch/store/migrations/20261229080224_retained_search_maintenance.up.sql:7,
-- the lock of one issue's search coverage row, which search_coverage_issue_refresh takes
begin;
select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('search-coverage-issue'), pg_catalog.hashtext(:'issue')) \g /dev/null
\echo '# captured at a5f526c0 (internal/dispatch/store/migrations/20261229080224_retained_search_maintenance.up.sql:7; standalone SQL capture on an isolated database)'
select 'search-coverage-issue', 'exclusive', 'transaction', 'issue=' || :'issue', * from fixture_advisory_locks;
rollback;
-- the key of internal/dispatch/api/access/project_proven_sessions.go:16, which a turn's opening tries
begin;
select listed.arg from pg_catalog.unnest(array[:'project']::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(hashtext('dispatch-proven-sessions'), hashtext(listed.arg)) \g /dev/null
\echo '# captured at dfad8d55 (internal/dispatch/store/turn.go:614-617,909-913; internal/dispatch/api/access/project_proven_sessions.go:16-17)'
select 'proven-sessions', 'tried', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;

-- 072ce90e internal/dispatch/githubsend/allowances.go:86-90, the locks of the GitHub send shares
\set share commit-pulls:4711
begin;
select pg_advisory_xact_lock(hashtext('github_send_allowances'), locks.h)
	from (select distinct hashtext(k) as h from unnest(array[:'share']::text[]) as k order by h) as locks \g /dev/null
\echo '# captured at 072ce90e (internal/dispatch/githubsend/allowances.go:86-90)'
select 'github-send-allowances', 'exclusive', 'transaction', 'share=' || :'share', * from fixture_advisory_locks;
rollback;

-- c67bbc91ab6a, the lock of one session and of one person that person_nodes_lock takes
-- (internal/dispatch/store/migrations/20261231213000_person_nodes.up.sql), which that commit's code
-- does not take
begin;
select pg_advisory_xact_lock(hashtext('person-nodes-session'), hashtext(:'session') & 255) \g /dev/null
\echo '# captured at c67bbc91ab6a (standalone SQL capture on an isolated database)'
select 'person-nodes-session', 'exclusive', 'transaction', 'value=' || :'session', * from fixture_advisory_locks;
rollback;
begin;
select pg_advisory_xact_lock(hashtext('person-nodes-person'), hashtext(:'login') & 255) \g /dev/null
select 'person-nodes-person', 'exclusive', 'transaction', 'value=' || :'login', * from fixture_advisory_locks;
rollback;

-- 72e6d200 internal/dispatch/store/turn.go:851-852 and turn_statements.go:107-117, a turn's
-- opening's try of the advisory keys it takes, here of the key of
-- internal/dispatch/api/issues/issuekit/issue_patch_links.go:74
begin;
select listed.arg from pg_catalog.unnest(array[:'repo' || '#7']::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(hashtextextended('external-link:' || listed.arg, 0)) \g /dev/null
\echo '# captured at 72e6d200 (internal/dispatch/store/turn.go:851-852; internal/dispatch/store/turn_statements.go:107-117; internal/dispatch/api/issues/issuekit/issue_patch_links.go:74)'
select 'external-link', 'tried', 'transaction', 'link=' || :'repo' || '#7', * from fixture_advisory_locks;
rollback;
-- the key of internal/dispatch/api/issues/issuekit/opening_pull_request.go:57
begin;
select listed.arg from pg_catalog.unnest(array[:'repo' || '#7']::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(hashtextextended('issue-create-external:' || listed.arg, 0)) \g /dev/null
\echo '# captured at 72e6d200 (internal/dispatch/store/turn.go:851-852; internal/dispatch/store/turn_statements.go:107-117; internal/dispatch/api/issues/issuekit/opening_pull_request.go:57)'
select 'issue-create-external', 'tried', 'transaction', 'reference=' || :'repo' || '#7', * from fixture_advisory_locks;
rollback;
-- the key of internal/dispatch/api/core/state.go:22-27, which a change of the marks tries exclusive
-- and a write beside the Inbox shared
begin;
select listed.arg from pg_catalog.unnest(array[:'login']::text[]) as listed(arg)
	where pg_try_advisory_xact_lock(1296126539, hashtext(listed.arg)) \g /dev/null
\echo '# captured at 72e6d200 (internal/dispatch/store/turn.go:851-852; internal/dispatch/store/turn_statements.go:107-117; internal/dispatch/api/core/state.go:22-27)'
select 'person-marks', 'tried', 'transaction', 'login=' || :'login', * from fixture_advisory_locks;
rollback;
begin;
select listed.arg from pg_catalog.unnest(array[:'login']::text[]) as listed(arg)
	where not pg_try_advisory_xact_lock_shared(1296126539, hashtext(listed.arg)) \g /dev/null
\echo '# captured at 72e6d200 (internal/dispatch/store/turn.go:851-852; internal/dispatch/store/turn_statements.go:107-117; internal/dispatch/api/core/state.go:22-27)'
select 'person-marks', 'tried shared', 'transaction', 'login=' || :'login', * from fixture_advisory_locks;
rollback;
-- the key of internal/dispatch/api/core/sightkit/project_proven_sessions.go:13-15, which an issue's
-- status or parent write tries shared
begin;
select listed.arg from pg_catalog.unnest(array[:'project']::text[]) as listed(arg)
	where not pg_try_advisory_xact_lock_shared(hashtext('dispatch-proven-sessions'), hashtext(listed.arg)) \g /dev/null
\echo '# captured at 72e6d200 (internal/dispatch/store/turn.go:851-852; internal/dispatch/store/turn_statements.go:107-117; internal/dispatch/api/core/sightkit/project_proven_sessions.go:13-15)'
select 'proven-sessions', 'tried shared', 'transaction', 'project=' || :'project', * from fixture_advisory_locks;
rollback;
\endif
