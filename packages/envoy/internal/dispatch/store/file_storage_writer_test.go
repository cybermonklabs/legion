package store

import (
	"bytes"
	"fmt"
	"io"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

const (
	fileStorageArtifact = "fa000000-0000-4000-8000-000000000001"
	fileStorageVersion  = "fa000000-0000-4000-8000-000000000002"
)

func seedConversationFile(t *testing.T, body []byte) *Store {
	t.Helper()
	database := openTestStore(t)
	installStamps(t, database, "artifact_versions")
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values ('PRIVX', 'Its writer', 'carol', 'private')`)
	contentCredentialWrite(t, database, "carol", "PRIVX", `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'file-storage', 'notes', 'notes.txt', 'file', '{"kind":"user","id":"carol"}')`, fileStorageArtifact)
	contentCredentialWrite(t, database, "carol", "PRIVX", `insert into artifact_versions (id, artifact_id, number, content, mime, size, sha256, authors)
		values ($1, $2, 1, $3, 'text/plain', $4, $5, '[{"kind":"user","id":"carol"}]')`,
		fileStorageVersion, fileStorageArtifact, body, len(body), files.SHA256(body))
	return database
}

func requireConversationFileWriter(t *testing.T, database *Store) {
	t.Helper()
	t.Run("version", func(t *testing.T) {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(v) from artifact_versions v where id = $1`, fileStorageVersion),
			fmt.Sprintf(`{"project_key":"PRIVX","owner":null,"parties":null,"writer_project":"PRIVX","writer_person":"carol","writer_recorded":true,"writer_decides":true,"writer_origin":%q}`,
				AbsentSessionOrigin+"-credential"))
	})
	t.Run("file", func(t *testing.T) {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(a) from artifacts a where id = $1`, fileStorageArtifact),
			`{"subject_project":"PRIVX","owner":null,"parties":null,"writer_project":"PRIVX","writer_person":"carol","writer_recorded":true,"writer_decides":false,"writer_origin":"parent"}`)
	})
}

func TestMovingAConversationFilesBytesKeepsItsWriter(t *testing.T) {
	t.Parallel()
	body := []byte("Carol's private notes.\n")
	database := seedConversationFile(t, body)
	bucket := filestest.NewMemory()
	for _, step := range []struct {
		name  string
		pass  func() (files.PassReport, error)
		inRow []byte
	}{
		{name: "written", inRow: body},
		{name: "moved to the bucket", pass: func() (files.PassReport, error) {
			return files.BackfillRows(t.Context(), database.Pool, bucket, io.Discard)
		}},
		{name: "restored to its row", inRow: body, pass: func() (files.PassReport, error) {
			return files.RestoreRows(t.Context(), database.Pool, bucket, io.Discard)
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.pass != nil {
				if report, err := step.pass(); err != nil || report.Done != 1 || len(report.Failed) != 0 {
					t.Fatalf("the pass answered %+v, %v, want the one version done", report, err)
				}
				if held, err := files.ReadAll(t.Context(), bucket, files.SHA256(body)); err != nil || !bytes.Equal(held, body) {
					t.Errorf("the bucket holds %q (%v), want %q", held, err, body)
				}
			}
			var inRow []byte
			if err := database.Pool.QueryRow(t.Context(), `select content from artifact_versions where id = $1`, fileStorageVersion).Scan(&inRow); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(inRow, step.inRow) {
				t.Errorf("the row holds %q, want %q", inRow, step.inRow)
			}
			requireConversationFileWriter(t, database)
		})
	}
}
