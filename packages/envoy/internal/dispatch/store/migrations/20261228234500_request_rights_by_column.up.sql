-- people holds each person's sign-in token and github_connections each person's GitHub tokens, all of them sealed. No request
-- reads one, so a request gets rights on the columns that its statements name and on no other. To lock a row it needs the right
-- to change one column of it. In github_connections that is updated_at, which nothing decides by.
revoke select, insert, update, delete on public.people, public.github_connections from dispatch_app;
grant select (email, name, member_kind), update (member_kind) on public.people to dispatch_app;
grant select (issuer, subject, github_user_id, connection_generation, token_generation, state, access_expires_at), update (updated_at)
  on public.github_connections to dispatch_app;
