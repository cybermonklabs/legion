#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-client-refusals
daemon_go_script_repo
daemon_go_commit
daemon_go_settings "$scratch/settings.json"
base=cd99d1b266d76f2a70d85011d826b839708d2be0
other=0123456789abcdef0123456789abcdef01234567

refused 'a script outside scripts/e2e' 'script:mod/run.sh' --step 'script:mod/run.sh'
refused 'a script path that climbs out of scripts/e2e' 'script:scripts/e2e/../../mod/run.sh' --step 'script:scripts/e2e/../../mod/run.sh'
refused 'a script the tested tree lacks' scripts/e2e/absent.sh --step 'script:scripts/e2e/absent.sh'
refused 'a script without a doc' scripts/e2e/nodoc.sh --step 'script:scripts/e2e/nodoc.sh'
refused 'a script whose doc has no Tools: line' scripts/e2e/bare.sh --step 'script:scripts/e2e/bare.sh'
refused 'a script whose Tools: line is in a code block' scripts/e2e/fenced.sh --step 'script:scripts/e2e/fenced.sh'
refused 'a script whose doc has two Tools: lines' scripts/e2e/twice.sh --step 'script:scripts/e2e/twice.sh'
refused 'a script whose Tools: line is followed by an empty one' scripts/e2e/trailing.sh --step 'script:scripts/e2e/trailing.sh'
refused 'a Tools: line that names a path' lib/loopback-dsn.py --step 'script:scripts/e2e/paths.sh'
refused 'a script whose doc has no Cases: line' 'Cases:' --step 'script:scripts/e2e/nocases.sh'
refused 'a script whose doc has two Cases: lines' 'Cases:' --step 'script:scripts/e2e/casestwice.sh'
refused 'a Cases: line that names a path' cells/c1/cell.json --step 'script:scripts/e2e/casespaths.sh'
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
