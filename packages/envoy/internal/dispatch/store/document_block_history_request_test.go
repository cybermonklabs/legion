//go:build testhooks

package store

import "testing"

// TestEachViewOfBlockTextsIsReadByTheRuleOfItsDocument reads both views as a request. The control gives a view its owner's
// rights, with which the outsider reads the text of the private project.
func TestEachViewOfBlockTextsIsReadByTheRuleOfItsDocument(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into people (email, member_kind) values ('inside', 'full'), ('outside', 'full')`)
	changeRow(t, database, `insert into projects (key, name, default_assignee, owner, visibility) values
		('HISTQ', 'A private project', 'inside', 'inside', 'private'), ('HISTP', 'A public project', 'inside', 'inside', 'public')`)
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by) values
		('b3000000-0000-4000-8000-000000000001', 'HISTQ', 'secret', 'Secret', 'doc', '{"kind":"user","id":"inside"}'),
		('b3000000-0000-4000-8000-000000000002', 'HISTP', 'notes', 'Notes', 'doc', '{"kind":"user","id":"inside"}')`)
	changeRow(t, database, `insert into artifact_versions (artifact_id, number, markdown) values
		('b3000000-0000-4000-8000-000000000001', 1, 'private words, private past'), ('b3000000-0000-4000-8000-000000000002', 1, 'public words, public past')`)
	changeRow(t, database, `insert into document_block_texts (artifact_id, block_id, version, kept_text) values
		('b3000000-0000-4000-8000-000000000001', 'b1', 1, 'private words'), ('b3000000-0000-4000-8000-000000000002', 'b1', 1, 'public words')`)
	changeRow(t, database, `insert into document_block_texts
			(artifact_id, block_id, version, shortened_version, shortened_offset, shortened_length, shortened_sha256, shortened_opening)
		select v.artifact_id, 'shortened', 1, 1, strpos(v.markdown, past.words), length(past.words), encode(sha256(past.words::bytea), 'hex'), past.words
		from artifact_versions v join (values
			('b3000000-0000-4000-8000-000000000001'::uuid, 'private past'), ('b3000000-0000-4000-8000-000000000002', 'public past')) as past (artifact_id, words)
			using (artifact_id)`)
	requireViewsReadAsTheirViewer(t, database, "HISTP", "HISTQ",
		map[string]string{"document_block_history": "text", "document_block_text_store": "kept_text"}, "block_id = 'b1'",
		map[string]shortenedTexts{"document_block_history": {inside: "private past, public past", outside: "public past"}, "document_block_text_store": {}})
}

type shortenedTexts struct{ inside, outside string }

type viewerRead struct {
	name, rows, change string
	viewer             Viewer
	want               string
}

func requireViewsReadAsTheirViewer(t *testing.T, database *Store, public, private string, wordsOf map[string]string, whole string, shortened map[string]shortenedTexts) {
	t.Helper()
	inside := Viewer{Person: "inside", Sees: []string{public, private}, Open: true}
	outside := Viewer{Person: "outside", Sees: []string{public}, Open: true}
	for view, column := range wordsOf {
		reads := []viewerRead{
			{"a member of the private project", whole, ``, inside, "private words, public words"},
			{"a full member outside", whole, ``, outside, "public words"},
			{"a full member outside, through a view with its owner's rights", whole, `alter view public.` + view + ` set (security_invoker = off)`, outside, "private words, public words"},
		}
		if past, holds := shortened[view]; holds {
			reads = append(reads,
				viewerRead{"a shortened text, to a member of the private project", "block_id = 'shortened'", ``, inside, past.inside},
				viewerRead{"a shortened text, to a full member outside", "block_id = 'shortened'", ``, outside, past.outside})
		}
		for _, read := range reads {
			t.Run(view+"/"+read.name, func(t *testing.T) {
				tx, err := database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				if read.change != "" {
					if _, err := tx.Exec(t.Context(), read.change); err != nil {
						t.Fatal(err)
					}
				}
				if err := SetViewer(t.Context(), tx, read.viewer); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
					t.Fatal(err)
				}
				var words string
				if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(`+column+`, ', ' order by `+column+`), '') from public.`+view+` where `+read.rows).Scan(&words); err != nil {
					t.Fatal(err)
				}
				if words != read.want {
					t.Errorf("reads %q, want %q", words, read.want)
				}
			})
		}
	}
}
