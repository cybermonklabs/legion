#!/usr/bin/env bash
# way1d.sh: the approved form of way 1 and A's partial indexes, links in and out of SHAPE-1, cold and warm
source "${ZZ_HOME:?}/lib.sh"
hide() { q "update pg_index set indisvalid = false where indexrelid in (select oid from pg_class where relname = any('{$1}'))"; }
show() { q "update pg_index set indisvalid = true where indexrelid in (select oid from pg_class where relname = any('{$1}'))"; }
r() { ZZ_REPLACE=$3 m "$1" "$2"; }
psql "$P" -Atc "select 'left behind: ' || string_agg(relname || case when indisvalid then '' else ' (hidden)' end, ', ' order by relname) from pg_class c join pg_index i on i.indexrelid = c.oid where relname like 'zz%' or not indisvalid"
psql "$P" -Atc "select 'node id equals the two ids in ' || count(*) filter (where from_node = 'comment/' || comment_id::text || '#' || block_id) || ' of ' || count(*) from comment_block_refs"
mapfile -t Z < <(psql "$P" -Atc "select relname from pg_class where relkind = 'i' and relname like 'zz%'"); for z in "${Z[@]}"; do q "drop index $z"; done
old=refs_to,comment_block_refs_to,refs_to_block_range,comment_block_refs_to_block_range
show $old,comment_blocks_pkey
q 'create index zz_way_refs on refs (to_kind, to_id collate "C") include (from_kind, from_id, kind, created_at)'
q 'create index zz_way_cbr on comment_block_refs (to_kind, to_id collate "C", (comment_id::text)) include (comment_id, block_id, kind, created_at)'
q 'create unique index zz_way_cb on comment_blocks (comment_id, block_id) include (position)'
for t in refs comment_block_refs comment_blocks block_refs message_block_refs ask_block_refs; do q "vacuum (analyze) $t"; done
IN=$B/way1.in.json OUT=$B/way1.out.json
hide zz_way_refs,zz_way_cbr,zz_way_cb; m d_in_today whole_in; m d_out_today whole_out
show zz_way_refs,zz_way_cbr; r d_in_links_both whole_in $IN; hide $old; r d_in_links_new whole_in $IN; r d_out_links_new whole_out $OUT
show zz_way_cb; hide comment_blocks_pkey; r d_in_all whole_in $IN; r d_out_all whole_out $OUT
hide zz_way_refs,zz_way_cbr; show $old; m d_in_cb_alone whole_in; m d_out_cb_alone whole_out
show zz_way_refs,zz_way_cbr,$old,comment_blocks_pkey
psql "$P" -Atc "select relname, pg_size_pretty(pg_relation_size(oid)) from pg_class where relname like 'zz_way%' or relname = any('{$old,comment_blocks_pkey}') order by 1"
