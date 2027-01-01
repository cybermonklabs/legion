//go:build testhooks

package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// diagLap logs the seconds since its last call. Diagnostic only: this file is on a scratch branch.
func diagLap(t *testing.T) func(string) {
	t.Helper()
	start := time.Now()
	last := start
	return func(what string) {
		now := time.Now()
		t.Logf("DIAG %s %s %.2fs (total %.2fs)", t.Name(), what, now.Sub(last).Seconds(), now.Sub(start).Seconds())
		last = now
	}
}

func diagApplyAbove(t *testing.T, database *Store, after int) {
	t.Helper()
	var n int
	var total time.Duration
	var over []string
	err := applyAboveWith(context.Background(), database, shippedMigrations(t), after, latestVersion, func(s *Store, ctx context.Context, all []pgmigrate.Migration, m pgmigrate.Migration) error {
		began := time.Now()
		err := s.applyMigration(ctx, all, m)
		took := time.Since(began)
		n++
		total += took
		if took > 400*time.Millisecond {
			over = append(over, fmt.Sprintf("%s=%.2fs", m.Name, took.Seconds()))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("DIAG %s migrations %d in %.2fs; over 0.4s: %s", t.Name(), n, total.Seconds(), strings.Join(over, " "))
}

// TestDiagRevisionsThroughApplyPending is the revisions case with the production runner's path.
func TestDiagRevisionsThroughApplyPending(t *testing.T) {
	t.Parallel()
	lap := diagLap(t)
	const release = 20261229080024
	const document = "a1000000-0000-4000-8000-000000000006"
	database := openMigratedTestStore(t, release)
	lap("open")
	seedContentProjects(t, database)
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'removed-document', 'Removed document', 'doc', '{"kind":"user","id":"carol"}')`, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
	contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	contentExec(t, database, `delete from artifact_versions where artifact_id = $1`, document)
	contentExec(t, database, `delete from artifacts where id = $1`, document)
	contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'KEYCASE-1', 100 + place, 'artifact.removed', '{"kind":"user","id":"carol"}', payload, false
		from unnest(array[jsonb_build_object('artifact', jsonb_build_object('id', $1::text)), '{"artifact":{"id":"no document"}}', '{}'])
			with ordinality removed(payload, place)`, document)
	lap("seed")
	applied, err := database.applyPending(context.Background(), shippedMigrations(t), pgmigrate.Through(latestVersion))
	if err != nil {
		t.Fatal(err)
	}
	lap(fmt.Sprintf("applyPending %d", len(applied)))
	contentWant(t, database, `select string_agg(artifact_id::text, ' ') from question_document_removals`, document)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	lap("fill")
	retainedRevisionKeys(t, database, document, "", "deployment")
	lap("keys")
}
