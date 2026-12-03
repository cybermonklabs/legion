package blocktexttest_test

import (
	"context"
	"math"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests under storetest.Main, which drops the databases they open.
func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

// The fixture's block texts are shaped as production's (blocktexttest.Production*), within the
// tolerances below, so a drift of the fixture fails here rather than moving the bounds measured on
// it unseen: the raw bytes of a text row at the 50th percentile within 15 % of production's 248,
// at the 90th within 20 % of 1,651 and at the 99th within 25 % of 10,789, the tail being the
// fewest rows; text rows a version that wrote any within 15 % of 19; indexed versions a document
// within 5 % of 7.40; and the share of stored text bytes in rows another row of the same version
// holds within 5 points of 41.5 %. The table's bytes a row is logged beside production's 1,260.
// It also holds each shape History promises, each read from the rows it wrote.
func TestTheFixtureIsShapedLikeProductionsVersions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	fixture := blocktexttest.History(t, database)
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
	refstest.RequireEverySpanReadsAsTheOldTable(t, database.Pool)
	refstest.RequireEveryOldTextHasItsSpan(t, database.Pool)
	ctx := context.Background()

	var heldBytes, storedBytes, heldRows, textRows int64
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(sum(octet_length(r.body)) filter (where r.held_in is not null), 0), coalesce(sum(octet_length(r.body)), 0),
		       count(*) filter (where r.held_in is not null), count(*)
		from (
			select s.held_in, coalesce(s.text, (
				select substr(h.text, s.start + 1, s.length) from document_block_spans h
				where h.artifact_id = s.artifact_id and h.block_id = s.held_in and h.version = s.version
			)) as body
			from document_block_spans s
			where s.text is not null or s.held_in is not null
		) r
	`).Scan(&heldBytes, &storedBytes, &heldRows, &textRows); err != nil {
		t.Fatalf("read the fixture's held share: %v", err)
	}
	var p50, p90, p99, rowsAVersion, versionsADocument, tableBytesARow float64
	if err := database.Pool.QueryRow(ctx, `
		select p[1], p[2], p[3],
		       (select count(*)::float8 / count(distinct (artifact_id, version)) from document_block_history where present),
		       (select count(*)::float8 / count(distinct artifact_id) from document_indexed_versions),
		       (select pg_total_relation_size('public.document_block_texts')::float8 / count(*) from document_block_texts)
		from (
			select percentile_disc(array[0.5, 0.9, 0.99]) within group (order by octet_length(text))::float8[] as p
			from document_block_history where present
		) percentiles
	`).Scan(&p50, &p90, &p99, &rowsAVersion, &versionsADocument, &tableBytesARow); err != nil {
		t.Fatalf("read the fixture's shape: %v", err)
	}
	share := float64(heldBytes) / float64(storedBytes)
	t.Logf("block-text fixture: %d documents, %d text rows, %d held (%.1f %%), %d stored text bytes, %d held (%.1f %%)",
		len(fixture.Documents), textRows, heldRows, 100*float64(heldRows)/float64(textRows), storedBytes, heldBytes, 100*share)
	t.Logf("block-text fixture: document_block_texts holds %.0f bytes a row, production's %.0f (13,160,087,552 bytes for 10,441,877 rows at 2026-12-01T23:58:40Z)",
		tableBytesARow, blocktexttest.ProductionTableBytesARow)
	for _, measure := range []struct {
		what            string
		got, want, near float64
	}{
		{"bytes of a text row at the 50th percentile", p50, blocktexttest.ProductionTextBytesP50, 0.15},
		{"bytes of a text row at the 90th percentile", p90, blocktexttest.ProductionTextBytesP90, 0.20},
		{"bytes of a text row at the 99th percentile", p99, blocktexttest.ProductionTextBytesP99, 0.25},
		{"text rows a version that wrote any", rowsAVersion, blocktexttest.ProductionTextRowsAVersion, 0.15},
		{"indexed versions a document", versionsADocument, blocktexttest.ProductionVersionsADocument, 0.05},
	} {
		t.Logf("block-text fixture: %s %.2f, production's %.2f", measure.what, measure.got, measure.want)
		if math.Abs(measure.got-measure.want) > measure.near*measure.want {
			t.Errorf("the fixture holds %.2f %s, want within %.0f %% of production's %.2f", measure.got, measure.what, 100*measure.near, measure.want)
		}
	}
	if math.Abs(share-blocktexttest.ProductionHeldShare) > 0.05 {
		t.Errorf("the fixture's held rows hold %.1f %% of its stored text bytes (%d of %d), want within 5 points of production's %.1f %%",
			100*share, heldBytes, storedBytes, 100*blocktexttest.ProductionHeldShare)
	}

	for _, shape := range []struct {
		what, query string
	}{
		{"a version of more than 2,000 rows", `
			select count(*) from (select 1 from document_block_history group by artifact_id, version having count(*) > 2000) v`},
		{"a version that writes only deletions", `
			select count(*) from (select 1 from document_block_history group by artifact_id, version having bool_and(not present)) v`},
		{"a version no block-aware build indexed", `
			select count(*) from artifact_versions v
			where not exists (select 1 from document_indexed_versions i where i.artifact_id = v.artifact_id and i.version = v.number)`},
		{"a held span after multibyte text of its holder, itself multibyte", `
			select count(*) from document_block_spans s
			join document_block_spans h on h.artifact_id = s.artifact_id and h.block_id = s.held_in and h.version = s.version
			where octet_length(substr(h.text, 1, s.start)) > s.start
			  and octet_length(substr(h.text, s.start + 1, s.length)) > s.length`},
		{"two equal paragraphs of one version, one held in the other", `
			select count(*) from document_block_spans s
			join document_block_spans h on h.artifact_id = s.artifact_id and h.block_id = s.held_in and h.version = s.version
			where s.start = 0 and s.length = char_length(h.text)`},
		{"an empty text", `select count(*) from document_block_spans where text = ''`},
		{"a deleted block restored under its own id", `
			select count(*) from document_block_history d
			where not d.present and exists (
				select 1 from document_block_history r
				where r.artifact_id = d.artifact_id and r.block_id = d.block_id and r.version > d.version and r.present)`},
		{"a table and a code block", `
			select (count(distinct type) = 2)::int from document_blocks where type in ('table', 'code_block')`},
		{"a list in a list", `
			select count(*) from document_blocks c
			join document_blocks p on p.artifact_id = c.artifact_id and p.block_id = c.parent_block_id
			where c.type in ('bullet_list', 'ordered_list') and p.type in ('bullet_list', 'ordered_list')`},
		{"a blockquote, a plan_task, a check and a callout", `
			select (count(distinct type) = 4)::int from document_blocks where type in ('blockquote', 'plan_task', 'check', 'callout')`},
	} {
		var found int64
		if err := database.Pool.QueryRow(ctx, shape.query).Scan(&found); err != nil {
			t.Fatalf("read whether the fixture holds %s: %v", shape.what, err)
		}
		if found == 0 {
			t.Errorf("the fixture holds no %s", shape.what)
		}
	}
}
