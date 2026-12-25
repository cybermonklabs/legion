prepare supersede_probe_insert_omitted as
insert into public.projects(key, name, default_assignee) values ('PRB' || nextval('public.supersede_probe_draw')::text, 'probe project', 'probe@example.test');
prepare supersede_probe_read_without_error as
select 1 / case when supersede_old_note is null then 1 else 0 end from public.projects where key = 'PRB100';
