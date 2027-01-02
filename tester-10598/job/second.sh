# job.sh <mode: real|bytes|old> <head> [<scratch main, for real>] ; runs in a build pod whose working directory is a checkout of the head under test
set -uo pipefail
mode=$1
HEAD=${2:?the head under test}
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
# second: two cuts by a command built from the head, each with --repo on a clean checkout of GitHub's main
T=$(git rev-parse HEAD); MAIN=$3; $H cat-file -e $MAIN || $H fetch -q origin $MAIN || exit 92
say "the head $T; GitHub's main $MAIN; main holds the command of the head: $($H fetch -q origin $T; $H diff --quiet $T $MAIN -- $B && echo yes || echo no)"
go -C packages/envoy build -o $W/baseline ./internal/dispatch/store/cmd/baseline || exit 96
makecut() { # dir, newest tag
  d=$W/$1; mkdir -p $d; mk $d $MAIN "$2"; ( cd $d/co; git switch -q --create next-baseline-$1 )
  [ -z "$(git -C $d/co status --porcelain)" ] && say "$1: the checkout is clean"
  $W/baseline cut --database-url "$S" --repo $d/co --recorded production=$O/rows/production.tsv --recorded staging=$O/rows/staging.tsv > $O/cut-$1.txt 2>&1; say "CUT $1: exit $?"
  git -C $d/co status --porcelain | sed 's/^/@@   /'
  f=$(newest $d); say "$1 made $(basename $f) $(sha256sum < $f | cut -c1-64) $(wc -c < $f) bytes; covers $(grep -ac '^-- pgmigrate:covers' $f); below the header $(grep -av '^-- pgmigrate:' $f | sha256sum | cut -c1-64)"; cp $f $O/$1.sql; }
makecut one legion-envoy-v107.0.0
[ "$(basename $(newest $W/one))" != 20261231211518_baseline.up.sql ] || { tail -40 $O/cut-one.txt; exit 94; }
( cd $W/one/co; tar -cf $O/made.tar $(git status --porcelain | cut -c4-) )
makecut two ""
say "DIFF of the two cuts:"; diff $O/one.sql $O/two.sql | cut -c1-300 | head -20 | sed 's/^/@@   /'
for c in one two; do $W/baseline prove --database-url "$S" --repo $W/$c/co > $O/prove-$c.txt 2>&1; say "PROVE $c with the head's command: exit $?"; tail -4 $O/prove-$c.txt | cut -c1-300 | sed 's/^/@@   /'; done
say "databases of the command that stay: $(left)"; say "done second"
