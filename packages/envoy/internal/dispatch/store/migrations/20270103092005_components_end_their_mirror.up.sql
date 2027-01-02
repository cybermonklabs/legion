-- 20270102032003_components_end_their_mirror.up.sql
--
-- Takes the triggers between components and component_facts off components. 20270102032004 drops the table. They are two files,
-- since one would lock components and projects together.
--
-- Lock, to the commit: ACCESS EXCLUSIVE on components, for a catalog-only change.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.components in access exclusive mode;
drop trigger components_take_facts on public.components;
drop trigger components_mirror_facts on public.components;
drop trigger components_drop_facts on public.components;
-- squawk-ignore ban-drop-function
drop function public.components_take_facts();
-- squawk-ignore ban-drop-function
drop function public.components_mirror_facts();
-- squawk-ignore ban-drop-function
drop function public.components_drop_facts();
