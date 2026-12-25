#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-client
daemon_go_script_repo
mapfile -t guards < <(grep -o 'script:scripts/e2e/[A-Za-z0-9_][A-Za-z0-9_.-]*[.]sh' "$e2e/docs/daemon-go-job.md" | sort -u)
for guard in "${guards[@]}"; do
  name=$(basename "$guard" .sh)
  printf '#!/usr/bin/env bash\n' >"$repo/scripts/e2e/$name.sh"
  cp "$e2e/docs/$name.md" "$repo/scripts/e2e/docs/$name.md"
done
daemon_go_commit
daemon_go_settings "$scratch/settings.json"
base=cd99d1b266d76f2a70d85011d826b839708d2be0
other=0123456789abcdef0123456789abcdef01234567

expect 'daemon-go-job.md names a script the Job runs' "$([ "${#guards[@]}" -gt 0 ] && echo named || echo 'none named')" named
for guard in "${guards[@]}"; do
  name=$(basename "$guard" .sh)
  submit "documented-$name" --step "$guard"
  expect "$guard, which daemon-go-job.md runs: the client reads the tools of its doc" "$status" 0
  [ "$status" = 0 ] || cat "$scratch/documented-$name.log" >&2
  expect "$guard, which daemon-go-job.md runs: its doc names a tool" \
    "$(jq '.steps[0].tools | length > 0' "$scratch/documented-$name/config.json" 2>/dev/null)" true
done

submit script-only --step 'script:scripts/e2e/guard.sh' --env RESULTS_MANY_HEADS_BASELINE=abc --build-dispatch "DISPATCH_BIN=$base"
expect 'a script step: the client renders the Job' "$status" 0
expect "a script step: the step names the script, the script as its one result, and each tool of its doc's Tools: line once" \
  "$(jq -c .steps "$scratch/script-only/config.json")" \
  '[{"script":"scripts/e2e/guard.sh","tests":["scripts/e2e/guard.sh"],"tools":["go","bun","curl","pg_dump"]}]'
expect 'a script step: the configuration names each server the Job builds' \
  "$(jq -c .build_dispatch "$scratch/script-only/config.json")" "[{\"name\":\"DISPATCH_BIN\",\"commit\":\"$base\"}]"
expect 'a script step: Bazel is asked about no Go package' "$(grep -c '//mod:' "$FAKE_CALLS/bazel-query" || true)" 0
expect '--env takes a name without the LEGION_ prefix' "$(jq -r .env.RESULTS_MANY_HEADS_BASELINE "$scratch/script-only/config.json")" abc
expect "--env's name is not in the container's environment, which the Job's bootstrap reads" \
  "$(grep -c 'RESULTS_MANY_HEADS_BASELINE' "$scratch/script-only/job.yaml" || true)" 0

submit go-then-script --step 'mod:.:TestA' --step 'script:scripts/e2e/proof.sh'
expect 'a Go step, then a script step: the client renders the Job' "$status" 0
expect 'a Go step, then a script step: the Job keeps their order' \
  "$(jq -c '[.steps[] | .dir // .script]' "$scratch/go-then-script/config.json")" '["mod","scripts/e2e/proof.sh"]'
expect 'a Go step beside a script step: Bazel is asked about its package' \
  "$(grep -qF '//mod:*' "$FAKE_CALLS/bazel-query" && echo asked || echo 'not asked')" asked
expect "a script step: the tools of its doc's Tools: line" "$(jq -c '.steps[1].tools' "$scratch/go-then-script/config.json")" '["git","tar"]'
expect 'a Go step: the configuration names no server to build' "$(jq -c .build_dispatch "$scratch/go-then-script/config.json")" '[]'

submit script-then-go --step 'script:scripts/e2e/proof.sh' --step 'mod:.:TestA'
expect 'a script step, then a Go step: the client renders the Job' "$status" 0
expect 'a script step, then a Go step: the Job keeps their order' \
  "$(jq -c '[.steps[] | .dir // .script]' "$scratch/script-then-go/config.json")" '["scripts/e2e/proof.sh","mod"]'

refused 'a script outside scripts/e2e' 'script:mod/run.sh' --step 'script:mod/run.sh'
refused 'a script path that climbs out of scripts/e2e' 'script:scripts/e2e/../../mod/run.sh' --step 'script:scripts/e2e/../../mod/run.sh'
refused 'a script the tested tree lacks' scripts/e2e/absent.sh --step 'script:scripts/e2e/absent.sh'
refused 'a script without a doc' scripts/e2e/nodoc.sh --step 'script:scripts/e2e/nodoc.sh'
refused 'a script whose doc has no Tools: line' scripts/e2e/bare.sh --step 'script:scripts/e2e/bare.sh'
refused 'a script whose Tools: line is in a code block' scripts/e2e/fenced.sh --step 'script:scripts/e2e/fenced.sh'
refused 'a script whose doc has two Tools: lines' scripts/e2e/twice.sh --step 'script:scripts/e2e/twice.sh'
refused 'a script whose Tools: line is followed by an empty one' scripts/e2e/trailing.sh --step 'script:scripts/e2e/trailing.sh'
refused 'a Tools: line that names a path' lib/loopback-dsn.py --step 'script:scripts/e2e/paths.sh'
refused 'a short commit to build' DISPATCH_BIN=cd99d1b --step 'script:scripts/e2e/guard.sh' --build-dispatch DISPATCH_BIN=cd99d1b
refused 'a variable name that is not upper case' "dispatch_bin=$base" \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "dispatch_bin=$base"
refused 'one name built twice' DISPATCH_BIN \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --build-dispatch "DISPATCH_BIN=$other"
accepted 'two names built' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --build-dispatch "OTHER_BIN=$other"
refused 'a build no script step reads' '' --step 'mod:.:TestA' --build-dispatch "DISPATCH_BIN=$base"
accepted 'the same build beside a script step' \
  --step 'mod:.:TestA' --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base"
refused 'a build over the runner-owned DATABASE_URL' DATABASE_URL --step 'script:scripts/e2e/guard.sh' --build-dispatch "DATABASE_URL=$base"
refused '--env of the runner-owned DATABASE_URL' DATABASE_URL --step 'script:scripts/e2e/guard.sh' --env DATABASE_URL=postgres://elsewhere
refused '--env of a name the Job template sets' HOME --step 'script:scripts/e2e/guard.sh' --env HOME=/elsewhere
refused '--env of the bucket the cluster gives the pod' BUILD_IO_BUCKET --step 'script:scripts/e2e/guard.sh' --env BUILD_IO_BUCKET=elsewhere
refused '--env of a nats-server path the runner exports' TESTNATS_SERVER_2_15_4 \
  --step 'script:scripts/e2e/guard.sh' --env TESTNATS_SERVER_2_15_4=/elsewhere
refused '--env of a name a build sets' DISPATCH_BIN \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --env DISPATCH_BIN=/elsewhere
accepted '--env of another name beside a build' \
  --step 'script:scripts/e2e/guard.sh' --build-dispatch "DISPATCH_BIN=$base" --env OTHER=/elsewhere
refused '--env of a name that is not upper case' lower=x --step 'script:scripts/e2e/guard.sh' --env lower=x

exit "$failed"
