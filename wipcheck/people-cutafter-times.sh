#!/usr/bin/env bash
# people-cutafter-times.sh: the three live parts of the cut as Bazel runs them, with their binaries built before, each alone on four processors, twice, with the time of each test
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m); E=//packages/envoy/cmd/cipherd; P=("$E:cipherd_connection_cut_test" "$E:cipherd_frozen_server_test" "$E:cipherd_list_look_test")
"${B[@]}" build --jobs=8 --spawn_strategy=local "${P[@]}" >/tmp/tb.log 2>&1; rc=$?; echo "TIMES_BUILD_EXIT $rc"; [ $rc = 0 ] || { tail -40 /tmp/tb.log; exit 1; }
"${B[@]}" shutdown
cpus=$(taskset -pc $$ | sed 's/.*: //' | python3 -I -c "
o=[]
for p in input().split(','):
    a,_,b=p.partition('-'); o+=range(int(a),int(b or a)+1)
print(','.join(map(str,o[:4])))")
bad=0
for round in 1 2; do for p in "${P[@]}"; do
  taskset -c "$cpus" "${B[@]}" test --jobs=2 --local_test_jobs=1 --spawn_strategy=local --nocache_test_results --test_output=all --test_arg=-test.v "$p" >/tmp/t.log 2>&1; rc=$?; [ $rc = 0 ] || bad=1
  echo "PART ${p##*:} round $round rc $rc on $cpus: $(grep -aE '(PASSED|FAILED|TIMEOUT) in ' /tmp/t.log | tr -s ' ' | head -2)"
  grep -aE '^ *--- (PASS|FAIL|SKIP)|^FAIL|panic:|stands still|counted both ends|goes on$|is let in at|gave its first answer|is finished$|Starting nats-server' /tmp/t.log | cut -c1-200 | head -60
done; done
"${B[@]}" shutdown; echo "TIMES_EXIT $bad"; exit $bad
