package supersedecases

func init() {
	const rows = `insert into public.artifact_versions (id, artifact_id, number, markdown, authors, created_at)
select '84270000-0000-4000-8000-000000000001'::uuid, a.id,
coalesce((select max(v.number) from public.artifact_versions v where v.artifact_id = a.id), 0) + 1,
'# Control B version count', '[]'::jsonb, '2026-01-01 00:00:00+00'::timestamptz
from public.artifacts a where a.kind = 'doc' order by a.id limit 1`
	Entries["20991231235952_supersede_version_count_triggers.up.sql"] = Entry{OldRows: rows, NewRows: rows}
}
