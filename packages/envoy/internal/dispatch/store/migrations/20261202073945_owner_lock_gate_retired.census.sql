-- Count the protocol-0 process and build rows that would hold off the migration.
-- These tables and columns shipped in earlier releases: 0135_server_processes,
-- 0136_dashboard_assets, 20261115100924_server_processes_owner_lock_protocol,
-- and 20261115200014_owner_lock_legacy_gate. A database can still be on the release without
-- 20261130115613_dashboard_builds_last_live. Read a missing last_live_at as null, exactly
-- what that migration adds before the boot guard can read it.
select (select pg_catalog.count(*) from public.server_processes
        where owner_lock_protocol = 0 and heartbeat_at > pg_catalog.now() - interval '70 minutes')
     + (select pg_catalog.count(*) from public.dashboard_builds as b
        where owner_lock_protocol = 0
          and (pg_catalog.to_jsonb(b)->>'last_live_at')::timestamptz > pg_catalog.now() - interval '1 hour');
