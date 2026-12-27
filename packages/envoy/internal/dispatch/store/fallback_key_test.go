package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestFallbackKeyReadsItsFallbackOnlyWhereThePrimaryIsNull takes each branch of the choice. A malformed
// id in a fallback that is cast fails only the row that needs it, unless CastableUUID reads it as none.
func TestFallbackKeyReadsItsFallbackOnlyWhereThePrimaryIsNull(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const primary, fallback = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	const cast, castable = "k.fallback_id::uuid", "castable"
	for _, row := range []struct {
		name, form        string
		primary, fallback any
		want              string
		fails             bool
	}{
		{"the primary", cast, primary, fallback, primary, false},
		{"the primary with no fallback", cast, primary, nil, primary, false},
		{"the fallback", cast, nil, fallback, fallback, false},
		{"neither", cast, nil, nil, "", false},
		{"a malformed fallback beside a primary", cast, primary, "no-id", primary, false},
		{"a malformed fallback alone", cast, nil, "no-id", "", true},
		{"a malformed fallback alone, read as none", castable, nil, "no-id", "", false},
	} {
		form := row.form
		if form == castable {
			form = CastableUUID("k.fallback_id")
		}
		var got string
		// The fence makes the row like a stored one. PostgreSQL would cast a bound value while it plans, before any check of it.
		err := database.Pool.QueryRow(t.Context(), "select coalesce("+FallbackKey("k.primary_id", form)+`::text, '')
			from (select * from (values ($1::uuid, $2::text)) bound(primary_id, fallback_id) offset 0) k`, row.primary, row.fallback).Scan(&got)
		if row.fails {
			if !ReadSQLState(err).Is(pgerrcode.InvalidTextRepresentation) {
				t.Errorf("%s gives %q (%v), want the refusal of a malformed id", row.name, got, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		if got != row.want {
			t.Errorf("%s gives %q, want %q", row.name, got, row.want)
		}
	}
}

// TestFallbackKeySearchesAProtectedTableWhereCoalesceDoesNot plans the join of a question to its document
// as a request sends it. The same join on COALESCE is the control.
func TestFallbackKeySearchesAProtectedTableWhereCoalesceDoesNot(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := SetViewer(t.Context(), tx, Viewer{Sees: []string{"SEEDA"}, Person: "dave", Open: true}); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"enable_seqscan = off", "enable_hashjoin = off", "enable_mergejoin = off", "role " + RequestRole} {
		if _, err := tx.Exec(t.Context(), "set local "+setting); err != nil {
			t.Fatal(err)
		}
	}
	for _, choice := range []struct {
		key      string
		searches bool
	}{
		{FallbackKey("k.artifact_id", "k.block_artifact_id"), true},
		{"coalesce(k.artifact_id, k.block_artifact_id)", false},
	} {
		var raw []byte
		if err := tx.QueryRow(t.Context(), `explain (format json) select a.slug from asks k left join artifacts a on a.id = `+choice.key+`
			where k.id = '00000000-0000-4000-8000-000000000001'`).Scan(&raw); err != nil {
			t.Fatalf("explain the join on %s: %v", choice.key, err)
		}
		plan := explaintest.OnePlan(t, raw)
		searches := false
		for _, scan := range explaintest.IndexScans(t, plan) {
			searches = searches || scan.Index == "artifacts_pkey" && strings.Contains(scan.Cond, "artifact_id")
		}
		if searches != choice.searches {
			t.Errorf("a request's join on %s searches artifacts_pkey: %t, want %t\n%s", choice.key, searches, choice.searches, explaintest.Outline(t, plan))
		}
	}
}
