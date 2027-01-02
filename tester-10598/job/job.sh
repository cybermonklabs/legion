# job.sh <mode: real|bytes|old> ; runs in a build pod whose working directory is a checkout of the head under test
set -uo pipefail
mode=$1
HEAD=7b9197f781719db06f6e66b681cab0bff1f91c5f
MERGED_OLD=8a31f1dd06a55a65e0a86d45041d82358297bd08
W=$(mktemp -d)/t; O=/work/out; S=$DISPATCH_TEST_DATABASE_URL
M=packages/envoy/internal/dispatch/store/migrations; B=packages/envoy/internal/dispatch/store/cmd/baseline
mkdir -p $W $O
export GIT_AUTHOR_NAME=trial GIT_AUTHOR_EMAIL=trial@example.com GIT_COMMITTER_NAME=trial GIT_COMMITTER_EMAIL=trial@example.com
say() { echo "@@ $(date -u +%T) $*"; }
db() { python3 -I -c "import sys
from urllib.parse import urlsplit,urlunsplit
p=urlsplit(sys.argv[1]); print(urlunsplit((p.scheme,p.netloc,'/'+sys.argv[2],p.query,'')))" "$S" "$1"; }
say "mode $mode; server $(psql "$S" -XAtc 'show server_version'), TimeZone $(psql "$S" -XAtc 'show timezone'), superuser $(psql "$S" -XAtc 'select rolsuper from pg_roles where rolname=current_user'); client $(pg_dump --version)"
git clone -q --bare https://github.com/cybermonklabs/legion.git $W/hub.git || exit 90
H="git -C $W/hub.git"
$H fetch -q origin $HEAD || exit 91
mk() { # dir, commit that is main, newest tag ("" for all)
  git init -q --bare $1/origin.git; echo $W/hub.git/objects > $1/origin.git/objects/info/alternates
  git -C $1/origin.git update-ref refs/heads/main $2; git -C $1/origin.git symbolic-ref HEAD refs/heads/main
  $H for-each-ref --format='%(refname) %(objectname)' 'refs/tags/legion-envoy-v*' > $1/tags
  python3 -I - "$1/tags" "$3" > $1/create <<'PY'
import sys,re
key=lambda t: tuple(map(int,re.fullmatch(r'refs/tags/legion-envoy-v(\d+)\.(\d+)\.(\d+)',t).groups()))
top=sys.argv[2] and key('refs/tags/'+sys.argv[2])
for l in open(sys.argv[1]):
    r,o=l.split()
    try: k=key(r)
    except AttributeError: continue
    if not top or k<=top: print('create',r,o)
PY
  git -C $1/origin.git update-ref --stdin < $1/create
  git clone -q --shared $1/origin.git $1/co
  say "$1: main $(git -C $1/co rev-parse origin/main); newest tag $(git -C $1/co tag | sort -V | tail -1)"
}
rows() { # dir, db name -> dir/$2.tsv : the rows of a database that ran each migration of the checkout
  psql "$S" -Xqc "create database $2 template template0" || return 1
  ( cd $1/co && mkdir -p $B/../zzdriver && cp $B/release-driver.go.txt $B/../zzdriver/main.go && go -C packages/envoy build -o $1/driver ./internal/dispatch/store/cmd/zzdriver; r=$?; rm -r $B/../zzdriver; exit $r ) || return 1
  db $2 | $1/driver || return 1
  psql "$(db $2)" -Xq -c "COPY (SELECT version, name, checksum, applied_checksum FROM schema_migrations ORDER BY version) TO STDOUT" > $1/$2.tsv
  say "$2: $(wc -l < $1/$2.tsv) rows; files in the checkout's set: $(ls $1/co/$M/*.up.sql | wc -l)"
}
newest() { ls $1/co/$M/*_baseline.up.sql | sort | tail -1; }
left() { psql "$S" -XAtc "select count(*) from pg_database where datname like 'baseline%'"; }

case $mode in
real)
  MAIN=$($H rev-parse refs/heads/main)
  tree=$($H merge-tree --write-tree $MAIN $HEAD) || { say "the head conflicts with main"; exit 92; }
  T=$($H commit-tree $tree -p $MAIN -m "the head, as a squash merge onto main makes it")
  say "GitHub main $MAIN; merged tree $tree; scratch main $T"
  d=$W/one; mkdir -p $d; mk $d $T ""; rows $d ran_all || exit 93
  cd $d/co; git switch -q --create "next-baseline-$(date -u +%Y%m%d%H%M%S)"
  say "the cut, by the command that the repository prints"
  go run ./$B cut --database-url "$S" --recorded production=$d/ran_all.tsv > $O/cut.txt 2>&1; say "CUT exit $?"
  git status --porcelain | sed 's/^/@@   /'
  made=$(newest $d); [ "$(basename $made)" != 20261231211518_baseline.up.sql ] || { tail -40 $O/cut.txt; exit 94; }
  cp $made $O/; say "made $(basename $made) $(sha256sum < $made | cut -c1-64) $(wc -c < $made) bytes; COMMENT ON lines: $(grep -ac '^COMMENT ON' $made)"; grep -a '^COMMENT ON' $made | cut -c1-240 | sed 's/^/@@   /'
  grep -aE "ok$|: ok|FAILED|reviewer|varying|left" $O/cut.txt | cut -c1-330 | sed 's/^/@@   /'
  git diff -- $B/varying.go | wc -l | sed 's/^/@@ lines of a diff of the lists: /'
  tar -cf $O/made.tar $(git status --porcelain | cut -c4-); echo $T > $O/scratch-main; echo $MAIN > $O/github-main
  cp $made $d/kept.sql
  prove() { go run ./$B prove --database-url "$S" --repo $d/co > $O/prove-$1.txt 2>&1; say "PROVE $1: exit $?"; grep -aE "FAILED|comment" $O/prove-$1.txt | cut -c1-300 | head -8 | sed 's/^/@@   /'; }
  prove untouched
  grep -av "^COMMENT ON COLUMN public.comments.note" $d/kept.sql > $made; diff $d/kept.sql $made | cut -c1-200 | sed 's/^/@@   removed: /'; prove without-the-comment
  python3 -I - $d/kept.sql $made <<'PY'
import sys
t=open(sys.argv[1]).read().split('\n'); i=[n for n,l in enumerate(t) if l.startswith('COMMENT ON COLUMN public.comments.note')][0]
t[i]=t[i].replace(" IS '"," IS 'x",1); open(sys.argv[2],'w').write('\n'.join(t))
PY
  prove with-one-letter-more
  cp $d/kept.sql $made
  say "the guard of #21983 (without the repair of #23291) beside the new baseline"
  run_guard() { go -C packages/envoy test -count=1 -run '^TestNoMigrationWritesAProjectedTable$' ./internal/dispatch/api/tests/issues > $O/guard-$1.txt 2>&1; say "GUARD $1: exit $?"; grep -aE "^(---|ok|FAIL|\s+projection)|baseline.up.sql|no test" $O/guard-$1.txt | cut -c1-300 | head -6 | sed 's/^/@@   /'; }
  run_guard new-rule
  $H show 77da914969b86e07455346ef46d4f9982261bbdb:packages/envoy/internal/dispatch/api/tests/issues/projection_sql_guard_test.go > packages/envoy/internal/dispatch/api/tests/issues/projection_sql_guard_test.go
  $H show 77da914969b86e07455346ef46d4f9982261bbdb:packages/envoy/internal/dispatch/api/tests/issues/projection_migrations_guard_test.go > packages/envoy/internal/dispatch/api/tests/issues/projection_migrations_guard_test.go
  run_guard old-rule
  git checkout -q -- packages/envoy/internal/dispatch/api
  say "databases of the command that stay: $(left)"
  say "the undo that the command prints for an open cut"
  git add -A; git commit -qm "feat(dispatch): a cut"; go run ./$B cut > $O/again.txt 2>&1; say "the next run exit $?"; head -20 $O/again.txt | cut -c1-200
  ;;
bytes)
  OLD=7b35057825118f2dd3658f1efce6839e0fd72f76; WANT=a3b77741789a1b7689286f9e30a02631f0334ce0
  $H fetch -q origin $WANT $OLD || exit 95
  say "the command: $(git rev-parse HEAD)"; go -C packages/envoy build -o $W/baseline ./internal/dispatch/store/cmd/baseline || exit 96
  d=$W/two; mkdir -p $d; mk $d $OLD legion-envoy-v102.5.0; rows $d ran_old || exit 97
  $H show $WANT:$M/20270102052021_baseline.up.sql > $d/wanted.sql
  cd $d/co; git switch -q --create next-baseline-trial
  $W/baseline cut --database-url "$S" --recorded production=$d/ran_old.tsv > $O/bytes-cut.txt 2>&1; say "CUT of the older main: exit $?"
  made=$(newest $d); say "made $(basename $made)"; sha256sum $made $d/wanted.sql | sed 's/^/@@   /'; wc -c $made $d/wanted.sql | sed 's/^/@@   /'
  cmp $made $d/wanted.sql && say "BYTES: no difference" || { say "BYTES: different"; diff $made $d/wanted.sql | head -5 | cut -c1-300; }
  head -5 $made | cut -c1-200 | sed 's/^/@@   /'
  say "control: one more seeded row in the set of that database"
  git stash -q -u 2>/dev/null; git switch -q -C more origin/main; git clean -fdq
  last=$(ls $M/*.up.sql | grep -v _baseline | sort | tail -1); v=$(( $(basename $last | cut -d_ -f1) + 1 ))
  echo "insert into podview_metric_refreshes (metric, attempted_at, held_until) values ('tester-control', '-infinity', '-infinity');" > $M/${v}_tester_control.up.sql
  git add -A; git commit -qm "one more seeded row"; git push -q origin HEAD:main; git fetch -q; git switch -q --create next-baseline-control origin/main
  rows $d ran_more || exit 98
  $W/baseline cut --database-url "$S" --recorded production=$d/ran_more.tsv > $O/control-cut.txt 2>&1; say "CUT of the control: exit $?"
  made=$(newest $d); cmp $made $d/wanted.sql > /dev/null && say "CONTROL: no difference" || say "CONTROL: different"
  diff $d/wanted.sql $made | grep -a '^[<>]' | grep -av '^[<>] -- ' | cut -c1-260 | head -6 | sed 's/^/@@   /'
  ;;
old)
  $H fetch -q origin $MERGED_OLD || exit 99
  T=$($H commit-tree $MERGED_OLD^{tree} -p 18b283ff099cdb06a54104cfc7af10721701e17c -m "#21983 merged into main 18b283ff09")
  d=$W/three; mkdir -p $d; mk $d $T ""; rows $d ran_old || exit 97
  cd $d/co; git switch -q --create next-baseline-trial
  run() { go run ./$B cut --database-url "$S" --recorded production=$d/ran_old.tsv > $O/old-$1.txt 2>&1; say "OLD COMMAND $1: exit $?"; grep -aE "stopped|deleted|renumber|comment|\.up\.sql" $O/old-$1.txt | cut -c1-420 | head -8 | sed 's/^/@@   /'; }
  run as-it-is
  $H show $HEAD:$B/covered.go > $B/covered.go; git diff --stat | sed 's/^/@@   /'
  run with-the-renumbering-repaired
  git checkout -q .
  say "the head's command over the same main and rows"
  $H archive $HEAD $B | tar -x -C $d/co; run is-now-the-heads
  ;;
esac
say "done $mode"
