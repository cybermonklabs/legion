# group.sh x <commit: head + baseline> <commit: the same + the group's files> <release commit> ; the repeat of the proof on the group's tree, without the command's own comparison
set -uo pipefail
MID=$2; ALL=$3; REL=$4; W=$(mktemp -d)/t; O=/work/out; S=$DISPATCH_TEST_DATABASE_URL; mkdir -p $W $O
M=packages/envoy/internal/dispatch/store/migrations; here=$(pwd)
say() { echo "@@ $(date -u +%T) $*"; }
db() { python3 -I -c "import sys
from urllib.parse import urlsplit,urlunsplit
p=urlsplit(sys.argv[1]); print(urlunsplit((p.scheme,p.netloc,'/'+sys.argv[2],p.query,'')))" "$S" "$1"; }
git init -q --bare $W/hub.git; for c in $MID $ALL $REL; do git -C $W/hub.git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $c || exit 91; git -C $W/hub.git update-ref refs/heads/k-$c $c; done; say "fetched the three commits"
driver() { # name commit
  git clone -q --shared --no-checkout $W/hub.git $W/$1; git -C $W/$1 checkout -q $2 || return 1
  mkdir -p $W/$1/packages/envoy/internal/dispatch/store/cmd/zzdriver; cp $here/packages/envoy/internal/dispatch/store/cmd/baseline/release-driver.go.txt $W/$1/packages/envoy/internal/dispatch/store/cmd/zzdriver/main.go
  go -C $W/$1/packages/envoy build -o $W/$1.bin ./internal/dispatch/store/cmd/zzdriver; say "driver $1 of ${2:0:12}: exit $?; $(ls $W/$1/$M/*.up.sql | wc -l) files"; }
driver rel $REL || exit 92; driver mid $MID || exit 93; driver all $ALL || exit 94
fresh() { psql "$S" -Xqc "create database $1 template template0"; }
run() { db $2 | $W/$1.bin > $O/run-$2-$1.txt 2>&1; say "$1 on $2: exit $?; rows $(psql "$(db $2)" -XAtc 'select count(*) from schema_migrations')"; tail -3 $O/run-$2-$1.txt | cut -c1-400; }
comm -13 <(ls $W/mid/$M | sort) <(ls $W/all/$M | sort) | grep up.sql > $O/group-files; say "the group adds $(wc -l < $O/group-files) files"
held() { psql "$(db $1)" -XAtc "select name from schema_migrations" | sort | comm -12 - <(sort $O/group-files) | wc -l; }
fresh a; run rel a; say "a holds $(held a) of the group's files"; run all a; say "a holds $(held a)"
fresh b; run all b; say "b holds $(held b)"
fresh c; run mid c; say "c holds $(held c)"; fresh m; run mid m; run all c; say "c holds $(held c)"
while read -r f; do v=${f%%_*}; say "  $f: $(for d in a b c; do echo -n "$d=$(psql "$(db $d)" -XAtc "select case when count(*)=1 then 'ran' else 'NO' end from schema_migrations where version=$((10#$v)) and name='$f'") "; done)"; done < $O/group-files
schema() { pg_dump "$(db $1)" --schema-only --restrict-key=x 2>$O/err-$1 > $O/$1.schema || { pg_dump "$(db $1)" --schema-only | grep -v '^.\(un\)\?restrict ' > $O/$1.schema; }; }
rowsof() { mkdir -p $O/rows-$1; psql "$(db $1)" -XAtc "select format('%I.%I', schemaname, tablename) from pg_tables where schemaname not in ('pg_catalog','information_schema') order by 1" > $O/tables-$1
  while read -r t; do case $t in public.schema_migrations) q="select version, name from $t";; *) q="select * from $t";; esac; psql "$(db $1)" -Xqc "copy ($q) to stdout" | LC_ALL=C sort > "$O/rows-$1/$t"; done < $O/tables-$1; }
for d in a b c m; do schema $d; rowsof $d; done
compare() { say "COMPARE $1 $2: schema lines that differ $(diff $O/$1.schema $O/$2.schema | grep -c '^[<>]') of $(wc -l < $O/$1.schema); tables $(wc -l < $O/tables-$1), with rows $(find $O/rows-$1 -size +0 | grep -c /public)"
  diff $O/$1.schema $O/$2.schema | head -${3:-30} | cut -c1-240 | sed 's/^/@@   /'
  diff -rq $O/rows-$1 $O/rows-$2 | sed 's/^/@@   /' | head -${3:-60}
  for t in $(diff -rq $O/rows-$1 $O/rows-$2 | grep -o "rows-$1/[^ ]*" | sed "s#rows-$1/##"); do echo "@@   -- $t: $(wc -l < $O/rows-$1/$t) and $(wc -l < $O/rows-$2/$t) rows"; diff $O/rows-$1/$t $O/rows-$2/$t | head -4 | cut -c1-330 | sed 's/^/@@      /'; done; }
compare a b; compare c b
say "control 1: a database without the group's files"; compare m b 6
say "control 2: one comment and one row more"
psql "$(db c)" -Xqc "comment on column comments.note is 'another'; insert into podview_metric_refreshes (metric, attempted_at, held_until) values ('tester-control', '-infinity', '-infinity')"; schema c; rowsof c; compare c b 10
say "done group"
