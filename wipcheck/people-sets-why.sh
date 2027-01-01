#!/usr/bin/env bash
# why.sh FAULT...: the repository's fault runner, which also prints the first failing lines of each named test
D=packages/envoy/scripts; python3 - <<'X'
s=open('packages/envoy/scripts/airlock-mutants.sh').read()
a='		failed) caught+="${caught:+, }$package $test" ;;\n'; assert s.count(a)==1
s=s.replace(a,'''		failed)
			caught+="${caught:+, }$package $test"
			echo "WHY: $name | $test | $(grep -E '_test\\.go:[0-9]+: |^panic|testwait|timed out' "$log" | grep -vE 'each client is nats.go|was cut [0-9.a-z]+ after its right|the change said so after|> (POST|PUT|GET) |^ *[a-z_]+_test\\.go:[0-9]+: [{(]' | head -n 3 | tr -s ' \\t\\n' ' ' | cut -c1-520)"
			;;
''')
open('packages/envoy/scripts/airlock-mutants-why.sh','w').write(s)
X
chmod +x $D/airlock-mutants-why.sh; exec $D/airlock-mutants-why.sh "$@"
