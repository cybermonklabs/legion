package refs

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The functions that carry links between text_links and the old tables read a few rows for each link that a statement
// wrote. Many other documents name the same targets, the statistics know none of this, and the session has planned each
// statement for one link already.
//
// Control: a lookup by the text alone reads 1,000,000 rows here, and one by the target alone reads 100,000.
func TestTheLinksOfATextAreCarriedFromFewRowsEach(t *testing.T) {
	t.Parallel()
	const links, others, rowsForEach = 1000, 100, 40
	w := newLinkWorld(t)
	w.mustRun(t)
	document, comment := w.texts[1], w.texts[4]
	for _, table := range []string{"text_links", "refs", "block_refs", "comment_block_refs", "graph_tuples", "graph_nodes"} {
		w.save(t, `alter table `+table+` set (autovacuum_enabled = off)`)
	}
	w.save(t, fmt.Sprintf(`
		set local session_replication_role = replica;
		create temporary table other on commit drop as
			select md5('other ' || d)::uuid as id, d, n from generate_series(1, %[1]d) d, generate_series(1, %[2]d) n;
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_version, created_at)
			select 'artifact', id, 'b' || n, 'mentions', 'issue', 'BIG-' || n, 1, now() from other;
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
			select id, 'b' || n, '', 'issue', 'BIG-' || n, 1 from other;
		insert into refs (from_kind, from_id, to_kind, to_id) select 'artifact', id::text, 'issue', 'BIG-' || n from other;
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', '%[3]s#b' || n, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
			from generate_series(10, %[2]d) n on conflict do nothing`, others, links, w.refKeys[document.ID]))

	for _, text := range []linkedText{document, comment} {
		for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
			t.Run(text.Kind+" under "+mode, func(t *testing.T) {
				tx := w.begin(t)
				defer tx.Rollback(t.Context())
				w.exec(t, tx, `select set_config('plan_cache_mode', $1, true)`, mode)
				saves := []struct{ name, statement string }{
					{"insert", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_version, created_at)
						select $1, $2::uuid, 'b' || n, 'mentions', 'issue', 'BIG-' || n, case $1 when 'artifact' then 1 end, now() from generate_series(10, $3::int + 9) n`},
					{"stamp", `update text_links set source_seq = 7, source_event = 7 where from_kind = $1 and from_id = $2::uuid and source_seq is null and $3 > 0`},
					{"delete", `delete from text_links where from_kind = $1 and from_id = $2::uuid and to_id like 'BIG-%' and $3 > 0`},
				}
				for _, count := range []int{1, links} {
					for _, save := range saves {
						before := tuplesRead(t, tx)
						w.exec(t, tx, save.statement, text.Kind, text.ID, count)
						if read := tuplesRead(t, tx) - before; count > 1 && read > rowsForEach*links {
							t.Errorf("the %s of %d links read %d rows, want at most %d", save.name, links, read, rowsForEach*links)
						} else {
							t.Logf("the %s of %d links read %d rows", save.name, count, read)
						}
					}
				}
			})
		}
	}

	w.save(t, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		select $1, 'b' || n, '', 'issue', 'BIG-' || n, 1 from generate_series(10, $2::int + 9) n`, document.ID, links)
	tx := w.begin(t)
	defer tx.Rollback(t.Context())
	w.exec(t, tx, writesAsACopy)
	before, place, parts := tuplesRead(t, tx), "{}", 0
	for done := false; !done; parts++ {
		if err := tx.QueryRow(t.Context(), `select coalesce(p::text, ''), p is null from text_links_walk('artifact', $1, $2::jsonb) p`, document.ID, place).Scan(&place, &done); err != nil {
			t.Fatalf("part %d of the walk: %v", parts+1, err)
		}
		if parts > 20 {
			t.Fatalf("the walk stands at %s after %d parts", place, parts)
		}
	}
	if read := tuplesRead(t, tx) - before; read > rowsForEach*links {
		t.Errorf("the walk over %d links read %d rows in %d parts, want at most %d", links, read, parts, rowsForEach*links)
	} else {
		t.Logf("the walk over %d links read %d rows in %d parts", links, read, parts)
	}
	before = tuplesRead(t, tx)
	requireBothAlike(t, tx, "after the walk", document.Kind, document.ID)
	if read := tuplesRead(t, tx) - before; read > rowsForEach*links {
		t.Errorf("the comparison of %d links read %d rows, want at most %d", links, read, rowsForEach*links)
	} else {
		t.Logf("the comparison of %d links read %d rows", links, read)
	}
}

func tuplesRead(t *testing.T, tx pgx.Tx) (read int64) {
	t.Helper()
	if err := tx.QueryRow(t.Context(), `select coalesce(sum(seq_tup_read + coalesce(idx_tup_fetch, 0)), 0)::bigint from pg_stat_xact_user_tables`).Scan(&read); err != nil {
		t.Fatalf("read how many rows the transaction has read: %v", err)
	}
	return read
}
