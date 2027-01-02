create or replace function verification_owe_keys(p_keys text[]) returns setof text
language sql stable as $$
  select distinct issue_key from unnest(p_keys) pending(issue_key) where issue_key <> ''
$$;
