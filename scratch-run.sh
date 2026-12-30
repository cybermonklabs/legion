#!/bin/bash
# The driver's own script (scratch-plays.sh, as pair.sh wrote it) with the real program, three real servers and a real replica for each play. Only its paths and, for this machine's disk, its two bars are changed.
t=/work/tmp/cp; mkdir -p $t/in $t/out $t/shared/1 $t/shared/2 /work/out; root=$PWD
(cd packages/envoy && CGO_ENABLED=0 go build -o $t/in/pace ./internal/fanout/fanouttest/cmd/pace) || exit 1
cp /work/in/pace-replay $t/in/replay; ip=$(hostname -i | cut -d" " -f1); export MEMBERS=$ip:7101,$ip:7102,$ip:7103 ENDS=$(date -u -d '+60 minutes' +%FT%TZ) NODE=here MACHINE_TYPE=plain PACE_WORD=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
for i in 1 2 3; do $t/in/pace server -listen=$ip:710$i -dir=$t/n$i -server-archive=/work/in/nats-server -server-sha256=80253efb9146c4988b85f4502b35f998ae131fe2cd71f66782e3d3e9e6a9b831 -node=host-$i -machine-type=plain -idle=15m 2>> $t/servers.log & done; sleep 1
files() { echo "== $1: files in the stores $(find $t/n1 $t/n2 $t/n3 -mindepth 1 | wc -l), in shared/1 $(find $t/shared/1 -mindepth 1 | wc -l), in shared/2 $(find $t/shared/2 -mindepth 1 | wc -l)"; }
script() { sed "s|/in/|$t/in/|g; s|/out|$t/out|g; s|/shared/|$t/shared/|g; $1" $root/scratch-plays.sh > $t/plays.sh; }
takes() { while sleep 1; do for r in $t/out/tars/*.tar; do [ -e "$r" ] && n=$(basename $r .tar) && [ ! -e $t/in/taken-$n ] && touch $t/in/taken-$n; done; done; }
takes & taker=$!
alive() { for n in 1 2; do p=$(pgrep -f "replica -shared=$t/shared/$n\$"); echo "== $1: replica $n is process ${p:-NONE}, plan.json $([ -e $t/shared/$n/plan.json ] && echo there || echo absent)"; done; }
echo "bound: $(cat /sys/fs/cgroup/cpu.max) / $(cat /sys/fs/cgroup/memory.max)"
for n in 1 2; do $t/in/pace replica -shared=$t/shared/$n 2>> $t/replica$n.log & done; sleep 2
files "before all"; alive "before all"
echo "== A: with bars that this machine cannot meet"; script "s|^median=.*|median=0.01 p99=4|"; sh $t/plays.sh > $t/a.txt 2>&1; echo "exit $?"; grep '^CHECK\|^PLAY\|^RECORD\|^ALL\|^before the servers\|^pace run' $t/a.txt | cut -c1-330; files "after the refusal"; alive "after the refusal"; echo "servers running: $(pgrep -c nats-server)"; rm -rf $t/out/* $t/in/taken-*
echo "== B: with bars that it meets"; script "s|^median=.*|median=200 p99=900|; s|-steady-p99=4ms|-steady-p99=900ms|"; ( until grep -q "^PLAY 1" $t/b.txt 2>/dev/null; do sleep 0.1; done; files "after the check, as the first play begins"; alive "after the check, as the first play begins" ) & sh $t/plays.sh > $t/b.txt 2>&1; echo "exit $?"
grep '^CHECK\|^PLAY\|^RECORD\|^ALL\|^before the servers\|^copies:\|^no server restarted\|^load:\|^requests\|no result' $t/b.txt | cut -c1-330; ls $t/out | xargs; ls $t/n1 | xargs; tail -n 2 $t/replica1.log $t/replica2.log | cut -c1-300
for r in $t/out/check-*; do python3 -I -c 'import json,sys; r=json.load(open(sys.argv[1]+"/result.json")); print(sys.argv[1].split("/")[-1], "| outcome", r["outcome"], "| not_played", r.get("not_played"), "| minutes", len(r["servers"]["before"]), "| server starts", r["servers"].get("starts"), "| copies owed", r["judged"]["copies"]["owed"])' $r; done
for r in $t/out/[12]-*; do python3 -I -c 'import json,sys; r=json.load(open(sys.argv[1]+"/result.json")); print(sys.argv[1].split("/")[-1], "| outcome", r["outcome"], "| log from", r["load"]["first_seq"], "| rows known", r["run"]["standing_rows"], "| server starts", r["servers"]["starts"], "| replica exit", r["replica"]["exit_code"])' $r; grep -o "mailboxes empty at the start" $r/summary.txt; done
python3 -I $root/scratch-figures.py $t/out/check-1-burst-q10000 2>&1 | tail -1
kill $taker $(jobs -p) 2>/dev/null; exit 0
