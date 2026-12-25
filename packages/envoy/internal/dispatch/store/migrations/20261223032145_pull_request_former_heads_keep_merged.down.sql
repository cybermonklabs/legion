create or replace function pull_request_former_heads_close() returns trigger language plpgsql as $$
begin
  delete from pull_request_former_heads f
  where lower(f.repo) = any(check_states_repo_spellings(new.repo)) and f.number = new.number;
  return null;
end $$;
