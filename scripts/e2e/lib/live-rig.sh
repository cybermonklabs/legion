# shellcheck shell=bash disable=SC2154 # root is the caller's (see the header)

# shellcheck source-path=SCRIPTDIR source=live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=process-tree.sh
. "$root/scripts/e2e/lib/process-tree.sh"

rig_machine=legion-rig

live_rig_repository=https://github.com/cybermonklabs/legion.git

live_rig_render_grants=yes

live_rig_model() {
  local model=$1 key=${LEGION_E2E_MODEL_KEY_FILE:-}${LEGION_E2E_MODEL_KEY_COMMAND:-}
  if [ "$model" = either ]; then
    model=standin
    [ -z "$key" ] || model=gateway
  fi
  case $model in
    standin)
      if [ -n "$key" ]; then
        echo "the proof runs on the driver's stand-in model, which reads no key: unset LEGION_E2E_MODEL_KEY_FILE and LEGION_E2E_MODEL_KEY_COMMAND" >&2
        return 2
      fi
      ;;
    gateway)
      if [ -z "${LEGION_E2E_MODEL_BASE_URL:-${ANTHROPIC_BASE_URL:-}}" ]; then
        echo "the run takes the model gateway and names no base URL: set LEGION_E2E_MODEL_BASE_URL (an issue pod's ANTHROPIC_BASE_URL is taken when it is unset)" >&2
        return 2
      fi
      if [ -z "$key" ]; then
        echo "the run takes the model gateway and names no key: set LEGION_E2E_MODEL_KEY_COMMAND (a command that prints it, which Oh My Pi runs) or LEGION_E2E_MODEL_KEY_FILE (a file that holds it)" >&2
        return 2
      fi
      ;;
    *)
      echo "the proof asks for the model '$1': it is standin, gateway or either" >&2
      return 2
      ;;
  esac
  echo "$model"
}

live_rig_fetch_source() {
  if git -C "$1" cat-file -e "$2^{commit}" 2>/dev/null; then
    echo checkout
  else
    echo "$live_rig_repository"
  fi
}

live_rig_fetch() {
  local repo=$1 root=$2 sha=$3 dir=$4 source from
  source=$(live_rig_fetch_source "$root" "$sha")
  from=$source
  if [ "$source" = checkout ]; then
    from=$(git -C "$root" rev-parse --path-format=absolute --git-common-dir) || return 1
  fi
  GIT_TERMINAL_PROMPT=0 git -C "$repo" -c credential.helper= -c protocol.version=2 -c gc.auto=0 \
    -c maintenance.auto=false fetch --quiet --depth 1 --no-tags "$from" "+$sha:refs/live-rig/$sha" >&2 || return 1
  git -C "$repo" worktree add --quiet --detach "$dir" "$sha" >&2 || return 1
  printf '%s\n' "$source"
}

live_rig_leftovers() {
  local pairs pid start
  local -a pids=()
  pairs=$(marked_processes "$1") || return 2
  while read -r pid start; do
    [ -n "$pid" ] && [ "$(proc_start "$pid")" = "$start" ] || continue
    pids+=("$pid")
  done <<<"$pairs"
  [ "${#pids[@]}" -eq 0 ] || proc_describe "${pids[@]}"
}

live_rig_pin() {
  awk -F'"' -v name="$1" '$0 ~ "^\t" name " +=" {print $2; exit}' "$root/packages/daemon/internal/testenvoy/pinned.go"
}

# Remove a directory within a bound. coreutils `timeout` does this in one word, but only the
# teardown wants it, so a proof must not refuse to start on a host without it. Fall back to a
# background remove that this shell kills itself once the bound is spent.
live_rig_bounded_rm() {
  local seconds=$1 target=$2 pid ticks=0
  if command -v timeout >/dev/null 2>&1; then
    timeout --signal=KILL "$seconds" rm -rf -- "$target"
    return $?
  fi
  rm -rf -- "$target" &
  pid=$!
  while kill -0 "$pid" 2>/dev/null; do
    if [ "$ticks" -ge "$((seconds * 10))" ]; then
      kill -KILL "$pid" 2>/dev/null
      wait "$pid" 2>/dev/null
      return 137
    fi
    sleep 0.1
    ticks=$((ticks + 1))
  done
  wait "$pid"
}

live_rig_cleanup() {
  local status=$?
  local remove_wait=${live_rig_remove_wait:-20} removal_log removed attempt
  trap '' HUP
  if [ -n "$work" ] && [ "${LEGION_E2E_RUN:-}" = "$work" ]; then
    stop_marked_processes "$work" || {
      echo "the run's sweep of its own processes failed (stop_marked_processes exited $?), so a process of the run may still be running" >&2
      [ "$status" -ne 0 ] || { status=1 check=process-sweep; }
    }
  fi
  if [ -n "$work" ]; then
    removal_log=$evidence/work-removal.log
    if IFS= read -r -t "$remove_wait" removed < <(
      trap - EXIT
      unset LEGION_E2E_RUN
      exec </dev/null 2>/dev/null
      exec 2>"$removal_log"
      for attempt in 1 2 3; do
        printf 'remove %s: attempt %s\n' "$work" "$attempt" >&2
        if live_rig_bounded_rm 5 "$work" >&2; then
          printf 'removed\n'
          exit 0
        else
          printf 'removal exited %s\n' "$?" >&2
        fi
      done
      printf 'failed\n'
    ); then
      if [ "$removed" != removed ]; then
        printf 'warning: could not remove work directory %s; see %s\n' "$work" "$removal_log" >&2
      fi
    else
      printf 'warning: did not confirm removal of work directory %s within %ss; it may remain; see %s\n' \
        "$work" "$remove_wait" "$removal_log" >&2
    fi
  fi
  run_verdict "$status" \
    "$proof_label e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "$proof_label e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}

live_rig_prepare_driver() {
  local driver=$1 evidence=$2 build_info
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    cp "$LIVE_RIG_PREBUILT/driver" "$driver" || fail "could not take the prebuilt driver"
    chmod 0755 "$driver" || fail "could not make the prebuilt driver executable"
  else
    build_daemon_driver "$driver" || fail "the driver did not build"
  fi
  if [ "${LEGION_E2E_RACE:-}" = 1 ]; then
    go version -m "$driver" >"$evidence/driver-buildinfo.txt" || fail "could not read the driver's build information"
    build_info=$(<"$evidence/driver-buildinfo.txt")
    [[ $build_info == *'-race=true'* ]] || fail "the requested race detector is absent from the driver's build information"
  fi
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    note "took the driver a build Job built with -tags e2e from $LIVE_RIG_PREBUILT"
  elif [ "${LEGION_E2E_RACE:-}" = 1 ]; then
    note "built $(basename "$driver") from $root/packages/daemon with -tags e2e -race"
  else
    note "built $(basename "$driver") from $root/packages/daemon with -tags e2e"
  fi
}

live_rig_checkout_envoy() {
  local command=$1 filename=$2 revision=$3 log="$evidence/$1-build.log" info
  shift 3
  local binary="$work/$filename"
  : >"$log"
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    [ -x "$LIVE_RIG_PREBUILT/$filename" ] || refuse "LIVE_RIG_PREBUILT has no executable $filename"
    cp "$LIVE_RIG_PREBUILT/$filename" "$binary" >>"$log" 2>&1 ||
      fail "could not take the prebuilt $filename; see $log"
  else
    env -u GOWORK GOFLAGS= CGO_ENABLED=0 go -C "$root/packages/envoy" build \
      -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=$revision" \
      -o "$binary" "$@" "./cmd/$command" >>"$log" 2>&1 ||
      fail "the checkout's $filename did not build; see $log"
  fi
  info=$(go version -m "$binary") || fail "could not read the build information of $binary"
  [[ $info == *$'\tpath\t'"github.com/sjawhar/envoy/cmd/$command"$'\n'* ]] ||
    fail "$binary is not the Envoy $command command"
  if [ "$command" = dispatch ] && [[ $info != *$'\tbuild\t-tags=testhooks'* ]]; then
    fail "$binary was not built with -tags testhooks"
  fi
  if [ -e "$root/.git" ] || [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    [[ $info == *$'\tbuild\tvcs.revision='"$revision"$'\n'* ]] ||
      fail "$binary's build information does not name checkout revision $revision"
  fi
  printf 'source base: %s\n%s\n' "$revision" "$info" >"$evidence/$command.txt"
  note "the checkout's $command uses source base $revision; build information in $evidence/$command.txt"
}

live_rig_subtest_pattern() {
  local script=$1 test=$2 name
  local -a names=()
  shift 2
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
    names+=("$1")
    shift
  done
  [ "$#" -eq 0 ] || shift
  local usage
  usage="usage: $script [$(IFS='|'; printf '%s' "${names[*]}")]"
  if [ "$#" -eq 0 ]; then
    printf '%s\n' "$test"
    return 0
  fi
  if [ "$#" -eq 1 ]; then
    for name in "${names[@]}"; do
      if [ "$1" = "$name" ]; then
        printf '%s/^%s$\n' "$test" "$1"
        return 0
      fi
    done
  fi
  echo "$usage" >&2
  return 2
}

live_rig_proof() {
  local slug=$2 pattern=$3 expect=${5:-pass} wanted=${6:-either} test_name nats_bin choice
  local base model_id key_from name repo listener_from grants_from changed missing leftovers removed
  local line waited release revision image grants_release grants_revision ldflags live_rig_status=0 live_rig_proof_failed=''
  local -A pins=()
  local listener_mode=${LIVE_RIG_LISTENER:-pinned} dispatch_mode=${LIVE_RIG_DISPATCH:-}
  local checkout_revision dispatch_binary='' pin_source=${LIVE_RIG_CHECKOUT_GIT:-$root}
  proof_label=$1
  local scratch_base
  scratch_base=$(CDPATH='' cd -- "${TMPDIR:-/tmp}" && pwd -P)
  evidence=${4:-$(mktemp -d "$scratch_base/legion-e2e-$slug-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  transcript_to "$evidence/transcript.log"
  work=$(mktemp -d "$scratch_base/legion-e2e-$slug.$$.XXXXXXXX")
  export LEGION_E2E_RUN="$work"
  driver=$work/$slug.test
  started=$SECONDS
  trap live_rig_cleanup EXIT
  test_name=${pattern%%/*}
  test_name=${test_name#^}
  test_name=${test_name%\$}

  begin prerequisites
  require_test_pg_dsn go git bun awk python3
  [ -d "$root/node_modules" ] ||
    fail "$root/node_modules is missing; run \`bun install --frozen-lockfile\` at the checkout's root first: the driver packs the panes' two plugins from this checkout, and their bundles import through it"
  [ -n "${LEGION_OMP_PATH:-}" ] && [ -x "$LEGION_OMP_PATH" ] ||
    refuse "LEGION_OMP_PATH must name an executable Oh My Pi: every pane of the rig runs it"
  note "go $(go version | awk '{print $3}'), store LEGION_TEST_PG_DSN (set; not printed), Oh My Pi $("$LEGION_OMP_PATH" --version 2>&1)"
  case $expect in
    pass | fail) ;;
    *) refuse "the proof expects '$expect' of its driver: it expects pass or fail" ;;
  esac
  case $listener_mode in
    pinned | checkout) ;;
    *) refuse "LIVE_RIG_LISTENER must be pinned or checkout" ;;
  esac
  case $dispatch_mode in
    '' | checkout) ;;
    *) refuse "LIVE_RIG_DISPATCH must be unset or checkout" ;;
  esac
  if [ "$listener_mode" = checkout ] || [ "$dispatch_mode" = checkout ]; then
    if [ -e "$root/.git" ]; then
      checkout_revision=$(git -C "$root" rev-parse --verify HEAD) ||
        fail "could not read the checkout revision"
    else
      checkout_revision=${LIVE_RIG_SOURCE_REVISION:-}
    fi
    [[ $checkout_revision =~ ^[0-9a-f]{40}$ ]] ||
      refuse "checkout service builds need a full source revision in HEAD or LIVE_RIG_SOURCE_REVISION"
  fi
  if ! choice=$(live_rig_model "$wanted" 2>&1); then
    refuse "$choice"
  fi
  export LEGION_E2E_RIG_MODEL="$choice"
  if [ "$choice" = standin ]; then
    unset LEGION_E2E_MODEL_KEY_FILE LEGION_E2E_MODEL_KEY_COMMAND
    {
      printf 'model: standin (the proof asks for %s)\n' "$wanted"
      printf "turns: the driver's scripted stand-in answers every pane; the run names no base URL and no key\n"
    } >"$evidence/model.txt"
    note "the panes' model: the driver's scripted stand-in (the proof asks for $wanted; LEGION_E2E_RIG_MODEL=standin)"
  else
    key_from="a command (LEGION_E2E_MODEL_KEY_COMMAND), which Oh My Pi runs at each call"
    if [ -z "${LEGION_E2E_MODEL_KEY_COMMAND:-}" ]; then
      [ -f "$LEGION_E2E_MODEL_KEY_FILE" ] && [ -r "$LEGION_E2E_MODEL_KEY_FILE" ] ||
        refuse "LEGION_E2E_MODEL_KEY_FILE names $LEGION_E2E_MODEL_KEY_FILE, which is no file this run can read"
      key_from="a file (LEGION_E2E_MODEL_KEY_FILE), which Oh My Pi reads at each call"
    fi
    base=${LEGION_E2E_MODEL_BASE_URL:-${ANTHROPIC_BASE_URL:-}}
    model_id=${LEGION_E2E_MODEL:-}
    [ -n "$model_id" ] || model_id="the driver's default"
    printf 'model: gateway (the proof asks for %s)\nbase url: %s\nmodel id: %s\nkey: %s\n' \
      "$wanted" "$base" "$model_id" "$key_from" >"$evidence/model.txt"
    note "the panes' model: the gateway at $base, model $model_id, its key from $key_from (the proof asks for $wanted; LEGION_E2E_RIG_MODEL=gateway)"
  fi
  require_nats_server
  pass

  if [ "$listener_mode" = checkout ]; then
    begin checkout-listener
  else
    begin pinned-listener
  fi
  for name in PinnedRelease PinnedRevision PinnedImage PinnedGrantsRelease PinnedGrantsRevision; do
    pins[$name]=$(live_rig_pin "$name") || fail "could not read packages/daemon/internal/testenvoy/pinned.go"
    [ -n "${pins[$name]}" ] || fail "packages/daemon/internal/testenvoy/pinned.go names no $name"
  done
  for name in PinnedRevision PinnedGrantsRevision; do
    [[ ${pins[$name]} =~ ^[0-9a-f]{40}$ ]] ||
      fail "packages/daemon/internal/testenvoy/pinned.go's $name is '${pins[$name]}', which is not a full commit"
  done
  release=${pins[PinnedRelease]} revision=${pins[PinnedRevision]} image=${pins[PinnedImage]}
  grants_release=${pins[PinnedGrantsRelease]} grants_revision=${pins[PinnedGrantsRevision]}
  case ${LIVE_RIG_GRANTS:-pinned} in
    pinned) ;;
    checkout)
      # The checkout's own Dispatch may need rights no released envoy-infra grants yet (a candidate's new
      # stream, say): render the three users' grants from the checkout's own packages/envoy instead.
      [[ ${checkout_revision:-} =~ ^[0-9a-f]{40}$ ]] ||
        refuse "LIVE_RIG_GRANTS=checkout renders the checkout's own grants, and needs a checkout service build"
      grants_release="the checkout's own grants" grants_revision=$checkout_revision
      ;;
    *) refuse "LIVE_RIG_GRANTS must be pinned or checkout" ;;
  esac
  note "the grants: $grants_release ($grants_revision)"
  : >"$evidence/listener-build.log"
  if ! removed=$(rm -f -- "$evidence/grants.json" 2>&1); then
    fail "the grants.json an earlier run left in $evidence is still there, and the driver would read it: $removed"
  fi
  ldflags="-X github.com/sjawhar/envoy/internal/buildversion.commit=$revision"
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    for name in envoy-listener grants.json driver; do
      [ -s "$LIVE_RIG_PREBUILT/$name" ] || refuse "LIVE_RIG_PREBUILT names $LIVE_RIG_PREBUILT, which holds no $name"
    done
    grants_from="prebuilt in $LIVE_RIG_PREBUILT"
    if [ "$listener_mode" = pinned ]; then
      cp "$LIVE_RIG_PREBUILT/envoy-listener" "$work/envoy-listener" ||
        fail "could not take the prebuilt listener from $LIVE_RIG_PREBUILT"
      chmod 0755 "$work/envoy-listener" || fail "could not make the prebuilt listener executable"
      listener_from="prebuilt in $LIVE_RIG_PREBUILT"
    fi
  else
    repo=$work/pinned
    git init -q "$repo" >>"$evidence/listener-build.log" 2>&1 || fail "could not make the run's own git repository $repo"
    grants_from=$(live_rig_fetch "$repo" "$pin_source" "$grants_revision" "$work/grants-src" 2>>"$evidence/listener-build.log") ||
      fail "could not fetch $grants_revision from $(live_rig_fetch_source "$pin_source" "$grants_revision"); see $evidence/listener-build.log"
    note "fetched $grants_revision (from: $grants_from) into $work/grants-src"
  fi
  if [ "$listener_mode" = checkout ]; then
    live_rig_checkout_envoy listener envoy-listener "$checkout_revision"
  elif [ -z "${LIVE_RIG_PREBUILT:-}" ]; then
    listener_from=$(live_rig_fetch "$repo" "$pin_source" "$revision" "$work/listener-src" 2>>"$evidence/listener-build.log") ||
      fail "could not fetch $revision from $(live_rig_fetch_source "$pin_source" "$revision"); see $evidence/listener-build.log"
    (cd "$work/listener-src" && bun install --frozen-lockfile --ignore-scripts --filter './' --filter './packages/contracts') \
      >>"$evidence/listener-build.log" 2>&1 || fail "bun install at $revision failed; see $evidence/listener-build.log"
    (cd "$work/listener-src/packages/contracts" && env -u GOWORK bun run gen:go) >>"$evidence/listener-build.log" 2>&1 ||
      fail "regenerating the Go contracts at $revision failed; see $evidence/listener-build.log"
    changed=$(git -C "$work/listener-src" status --porcelain --untracked-files=no) ||
      fail "could not read the status of the tree of $revision"
    [ -z "$changed" ] ||
      fail "regenerating the Go contracts at $revision changed its tracked files, so a listener built there is not that commit's: ${changed//$'\n'/; }"
    (cd "$work/listener-src/packages/envoy" &&
      env -u GOWORK CGO_ENABLED=0 go build -ldflags "$ldflags" -o "$work/envoy-listener" ./cmd/listener) \
      >>"$evidence/listener-build.log" 2>&1 ||
      fail "the listener at $revision did not build; see $evidence/listener-build.log"
  fi
  if [ "$listener_mode" = checkout ]; then
    printf 'grants: %s %s\ngrants fetched from: %s\n' "$grants_release" "$grants_revision" "$grants_from" >>"$evidence/listener.txt"
  else
    build_info=$(go version -m "$work/envoy-listener" |
      awk '$1 == "path" {printf "path=%s ", $2} $1 == "build" && $2 ~ /^vcs\.(revision|modified)=/ {printf "%s ", $2}') ||
      fail "could not read the build information of $work/envoy-listener"
    build_info=${build_info% }
    note "the listener $work/envoy-listener of packages/envoy at $revision ($listener_from), as testenvoy.PinnedBuild says: $build_info"
    {
      printf 'listener: %s %s\n' "$release" "$revision"
      printf 'image: %s\n' "$image"
      printf 'listener fetched from: %s\n' "$listener_from"
      printf 'grants: %s %s\n' "$grants_release" "$grants_revision"
      printf 'grants fetched from: %s\n' "$grants_from"
      printf 'build: CGO_ENABLED=0 go build -ldflags "%s" -o envoy-listener ./cmd/listener\n' "$ldflags"
      printf 'binary: %s\n' "$build_info"
    } >"$evidence/listener.txt"
    [[ " $build_info " == *" vcs.revision=$revision "* && " $build_info " == *" vcs.modified=false "* ]] ||
      fail "the listener built at $revision names $build_info, and testenvoy.CheckPinned takes only vcs.revision=$revision vcs.modified=false: Go reads vcs.modified from the tree's status, its untracked files among them"
  fi
  if [ "$live_rig_render_grants" = no ]; then
    note "the grants are left out: any $evidence/grants.json an earlier run left was removed before the build, none is written, and the driver is told that path all the same"
  elif [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    python3 - "$LIVE_RIG_PREBUILT/grants.json" "$grants_revision" >"$evidence/grants.json" <<'EOF' || fail "the prebuilt grants are not the grants of $grants_revision"
import json, sys
grants = json.load(open(sys.argv[1]))
if grants.get("revision") != sys.argv[2]:
    sys.exit("the prebuilt grants name revision %r" % grants.get("revision"))
json.dump(grants, sys.stdout, indent=2)
EOF
    note "the grants of $grants_release in $evidence/grants.json, prebuilt, their revision $grants_revision"
  else
    cp "$root/scripts/e2e/lib/live-rig-grants.go.txt" "$work/grants-src/packages/envoy/infra/live-rig-grants.go" ||
      fail "could not lay live-rig-grants.go into the tree of $grants_revision"
    (cd "$work/grants-src/packages/envoy/infra" && env -u GOWORK go run $(nats_server_stamp ..) ./live-rig-grants.go "$rig_machine") \
      >"$work/grants.raw.json" 2>>"$evidence/listener-build.log" ||
      fail "the grants of $grants_revision could not be read; see $evidence/listener-build.log"
    python3 - "$work/grants.raw.json" "$grants_revision" >"$evidence/grants.json" <<'EOF' || fail "could not record the grants"
import json, sys
grants = json.load(open(sys.argv[1]))
grants["revision"] = sys.argv[2]
json.dump(grants, sys.stdout, indent=2)
EOF
    note "the grants of $grants_release in $evidence/grants.json: the listener's user core.ListenerHostPermissions($rig_machine), the sessions' core.SessionPermissions, Dispatch's core.DispatchPermissions($rig_machine)"
  fi
  note "recorded in $evidence/listener.txt"
  pass

  if [ "$dispatch_mode" = checkout ]; then
    begin checkout-dispatch
    live_rig_checkout_envoy dispatch dispatch "$checkout_revision" -tags testhooks
    dispatch_binary=$work/dispatch
    pass
  fi

  begin driver
  live_rig_prepare_driver "$driver" "$evidence"
  pass

  begin proof
  : >"$evidence/daemon.log"
  rm -f "$evidence/proof.log"
  env -u ENVOY_CONFIG_FILE -u ENVOY_MACHINE_ID -u ENVOY_URL -u ENVOY_TOKEN -u ENVOY_TOKEN_FILE \
    -u ENVOY_NATS_URL -u ENVOY_NATIVE_NATS_URL -u ENVOY_SESSION_ID -u ENVOY_ROLE_TOPICS -u ENVOY_INBOUND \
    -u DISPATCH_URL -u DISPATCH_PUBLIC_URL -u DISPATCH_HOST -u DISPATCH_PROXY_SOCKET -u DISPATCH_TOKEN \
    -u DISPATCH_TOKEN_FILE -u DISPATCH_TOKEN_BROKER -u DISPATCH_TOKEN_BROKER_READ -u DISPATCH_TOKEN_BROKER_AS_OF \
    -u DISPATCH_BROKER_TOKEN_FILE -u DISPATCH_BROKER_DPOP_KEY_FILE -u DISPATCH_RESULTS_TOKEN \
    -u DISPATCH_SESSION_ID -u DISPATCH_SESSION_TITLE -u DISPATCH_STATE_DIR \
    -u NATS_URLS -u NATS_AUTH -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u NATS_DAEMON_NKEY_SEED \
    -u NATS_DAEMON_NKEY_SEED_FILE -u NATS_DAEMON_SERVICE_TOKEN_FILE -u LEGION_E2E_NATS_URL \
    -u OMP_SESSION_ID -u OMP_SESSION_STORAGE -u OMP_SESSION_SQL_DSN -u OMP_SESSION_SQL_DSN_FILE \
    -u OMP_CONFIG_ROOT -u OMP_PROFILE -u PI_PROFILE -u PI_SESSION_FILE -u PI_SESSION_ID -u PI_CONFIG_FILES \
    -u PI_CONFIG_DIR -u PI_CODING_AGENT_DIR -u PI_SHELL_PREFIX -u PI_TOOL_CALL_ID \
    LEGION_E2E_NATS_BIN="$nats_bin" \
    LEGION_E2E_ENVOY_LISTENER="$work/envoy-listener" \
    LEGION_E2E_RIG_GRANTS="$evidence/grants.json" \
    LEGION_E2E_RIG_GRANTS_REVISION="$grants_revision" \
    LEGION_E2E_DAEMON_LOG="$evidence/daemon.log" \
    LEGION_E2E_RIG_MODEL="$choice" \
    LEGION_E2E_RIG_WORK="$work" \
    LEGION_E2E_RIG_LEAVE_OUT="${LEGION_E2E_RIG_LEAVE_OUT:-}" \
    LIVE_RIG_LISTENER="$listener_mode" \
    LEGION_E2E_RIG_DISPATCH_BINARY="$dispatch_binary" \
    TMPDIR="$work" \
    "$driver" -test.count=1 -test.timeout="${LIVE_RIG_TEST_TIMEOUT:-90m}" -test.v -test.run "$pattern" 2>&1 |
    tee "$evidence/proof.log" || live_rig_status=${PIPESTATUS[0]}
  note "the driver exited $live_rig_status"
  if ! grep -qxF "=== RUN   $test_name" "$evidence/proof.log"; then
    live_rig_proof_failed="the driver ran no $test_name: -test.run matched nothing; see $evidence/proof.log"
  elif grep -q -- "^--- SKIP: $test_name (" "$evidence/proof.log"; then
    live_rig_proof_failed="the driver skipped $test_name, so it proved nothing; its skip line is in $evidence/proof.log"
  elif [ "$expect" = pass ] && [ "$live_rig_status" -ne 0 ]; then
    live_rig_proof_failed="$test_name did not pass: the driver exited $live_rig_status; see $evidence/proof.log and $evidence/daemon.log"
  elif [ "$expect" = pass ] && ! missing=$(go_tests_passed "$evidence/proof.log" "$test_name"); then
    live_rig_proof_failed="the driver printed no --- PASS line for $missing; see $evidence/proof.log"
  fi
  if [ -n "$live_rig_proof_failed" ]; then
    echo "FAIL $check: $live_rig_proof_failed" >&2
  else
    pass
  fi

  begin teardown
  waited=0
  while :; do
    leftovers=$(live_rig_leftovers "$work") ||
      fail "the machine's processes could not be read, so whether the run left any is not known"
    [ -n "$leftovers" ] && [ "$waited" -lt 20 ] || break
    sleep 0.5
    waited=$((waited + 1))
  done
  if [ -n "$leftovers" ]; then
    while IFS= read -r line; do
      note "left: $line"
    done <<<"$leftovers"
    trap '' HUP
    stop_marked_processes "$work" || note "stop_marked_processes could not end every one of them, and said why above"
    fail "$(wc -l <<<"$leftovers") processes of the run (LEGION_E2E_RUN=$work) were still running 10 s after the driver exited, each named above; the run ended them"
  fi
  note "no process carries the run's mark (marked_processes $work names none)"
  pass
  if [ -n "$live_rig_proof_failed" ]; then
    check=proof
    exit 1
  fi
  run_end
}
