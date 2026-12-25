package supersedecases

func init() {
	Entries["20991231235952_supersede_new_note.up.sql"] = Entry{
		OldRows: "update public.projects set supersede_old_note = 'named' where key = (select min(key) from public.projects)",
		NewRows: "insert into public.supersede_notes select key, 'named' from public.projects order by key limit 1",
		Objects: []Object{
			{
				Name:      "column public.projects.supersede_old_note",
				RemoveSQL: "alter table public.projects drop column if exists supersede_old_note",
				Reason:    "The nullable old column has no default and the head uses supersede_notes instead.",
			},
		},
	}
}
