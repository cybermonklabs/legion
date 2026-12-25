prepare supersede_probe_insert_omitted as
insert into public.projects(key, name, default_assignee) values ('PRB' || nextval('public.supersede_probe_draw')::text, 'probe project', 'probe@example.test');
prepare supersede_probe_read_omitted as
select key, supersede_old_note from public.projects where key = 'PRB100';
