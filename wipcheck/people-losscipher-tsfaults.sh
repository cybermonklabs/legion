#!/usr/bin/env bash
# people-losscipher-tsfaults.sh: plants each fault of the client, runs the suites that must catch it, and puts the file back
set -uo pipefail
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m); bad=0; C=packages/cipher-client/src
fault() { # NAME FILE OLD NEW WANTED LABEL
  cp "$2" /tmp/kept.ts
  python3 -I - "$2" "$3" "$4" <<'PY' || { echo "TSFAULT $1 NOT PLANTED"; bad=1; return; }
import sys
p,a,b=sys.argv[1:]; s=open(p).read(); assert s.count(a)==1,(s.count(a),a); open(p,'w').write(s.replace(a,b))
PY
  "${B[@]}" test --jobs=8 --spawn_strategy=local --test_output=all "$6" >/tmp/tf.log 2>&1; code=$?
  cp /tmp/kept.ts "$2"; tr -d '\026' </tmp/tf.log >/tmp/tf.txt
  echo "TSFAULT $1 exit $code"; grep -aE '^\(fail\)|\(fail\) |error: |^Expected|^Received' /tmp/tf.txt | cut -c1-330 | head -24
  if [ "$code" = 3 ] && grep -aqF "(fail) $5" /tmp/tf.txt; then echo "TSFAULT $1 CAUGHT by: $5"; else echo "TSFAULT $1 MISSED"; bad=1; fi
}
ONE="a restricted member's trade that names no project fails for good"
fault unread "$C/token-client.ts" 'answered[ANSWER_PROJECTS_REQUIRED] === true' 'answered[ANSWER_PROJECTS_REQUIRED] === "never"' "$ONE" //packages/cipher-client:bun_test
fault traded-again "$C/token-errors.ts" $'    error instanceof ProjectsRequiredError ||\n' '' "$ONE" //packages/cipher-client:bun_test
fault every-answer "$C/token-client.ts" 'answered[ANSWER_PROJECTS_REQUIRED] === true' 'this.#projects.length === 0' "with a sign-in, the trade is the person's" //packages/cipher-client:bun_test
fault asks-for-a-new-sign-in "$C/token-client.ts" 'throw new ProjectsRequiredError(this.describe());' 'throw new (require("./token-errors").SignInEndedError)("the broker", this.describe());' "$ONE" //packages/cipher-client:bun_test
fault refused-with-a-project-too "$C/environment.ts" $'  PROJECTS_VAR,\n  POOL_AUDIENCE_VAR,' $'  POOL_AUDIENCE_VAR,' "a restricted member who names no project is told what to set" //packages/envoy-client:bun_test_long
"${B[@]}" shutdown; git status --short | head; printf 'TSFAULTS_EXIT %d\n' "$bad"; exit "$bad"
