package blocktexttest_test

import (
	"context"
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

// The fixture stores its block texts in the proportion production's versions do: production's
// held rows hold 41.5 % of its stored text bytes (5,196,865 of 12,529,795 in 148 sampled
// versions, dispatch://INFRA-7336/comment/1dd57cfe-7015-437e-b1d6-fe2865424bce), and the
// fixture's must hold between 30 % and 55 % of its own, so a drift of the fixture fails here
// rather than moving the bound measured on it unseen. It also holds each shape History promises,
// each read from the rows it wrote.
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
	share := float64(heldBytes) / float64(storedBytes)
	t.Logf("block-text fixture: %d documents, %d text rows, %d held (%.1f %%), %d stored text bytes, %d held (%.1f %%)",
		len(fixture.Documents), textRows, heldRows, 100*float64(heldRows)/float64(textRows), storedBytes, heldBytes, 100*share)
	if share < 0.30 || share > 0.55 {
		t.Errorf("the fixture's held rows hold %.1f %% of its stored text bytes (%d of %d), want 30 %% to 55 %%, as production's 41.5 %%",
			100*share, heldBytes, storedBytes)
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
