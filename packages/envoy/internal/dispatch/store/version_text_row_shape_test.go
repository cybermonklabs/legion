package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Every invalid delta or schema-version shape on artifact_versions is refused with SQLSTATE
// 23514 (check_violation), while a valid delta row, a valid whole row and a valid file row are
// taken (INFRA-7476, plan S1.1 and S7 T2).
//
// At the base commit, before migration M1, the test adds the six nullable columns with no
// constraint so each invalid write succeeds and the test fails on its assertions.
func TestTheVersionRowShapeRefusesEveryInvalidDelta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigratedTestStore(t, latestVersion)

	// No-op at the head where M1 added these columns; at the base commit it lets the invalid
	// shapes below run against an unconstrained table so the test fails on its assertions.
	if _, err := s.Pool.Exec(ctx, `
		alter table artifact_versions
		  add column if not exists text_form smallint,
		  add column if not exists delta_base integer,
		  add column if not exists delta jsonb,
		  add column if not exists text_sha256 bytea,
		  add column if not exists text_length integer,
		  add column if not exists schema_version integer
	`); err != nil {
		t.Fatalf("ensure version-form columns exist: %v", err)
	}

	var artifactID string
	if err := s.Pool.QueryRow(ctx, `
		with p as (insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example') returning key),
		i as (insert into issues (key, project_key, number, title, created_by, rank)
		      select 'CORE-1', key, 1, 'Spec', '{"kind":"user","id":"alice"}', 'U' from p returning key),
		a as (insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		      select key, 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id)
		select id::text from a
	`).Scan(&artifactID); err != nil {
		t.Fatalf("seed a document artifact: %v", err)
	}

	sum := sha256.Sum256([]byte("hello\n"))
	validSHA := sum[:]
	shortSHA := []byte("too-short")
	validDelta := `["hello\n"]`
	textForm2 := int16(2)
	textForm1 := int16(1)
	len6 := 6
	lenNeg := -1
	base2 := 2
	base3 := 3
	schema0 := 0
	schema1 := 1
	md := "hello\n"

	type rowWrite struct {
		name          string
		number        int
		markdown      *string
		content       []byte
		textForm      *int16
		deltaBase     *int
		delta         *string
		textSHA256    []byte
		textLength    *int
		schemaVersion *int
	}

	invalid := []rowWrite{
		{
			name:       "delta row with text_form null",
			number:     1,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:       "delta row with no text_length",
			number:     1,
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
		},
		{
			name:       "delta row with negative text_length",
			number:     1,
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &lenNeg,
		},
		{
			name:       "delta row with no text_sha256",
			number:     1,
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textLength: &len6,
		},
		{
			name:       "delta row with text_sha256 not 32 bytes",
			number:     1,
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: shortSHA,
			textLength: &len6,
		},
		{
			name:       "delta row with delta_base other than number + 1",
			number:     1,
			textForm:   &textForm2,
			deltaBase:  &base3,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:       "row holding both markdown and delta (text_form = 2)",
			number:     1,
			markdown:   &md,
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:     "row holding both markdown and delta (text_form null)",
			number:   1,
			markdown: &md,
			delta:    &validDelta,
		},
		{
			name:       "delta row with content non-null",
			number:     1,
			content:    []byte("bytes"),
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:       "unknown text_form",
			number:     1,
			textForm:   &textForm1,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:          "schema_version of 0",
			number:        1,
			markdown:      &md,
			schemaVersion: &schema0,
		},
	}

	const insertSQL = `
		insert into artifact_versions
			(artifact_id, number, markdown, content, text_form, delta_base, delta, text_sha256, text_length, schema_version)
		values ($1::uuid, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, $10)
	`

	for i, tc := range invalid {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			num := 100 + i
			if tc.deltaBase != nil && *tc.deltaBase == tc.number+1 {
				b := num + 1
				tc.deltaBase = &b
			}
			_, err := s.Pool.Exec(ctx, insertSQL,
				artifactID, num, tc.markdown, tc.content, tc.textForm, tc.deltaBase, tc.delta, tc.textSHA256, tc.textLength, tc.schemaVersion)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
				t.Errorf("%s: err = %v, want PostgreSQL SQLSTATE 23514 (check_violation)", tc.name, err)
			}
		})
	}

	valid := []rowWrite{
		{
			name:     "valid whole row without schema_version",
			number:   1,
			markdown: &md,
		},
		{
			name:          "valid whole row with schema_version",
			number:        2,
			markdown:      &md,
			schemaVersion: &schema1,
		},
		{
			name:          "valid delta row",
			number:        3,
			textForm:      &textForm2,
			deltaBase:     func() *int { n := 4; return &n }(),
			delta:         &validDelta,
			textSHA256:    validSHA,
			textLength:    &len6,
			schemaVersion: &schema1,
		},
		{
			name:    "valid file row",
			number:  4,
			content: []byte("raw-file-bytes"),
		},
	}
	for _, tc := range valid {
		t.Run("accepts "+tc.name, func(t *testing.T) {
			if _, err := s.Pool.Exec(ctx, insertSQL,
				artifactID, tc.number, tc.markdown, tc.content, tc.textForm, tc.deltaBase, tc.delta, tc.textSHA256, tc.textLength, tc.schemaVersion); err != nil {
				t.Errorf("%s: unexpected error: %v", tc.name, err)
			}
		})
	}
}
