-- Control for slice 2k, not for merge: a key migration's foreign key to a key column this slice
-- adds (issue_components.project_key), which only a flip slice may add, after its guard reads the
-- fill done. TestAnUnfilledRowTakesTheOldWritersUpdates must fail at the member's insert under its
-- unkeyed attachment, refused by this key; TestEveryOneTableMigrationIsItsShape names this file.
create unique index issue_components_control_keys on public.issue_components (issue_key, project_key);
alter table public.issue_component_members add constraint issue_component_members_control_fkey
	foreign key (issue_key, project_key) references public.issue_components (issue_key, project_key) on update cascade not valid;
