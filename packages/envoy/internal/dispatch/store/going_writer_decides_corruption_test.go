//go:build testhooks

package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestGoingStoredKeyChecksDoNotProveItsOriginalWriterDecision(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	const id = "97000000-0000-4000-8000-000000000001"
	const project = "DECIDECHK"
	plant(t, database, "projects", map[string]any{"key": project, "visibility": "public"})
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", HeldTo: project, Open: true, Sees: []string{project}}); err != nil {
			return err
		}
		facts.Exec(t, tx, `insert into going_requests (id,author,project,words,ends_at)
			values ($1,'{"kind":"user","id":"carol"}',$2,'writer decision evidence',now()+interval '1 hour')`, id, project)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from going_requests t where id=$1`, id),
		`{"project_key":"DECIDECHK","writer_project":"DECIDECHK","writer_recorded":true,"writer_decides":false,"writer_origin":"parent"}`)

	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "going_requests")
	if err != nil {
		t.Fatal(err)
	}
	expected, err := RowSecurityExpectedKeys(RowSecurityClasses, "going_requests")
	if err != nil {
		t.Fatal(err)
	}
	var stored, wanted []string
	for _, column := range metadata.Columns {
		stored = append(stored, "t."+pgx.Identifier{column.Name}.Sanitize())
		wanted = append(wanted, "k."+pgx.Identifier{"key_" + column.Name}.Sanitize())
	}
	readChecks := func(stage string, wantDecides, wantOriginMatches bool) {
		t.Helper()
		comparison := "row(" + strings.Join(stored, ", ") + ") is not distinct from row(" + strings.Join(wanted, ", ") + ")"
		var keysMatch, complete, metadataKeysMatch, metadataComplete, actualDecides, expectedDecides, originMatches bool
		query := fmt.Sprintf(`select %s, (%s) is true,
			(select row(%s) is not distinct from row(%s) from (%s) k), (%s) is true,
			t.writer_decides,k.key_writer_decides,t.writer_origin is not distinct from k.key_writer_origin
			from going_requests t cross join lateral (%s) k where t.id=$1::uuid`,
			comparison, metadata.Complete, strings.Join(stored, ", "), strings.Join(wanted, ", "), metadata.ExpectedKeys,
			metadata.Complete, expected)
		if err := database.Pool.QueryRow(ctx, query, id).Scan(&keysMatch, &complete, &metadataKeysMatch, &metadataComplete, &actualDecides, &expectedDecides, &originMatches); err != nil {
			t.Fatal(err)
		}
		if !keysMatch || !complete || !metadataKeysMatch || !metadataComplete {
			t.Errorf("%s: canonical keys=%t complete=%t metadata keys=%t complete=%t; expected all current stored-key checks to accept the same-project row", stage, keysMatch, complete, metadataKeysMatch, metadataComplete)
		}
		if actualDecides != wantDecides || expectedDecides != wantDecides || originMatches != wantOriginMatches {
			t.Errorf("%s: stored decision=%t expected decision=%t origin matches=%t, want %t/%t/%t", stage, actualDecides, expectedDecides, originMatches, wantDecides, wantDecides, wantOriginMatches)
		}
		t.Logf("%s: key equality=%t completeness=%t metadata equality=%t metadata completeness=%t stored/expected writer_decides=%t/%t writer_origin agrees=%t", stage, keysMatch, complete, metadataKeysMatch, metadataComplete, actualDecides, expectedDecides, originMatches)
	}
	readChecks("before corruption", false, true)

	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table going_requests disable trigger zz_row_security_stamp`); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update going_requests set writer_decides=true where id=$1::uuid and writer_decides=false`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("corrupted %d rows, want exactly one", tag.RowsAffected())
		}
		_, err = tx.Exec(ctx, `alter table going_requests enable trigger zz_row_security_stamp`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	readChecks("one writer_decides bit corrupted", true, false)
	changeRow(t, database, `update going_requests set project_key=project_key where id=$1::uuid`, id)
	readChecks("after viewerless restamp", true, false)
	requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from going_requests t where id=$1`, id),
		`{"project_key":"DECIDECHK","writer_project":"DECIDECHK","writer_decides":true,"writer_origin":"parent"}`)
}
