median=2.5 p99=4
steady() { # whether the summary $1 has one minute with a median of at most $median and a p99 of at most $p99 on each of three disks. It runs in the driver, whose shell and awk are busybox's
  awk -v median="$median" -v p99="$p99" '
    /^before the servers started, / {
      minutes++; sub(/; wanted .*/, "")
      if (!sub(/^before the servers started, 1m0s from [0-9:]+: a synced write of 4 KiB took /, "")) next
      disks = split($0, disk, / \| /); met = 0
      for (i = 1; i <= disks; i++) if (disk[i] ~ /^median [0-9]+\.[0-9][0-9] ms, p99 [0-9]+\.[0-9][0-9] ms over [1-9][0-9]*$/) { split(disk[i], word, " "); met += word[2] + 0 <= median + 0 && word[5] + 0 <= p99 + 0 }
    }
    END { exit !(minutes == 1 && disks == 3 && met == 3) }' "$1"
}
n=0; mkdir -p /out/tars
record() { [ -d "/out/$1" ] || { echo "NO RECORD $1"; exit 4; }; tar -C /out -cf "/out/tars/$1.tar" "$1"; echo "RECORD $1 $(sha256sum "/out/tars/$1.tar" | cut -d" " -f1) $(stat -c %s "/out/tars/$1.tar")"; }
taken() { until [ -e "/in/taken-$1" ]; do sleep 1; done; }
run() { name=$1 load=$2 quiet=$3; shift 3; code=0
/in/pace run -members="$MEMBERS" -shared="/shared/$n" -replay=/in/replay -out="/out/$name" -arrangement="$load" -quiet-open="$quiet" -commit=c4426aa4949593fb8cf222a147b7bc91618af812 -server-commit=d88632a -job-ends="$ENDS" -node="$NODE" -machine-type="$MACHINE_TYPE" \
  -steady-clocks=20ms "$@" -server-cores=5 -server-cores-high=3 \
  -disk-writes='15800:the most that INFRA-7052 measured on a c3d-highmem-8' -disk-writes='4590:the limit of a c2d-highmem-8, the machine of production today' -short-play=5s  || code=$?; }
check() { run "check-$1" "$2" "$3" -steady-p99=1ns -steady-within=61s; [ "$code" = 3 ] && steady "/out/check-$1/summary.txt"; }
nothing() { taken "$1"; echo "ALL DONE: nothing was played"; exit 3; }
play() { n=$((n + 1)); p="$n-$1-q$2"; echo "CHECK $p begins $(date -u +%FT%TZ)"
  if check "$p" "$1" "$2"; then echo "CHECK $p met"; record "check-$p"; else echo "CHECK $p REFUSED: a median over $median ms, a p99 over $p99 ms, or no whole minute"; record "check-$p"; nothing "check-$p"; fi
  echo "PLAY $p begins $(date -u +%FT%TZ)"; run "$p" "$1" "$2" -steady-p99=4ms -steady-within=5m; echo "PLAY $p exit $code"; record "$p"; taken "check-$p"; [ "$code" != 3 ] || nothing "$p"; taken "$p"; }
play burst 10000
play burst 1
echo "ALL DONE"
