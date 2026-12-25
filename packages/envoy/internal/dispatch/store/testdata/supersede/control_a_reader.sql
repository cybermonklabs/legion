prepare supersede_probe_insert_explicit as
insert into public.projects(key, name, default_assignee, supersede_old_note) values ('PRB' || nextval('public.supersede_probe_draw')::text, 'probe project', 'probe@example.test', 'explicit');
prepare supersede_probe_read_explicit as
select key, supersede_old_note from public.projects where key = 'PRB100';
prepare supersede_probe_insert_null as
insert into public.projects(key, name, default_assignee, supersede_old_note) values ('PRB' || nextval('public.supersede_probe_draw')::text, 'probe project', 'probe@example.test', null);
prepare supersede_probe_read_null as
select key, supersede_old_note from public.projects where key = 'PRB101';
