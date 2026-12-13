package store

import (
	"context"
	"crypto/sha256"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
)

// Every invalid delta or schema-version shape of a version's form row (artifact_version_forms) is
// refused with SQLSTATE 23514 (check_violation), while a valid delta form row, the form row of a
// whole row with and without a schema version, and a form row that records nothing are taken. A
// form row names its version by id alone, with no foreign key, so each row here names a version
// id of its own.
func TestTheVersionRowShapeRefusesEveryInvalidDelta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigratedTestStore(t, latestVersion)

	// No-op where the migrations have created the table.
	if _, err := s.Pool.Exec(ctx, `
		create table if not exists artifact_version_forms (
		  version_id uuid primary key,
		  text_form smallint,
		  delta_base integer,
		  delta jsonb,
		  text_sha256 bytea,
		  text_length integer,
		  schema_version integer
		)
	`); err != nil {
		t.Fatalf("ensure the version form table exists: %v", err)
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
	schema0 := 0
	schema1 := 1

	type formWrite struct {
		name          string
		textForm      *int16
		deltaBase     *int
		delta         *string
		textSHA256    []byte
		textLength    *int
		schemaVersion *int
	}

	invalid := []formWrite{
		{
			name:       "delta with text_form null",
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:       "delta with no text_length",
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
		},
		{
			name:       "delta with negative text_length",
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &lenNeg,
		},
		{
			name:       "delta with no text_sha256",
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textLength: &len6,
		},
		{
			name:       "delta with text_sha256 not 32 bytes",
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: shortSHA,
			textLength: &len6,
		},
		{
			name:       "text_form 2 with no delta",
			textForm:   &textForm2,
			deltaBase:  &base2,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:       "text_form 2 with no delta_base",
			textForm:   &textForm2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:       "unknown text_form",
			textForm:   &textForm1,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
		{
			name:       "text_form null with a text_sha256 alone",
			textSHA256: validSHA,
		},
		{
			name:       "text_form null with a text_length alone",
			textLength: &len6,
		},
		{
			name:          "schema_version of 0",
			schemaVersion: &schema0,
		},
	}

	const insertSQL = `
		insert into artifact_version_forms
			(version_id, text_form, delta_base, delta, text_sha256, text_length, schema_version)
		values (gen_random_uuid(), $1, $2, $3::jsonb, $4, $5, $6)
	`

	for _, tc := range invalid {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			_, err := s.Pool.Exec(ctx, insertSQL, tc.textForm, tc.deltaBase, tc.delta, tc.textSHA256, tc.textLength, tc.schemaVersion)
			if !sqlstate.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
				t.Errorf("%s: err = %v, want PostgreSQL SQLSTATE "+pgerrcode.CheckViolation+" (check_violation)", tc.name, err)
			}
		})
	}

	valid := []formWrite{
		{
			name: "form row of a whole row without schema_version",
		},
		{
			name:          "form row of a whole row with schema_version",
			schemaVersion: &schema1,
		},
		{
			name:          "valid delta with schema_version",
			textForm:      &textForm2,
			deltaBase:     &base2,
			delta:         &validDelta,
			textSHA256:    validSHA,
			textLength:    &len6,
			schemaVersion: &schema1,
		},
		{
			name:       "valid delta without schema_version",
			textForm:   &textForm2,
			deltaBase:  &base2,
			delta:      &validDelta,
			textSHA256: validSHA,
			textLength: &len6,
		},
	}
	for _, tc := range valid {
		t.Run("accepts "+tc.name, func(t *testing.T) {
			if _, err := s.Pool.Exec(ctx, insertSQL, tc.textForm, tc.deltaBase, tc.delta, tc.textSHA256, tc.textLength, tc.schemaVersion); err != nil {
				t.Errorf("%s: unexpected error: %v", tc.name, err)
			}
		})
	}
}
