insert into people (email) values ('person-seed') on conflict do nothing;
    update events set actor = actor || jsonb_build_object('owner', 'person-seed')
    where type = 'project.created' and coalesce(actor->>'kind', '') <> 'user'
      and coalesce(actor->>'owner', '') = ''