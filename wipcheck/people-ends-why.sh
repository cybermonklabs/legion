#!/usr/bin/env bash
# people-ends-why.sh FAULT...: the repository's fault runner, which also prints the first failing lines of each named test
printf 'ENDS_FAULTS %d: %s\n' "$#" "$*"
[ "$#" -gt 0 ] || { echo 'ENDS_FAULTS_ERROR no fault is named'; exit 1; }
for f in "$@"; do
  [ "$(find packages/envoy -path '*/testdata/mutants/*' -name "$f.patch" | wc -l)" = 1 ] || { echo "ENDS_FAULTS_ERROR no single patch is named $f"; exit 1; }
done
D=packages/envoy/scripts; python3 - <<'X'
s=open('packages/envoy/scripts/airlock-mutants.sh').read()
a='		failed) caught+="${caught:+, }$package $test" ;;\n'; assert s.count(a)==1
s=s.replace(a,'''		failed)
			caught+="${caught:+, }$package $test"
			echo "WHY: $name | $test | $(grep -E '_test\\.go:[0-9]+: |^panic|testwait|timed out' "$log" | grep -vE '> (POST|PUT|GET|CONNECT) |^ *[a-z_]+_test\\.go:[0-9]+: [{(]' | grep -vE '_test\\.go:[0-9]+: the end map.* = [0-9]+ ".*" after [0-9.]+m?s$' | head -n 3 | tr -s ' \\t\\n' ' ' | cut -c1-520)"
			;;
''')
open('packages/envoy/scripts/airlock-mutants-ends-why.sh','w').write(s)
X
chmod +x $D/airlock-mutants-ends-why.sh; $D/airlock-mutants-ends-why.sh "$@" 2>&1 | tee /tmp/ends-faults.log; rc=${PIPESTATUS[0]}
ran=$(grep -cE '^(PASS|FAIL): ' /tmp/ends-faults.log); echo "ENDS_FAULTS_RAN $ran of $#, exit $rc"
[ "$ran" = "$#" ] || exit 1
exit "$rc"
