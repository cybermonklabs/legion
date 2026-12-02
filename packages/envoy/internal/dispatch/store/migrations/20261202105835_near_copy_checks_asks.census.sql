-- 20261202105835 adds kind, ask_id, artifact_id and restricted_candidates to near_copy_checks,
-- replaces the spec and issue_key checks with kind-aware ones, and widens read_stage to admit
-- 'decisions'. Every existing row takes kind = 'issue' and restricted_candidates = '[]' from
-- their constant defaults, holds ask_id and artifact_id null, and already satisfies the widened
-- constraints. Every subcommand is catalog-only (add column with constant default or no default,
-- drop constraint without cascade, add constraint ... check ... not valid), so no existing row is
-- refused or rewritten.
select 0;
