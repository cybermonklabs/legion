#!/usr/bin/env bash
# people-losscipher-longfault2.sh: bun_test_long as it is, then the fault on it; only where it does not build, both once more with a writable copy of the generated tree (in this run's files alone)
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
B=("$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m); bad=0; L=//packages/envoy-client:bun_test_long
id; plain() { tr -d '\026' <"$1" | sed 's/\x1b\[[0-9;]*m//g'; }
"${B[@]}" test --color=no --jobs=8 --spawn_strategy=local --test_output=errors $L >/tmp/a.log 2>&1; echo "AS-IT-IS EXIT $?"; plain /tmp/a.log | grep -aA22 'EnvoyClientTestInputs' | cut -c1-300 | head -40
G=$(find -L "$TMPDIR/bazel" -maxdepth 9 -name 'bun_test_long_inputs' -type d 2>/dev/null | head -1); echo "OUT $G"; find "$G" -maxdepth 5 -type d -printf '%m %u %p\n' 2>/dev/null | sed "s#$G##" | head -14
run() { "${B[@]}" test --color=no --jobs=8 --spawn_strategy=local --test_output=all $L >/tmp/r.log 2>&1; code=$?; echo "LONG $1 EXIT $code"; plain /tmp/r.log | grep -aE '^ERROR|^error: |\(fail\)|\(pass\) a restricted|^ *[0-9]+ (pass|fail|skip)|^Executed|^Expected|^Received' | cut -c1-330 | head -24; }
run as-it-is
if [ "$code" = 0 ]; then echo 'BASE BUILDS IT'; else echo 'BASE DOES NOT BUILD IT'
W=packages/envoy-client/scripts/test-inputs.ts
python3 -I - "$W" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read(); a='for (const tree of generated) cpSync(tree, out, { recursive: true });\n'; assert s.count(a)==1
open(p,'w').write(s.replace(a,a+'Bun.spawnSync(["/bin/chmod", "-R", "u+w", out]);\n'))
PY
run writable; fi
[ "$code" = 0 ] || { bad=1; plain /tmp/r.log | grep -aA22 'EnvoyClientTestInputs' | cut -c1-300 | head -30; }
E=packages/cipher-client/src/environment.ts; cp $E /tmp/env.ts
python3 -I - "$E" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read(); a='  PROJECTS_VAR,\n  POOL_AUDIENCE_VAR,'; assert s.count(a)==1; open(p,'w').write(s.replace(a,'  POOL_AUDIENCE_VAR,'))
PY
run refused-with-a-project-too; cp /tmp/env.ts $E
if [ "$code" = 3 ] && plain /tmp/r.log | grep -aqF '(fail) a restricted member who names no project is told what to set'; then echo "TSFAULT refused-with-a-project-too CAUGHT"; else echo "TSFAULT refused-with-a-project-too MISSED"; bad=1; fi
"${B[@]}" shutdown; echo "LONGFAULT_EXIT $bad"; exit "$bad"
