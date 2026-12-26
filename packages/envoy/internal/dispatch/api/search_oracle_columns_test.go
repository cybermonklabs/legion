package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSearchOracleKeepsEveryComparableColumn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const columns = `select 7::bigint as total, 3::bigint as reachable, 'document'::text as kind,
		'document'::text as owner_kind, null::text as issue_key, null::text as issue_title,
		null::text as issue_status, 'DOCS'::text as owner_project, 'notes'::text as owner_slug,
		'doc'::text as owner_artifact_id, 'Notes'::text as owner_name, 'notes'::text as artifact_slug,
		'Notes'::text as artifact_name, false as artifact_is_primary, 'doc'::text as id,
		null::text as block_id, null::text as hit_block_id, 0.5::float8 as score,
		'headline'::text as headline, 'text'::text as text, 'start'::text as start_sel,
		'stop'::text as stop_sel, true as is_free, 1 as window_start, null::text as origin_text,
		null::text[] as origin_pieces, null::text as headline_parts, null::text as text_parts`
	const protection = `, 'DOCS'::text as source_project, null::text as source_owner,
		null::text[] as source_parties, '{}'::text[] as source_targets,
		false as source_owner_required, '{}'::text[] as source_target_parties`
	read := func(sql string) statementAnswer {
		return readStatementAnswer(t, context.Background(), database, sql, nil, nil)
	}
	original := read(columns)
	capped := read(columns + ", false as capped")
	live := read(columns + ", false as capped" + protection)
	if !slices.Equal(live.mainRows, capped.rows) || !slices.Equal(live.uncapped, original.rows) || slices.Equal(live.rows, capped.rows) {
		t.Fatalf("comparison rows %v and uncapped %v, want %v and %v; full rows must keep their protection: %v",
			live.mainRows, live.uncapped, capped.rows, original.rows, live.rows)
	}
	for _, mutation := range [][2]string{
		{"7::bigint as total", "8::bigint as total"},
		{"3::bigint as reachable", "4::bigint as reachable"},
		{"0.5::float8 as score", "0.6::float8 as score"},
		{"'headline'::text as headline", "'changed'::text as headline"},
		{"false as capped", "true as capped"},
	} {
		changed := read(strings.Replace(columns+", false as capped"+protection, mutation[0], mutation[1], 1))
		if slices.Equal(changed.mainRows, live.mainRows) {
			t.Errorf("comparison lost the change of %s", mutation[0])
		}
	}
	unknown := read(columns + ", false as capped" + strings.Replace(protection, "source_target_parties", "unknown_extension", 1))
	if !slices.Equal(unknown.mainRows, unknown.rows) {
		t.Error("comparison discarded an unknown row extension")
	}
}
