-- Only migrations write these type nodes. Primary-key updates move the eight
-- type versions from 15 to 16 and the two still-staged elements, plan_role and
-- check/ci_repo, to creatable_since 17, over what
-- 20261201193844_graph_supertags_version_15 left on them, and on ask what
-- 20261203111020_graph_supertags_ask_waits_on_person left. No existing content changes.
select 0
