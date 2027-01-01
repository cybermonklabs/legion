B=${ZZ_HOME:?}; P='postgres://postgres@127.0.0.1:55784/zz_base?sslmode=disable'
q() { psql "$P" -q -v ON_ERROR_STOP=1 -c 'set statement_timeout = 0' -c 'set session_replication_role = replica' -c "$1" || exit 1; echo "| ${1:0:150}"; }
m() { # m <name> <statement>: cold and warm
  ZZ_DSN="$P" ZZ_ISSUE=${ISSUE:-SHAPE-1} ZZ_STATEMENT=$2 ZZ_OUT=$B/$1 $B/refs.test -test.run '^TestZZDeliberate$' -test.v 2>&1 | grep -E 'ANSWER|FAIL|_test.go' | cut -c1-300
  for p in cold warm; do echo "== $1 $p"; python3 -I $B/explain.py $B/$1.$p.json | sed -n 1,${LINES_OF:-7}p | cut -c1-150; done; }
