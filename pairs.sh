# A trial <name>.pair: programs beside each other, one search at a time, on one full-size database that stays between such trials.
# base <commit>: the program whose own commands bring a fresh copy of the loaded database forward. A later trial with the same base takes the database as it stands.
# ask <name>=<commit> ...: up to three programs with the same migrations as the base, the earlier form first. rows, every, leave: what one.py asks. Without "ask" the trial only makes the database.
trypair() { local f=$1 w=/work/tmp/trials/now/$1.pair d=packages/envoy/internal/dispatch/store/migrations b x n c k=0 who= t0=$SECONDS
  b=$(awk '$1 == "base" {print $2}' $w); [[ $b =~ ^[0-9a-f]{40}$ ]] || { echo "NAMED TRY $f | REFUSED: it names no full commit as its base"; return 0; }
  if [ "$(cat $S/pair 2>/dev/null)" != "$b" ]; then rm -f $S/pair; fresh 2>&1 | say "TRY $f |"; [ ${PIPESTATUS[0]} = 0 ] || { touch $S/dirty; echo "NAMED TRY $f | REFUSED: no fresh copy"; return 0; }
    tree landbase $b > $O/try-$f-base.log 2>&1 || { echo "NAMED TRY $f | REFUSED: $b does not build"; tail -30 $O/try-$f-base.log | cut -c1-300 | say "TRY $f |"; return 0; }
    touch $S/left-head; locked $f migrations stand landbase 2>&1 | say "TRY $f |"; [ ${PIPESTATUS[0]} = 0 ] || { touch $S/dirty; echo "NAMED TRY $f | REFUSED: the database does not come forward to $b"; return 0; }
    echo "NAMED TRY $f | forward after $((SECONDS - t0)) s"; psql "$(dsn)" -XAtq -c 'vacuum analyze' -c checkpoint || { touch $S/dirty; echo "NAMED TRY $f | REFUSED: the vacuum ends in an error"; return 0; }; tables "after the migrations"
    asked landbase try-$f-warm || { touch $S/dirty; echo "NAMED TRY $f | REFUSED: $b does not serve"; return 0; }; CUT=time python3 $L/replay.py oracle $O/$T-try-$f-warm.jsonl $O/$N-f$F-exact-filled.jsonl 2>&1 | say "TRY $f | ANSWERS of the base:"
    echo $b > $S/pair; echo "NAMED TRY $f | THE DATABASE STANDS at $b after $((SECONDS - t0)) s, $(psql "$(dsn)" -XAtqc 'select count(*) from public.schema_migrations') migrations, and waits for the programs"; fi
  for x in $(sed -n 's/^ask //p' $w); do n=${x%%=*} c=${x#*=}; [[ $n =~ ^[a-z][a-z0-9]*$ ]] && [[ $c =~ ^[0-9a-f]{40}$ ]] && [ $k -lt 3 ] || { down; echo "NAMED TRY $f | REFUSED: $x is no program, or the fourth"; return 0; }
    [ "$(cat $S/tree-pair$n 2>/dev/null)" = $c ] || { rm -f $S/tree-pair$n; tree pair$n $c > $O/try-$f-$n.log 2>&1 && echo $c > $S/tree-pair$n; } || { down; echo "NAMED TRY $f | REFUSED: $n, $c, does not build"; tail -30 $O/try-$f-$n.log | cut -c1-300 | say "TRY $f |"; return 0; }
    diff -rq /work/tmp/landbase/$d /work/tmp/pair$n/$d > $O/try-$f-$n.diff || { down; echo "NAMED TRY $f | REFUSED: the migrations of $n are not the base's: $(head -3 $O/try-$f-$n.diff | tr '\n' ' ' | cut -c1-400)"; return 0; }
    echo "NAMED TRY $f | $n is $c, $(git diff --shortstat $b $c -- packages/envoy ':!*_test.go' | sed 's/^ *//') against the base"; k=$((k + 1)); who="$who $n=$((18201 + 2 * k))"; done
  [ -n "$who" ] || { echo "NAMED TRY $f | is over $(date -u +%T)"; return 0; }
  for x in $who; do serve pair${x%=*} pair${x%=*} ${x#*=} $R Z_OWN_BOUND=1 || { down; echo "NAMED TRY $f | REFUSED: ${x%=*} does not serve"; return 0; }; done
  python3 $L/one.py $RP $O/try-$f.jsonl $w $who 2>&1 | say "TRY $f |"; c=$(awk '$1 == "step" {print $2}' $w); [ -z "$c" ] || { records $O/try-$f-records.tsv; python3 $L/pairsteps.py $O/try-$f.jsonl $O/try-$f-records.tsv $c 2>&1 | say "TRY $f |"; }; down; emit $O/try-$f.jsonl; echo "NAMED TRY $f | is over $(date -u +%T)"; }
