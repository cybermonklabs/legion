-- 20270101182001_components_hold_their_facts.down.sql: the way back from the migration of the same version. Run it once no
-- process serves a build that reads the three columns of components. component_facts holds each value of them.
set local lock_timeout = '500ms';

lock table public.component_facts, public.components in share row exclusive mode nowait;

drop trigger component_facts_mirror on public.component_facts;
drop trigger components_drop_facts on public.components;
drop trigger components_mirror_facts on public.components;
drop trigger components_take_facts on public.components;
drop function public.component_facts_mirror();
drop function public.components_drop_facts();
drop function public.components_mirror_facts();
drop function public.components_take_facts();

delete from schema_migrations where version = 20270101182001;
