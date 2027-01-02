# shellcheck shell=bash
daemon_rig_omp() {
  local home_dir=$1 omp=$2 token=$3 project=$4
  mkdir -p "$home_dir"
  (umask 077 && printf 'e2e-operator-%s\n' "$project" >"$token")
  cat >"$omp" <<'EOF'
#!/bin/sh
if [ "$1" = --help ]; then
  echo '      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file'
  echo '      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it'
  exit 0
fi
if [ "$1" = models ]; then
  echo LEGION_LAUNCH_PROBE=loaded >&2
  [ -n "${LEGION_PROMPT_AGENTS:-}" ] && echo LEGION_PROMPT_AGENTS=resolved >&2
  [ -n "${LEGION_PROMPT_AGENTS:-}" ] && [ -z "${LEGION_SKIP_AGENT_MODELS:-}" ] && echo LEGION_AGENT_MODELS=resolved >&2
  [ -n "${LEGION_PROMPT_SKILLS:-}" ] && echo LEGION_PROMPT_SKILLS=resolved >&2
  exit 0
fi
echo 'the real-process proof launches no agent' >&2
exit 1
EOF
  chmod 0755 "$omp"
}
