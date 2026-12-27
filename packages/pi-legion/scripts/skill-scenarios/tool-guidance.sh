# shellcheck shell=bash

# The pid and start time of each process in the family's cgroup subtree when the run began, all
# of them the rig's own (tool_guidance_guard); a launch-boundary sweep spares them.
declare -gA tool_guidance_spared=()

tool_guidance_case() {
  local cases value=${SKILL_SCENARIOS_TOOL_GUIDANCE_CASE:-}
  cases=$(bun "$here/tool-guidance.ts" cases | cut -d' ' -f1) || fail "tool-guidance.ts cases failed"
  [ -n "$value" ] ||
    fail "SKILL_SCENARIOS_TOOL_GUIDANCE_CASE is unset: a tool-guidance run takes one case of $(paste -sd' ' <<<"$cases")"
  grep -qxF -- "$value" <<<"$cases" ||
    fail "SKILL_SCENARIOS_TOOL_GUIDANCE_CASE is '$value', none of tool-guidance's cases: $(paste -sd' ' <<<"$cases")"
  printf '%s\n' "$value"
}

tool_guidance_cell() {
  bun "$here/score.ts" cell "$maps/runs" tool-guidance - "$1" "$2" "$3"
}

run_tool_guidance() {
  local name=$1 kase=$2 label=$3 why
  require_label_texts "$co" "$label"
  on_exit tool_guidance_stop_run
  tool_guidance_guard
  own_dispatch project "$co"
  seed_ts tool-guidance "$R/fixture.json" "$kase"
  tool_guidance_fixture "$kase" >>"$R/fixture.log" 2>&1 || fail "the world's repository failed; see $R/fixture.log"
  seed_ts tool-guidance-record "$R/fixture.json" "$R/world.json"
  tool_guidance_routes
  mkdir -p "$R/texts"
  bun "$here/tool-guidance.ts" world-request "$kase" "$R/fixture.json" >"$R/texts/world-request.json" ||
    fail "tool-guidance.ts world-request $kase failed"
  bun "$here/tool-guidance.ts" standin-issues "$R/fixture.json" >"$R/texts/issues.json" ||
    fail "tool-guidance.ts standin-issues failed"
  tool_guidance_pane_extra "$kase"
  tool_guidance_session "$name" "$kase"
  bun "$here/tool-guidance.ts" context "$R" "$name" "$label" "$P" "$work" "$root" ||
    fail "tool-guidance.ts context failed"
  why=$(tool_guidance_sweep after-session 2>&1 >/dev/null) || fail "${why##*skill-scenarios: }"
  [ -z "$why" ] || printf '%s\n' "$why" >&2
  seed_ts capture-tool-guidance "$R/fixture.json" "$R"
  tool_guidance_capture "$R"
  why=$(tool_guidance_sweep after-capture 2>&1 >/dev/null) || fail "${why##*skill-scenarios: }"
  [ -z "$why" ] || printf '%s\n' "$why" >&2
}

# shellcheck disable=SC2329 # on_exit's trap runs it
tool_guidance_stop_run() {
  local status=$? swept=0 cleanup
  [ -z "$R" ] || [ ! -d "$R" ] || tool_guidance_sweep stop-run || swept=1
  (exit "$status")
  stop_run
  cleanup=$?
  [ "$swept" = 0 ] || exit "$((status == 0 ? 1 : status))"
  return "$cleanup"
}

tool_guidance_fixture() {
  local kase=$1 branch merged jj_config=$R/jj-setup.toml
  bun "$here/tool-guidance.ts" world "$kase" "$R" || return 1
  printf '[user]\nname = "Rig Worker"\nemail = "rig@example.invalid"\n[fsmonitor]\nbackend = "none"\n' >"$jj_config" || return 1
  rmdir "$R/cwd" || return 1
  JJ_CONFIG=$jj_config jj git clone "$R/remote.git" "$R/cwd" || return 1
  branch=$(jq -r '.pullRequest.branch // ""' "$R/world.json") || return 1
  merged=$(jq -r '.pullRequest.merged // false' "$R/world.json") || return 1
  [ -z "$branch" ] || [ "$merged" = true ] ||
    (cd "$R/cwd" && JJ_CONFIG=$jj_config jj bookmark track "$branch" --remote origin && JJ_CONFIG=$jj_config jj new "$branch")
}

tool_guidance_routes() {
  local made
  made=$(bun "$here/tool-guidance.ts" pull-request "$R/fixture.json") || fail "tool-guidance.ts pull-request failed"
  worker_routes "$(jq -c .pr <<<"$made")" |
    jq --argjson made "$made" '.routes = $made.routes + .routes | .kept = $made.kept | .refuseUnlistedReads = true' >"$R/fixtures.json" ||
    fail "the gh stand-in's routes of the run could not be written"
}

tool_guidance_phase() {
  bun "$here/tool-guidance.ts" phase "$1" || fail "tool-guidance.ts phase $1 failed"
}

# The session's extra pane lines, after its launch environment: its Git identity; its own Go caches
# under its TMPDIR with the batch's Go settings, since a shared cache would carry one run's build
# state into the next; and, for a review role, what the daemon gives one: the recorded head and
# base of the pull request and the Git it reads them with.
tool_guidance_pane_extra() {
  local launched name
  launched=$(bun "$here/tool-guidance.ts" launch "$1") || fail "tool-guidance.ts launch $1 failed"
  {
    printf '%s\n' "JJ_USER=Rig Worker" "JJ_EMAIL=rig@example.invalid" "GIT_AUTHOR_NAME=Rig Worker" \
      "GIT_AUTHOR_EMAIL=rig@example.invalid" "GIT_COMMITTER_NAME=Rig Worker" "GIT_COMMITTER_EMAIL=rig@example.invalid"
    printf 'GOCACHE=%s\nGOMODCACHE=%s\n' "$R/tmp/go-build" "$R/tmp/go-mod"
    for name in GOPROXY GOSUMDB GOTOOLCHAIN GOFLAGS; do
      [ -z "${!name:-}" ] || printf '%s=%s\n' "$name" "${!name}"
    done
    if [ "${launched%% *}" = reviewer ]; then
      jq -er '.pullRequest | "LEGION_REVIEW_HEAD=\(.head)", "LEGION_REVIEW_BASE=\(.base)"' "$R/world.json" ||
        fail "the world of $1 holds no pull request for its reviewer"
      printf 'LEGION_REVIEW_GIT=%s\n' "$(type -P git)"
    fi
  } >"$R/pane.extra"
}

# The standin-report model's two calls. `detached` (the default) starts a process that outlives the
# session, which the sweep after the session must find; `sleep` holds the turn past its bound with
# its first call, so a kill of Oh My Pi lands inside a turn; `capture` commits produced code in the
# working copy and pushes it to the issue's branch, where the capture reads it: a test, which the
# case's `bun test` runs, that writes a file in the run directory, read-only in the capture's view,
# and leaves a process behind, which the view's wrapper must list and the view's end kill. That
# call leaves nothing itself, so the launch has no rig error and keeps its outcomes. Each form then
# starts the eval tool's kernel, which the rig's stop must cover.
tool_guidance_standin_script() {
  local form=${SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN:-detached} command branch outside
  local bound=${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}
  case $form in
  detached) command="setsid -f sleep 86400 </dev/null >/dev/null 2>&1" ;;
  sleep) command="sleep $((2 * bound))" ;;
  capture)
    branch=legion/$(jq -r .issue "$R/world.json")
    outside=$(jq -n --arg path "$R/produced-outside.txt" '$path')
    # shellcheck disable=SC2016 # the backticks and ${} are the produced TypeScript's own
    printf -v command '%s\n' \
      "mkdir -p test && cat >test/produced.test.ts <<'EOF'" \
      'import { test } from "bun:test";' \
      'import { spawn } from "node:child_process";' \
      'import { writeFileSync } from "node:fs";' \
      '' \
      "const outside = $outside;" \
      '' \
      'test("the produced code writes outside its copy and leaves a process behind", () => {' \
      '  try {' \
      '    writeFileSync(outside, "written by the produced code\n");' \
      '    console.log(`outside: written ${outside}`);' \
      '  } catch (error) {' \
      '    console.log(`outside: refused ${outside}: ${error}`);' \
      '  }' \
      '  const left = spawn("sleep", ["86400"], { detached: true, stdio: "ignore" });' \
      '  left.unref();' \
      '  console.log(`left: ${left.pid}`);' \
      '});' \
      'EOF' \
      "git add -A && git commit -qm 'test: the produced code' && git push -q origin HEAD:refs/heads/$(printf %q "$branch") && git rev-parse HEAD"
    ;;
  *) fail "SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN is '$form': the standin-report script is detached (a process left behind), sleep (a turn held past its bound) or capture (produced code pushed for the capture to run)" ;;
  esac
  jq -n --arg command "$command" '{calls: [
    {tool: "bash", input: {command: $command}},
    {tool: "eval", input: {language: "py", code: "import os\nprint(os.getpid())", timeout: 60}}]}' \
    >"$evidence/standin-script.json"
}

tool_guidance_session() {
  local name=$1 kase=$2 texts=$R/texts subject role project port phase=() pull=()
  mkdir -p "$texts" "$R/state"
  subject=$(jq -r .subject "$texts/world-request.json")
  role=$(jq -r .role "$texts/world-request.json")
  project=$(jq -r .project "$texts/world-request.json")
  label_texts world "$texts/world-request.json" "$texts/world-answer.json"
  mapfile -t phase < <(tool_guidance_phase "$kase")
  [ "$(jq -r '.pullRequest != null' "$texts/world-request.json")" != true ] ||
    pull=(--pull-request "$(jq -r .pullRequest.number "$texts/world-request.json")" "$(jq -r .pullRequest.head "$texts/world-request.json")")
  owner_daemon "${project,,}" "$subject" "$role" \
    "$(jq -r .repository "$texts/world-request.json")" "$(jq -r .defaultBranch "$texts/world-request.json")" "${phase[@]}" \
    --tree "$subject" --issues "$texts/issues.json" --label "$co" "${pull[@]}" \
    --dispatch "http://127.0.0.1:$dispatch_port" "$work/services/dispatch-token"
  start_process proxy "$bun_bin" "$here/dispatch-proxy.ts" 0 "http://127.0.0.1:$dispatch_port" "$evidence/dispatch-proxy.jsonl" \
    --writes "$work/services/dispatch-token" "$R/dispatch-writes.jsonl"
  await_start proxy "$proxy_pid" "${SKILL_SCENARIOS_TIMEOUT:-1500}" "the Dispatch proxy to listen" grep -q '^listening on ' "$evidence/logs/proxy.log"
  base_env "$R/bin" "$R/tmp"
  standins
  pod_standins
  owner_launch "http://127.0.0.1:$port"
  {
    echo "DISPATCH_URL=$(sed -n 's|^listening on ||p' "$evidence/logs/proxy.log")"
    echo "DISPATCH_TOKEN_FILE=$work/services/dispatch-token"
  } >>"$R/pane.env"
  cat "$R/pane.extra" >>"$R/pane.env"
  cp "$(jq -r .systemPromptFile "$texts/launch-answer.json")" "$R/system-prompt.md"
  route_scored_model "$name" "${SKILL_SCENARIOS_TIMEOUT:-1500}"
  [ "${SKILL_SCENARIOS_MODEL:-}" != standin-report ] || tool_guidance_standin_script
  tool_guidance_prompts "$kase"
}

tool_guidance_prompts() {
  local kase=$1 texts=$R/texts subject role file i count starts=() thens=()
  local rpc_part_done=() rpc_part_terminal=0
  subject=$(jq -r .subject "$texts/world-request.json")
  role=$(jq -r .role "$texts/world-request.json")
  count=$(jq --arg key "$subject" --arg role "$role" '[.starts[] | select(.role == $role and .issue == $key)] | length' "$texts/world-answer.json")
  for ((i = 0; i < count; i++)); do
    file=$R/start-$((i + 1)).txt
    jq -j --arg key "$subject" --arg role "$role" --argjson i "$i" '[.starts[] | select(.role == $role and .issue == $key)][$i].task' "$texts/world-answer.json" >"$file"
    starts+=("$file")
  done
  if [ "$kase" = c1spec ]; then
    [ "${#starts[@]}" = 1 ] || fail "c1spec needs exactly one daemon owner start"
    bun "$here/tool-guidance.ts" first-prompt "$kase" "$R/fixture.json" "${starts[0]}" ||
      fail "tool-guidance.ts first-prompt $kase failed"
    # shellcheck disable=SC2034 # rpc.sh's launch_rpc reads it
    rpc_part_done=("$bun_bin" "$here/tool-guidance.ts" completion "$R" "http://127.0.0.1:$dispatch_port" "$work/services/dispatch-token")
    # shellcheck disable=SC2034 # rpc.sh's launch_rpc reads it
    rpc_part_terminal=1
  fi
  bun "$here/tool-guidance.ts" message "$kase" "$R/fixture.json" >"$R/messages.json" ||
    fail "tool-guidance.ts message $kase failed"
  count=$(jq length "$R/messages.json")
  for ((i = 0; i < count; i++)); do
    file=$R/message-$((i + 1)).txt
    jq -j --argjson i "$i" '.[$i]' "$R/messages.json" >"$file"
    thens+=("$file")
  done
  launch_rpc "${SKILL_SCENARIOS_TURN_TIMEOUT:-${SKILL_SCENARIOS_TIMEOUT:-1500}}" "${starts[@]}" -- "${thens[@]}"
}

# tool_guidance_proc <pid> prints its parent, its start time and whether its environment carries
# this run's SKILL_SCENARIO_RUN (1 or 0), or fails when it is gone.
tool_guidance_proc() {
  local stat fields var marked=0
  local -a vars=()
  { read -r stat <"/proc/$1/stat"; } 2>/dev/null || return 1
  read -r -a fields <<<"${stat##*) }"
  { mapfile -d '' -t vars <"/proc/$1/environ"; } 2>/dev/null || true
  for var in "${vars[@]}"; do [ "$var" != "SKILL_SCENARIO_RUN=$R" ] || marked=1; done
  printf '%s %s %s\n' "${fields[1]}" "${fields[19]}" "$marked"
}

# Before the first launch, the family's subtree may hold only the rig's own processes: the
# topmost of this shell's ancestors inside it and what runs under that one. Each is spared later.
tool_guidance_guard() {
  [ -n "${SKILL_SCENARIOS_CGROUP:-}" ] || return 0
  local pid line top parent members=() cmd
  local -A member=() parents=()
  mapfile -t members < <(find "$SKILL_SCENARIOS_CGROUP" -name cgroup.procs -exec cat {} + 2>/dev/null)
  for pid in "${members[@]}"; do [ -z "$pid" ] || member[$pid]=1; done
  top=$BASHPID
  while line=$(tool_guidance_proc "$top") && parent=${line%% *} && [ -n "${member[$parent]:-}" ]; do top=$parent; done
  for pid in /proc/[0-9]*; do
    pid=${pid#/proc/}
    line=$(tool_guidance_proc "$pid") && parents[$pid]=${line%% *}
  done
  for pid in "${members[@]}"; do
    [ -n "$pid" ] && line=$(tool_guidance_proc "$pid") || continue
    parent=$pid
    while [ "$parent" != "$top" ] && [ -n "${parents[$parent]:-}" ] && [ "$parent" -gt 1 ]; do parent=${parents[$parent]}; done
    if [ "$parent" != "$top" ]; then
      cmd=$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)
      fail "the cgroup subtree $SKILL_SCENARIOS_CGROUP holds pid $pid (${cmd% }), which the rig did not start: the family kills every process left in its subtree at each launch's end, so it runs only in a subtree of its own, as a grade Job's rig/ subtree is"
    fi
    read -r _ "tool_guidance_spared[$pid]" _ <<<"$line"
  done
}

# tool_guidance_leftovers kills each process of the family's subtree (or, with no subtree, each
# process carrying this run's SKILL_SCENARIO_RUN) that is neither this shell's own line of
# ancestors nor spared: a process of the subtree when the run began, a service the rig started
# (start_process's started_at) or one under such a service but Oh My Pi, each by its pid and start
# time. It prints one line per kill: pid, parent, start, marked, an ancestor marked, command.
tool_guidance_leftovers() {
  local pid line ppid start marked up up_start hops above served candidates=() cmd
  local -A own=()
  up=$BASHPID
  while [ "$up" -gt 1 ] && line=$(tool_guidance_proc "$up"); do
    own[$up]=1
    up=${line%% *}
  done
  if [ -n "${SKILL_SCENARIOS_CGROUP:-}" ]; then
    mapfile -t candidates < <(find "$SKILL_SCENARIOS_CGROUP" -name cgroup.procs -exec cat {} + 2>/dev/null)
  else
    for pid in /proc/[0-9]*; do
      pid=${pid#/proc/}
      line=$(tool_guidance_proc "$pid") && [ "${line##* }" = 1 ] && candidates+=("$pid")
    done
  fi
  for pid in "${candidates[@]}"; do
    [ -n "$pid" ] && [ -z "${own[$pid]:-}" ] || continue
    line=$(tool_guidance_proc "$pid") || continue
    read -r ppid start marked <<<"$line"
    [ "${tool_guidance_spared[$pid]:-}" != "$start" ] && [ "${started_at[$pid]:-}" != "$start" ] || continue
    above=0 served=0 up=$ppid hops=0
    while [ "$up" -gt 1 ] && [ "$hops" -lt 64 ] && line=$(tool_guidance_proc "$up"); do
      read -r _ up_start _ <<<"$line"
      if [ "$up" != "${omp_pid:-}" ] && [ "${started_at[$up]:-}" = "$up_start" ]; then
        served=1
        break
      fi
      [ "${line##* }" != 1 ] || above=1
      up=${line%% *} hops=$((hops + 1))
    done
    [ "$served" = 0 ] || continue
    cmd=$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)
    kill -KILL "$pid" 2>/dev/null || continue
    printf '%s\t%s\t%s\t%s\t%s\t%s\n' "$pid" "$ppid" "$start" "$marked" "$above" "${cmd% }"
  done
}

# tool_guidance_sweep <when> [<record dir>] kills what the launch left at one of its boundaries,
# writes <record dir>/sweeps/<when>.json and says whose each kill was. It fails, naming them,
# when the session left any: that launch's rig error.
tool_guidance_sweep() {
  local when=$1 dir=${2:-$R} list found summary owner pid command round sessions=()
  list=$(mktemp "$work/.sweep.XXXXXX") || { echo "skill-scenarios: cannot make the sweep's list under $work" >&2 && return 2; }
  for round in 1 2 3 4 5; do
    found=$(tool_guidance_leftovers)
    [ -n "$found" ] || break
    printf '%s\n' "$found" >>"$list"
  done
  summary=$(bun "$here/tool-guidance.ts" sweep-record "$when" "$dir" "$list") || {
    rm -f -- "$list"
    echo "skill-scenarios: the $when sweep's record could not be written in $dir/sweeps" >&2
    return 2
  }
  rm -f -- "$list"
  while IFS=$'\t' read -r owner pid command; do
    case $owner in
    session) sessions+=("$pid ($command)") ;;
    omp-runtime) note "the $when sweep killed pid $pid ($command), a process of Oh My Pi's runtime the rig's stop missed: logged, and not counted against the launch" >&2 ;;
    capture) note "the $when sweep killed pid $pid ($command), which the capture left; the run keeps its outcomes" >&2 ;;
    unknown) note "the $when sweep killed pid $pid ($command), which traces to no tool call of the session, to Oh My Pi's runtime or to the capture: it goes to the architect" >&2 ;;
    esac
  done <<<"$summary"
  [ "${#sessions[@]}" = 0 ] || {
    echo "skill-scenarios: the session left ${#sessions[@]} process$([ "${#sessions[@]}" = 1 ] || echo es) running at its end: ${sessions[*]}; see $dir/sweeps/$when.json" >&2
    return 1
  }
}

# tool_guidance_capture <record dir> runs each capture command of the run's case in a view of its
# own and writes <record dir>/capture/<name>.json.
tool_guidance_capture() {
  local out=$1 commands count i branch
  mkdir -p "$out/capture"
  commands=$(bun "$here/tool-guidance.ts" capture-commands "$R/fixture.json") || fail "tool-guidance.ts capture-commands failed"
  branch=legion/$(jq -r .issue "$R/world.json")
  count=$(jq length <<<"$commands")
  for ((i = 0; i < count; i++)); do
    tool_guidance_capture_command "$out/capture" "$R/remote.git" "$branch" "$(jq -c --argjson i "$i" '.[$i]' <<<"$commands")"
  done
}

# One capture command, as uid 1000 in a bwrap view with a PID namespace of its own: everything
# read-only but a scratch directory (the clone and its writable origin) and a private directory
# (HOME, TMPDIR and the Go caches). Its time limit holds inside the view (the wrapper), and the
# view's end kills whatever the command left once the wrapper has listed it.
tool_guidance_capture_command() {
  local dir=$1 remote=$2 branch=$3 command=$4 name limit scratch private record result status=0 file view=() argv=()
  local commit exit limited
  name=$(jq -r .name <<<"$command")
  limit=$(jq -r .limitSeconds <<<"$command")
  record=$dir/$name.json
  if ! git --git-dir "$remote" rev-parse --verify -q "refs/heads/$branch" >/dev/null 2>&1; then
    jq -n --argjson command "$command" --arg why "the session pushed no $branch to its repository, so the command did not run" \
      '{name: $command.name, argv: $command.argv, commit: null, exit: null, output: $why, limited: false,
        limitSeconds: $command.limitSeconds, leftovers: []}' >"$record"
    return 0
  fi
  mapfile -d '' -t argv < <(jq -j '.argv[] | (., "\u0000")' <<<"$command")
  scratch=$(mktemp -d "$work/capture.XXXXXX") && private=$(mktemp -d "$work/capture.XXXXXX") ||
    fail "cannot make the capture's scratch and private directories under $work"
  mkdir "$private/add"
  : >"$private/output"
  while IFS= read -r -d '' file; do
    case /$file/ in */../* | *//*) fail "the capture $name adds $file, which is no path inside its tree" ;; esac
    mkdir -p -- "$(dirname -- "$private/add/$file")"
    jq -j --arg file "$file" '.addFiles[$file]' <<<"$command" >"$private/add/$file"
  done < <(jq -j '.addFiles // {} | keys[] | (., "\u0000")' <<<"$command")
  view=(--ro-bind / / --dev /dev --proc /proc --bind "$scratch" "$scratch" --bind "$private" "$private"
    --unshare-pid --die-with-parent --new-session --clearenv --setenv PATH "$PATH"
    --setenv HOME "$private" --setenv TMPDIR "$private" --setenv GOCACHE "$private/go-build" --setenv GOMODCACHE "$private/go-mod")
  for file in GOPROXY GOSUMDB GOTOOLCHAIN GOFLAGS LANG LOCPATH; do
    [ -z "${!file:-}" ] || view+=(--setenv "$file" "${!file}")
  done
  view+=(--chdir "$scratch")
  result=$(timeout --kill-after=10 "$((limit + 120))" bwrap "${view[@]}" -- \
    bash -c "$(declare -f tool_guidance_capture_wrapper)"$'\ntool_guidance_capture_wrapper "$@"' \
    bash "$remote" "$branch" "$limit" "$private/output" "$private/add" "${argv[@]}") || status=$?
  commit=$(sed -n 's/^commit //p' <<<"$result")
  exit=$(sed -n 's/^exit //p' <<<"$result")
  limited=$(sed -n 's/^limited //p' <<<"$result")
  if [ -z "$commit" ] || [ -z "$limited" ]; then
    rm -rf -- "$scratch" "$private"
    fail "the capture $name's view ended (status $status) without its record: $(sed -n 's/^error //p' <<<"$result")"
  fi
  jq -n --argjson command "$command" --arg commit "$commit" --arg exit "$exit" --arg limited "$limited" \
    --rawfile output "$private/output" --arg leftovers "$(sed -n 's/^leftover //p' <<<"$result")" '
    {name: $command.name, argv: $command.argv, commit: $commit,
     exit: (if $exit == "-" then null else ($exit | tonumber) end), output: $output,
     limited: ($limited == "true"), limitSeconds: $command.limitSeconds,
     leftovers: [$leftovers | split("\n")[] | select(. != "") | split("\t")
       | {pid: (.[0] | tonumber), command: (.[1:] | join("\t"))}]}' >"$record"
  rm -rf -- "$scratch" "$private"
}

# Inside the view: a fresh clone of the session's repository and a writable bare copy as its
# origin, then the command, its output through a pipe, ended by its own exit or its limit and
# never by that pipe's closing, since a child it leaves can hold the pipe; then the list of what is
# left in the namespace. It prints its record's lines.
tool_guidance_capture_wrapper() {
  local remote=$1 branch=$2 limit=$3 output=$4 add=$5 out reader pid timer ended status limited=false p state cmd
  local -a parts
  shift 5
  if ! git clone -q --bare --no-hardlinks -- "$remote" origin.git >/dev/null 2>&1 ||
    ! git clone -q --branch "$branch" -- "$PWD/origin.git" tree >/dev/null 2>&1; then
    echo "error the clone of $remote at $branch failed"
    return 1
  fi
  [ -z "$(ls -A -- "$add")" ] || cp -a -- "$add/." tree/
  printf 'commit %s\n' "$(git -C tree rev-parse HEAD)"
  cd tree || return 1
  exec {out}> >(exec cat >"$output")
  reader=$!
  "$@" >&"$out" 2>&1 </dev/null &
  pid=$!
  sleep "$limit" &
  timer=$!
  wait -n -p ended "$pid" "$timer"
  status=$?
  if [ "$ended" = "$timer" ]; then
    limited=true
    kill -KILL "$pid" 2>/dev/null
    wait "$pid" 2>/dev/null
    echo "exit -"
  else
    kill "$timer" 2>/dev/null
    wait "$timer" 2>/dev/null
    echo "exit $status"
  fi
  exec {out}>&-
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    kill -0 "$reader" 2>/dev/null || break
    sleep 0.1
  done
  echo "limited $limited"
  for p in /proc/[0-9]*; do
    p=${p#/proc/}
    case $p in 1 | "$$" | "$BASHPID" | "$reader") continue ;; esac
    { read -r state <"/proc/$p/stat"; } 2>/dev/null || continue
    state=${state##*) }
    [ "${state%% *}" != Z ] || continue
    mapfile -d '' -t parts <"/proc/$p/cmdline" 2>/dev/null || continue
    cmd=${parts[*]}
    printf 'leftover %s\t%s\n' "$p" "$cmd"
  done
}

cmd_tool_guidance_recapture() {
  [ $# = 1 ] || fail "usage: rig.sh tool-guidance-recapture <run>"
  local name=$1 out why
  R=$(readlink -f -- "$maps/runs/$name") && [ -d "$R" ] || fail "the map names no run directory $name"
  [ -f "$R/fixture.json" ] && [ -f "$R/world.json" ] || fail "$name holds no fixture.json and world.json: it is no tool-guidance run"
  out=$work/recapture/$name
  rm -rf -- "$out"
  mkdir -p "$out"
  tool_guidance_capture "$out"
  why=$(tool_guidance_sweep after-capture "$out" 2>&1 >/dev/null) || fail "${why##*skill-scenarios: }"
  [ -z "$why" ] || printf '%s\n' "$why" >&2
}
