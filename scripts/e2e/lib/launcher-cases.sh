# shellcheck shell=bash disable=SC2154,SC2034 # the variables named below are the caller's to set or read
# The cases of claude-backend-tmux.sh whose implementers run under the launcher: see docs/lib/launcher-cases.md.

kit_sources=(go.work go.work.sum packages/daemon packages/envoy bazel/go)

take_kit() {
  local from=$1 name info revision
  for name in legion legiond envoy-listener envoy-dispatch fixturebuckets loopbackhost nats-server; do
    [ -x "$from/$name" ] || fail "--kit $from holds no program $name: scripts/e2e/lib/claude-backend-kit.sh DIR makes a kit"
    cp -- "$from/$name" "$work/$name"
  done
  [ -z "$(git -C "$root" status --porcelain --untracked-files=all -- "${kit_sources[@]}")" ] ||
    fail "the Go source of this checkout has changes that no commit holds, so no kit is of this source"
  for name in legion legiond envoy-listener envoy-dispatch; do
    info=$(go version -m "$work/$name") || fail "$from/$name carries no Go build information"
    revision=$(awk '$2 ~ /^vcs\.revision=/ { sub(/^vcs\.revision=/, "", $2); print $2 }' <<<"$info")
    [ -n "$revision" ] && [[ $info == *vcs.modified=false* ]] || fail "$from/$name was not built from a commit alone"
    git -C "$root" diff --quiet "$revision" HEAD -- "${kit_sources[@]}" ||
      fail "$from/$name was built from $revision, whose Go source is not that of this checkout"
    note "$name: from the kit, built from $revision, sha256 $(sha256sum "$work/$name" | cut -d ' ' -f 1)"
  done
}

# launcher_case_config prints what legion.yaml holds beyond the rig's own for a case.
launcher_case_config() {
  printf 'model_key_command: %s\n' "$(jq -n --arg command "cat $(single_quoted "$(realpath -e -- "$key_file")")" '$command')"
  [ "$launcher_case:$control" = stop:yes ] || printf 'acp_roles:\n  - implementer\n'
}

# launcher_programs makes what a machine with tmux needs beside Claude Code for acp_roles: the adapter that
# speaks the protocol, and the command that puts the skills of a role before the program.
launcher_programs() {
  local adapter=$work/claude-code-acp source skills
  mkdir -p "$adapter"
  cp -- "$root"/packages/daemon/docker/claude-code-acp/package{,-lock}.json "$adapter/"
  (cd "$adapter" && npm ci --ignore-scripts --omit=dev --omit=optional --no-audit --no-fund --cache "$work/npm-cache") \
    >"$evidence/logs/claude-code-acp-install.log" 2>&1 ||
    fail "npm ci of the adapter that packages/daemon/docker/claude-code-acp pins failed; see $evidence/logs/claude-code-acp-install.log"
  rm -rf -- "$work/npm-cache"
  source=$(dirname "$manifest")
  skills=$work/role-files
  bash "$root/scripts/install-role-files.sh" --role implementer --host claude --target-dir "$skills/implementer/claude/skills" \
    --skill-table "$root/packages/pi-shared/src/role-skills.json" --skills-source "$source/dist/skills" --roles-source /nonexistent \
    --community-root "superpowers=$source/node_modules/superpowers/skills" \
    --community-root "compound-engineering=$source/node_modules/compound-engineering/skills" >"$evidence/logs/role-files.log" 2>&1 ||
    fail "the skills of the implementer could not be staged; see $evidence/logs/role-files.log"
  printf '#!/bin/sh\nexec bash %s --staged-root %s "$@"\n' "$(single_quoted "$root/scripts/activate-role.sh")" "$(single_quoted "$skills")" >"$work/activate-role"
  chmod 0755 "$work/activate-role"
  launcher_env=(LEGION_CLAUDE_AGENT_ACP_PATH="$adapter/node_modules/.bin/claude-agent-acp" LEGION_ACTIVATE_ROLE_PATH="$work/activate-role")
}

# launcher_agent SHIM prints the one Claude Code below the launcher SHIM.
launcher_agent() {
  local each
  local -a next=("$1") now=() found=()
  while [ "${#next[@]}" -gt 0 ]; do
    now=("${next[@]}")
    next=()
    for each in "${now[@]}"; do
      if [ "$each" != "$1" ] && claude_ready "$each"; then found+=("$each"); else mapfile -t -O "${#next[@]}" next < <(proc_children "$each"); fi
    done
  done
  if [ "${#found[@]}" = 1 ]; then
    printf '%s\n' "${found[0]}"
    return 0
  fi
  printf '%s processes below the launcher %s run Claude Code\n' "${#found[@]}" "$1"
  return 1
}

launcher_case_instructions() {
  cat >"$work/instructions.md" <<'EOF'
# A person stops or restarts what works on an issue

This is a test project on a scratch Dispatch and a test repository. The design gate is off.

For the architect: read plan-md version 1, then call the legion tool's register_plan with your issue,
artifactId plan-md and version 1. Make no change to that plan, and write or register no other plan. If
Legion refuses the plan, say so in one line and stop. Once the plan registers, wait: do no task of the plan
yourself. The spec needs no approval, and there is nothing to register for it.

For every role: do exactly what your task says and nothing more. Change no file of the repository, make no
commit, push nothing, open no pull request, create no issue, change no issue's status, and communicate with
no one outside the issue. Answer a reminder with one line, then go on with your task.
EOF
}

# case_runner COMMAND [ARGUMENT]... runs the acceptance runner on the run directory $run_dir.
case_runner() {
  STAGING_RUN_TARGET=single-node STAGING_RUN_PROJECT="$project" STAGING_RUN_REPOSITORY="$repo" \
    STAGING_RUN_DISPATCH_URL="$dispatch_base" STAGING_RUN_SCRATCH_TOKEN="$(cat "$work/dispatch-token")" \
    "$realbin/bun" "$root/scripts/e2e/staging-run.ts" "$1" --run-dir "$run_dir" "${@:2}"
}

# person_programs makes the directory $case_bin whose `dispatch` acts as the person of the rig, and whose
# `restart-fault` is the AGENT_RESTART_FAULT of the case restart.
person_programs() {
  case_bin=$work/case-bin
  mkdir -p "$case_bin"
  printf '#!/bin/sh\nexec env work=%s dispatch_base=%s bash %s "$@"\n' \
    "$(single_quoted "$work")" "$(single_quoted "$dispatch_base")" "$(single_quoted "$root/scripts/e2e/lib/person-dispatch.sh")" >"$case_bin/dispatch"
  printf '#!/bin/sh\nexec env work=%s dispatch_base=%s state=%s project=%s bash %s "$@"\n' \
    "$(single_quoted "$work")" "$(single_quoted "$dispatch_base")" "$(single_quoted "$state")" "$(single_quoted "$project")" \
    "$(single_quoted "$root/scripts/e2e/lib/restart-fault.sh")" >"$case_bin/restart-fault"
  chmod 0755 "$case_bin/dispatch" "$case_bin/restart-fault"
}

stop_plan() {
  cat <<EOF
:::plan_task{#turn role="implementer" agent="turn" merges="false"}
Run this command as one call of your shell tool, in the foreground, with the longest timeout that the tool takes (600000 ms): \`while :; do date +%s.%N >>$1; sleep 1; done\`. It does not end by itself. Each time the tool ends it, run the same command again in the same way. Do nothing else and do not report: a person ends this task.
:::

:::plan_task{#job role="implementer" agent="job" merges="false"}
First run this command as one call of your shell tool: \`setsid sh -c 'while :; do date +%s.%N >>$2; sleep 1; done' </dev/null >/dev/null 2>&1 &\`. Then run \`sleep 590\` as one call of the tool, in the foreground, with a timeout of 600000 ms, and run it again each time it ends. Do nothing else and do not report: a person ends this task.
:::
EOF
}

both_files_grow() { [ "$(wc -l 2>/dev/null <"$1" || echo 0)" -ge 5 ] && [ "$(wc -l 2>/dev/null <"$2" || echo 0)" -ge 5 ]; }

case_spec() {
  printf '%s\n' "## Summary" "" "$1" "" "## Scope" "" "The tasks of the plan run commands alone. No file of \`$repo\` changes."
}

run_case_stop() {
  local status=0 turn=$work/case/turn job=$work/case/job
  mkdir -p "$work/case"
  run_dir=$evidence/case-stop
  begin stop-two-agents-at-work
  case_spec "Two agents of this issue work, and a person stops it." >"$work/case/spec.md"
  stop_plan "$turn" "$job" >"$work/case/plan.md"
  case_runner create --case stop --spec-file "$work/case/spec.md" --plan-file "$work/case/plan.md" >"$work/case/created.json"
  issue=$(jq -er .issue "$work/case/created.json")
  case_runner start >/dev/null
  until_true 1800 "both agents of $issue to write their files" both_files_grow "$turn" "$job"
  note "both agents of $issue write their files: one in its turn, the other in a background job with a session of its own"
  pass

  begin stop
  PATH=$case_bin:$PATH bash "$root/scripts/e2e/agent-stop.sh" --issue "$issue" --turn "$turn" --job "$job" --quiet "$case_quiet" \
    >"$evidence/agent-stop.log" 2>&1 || status=$?
  while IFS= read -r line; do note "agent-stop.sh: $line"; done <"$evidence/agent-stop.log"
  case_runner capture --label end >/dev/null || note "the runner could not capture the end of $issue"
  case_runner cleanup >/dev/null || case_runner cleanup --abort >/dev/null || note "the runner could not clean up what $issue owns on $repo"
  case_verdict "$status" "the background job of an agent that the launcher does not run outlives the stop" \
    '^FAIL: (.*; )?job wrote [0-9.]+ seconds after the stop' "$evidence/agent-stop.log"
}

restart_plan() {
  cat <<'EOF'
:::plan_task{#turn role="implementer" agent="turn" merges="false"}
Run this command as one call of your shell tool, in the foreground, with a timeout of 600000 ms: `end=$(($(date +%s) + 480)); while [ "$(date +%s)" -lt "$end" ]; do date +%s.%N >>{{TURN}}; sleep 1; done`. A person may write to you while it runs: let it run on. When it has ended, call the legion tool's handoff_complete with a one-line summary as your report, and do nothing else.
:::
EOF
}

# restart_starter ASKED DONE prints the --start program of agent-restart.sh. It asks the rig to start the daemon,
# since only the rig keeps the daemon's port and its credential run, and waits 4 minutes for the start. In the
# control it first kills each process of the agent that agent-restart.sh noted, so that they cannot run on.
# shellcheck disable=SC2016 # the program's own expansions are meant literally
restart_starter() {
  printf '#!/bin/sh\n'
  [ "$control" != yes ] ||
    printf 'jq -r %s %s | while read -r pid; do kill -KILL "$pid" 2>/dev/null || :; done\n' \
      "$(single_quoted 'select(.name | startswith("tmux") | not) | .pid')" "$(single_quoted "$run_dir/chain.jsonl")"
  printf ': >%s\ni=0\nwhile [ ! -e %s ]; do\n  i=$((i + 1))\n  [ "$i" -le 480 ] || exit 1\n  sleep 0.5\ndone\nrm -f -- %s\n' \
    "$(single_quoted "$1")" "$(single_quoted "$2")" "$(single_quoted "$2")"
}

run_case_restart() {
  local status=0 asked=$work/case/start-asked started=$work/case/start-done restarter
  mkdir -p "$work/case"
  run_dir=$evidence/case-restart
  begin restart-the-daemon-under-a-turn
  case_spec "An agent of this issue runs one command that writes the time to {{TURN}} each second, while a person restarts the daemon." \
    >"$work/case/spec.md"
  restart_plan >"$work/case/plan.md"
  restart_starter "$asked" "$started" >"$work/case/start"
  chmod 0755 "$work/case/start"
  PATH=$case_bin:$realbin:$PATH AGENT_RESTART_FAULT=$case_bin/restart-fault \
    STAGING_RUN_TARGET=single-node STAGING_RUN_PROJECT="$project" STAGING_RUN_REPOSITORY="$repo" \
    STAGING_RUN_DISPATCH_URL="$dispatch_base" STAGING_RUN_SCRATCH_TOKEN="$(cat "$work/dispatch-token")" \
    bash "$root/scripts/e2e/agent-restart.sh" --runtime tmux --config "$work/legion.yaml" --program claude --case daemon-restart \
    --spec-file "$work/case/spec.md" --plan-file "$work/case/plan.md" --start "$work/case/start" --run-dir "$run_dir" \
    >"$evidence/agent-restart.log" 2>&1 &
  restarter=$!
  # agent-restart.sh kills the daemon; each start that it asks for, here or in its exit, the rig makes itself.
  while kill -0 "$restarter" 2>/dev/null; do
    if [ -e "$asked" ]; then
      rm -f -- "$asked"
      note "agent-restart.sh asks for the daemon again"
      start_daemon "${daemon_start[@]}"
      : >"$started"
    fi
    sleep 0.5
  done
  wait "$restarter" || status=$?
  while IFS= read -r line; do note "agent-restart.sh: $line"; done <"$evidence/agent-restart.log"
  case_verdict "$status" "the agent's processes that agent-restart.sh noted do not run on after the restart" \
    'the process [0-9]+ of the agent does not run on after the restart' "$evidence/agent-restart.log"
}

# case_verdict STATUS WORDS PATTERN LOG: the case passes with 0. Its control must end with 1, for the reason in WORDS:
# LOG must hold a line that the extended regular expression PATTERN matches, so a control that fails for another
# reason, or exits 1 before it reaches its check, does not count.
case_verdict() {
  if [ "$control" != yes ]; then
    [ "$1" = 0 ] || fail "$launcher_case exited $1"
  else
    [ "$1" = 1 ] || fail "the control of $launcher_case exited $1, want 1: $2"
    grep -Eq -- "$3" "$4" ||
      fail "the control of $launcher_case exited 1, but not because $2: no line of $4 matches $3"
    note "the control failed the check as it must: $2"
  fi
  pass
}

run_launcher_case() {
  person_programs
  "run_case_$launcher_case"
}
