#!/usr/bin/env bash
# people-ends-why.sh FAULT...: the repository's fault runner, which also prints the first failing lines of each named test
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
chmod +x $D/airlock-mutants-ends-why.sh; exec $D/airlock-mutants-ends-why.sh "$@"
