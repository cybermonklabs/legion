-- replaces: 20261101143203_outbox_claim.up.sql sha256:811ce7807b8286f945e6e1defffd8772c8322fa7fbfb5e067dedcbf4b2fbaf99
-- replaces: 20261101143203_outbox_claim.up.sql sha256:b5f56bb4223e4f326c00e9e8979a3183f22aa846ef7394ec2b70f3863cbd9550
-- replaces: 20261101143203_outbox_claim.up.sql sha256:485dca3ce0c7a895ab1d0e324bb7fb6e6498364b1ef93cbcf291c300b0be6bde
create index events_outbox_fresh on events (id)
  where published_at is null and next_attempt_at is null and (payload ->> 'pending') is distinct from 'true';

create index events_outbox_retry on events (next_attempt_at, id)
  where published_at is null and next_attempt_at is not null and (payload ->> 'pending') is distinct from 'true';

create index events_outbox_owner on events (coalesce(issue_key, artifact_id::text, project_key), id)
  where published_at is null and (payload ->> 'pending') is distinct from 'true';

alter table events add column publish_error text;

drop index events_unpublished;
drop index events_unpublished_ready;
