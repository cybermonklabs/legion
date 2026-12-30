-- The time a link of the connection completed: CompleteLink writes clock_timestamp() in the
-- statement that stores the link's tokens, and no other write sets it. A refresh, an unlink and the
-- end of a grant leave it. A revocation the intake parked (store.GitHubAuthorityChange's
-- ConnectionsWrittenBy) compares the time of the park to it, not to updated_at, which a refresh
-- also moves. Each connection that exists before this migration holds null, and such a revocation
-- counts null as linked before the park, so it ends that connection.
-- A nullable column with no default and no constraint is a catalog change that refuses and
-- rewrites no row, under github_connections' ACCESS EXCLUSIVE lock for milliseconds. The release
-- before neither reads nor writes it, so a link that release completes leaves it null or at the
-- time of an earlier link. A parked revocation then ends that connection unless the earlier link
-- came after the park, also when the later link came after the park: that fails closed.
-- An image rollback leaves this additive column in place; no down migration is needed.
-- dispatch_reader reads the column, since it holds no credential.
alter table github_connections add column linked_at timestamptz;
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (linked_at) on public.github_connections to dispatch_reader;
end
$$;
