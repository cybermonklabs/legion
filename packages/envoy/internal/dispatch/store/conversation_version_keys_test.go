//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestANewVersionOfAConversationsFileGivesTheFileItsWritersKeys(t *testing.T) {
	t.Parallel()
	const (
		file    = "9a000000-0000-4000-8000-000000000001"
		request = "9a000000-0000-4000-8000-000000000002"
		version = `insert into artifact_versions (artifact_id, number, content, mime, size, authors) values ($1, $2, '\x61', 'text/plain', 1, $3)`
	)
	for _, passes := range []bool{true, false} {
		t.Run(map[bool]string{true: "the insert passes its keys", false: "the insert passes nothing"}[passes], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			beginKeyFills(t, database)
			changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
				('SEEN', 'Seen', 'carol', 'public'), ('HIDDEN', 'Hidden', 'dave', 'private')`)
			changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
				values ($1, 'conversation', 'notes', 'notes.txt', 'file', '{"kind":"user","id":"carol"}')`, file)
			changeRow(t, database, version, file, 1, `[{"kind":"user","id":"carol"}]`)
			facts.Exec(t, database.Pool, `insert into going_requests (id, author, project, words, ends_at)
				values ($1, '{"kind":"user","id":"carol"}', 'SEEN', 'What do the notes say?', now())`, request)
			changeRow(t, database, `insert into going_request_sources (request_id, kind, item_id) values ($1, 'document', $2)`, request, file)
			if !passes {
				changeRow(t, database, WithoutInsertStepForTest("artifact_versions"))
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if err := SetViewer(t.Context(), tx, Viewer{Person: "dave", HeldTo: "HIDDEN", Open: true, Sees: []string{"HIDDEN", "SEEN"}}); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), version, file, 2, `[{"kind":"user","id":"dave"}]`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			want := "none | none | {}"
			if passes {
				want = "HIDDEN | HIDDEN | {HIDDEN}"
				requireRowSecurityExpectedKeys(t, database, []string{"artifact_version_counts", "artifact_versions", "artifacts", "going_request_sources"})
			} else {
				found, err := database.MisKeyedRowsForTest(t.Context(), KeyedTablesForTest()...)
				if err != nil || !slices.ContainsFunc(found, func(rows string) bool { return strings.HasPrefix(rows, "artifacts holds 1 rows ") }) {
					t.Errorf("the check of every table reports %q (%v), want the file that kept the first writer's keys", found, err)
				}
			}
			var got string
			if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' | ', coalesce(a.subject_project, 'none'), coalesce(counts.project_key, 'none'), source.target_project_keys::text)
				from artifacts a join artifact_version_counts counts on counts.artifact_id = a.id
				join going_request_sources source on source.item_id = a.id::text where a.id = $1`, file).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("the file, its count and the request's source name the projects %q, want %q", got, want)
			}
		})
	}
}
