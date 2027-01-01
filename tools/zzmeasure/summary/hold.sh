#!/usr/bin/env bash
# hold.sh: links in and out of SHAPE-1 without the test of the part that holds a link, with and without the covering indexes
source "${ZZ_HOME:?}/lib.sh"
hide() { q "update pg_index set indisvalid = false where indexrelid in (select oid from pg_class where relname = any('{$1}'))" > /dev/null; }
show() { q "update pg_index set indisvalid = true where indexrelid in (select oid from pg_class where relname = any('{$1}'))" > /dev/null; }
w() { bash $B/way.sh "$1" zz_base ${2:-} | sed -n "1,${3:-9}p"; }
mapfile -t Z < <(psql "$P" -Atc "select relname from pg_class where relkind = 'i' and relname like 'zz%'"); for z in "${Z[@]}"; do q "drop index $z" > /dev/null; done
for i in comment message ask; do psql "$P" -Atc "select '${i}_block_refs without a part that stands: ' || count(*) from ${i}_block_refs r where not exists (select 1 from ${i}_blocks b where b.${i}_id = r.${i}_id and b.block_id = r.block_id and b.position is not null)"; done
R=refs_to,refs_to_block_range C=comment_block_refs_to,comment_block_refs_to_block_range
show $R,$C,comment_blocks_pkey; w h_today; w h_a $B/h.a.json; m h_out_today whole_out; ZZ_REPLACE=$B/h.out.json m h_out_a whole_out
q 'create index zz_way_refs on refs (to_kind, to_id collate "C") include (from_kind, from_id, kind, created_at)'
q 'create index zz_way_cbr on comment_block_refs (to_kind, to_id collate "C", (comment_id::text)) include (comment_id, block_id, kind, created_at)'
q 'create unique index zz_way_cb on comment_blocks (comment_id, block_id) include (position)'
for t in refs comment_block_refs comment_blocks; do q "vacuum (analyze) $t" > /dev/null; done
hide zz_way_cb; w h_b_both $B/h.b.json; hide $R,$C; w h_b_new $B/h.b.json
show $C; hide zz_way_cbr; w h_refs_alone $B/h.refs.json; show zz_way_cbr,$R; hide zz_way_refs,$C; w h_cbr_alone $B/h.cbr.json
show zz_way_refs,zz_way_cb; hide $R,comment_blocks_pkey; w h_b_and_cb $B/h.b.json
show $R,$C,comment_blocks_pkey; for z in zz_way_refs zz_way_cbr zz_way_cb; do q "drop index $z" > /dev/null; done
