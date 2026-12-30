package store

import "testing"

func init() {
	registerRowSecurityKeyCases(askAttachmentsSurface, askAttachmentKeyCases)
}

func askAttachmentKeyCases(*testing.T, *Store) []rowSecurityKeyCase {
	return []rowSecurityKeyCase{{
		Name:                  "ask-attachments",
		Tables:                []string{"ask_attachments"},
		MoveNotApplicable:     "No request gives an ask another issue or document, so the record of what it attaches keeps the project it was written with.",
		WriteOldNotApplicable: "No build before 20261230082337_ask_attachments has the table, so none writes a row of it without its key.",
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into asks (issue_key, author, question)
				select key, '{"kind":"user","id":"carol"}', 'Which reference holds?' from issues where key in ('KEYCASE-1', 'KEYCASE-2')`)
			contentExec(t, database, `insert into ask_attachments (ask_id, ref)
				select id, 'dispatch://' || issue_key || '/spec' from asks where issue_key in ('KEYCASE-1', 'KEYCASE-2')`)
			// The statement of asks.queueAttachments, which replaces the record of an ask that holds one.
			contentExec(t, database, `insert into ask_attachments (ask_id, ref, footer_at, pictures, pictures_at)
				select id, 'dispatch://KEYCASE-1/spec#b-later', 7, array['![ridge](dispatch://KEYCASE-1/artifact/ridge-png@v1)'], 40
				from asks where issue_key = 'KEYCASE-1'
				on conflict (ask_id) do update set ref = excluded.ref, footer_at = excluded.footer_at,
					pictures = excluded.pictures, pictures_at = excluded.pictures_at`)
		},
		Verify: func(t *testing.T, database *Store, _ string) {
			for project, want := range map[string]string{
				"SEEDA": "KEYCASE-1 dispatch://KEYCASE-1/spec#b-later 7 1 40",
				"SEEDB": "KEYCASE-2 dispatch://KEYCASE-2/spec - 0 -",
			} {
				contentWant(t, database, `select coalesce(string_agg(a.issue_key || ' ' || r.ref || ' ' || coalesce(r.footer_at::text, '-') || ' ' ||
						cardinality(r.pictures) || ' ' || coalesce(r.pictures_at::text, '-'), ',' order by a.issue_key), '')
					from ask_attachments r join asks a on a.id = r.ask_id where r.project_key = '`+project+`'`, want)
			}
		},
	}}
}
