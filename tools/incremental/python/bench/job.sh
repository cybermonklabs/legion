#!/usr/bin/env bash
# job.sh ROUNDS: in the Job; with 0 rounds only what is about Lean. All results are in /work/evidence.
set -uo pipefail
D=/work/tmp/lib-or-prog.OdI0dz C=/work/tmp/pivot-cut
cd $D || exit 90
export PATH=$C/pivot/.venv/bin:/usr/local/bin:/usr/bin:/bin TMPDIR=/work/tmp/t LANG=C.UTF-8 HOME=/work/tmp/home
mkdir -p $TMPDIR $HOME /work/evidence
echo "== $(date -u +%FT%TZ) $(nproc) CPUs, cpu.max $(cat /sys/fs/cgroup/cpu.max 2>/dev/null), $(python -V), nice $(nice), $(uname -r)"
if [ "$1" = split ]; then
	python -m compileall -q $C/base/packages $C/frozen/j/packages $D/pivot/packages $C/pivot/.venv/lib >/dev/null 2>&1
	python tools/split.py /work/tmp/split "$2" 2>&1 | tee /work/evidence/split.log
	code=${PIPESTATUS[0]}
	cp /work/tmp/split/rows.json /work/evidence/split.json
	exit "$code"
fi
if [ "$1" = crash ]; then
	python -m compileall -q $C/base/packages $D/pivot/packages $C/pivot/.venv/lib >/dev/null 2>&1
	python tools/crash.py /work/tmp/crash "$2" ${3:-} 2>&1 | tee /work/evidence/crash.log
	exit "${PIPESTATUS[0]}"
fi
bench=0 same=0 planted=0
if [ "$1" != 0 ]; then
# Compiled files first: a run that writes them makes the next run repeat everything.
python -m compileall -q $C/base/packages $C/frozen/j/packages $D/pivot/packages $C/pivot/.venv/lib >/dev/null 2>&1
echo "== compiled $(date -u +%FT%TZ)"
python tools/bench.py /work/tmp/bench "$1" 2>/work/evidence/bench.err | tee /work/evidence/bench.log
bench=$?
tail -n 20 /work/evidence/bench.err
cp /work/tmp/bench/rows.json /work/evidence/
echo "== bench: exit $bench $(date -u +%FT%TZ)"
python tools/same.py /work/tmp/same 2>&1 | tee /work/evidence/same.log
same=$?
echo "== the same decisions: exit $same $(date -u +%FT%TZ)"
python tools/same.py /work/tmp/planted --plant 2>&1 | tee /work/evidence/planted.log
planted=$?
echo "== the planted fault is found: exit $planted $(date -u +%FT%TZ)"
fi
lean=0
if [ "$1" = 0 ]; then
for questions in 0 100 1000; do
	for round in 1 2 3 4 5; do ./lean-out/call ./lean-out/lean-call-program 10000 $questions 200 | sed "s/^/$questions\t$round\t/"; done
done | tee /work/evidence/lean.tsv
lean=${PIPESTATUS[0]}
for changed in 5 200 5000; do
	for round in 1 2 3 4 5; do ./lean-out/keys ./lean-out/lean-call-program 10000 32700 $changed | sed "s/^/$changed\t$round\t/" || exit 91; done
done | tee /work/evidence/keys.tsv
[ "${PIPESTATUS[0]}" = 0 ] || lean=91
fi
echo "== Lean: exit $lean $(date -u +%FT%TZ)"
[ $bench$same$planted$lean = 0000 ]
