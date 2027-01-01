//go:build testhooks

package store

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

// TestAWindowFollowsItsItemIntoAnotherProject: a new version of a conversation's file gives the file, and the posts on
// it, the project of the version's writer. No other write of Dispatch gives an item with windows another project. The
// windows take it in the same statement, or have no keys until the key fill reaches them. The column project_key of a
// window is only the label that its writer gave it.
func TestAWindowFollowsItsItemIntoAnotherProject(t *testing.T) {
	t.Parallel()
	const (
		file    = "9d000000-0000-4000-8000-000000000001"
		comment = "9d000000-0000-4000-8000-000000000002"
		ask     = "9d000000-0000-4000-8000-000000000003"
		version = `insert into artifact_versions (artifact_id, number, markdown, authors) values ('` + file + `', $1, 'words', jsonb_build_array($2::jsonb))`
		windows = `select string_agg(kind || ' ' || coalesce(subject_project, 'unfinished'), ', ' order by kind) from embeddings where kind = any($1::text[])`
	)
	kinds := []string{"ask_part", "comment_block", "document_block"}
	each := func(state string) string { return strings.Join(kinds, " "+state+", ") + " " + state }
	for _, began := range []bool{true, false} {
		name, author, written, moved := "the fill has begun", `{"kind":"user","id":"carol","project":"SEEDA"}`, each("SEEDA"), each("SEEDB")
		if !began {
			name, author, written, moved = "before the fill", `{"kind":"session","id":"not placed yet"}`, each("unfinished"), each("unfinished")
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			facts.LoadHandWrittenRows(t, database.Pool)
			seedContentProjects(t, database)
			if began {
				beginKeyFills(t, database)
			}
			changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
				values ($1, 'conversation', 'words', 'words.md', 'doc', $2::jsonb)`, file, author)
			changeRow(t, database, version, 1, author)
			changeRow(t, database, `insert into comments (id, artifact_id, author, body) values ($1, $2, '{"kind":"user","id":"carol"}', 'words')`, comment, file)
			changeRow(t, database, `insert into asks (id, artifact_id, author, question) values ($1, $2, '{"kind":"user","id":"carol"}', 'words?')`, ask, file)
			changeRow(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values
				('document_block', $1 || '#w1', 'words', 'hash'), ('comment_block', 'comment/' || $2 || '#w1', 'words', 'hash'), ('ask_part', 'ask/' || $3 || '#w1', 'words?', 'hash')`,
				file, comment, ask)
			require := func(when, want string) {
				t.Helper()
				var held string
				if err := database.Pool.QueryRow(t.Context(), windows, kinds).Scan(&held); err != nil || held != want {
					t.Errorf("%s the windows hold %q (%v), want %q", when, held, err, want)
				}
			}
			require("as written", written)
			changeRow(t, database, version, 2, `{"kind":"user","id":"dave","project":"SEEDB"}`)
			require("after a version by a writer of SEEDB", moved)
			if !began {
				fillEntries(t, database)
				for _, table := range []string{"asks", "comments", "embeddings"} {
					statement, err := RowSecurityClasses.fillStatement(table)
					if err != nil {
						t.Fatal(err)
					}
					markerCopyPass(t, database, statement)
				}
				require("after the fill", each("SEEDB"))
			}
			requireRowSecurityExpectedKeys(t, database, []string{"artifacts", "asks", "comments", "embeddings"})
		})
	}
}
