-- replaces: 20261206090013_pull_request_heads_ci_record_expires_at.up.sql sha256:a9a1c35bee068c158c7254953a33522c33f1205307787935a342254c21c31eb6
-- replaces: 20261206090013_pull_request_heads_ci_record_expires_at.up.sql sha256:238ca9d836c1bf49c8c8750a25937254be1d4ccdbf80ab1cc3416ea8d1b91930
alter table pull_request_heads
  add column ci_record_expires_at timestamptz,
  add column ci_gave_up_sha text;

create function pull_request_heads_ci_record_expiry() returns trigger language plpgsql as $$
begin
  new.ci_record_expires_at := null;
  return new;
end $$;

create trigger pull_request_heads_ci_record_expiry before update of head_sha on pull_request_heads
  for each row when (new.head_sha is distinct from old.head_sha)
  execute function pull_request_heads_ci_record_expiry();
