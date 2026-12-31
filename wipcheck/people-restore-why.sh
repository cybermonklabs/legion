#!/usr/bin/env bash
# people-restore-why.sh FAULT...: the repository's fault runner, which also prints the assertions that failed, without the lines that a passing test logs too
D=packages/envoy/scripts; python3 - <<'X'
s=open('packages/envoy/scripts/airlock-mutants.sh').read()
a='		failed) caught+="${caught:+, }$package $test" ;;\n'; assert s.count(a)==1
s=s.replace(a,'''		failed)
			caught+="${caught:+, }$package $test"
			echo "WHY: $name | $test"
			grep -E '_test\\.go:[0-9]+: |^panic|timed out|Error: +|deadlock' "$log" | grep -vE '> (POST|PUT|GET|DELETE|CONNECT) |the broker holds|the command printed:$' | head -n 6 | tr -s ' \\t' ' ' | cut -c1-260 | sed 's/^/WHY:   /' || true
			;;
''')
open('packages/envoy/scripts/airlock-mutants-restore-why.sh','w').write(s)
X
chmod +x $D/airlock-mutants-restore-why.sh; exec $D/airlock-mutants-restore-why.sh "$@"
