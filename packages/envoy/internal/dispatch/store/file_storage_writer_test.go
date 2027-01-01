//go:build testhooks

package store

import (
	"bytes"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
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
	const agent = `{"kind":"session","id":"file-storage","project":"PRIVX"}`
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(t.Context(), tx, Viewer{Person: "carol", Session: "file-storage", HeldTo: "PRIVX", Sees: []string{"PRIVX"}, Open: true}); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1, 'file-storage', 'notes', 'notes.txt', 'file', $2::jsonb)`, fileStorageArtifact, agent); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into artifact_versions (id, artifact_id, number, content, mime, size, sha256, authors)
			values ($1, $2, 1, $3, 'text/plain', $4, $5, jsonb_build_array($6::jsonb))`,
			fileStorageVersion, fileStorageArtifact, body, len(body), files.SHA256(body), agent)
		return err
	}); err != nil {
		t.Fatalf("store the agent's file: %v", err)
	}
	return database
}

func requireConversationFileWriter(t *testing.T, database *Store) {
	t.Helper()
	t.Run("version", func(t *testing.T) {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(v) from artifact_versions v where id = $1`, fileStorageVersion),
			`{"project_key":"PRIVX","owner":null,"parties":null,"writer_project":"PRIVX","writer_person":"carol","writer_recorded":true,"writer_decides":true,"writer_origin":"credential"}`)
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
