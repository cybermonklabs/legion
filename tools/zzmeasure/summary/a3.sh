#!/usr/bin/env bash
# a3.sh: part A with each candidate set of partial indexes built alone, so that no other partial index hides a missing one
source "${ZZ_HOME:?}/lib.sh"
one() { ZZ_REPLACE=$3 LINES_OF=5 m "$1" "$2" | grep -vE 'REPLACED' | sed -n "1,7p"; }
clear() { mapfile -t Z < <(psql "$P" -Atc "select relname from pg_class where relkind = 'i' and relname like 'zz%'"); for z in "${Z[@]}"; do q "drop index $z" > /dev/null; done; }
declare -A D=( [to_refs]='refs (to_kind, to_id collate "C")' [to_block_refs]='block_refs (to_kind, to_id collate "C")' [to_comment_block_refs]='comment_block_refs (to_kind, to_id collate "C")' [from_refs]='refs (from_kind, from_id)' [from_block_refs]='block_refs (artifact_id)')
build() { clear; for i in "$@"; do q "create index zz_$i on ${D[$i]} where kind <> 'mentions'" > /dev/null; done; for t in refs block_refs comment_block_refs; do q "analyze $t" > /dev/null; done; }
psql "$P" -Atc "select t || ': ' || n || ' links, ' || d || ' set on purpose' from (select 'refs' t, count(*) n, count(*) filter (where kind <> 'mentions') d from refs union all select 'block_refs', count(*), count(*) filter (where kind <> 'mentions') from block_refs union all select 'comment_block_refs', count(*), count(*) filter (where kind <> 'mentions') from comment_block_refs union all select 'message_block_refs', count(*), count(*) filter (where kind <> 'mentions') from message_block_refs union all select 'ask_block_refs', count(*), count(*) filter (where kind <> 'mentions') from ask_block_refs) x"
# the equality stays as it is for a table without a partial index in "C": only the built tables compare in "C"
W="\n\t\t\t\twhere r.to_kind = k.kind and r.to_id = any(k.ids)"
rep() { python3 -I - "$B/a3.json" "$@" <<'P'
import json,sys
W="\n\t\t\t\twhere r.to_kind = k.kind and r.to_id = any(k.ids)"; C=W.replace("r.to_id =",'r.to_id collate "C" =')
F={"to_refs":"from refs r","to_block_refs":"from block_refs r","to_comment_block_refs":"from comment_block_refs r left join comment_blocks b on b.comment_id = r.comment_id and b.block_id = r.block_id"}
json.dump([[F[i]+W,F[i]+C] for i in sys.argv[2:]],open(sys.argv[1],"w"))
P
}
in_() { n=$1; shift; build "$@"; rep "$@"; one "a3_in_$n" in $B/a3.json; }
in_ refs_block_comment to_refs to_block_refs to_comment_block_refs; in_ block_comment to_block_refs to_comment_block_refs; in_ refs_comment to_refs to_comment_block_refs; in_ refs_block to_refs to_block_refs; in_ comment to_comment_block_refs
build from_refs from_block_refs; one a3_out_refs_block out ""; build from_refs; one a3_out_refs out ""; build from_block_refs; one a3_out_block out ""; clear
