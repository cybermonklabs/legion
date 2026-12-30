#!/bin/bash
# Plays the same few seconds with the program before the repair and with the one after it, in turn, and measures the writes of rows. Plays a few seconds with three `pace server` on plain directories, a `pace replica -shared` and a `pace run`, once with each server archive, and then with wrong inputs. Run from the repository's root in a container of 2 CPUs and 8 GiB.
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
git apply scratch-before.patch && (cd packages/envoy && CGO_ENABLED=0 go build -o $tmp/before ./internal/fanout/fanouttest/cmd/pace) || exit 1; after=$pace
sha256sum $tmp/before $after
sum=80253efb9146c4988b85f4502b35f998ae131fe2cd71f66782e3d3e9e6a9b831
for turn in 1-before 1-after 2-after 2-before 3-before 3-after; do
  case $turn in *before) pace=$tmp/before;; *) pace=$after;; esac
  play $turn nats-server $sum d88632a > $out/$turn.play; close >> $out/$turn.play; grep '^copies:\|requests without' $out/$turn.txt | cut -c1-300; rm -rf $tmp/$turn
done
python3 -I - $out <<'PY'
import gzip, json, sys
def at(values, share): return values[min(len(values) - 1, int(share * len(values)))] / 1e6
for turn in ['1-before', '1-after', '2-after', '2-before', '3-before', '3-after']:
    run = json.load(gzip.open(f'{sys.argv[1]}/{turn}/record.json.gz'))['result']['run']
    rows, copies = sorted(w['took'] for w in run['row_writes']), sorted(w['took'] for w in run['writes'])
    s = run['slices']
    print(f"{turn}: rows {len(rows)}, median {at(rows, .5):.2f} ms, p99 {at(rows, .99):.2f} ms, most {rows[-1] / 1e6:.2f} ms | copies {len(copies)}, median {at(copies, .5):.2f} ms, p99 {at(copies, .99):.2f} ms | refused rows {sum(x['row_refusals'] for x in s)}, unknown {sum(x['row_unknown'] for x in s)}, notes {sum(len(x.get('notes') or []) for x in s)}, owner reads {sum(x.get('owner_reads', 0) for x in s)}, refused copies {sum(1 for w in run['writes'] if w.get('refused'))}")
PY
exit 0
