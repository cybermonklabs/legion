insert into projects (key,name,default_assignee) values ('HUB','Hub','alice'),('NOISE','Noise','alice') on conflict do nothing;
insert into issues (key,project_key,number,title,status,created_by,rank)
  select 'HUB-1','HUB',1,'The busy issue','in_progress','{"kind":"user","id":"alice"}'::jsonb,'a' union all
  select 'NOISE-'||n,'NOISE',n,'Citing issue '||n,'todo','{"kind":"user","id":"alice"}'::jsonb,'a'||n from generate_series(1,2000) n on conflict do nothing;
insert into artifact_versions (artifact_id,number,authors) select id,1,'[{"kind":"user","id":"alice"}]'::jsonb from artifacts a where project_key in ('HUB','NOISE') and not exists (select from artifact_versions v where v.artifact_id=a.id);
vacuum (analyze);
select 'issues', count(*) from issues;
