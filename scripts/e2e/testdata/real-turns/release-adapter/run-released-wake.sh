#!/usr/bin/env bash
set -euo pipefail
umask 077

adapter=$(realpath "$(dirname "$0")")
mode=${1:?use rehearsal, refresh or first-start}
driver=${2:?pass the compiled wake.test by absolute path}
evidence=${3:?pass a new evidence directory below release-adapter}
checkout=${LEGION_E2E_REPO_ROOT:?pass the selected 399f checkout}
old_checkout=${LEGION_E2E_OLD_PLUGIN_ROOT:?pass the clean f770 checkout}
commit=399f783af661eb4ec9d5489793411b889cd3bcde
old_commit=f7705423a455c87742034d80b5b62f0f02a56b96

[[ $driver == /* && -x $driver && $evidence == /* && $# -eq 3 ]]
evidence=$(realpath -m "$evidence")
[[ $evidence == "$adapter/"* && ! -e $evidence ]]
[[ $(GIT_NO_LAZY_FETCH=1 git -C "$checkout" rev-parse HEAD) == "$commit" ]]
[[ $(GIT_NO_LAZY_FETCH=1 git -C "$old_checkout" rev-parse HEAD) == "$old_commit" ]]
[[ -x ${LEGION_OMP_PATH:?pass the host Oh My Pi executable for the selected fixture} ]]
[[ -x ${LEGION_E2E_NATS_BIN:?pass the NATS server executable} ]]
[[ -x ${LEGION_E2E_ENVOY_LISTENER:?pass the checkout-pinned listener binary} ]]
[[ -s ${LEGION_E2E_RIG_GRANTS:?pass the checkout-pinned NATS grants JSON} ]]
python3 -c 'import sys; from urllib.parse import urlsplit; p = urlsplit(sys.argv[1]); sys.exit(0 if p.scheme in ("postgres", "postgresql") and p.hostname == "127.0.0.1" and p.port else "use an owned loopback PostgreSQL fixture")' "${LEGION_TEST_PG_DSN:?pass the scratch PostgreSQL DSN}"

pattern='^TestWakePacingAndLoadedPluginCutoverLive$'
settings=${LEGION_E2E_WAKE_SETTINGS_DIR:-}
current_image=${LEGION_E2E_WAKE_CURRENT_IMAGE:-}
rehearsal=0
case "$mode" in
  rehearsal)
    rehearsal=1
    current_image=
    pattern+='/^loaded-old-plugin-controller-false$'
    bound=90s
    ;;
  refresh)
    [[ -n $current_image ]]
    pattern+='/^loaded-old-plugin-(controller-(true|false)|background|registration)$'
    bound=30m
    ;;
  first-start)
    [[ -n $current_image && -d $settings ]]
    pattern+='/^first-start-settings-copies$'
    bound=40m
    ;;
  *) exit 2 ;;
esac
mkdir "$evidence"
cp "$adapter/overlay/sources.json" "$evidence/sources.json"
printf '%s\n' "$commit" > "$evidence/tested-commit.txt"
printf '%s\n' "$mode" > "$evidence/mode.txt"
gomodcache=$(go env GOMODCACHE)
(
  cd "$checkout"
  env -i "PATH=$PATH" "TMPDIR=$adapter" "XDG_CACHE_HOME=$adapter/cache" \
    "GOCACHE=$adapter/go-cache" "GOMODCACHE=$gomodcache" GOPROXY=off GOSUMDB=off GIT_NO_LAZY_FETCH=1 \
    "LEGION_TEST_PG_DSN=$LEGION_TEST_PG_DSN" "LEGION_OMP_PATH=$LEGION_OMP_PATH" \
    "LEGION_E2E_ENVOY_LISTENER=$LEGION_E2E_ENVOY_LISTENER" "LEGION_E2E_RIG_GRANTS=$LEGION_E2E_RIG_GRANTS" \
    "LEGION_E2E_NATS_BIN=$LEGION_E2E_NATS_BIN" "LEGION_E2E_RIG_MODEL=standin" \
    "LEGION_E2E_REPO_ROOT=$checkout" "LEGION_E2E_CHECKOUT_ROOT=$checkout" \
    "LEGION_E2E_PREBUILT_ENVOY=${LEGION_E2E_PREBUILT_ENVOY:-}" \
    "LEGION_E2E_LEGION_BINARY=${LEGION_E2E_LEGION_BINARY:-}" \
    "LEGION_E2E_RIG_WORK=$adapter" "LEGION_E2E_RUN=$adapter" \
    "LEGION_E2E_DAEMON_LOG=$evidence/daemon.log" "LEGION_E2E_OLD_PLUGIN_ROOT=$old_checkout" \
    "LEGION_E2E_WAKE_SETTINGS_DIR=$settings" "LEGION_E2E_WAKE_RELEASED_LAUNCHER=$adapter/released-worker.py" \
    "LEGION_E2E_WAKE_CURRENT_IMAGE=$current_image" "LEGION_E2E_WAKE_IMAGE_REHEARSAL=$rehearsal" \
    "$driver" -test.run "$pattern" -test.count=1 -test.v -test.timeout "$bound"
) 2>&1 | tee "$evidence/proof.log"
grep -Eq '^--- PASS: TestWakePacingAndLoadedPluginCutoverLive \(' "$evidence/proof.log"
