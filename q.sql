set local statement_timeout = '25s';
select 'projects', count(*) filter (where 'decisions' = any(gated_steps)), count(*) from projects;
select 'design_gates', count(*) filter (where step = 'decisions'), count(*) from design_gates;
select 'artifacts.role', count(*) from artifacts where role = 'decisions';
select 'project events', count(*) filter (where e.payload->'gated_steps' ? 'decisions'), count(*) from projects p join events e on e.project_key = p.key and e.type in ('project.created','project.updated');
