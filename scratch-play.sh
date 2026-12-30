#!/bin/bash
# Plays a few seconds with three `pace server` on plain directories, a `pace replica -shared` and a `pace run`, once with each server archive, and then with wrong inputs. Run from the repository's root in a container of 2 CPUs and 8 GiB.
out=/work/out tmp=/work/tmp/play; mkdir -p $out $tmp
echo "bound: $(cat /sys/fs/cgroup/cpu.max) / $(cat /sys/fs/cgroup/memory.max)"
(cd packages/envoy && CGO_ENABLED=0 go build -o $tmp/pace ./internal/fanout/fanouttest/cmd/pace) || exit 1
cp $tmp/pace $out/pace; sha256sum $out/pace; pace=$tmp/pace; ip=$(hostname -i | cut -d" " -f1); at=$ip:7101,$ip:7102,$ip:7103; echo "own address: $ip"
PACE_WORD=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n'); export PACE_WORD
ends=$(date -u -d '+80 minutes' +%FT%TZ)
servers() { # <name> <input> <sum>
  pids=()
  for i in 1 2 3; do
    $pace server -listen=$ip:710$i -dir=$tmp/$1/n$i -server-archive=/work/in/$2 -server-sha256=$3 -node=host-$i -machine-type=plain -idle=2m 2> $out/$1.server$i.log & pids+=($!)
  done
}
run() { # <name> <more arguments>
  local name=$1; shift
  $pace run -members=$at -shared=$tmp/$name/shared -replay=/work/in/pace-replay -out=$out/$name -arrangement=burst -short-play=5s -job-ends=$ends -node=here -machine-type=plain \
    -steady-p99=100ms -steady-window=5s -steady-within=1m '-disk-writes=15800:measured on the machine of the trials' '-disk-writes=4590:limit of the machine of production' -server-cores=5 -server-cores-high=3 "$@"
}
play() { # <name> <input> <sum> <commit>
  mkdir -p $tmp/$1/shared; servers "$1" "$2" "$3"
  $pace replica -shared=$tmp/$1/shared 2> $out/$1.replica.log & local replica=$!
  sleep 1; run "$1" -server-commit="$4" > $out/$1.txt 2>&1; echo "== $1: pace run exit $?"
  wait $replica; echo "== $1: pace replica exit $?"
  cut -c1-330 $out/$1.txt | sed -n '1,60p'; tail -n 3 $out/$1.txt | cut -c1-600
}
close() { kill "${pids[@]}"; wait "${pids[@]}"; echo "== the servers' exit $?"; pgrep -c nats-server; }
play legion4 nats-server 80253efb9146c4988b85f4502b35f998ae131fe2cd71f66782e3d3e9e6a9b831 d88632a
ls -l $out/legion4; zcat $out/legion4/disks.tsv.gz | head -4
$pace judge -record $out/legion4/record.json.gz -replay /work/in/pace-replay -out $out/again > $out/again.txt 2>&1; echo "== pace judge exit $?"
diff <(grep -v '^commit\|judge:' $out/again.txt) <(grep -v '^commit\|pace run:' $out/legion4.txt) > $out/again.diff; echo "== the summary judged again differs in $(grep -c '^[<>]' $out/again.diff) lines"; head -6 $out/again.diff | cut -c1-300
echo "== WRONG: the same servers with another word"
mkdir -p $tmp/wrong/shared; PACE_WORD=wrong run wrong 2>&1 | cut -c1-300 | tail -n 4
echo "== WRONG: a shared directory that a replica used"
run legion4 -out=$out/used 2>&1 | cut -c1-300 | tail -n 4
echo "== WRONG: a second replica there"
$pace replica -shared=$tmp/legion4/shared 2>&1 | cut -c1-300; 
echo "== WRONG: a second server commit"
mkdir -p $tmp/commit/shared; $pace replica -shared=$tmp/commit/shared 2> $out/commit.replica.log & r=$!
run commit -server-commit=09f21ce 2>&1 | cut -c1-300 | tail -n 4; kill $r 2>/dev/null; wait $r; echo "== its replica's exit $?"
close
echo "== WRONG: a server that is killed in the window"
mkdir -p $tmp/dead/shared; servers dead nats-server 80253efb9146c4988b85f4502b35f998ae131fe2cd71f66782e3d3e9e6a9b831
$pace replica -shared=$tmp/dead/shared 2> $out/dead.replica.log & r=$!
run dead -server-commit=d88632a > $out/dead.txt 2>&1 & d=$!
until [ -e $tmp/dead/shared/plan.json ]; do sleep 0.2; done; sleep 10
victim=$(pgrep -f "nats-server.*$tmp/dead/n2/"); echo "killed n2's server $victim: $(tr '\0' ' ' < /proc/$victim/cmdline)"; kill -9 $victim
wait $d; echo "== a run whose server was killed: exit $?"; wait $r; echo "== its replica's exit $?"
grep -c 'no result' $out/dead.txt; grep 'server ended\|no result\|restart\|^copies:' $out/dead.txt | cut -c1-400; tail -n 6 $out/dead.txt | cut -c1-600
python3 -I -c 'import json,sys; r=json.load(open(sys.argv[1])); print("record: ended", r["servers"].get("ended"), "| failures", r["failures"], "| no_result", r["no_result"], "| the run ended:", r.get("ended"))' $out/dead/result.json || cat $out/dead/result.json | tr ',' '\n' | grep -i 'ended\|no_result'
date -u +"killed at about %FT%TZ minus the run's rest"; python3 -I -c 'import json,sys; r=json.load(open(sys.argv[1])); [print("slice", s["slice"], "done", s["done"], "read", s["read"], "after %.1f s" % s["seconds"], "err", s.get("err"), "notes", {k: sum(1 for n in s.get("notes") or [] if n["what"]+" "+n["kind"]==k) for k in sorted({n["what"]+" "+n["kind"] for n in s.get("notes") or []})}, "owner reads", s.get("owner_reads")) for s in r["run"]["slices"]]' $out/dead/result.json; grep 'requests without an answer' $out/dead.txt
tail -n 2 $out/dead/nats-n2.log | cut -c1-200; close
echo "== WRONG: an archive with another sum"
$pace server -listen=$ip:7109 -dir=$tmp/sum -server-archive=/work/in/nats-server -server-sha256=1be87f03d8b3903655c57405240b1d3f4ccf40d920bd58c10d3a05de79f91c07; echo "exit $?"
play legion5 legion5 1be87f03d8b3903655c57405240b1d3f4ccf40d920bd58c10d3a05de79f91c07 d9b21ea > $out/legion5.play; close >> $out/legion5.play; grep '^==\|servers:\|SHORT\|pace SHORT\|copies:\|^n[123]:\|refus' $out/legion5.play | cut -c1-400
play test testbuild ac6bd2f5e1b7df8e37e6fc5dd80491fb7a67a4db2317a1f1550d919629219ad4 09f21ce > $out/test.play; close >> $out/test.play; grep '^==\|servers:\|SHORT\|pace SHORT\|copies:\|^n[123]:\|refus' $out/test.play | cut -c1-400
exit 0
