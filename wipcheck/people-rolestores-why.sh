#!/usr/bin/env bash
# people-rolestores-why.sh FAULT...: the repository's fault runner, which also prints the failing line of each named test and its message
D=packages/envoy/scripts; python3 - <<'X'
s=open('packages/envoy/scripts/airlock-mutants.sh').read()
a='		failed) caught+="${caught:+, }$package $test" ;;\n'; assert s.count(a)==1
s=s.replace(a,'''		failed)
			caught+="${caught:+, }$package $test"
			echo "WHY: $name | $test | $(grep -E 'Error Trace:|Messages:|^ *[a-z_]+_test\\.go:[0-9]+: .+' "$log" | grep -vE 'testnats: the cluster|member n[0-9]' | head -n 4 | tr -s ' \\t\\n' ' ' | cut -c1-600)"
			;;
''')
open('packages/envoy/scripts/airlock-mutants-why.sh','w').write(s)
X
chmod +x $D/airlock-mutants-why.sh; $D/airlock-mutants-why.sh "$@"; rc=$?; rm -f $D/airlock-mutants-why.sh; printf 'ROLES_FAULTS_EXIT %d\n' "$rc"; exit "$rc"
