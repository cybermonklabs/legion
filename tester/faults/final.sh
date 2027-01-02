#!/bin/bash
# final.sh, by the words at f6d43cb8: every repair in (both readings of step 4, and the drop before the second release), then one taken out at a time
cd $TMPDIR/t2/faults; U="uv run --no-project --with psycopg[binary]==3.2.9 python -I"
r(){ n=$1; shift; env DBNAME=t2_final "$@" timeout 90 $U three6.py > f-$n.log 2>&1; echo "$n | wrong: $(grep -oE 'wrong: [0-9]+' f-$n.log) | ok: $(grep -c '^ok' f-$n.log) | $(grep -E '^WRONG|Traceback|Error:' f-$n.log | head -2 | cut -c1-210 | tr '\n' '~')"; }
r all RACE=6; r all-text RACE=6 STEP4=text; r all-busy RACE=4 BUSY=1; r all-cascade RACE=6 FK='on delete cascade'
for k in fill fkey null default value first again; do r "no-$k" RACE=0 NO=$k; done; r no-fkey-cascade RACE=0 NO=fkey FK='on delete cascade'; r no-value-text RACE=0 NO=value STEP4=text; r no-fill-text RACE=0 NO=fill STEP4=text
psql "$LEGION_TEST_PG_DSN" -qXc "create database t2_strict2"; cd $TMPDIR/t2/faults; r2(){ n=$1; shift; env "$@" timeout 150 $U strict2.py > s-$n.log 2>&1; echo "strict $n | $(grep -E '^## wrong' s-$n.log) | ok: $(grep -c '^ok' s-$n.log) | $(grep -E '^WRONG|Traceback|Error' s-$n.log | head -2 | cut -c1-220 | tr '\n' '~')"; grep -E '^control' s-$n.log | cut -c1-170; }
r2 full STAMP=1 UPD4=1 PARENT=1 RACE=5; r2 live STAMP=1 UPD4=1 PARENT=1 LIVE=1 RACE=3; r2 rulenew STAMP=1 UPD4=1 PARENT=1 RULE=new RACE=2; r2 trigger STAMP=1 UPD4=1 PARENT=1 BTRIG=1 RACE=3
psql "$LEGION_TEST_PG_DSN" -qXc "drop database t2_strict2"
echo "## end"
