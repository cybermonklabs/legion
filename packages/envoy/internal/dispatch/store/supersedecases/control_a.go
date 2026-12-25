package supersedecases

func init() {
	Entries["20991231235951_supersede_new_note.up.sql"] = Entry{
		OldRows: "update public.projects set supersede_old_note = 'named' where key = (select min(key) from public.projects)",
		NewRows: "insert into public.supersede_notes select key, 'named' from public.projects order by key limit 1",
		Objects: []Object{
			{
				Name:      "column public.projects.supersede_old_note",
				RemoveSQL: "alter table public.projects drop column if exists supersede_old_note",
				Reason:    "The head uses supersede_notes. The old column stays nullable; its non-null default supplies omitted writes, and its exact-column exception records the scratch L-only reader statements.",
			},
		},
		Exceptions: []Exception{
			{
				Object:   "column public.projects.supersede_other_note",
				Review:   "packages/envoy/internal/dispatch/store/testdata/supersede/control_a_reader.sql#supersede_probe_insert_explicit; fixture compatibility evidence only, not human approval; the independent reviewer must verify the expected outcomes and completeness of the relevant L-only statements",
				Releases: []string{"Every scratch release containing 20991231235950_supersede_old_note.up.sql and not 20991231235951_supersede_new_note.up.sql; this control defines only the reader statements in packages/envoy/internal/dispatch/store/testdata/supersede/control_a_reader.sql"},
				Statements: []Statement{
					{
						Name:         "insert explicit note with sequence",
						SQL:          "insert into public.projects(key, name, default_assignee, supersede_old_note) values ('PRB' || nextval('public.supersede_probe_draw')::text, 'probe project', 'probe@example.test', 'explicit')",
						SourceFile:   "packages/envoy/internal/dispatch/store/testdata/supersede/control_a_reader.sql",
						SourceSymbol: "supersede_probe_insert_explicit",
						WantTag:      "INSERT 0 1",
					},
					{
						Name:         "read explicit note",
						SQL:          "select key, supersede_old_note from public.projects where key = 'PRB100'",
						SourceFile:   "packages/envoy/internal/dispatch/store/testdata/supersede/control_a_reader.sql",
						SourceSymbol: "supersede_probe_read_explicit",
						WantRows:     "[[\"PRB100\",\"explicit\"]]",
					},
					{
						Name:         "insert explicit null with sequence",
						SQL:          "insert into public.projects(key, name, default_assignee, supersede_old_note) values ('PRB' || nextval('public.supersede_probe_draw')::text, 'probe project', 'probe@example.test', null)",
						SourceFile:   "packages/envoy/internal/dispatch/store/testdata/supersede/control_a_reader.sql",
						SourceSymbol: "supersede_probe_insert_null",
						WantTag:      "INSERT 0 1",
					},
					{
						Name:         "read explicit null",
						SQL:          "select key, supersede_old_note from public.projects where key = 'PRB101'",
						SourceFile:   "packages/envoy/internal/dispatch/store/testdata/supersede/control_a_reader.sql",
						SourceSymbol: "supersede_probe_read_null",
						WantRows:     "[[\"PRB101\",null]]",
					},
				},
			},
		},
	}
}
