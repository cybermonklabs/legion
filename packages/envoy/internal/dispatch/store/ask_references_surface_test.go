package store

import "testing"

func init() {
	registerRowSecurityKeyCases(askReferencesSurface, askReferenceKeyCases)
}

func askReferenceKeyCases(*testing.T, *Store) []rowSecurityKeyCase {
	return []rowSecurityKeyCase{{
		Name:                  "ask-question-references",
		Tables:                []string{"ask_question_refs"},
		MoveNotApplicable:     "No request gives an ask another issue or document, so the reference of its question keeps the project it was written with.",
		WriteOldNotApplicable: "No build before 20261230082337_ask_question_refs has the table, so none writes a row of it without its key.",
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			contentExec(t, database, `insert into asks (issue_key, author, question)
				select key, '{"kind":"user","id":"carol"}', 'Which reference holds?' from issues where key in ('KEYCASE-1', 'KEYCASE-2')`)
			contentExec(t, database, `insert into ask_question_refs (ask_id, target)
				select id, 'dispatch://' || issue_key || '/spec' from asks where issue_key in ('KEYCASE-1', 'KEYCASE-2')`)
			// The statement of asks.queueQuestionRef, which replaces the reference of an ask that holds one.
			contentExec(t, database, `insert into ask_question_refs (ask_id, target, footer_at)
				select id, 'dispatch://KEYCASE-1/spec#b-later', 7 from asks where issue_key = 'KEYCASE-1'
				on conflict (ask_id) do update set target = excluded.target, footer_at = excluded.footer_at`)
		},
		Verify: func(t *testing.T, database *Store, _ string) {
			for project, want := range map[string]string{"SEEDA": "KEYCASE-1 dispatch://KEYCASE-1/spec#b-later 7", "SEEDB": "KEYCASE-2 dispatch://KEYCASE-2/spec -"} {
				contentWant(t, database, `select coalesce(string_agg(a.issue_key || ' ' || r.target || ' ' || coalesce(r.footer_at::text, '-'), ',' order by a.issue_key), '')
					from ask_question_refs r join asks a on a.id = r.ask_id where r.project_key = '`+project+`'`, want)
			}
		},
	}}
}
