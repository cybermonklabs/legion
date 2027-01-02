#!/usr/bin/env bash

set -euo pipefail

me=activate-role
refuse() { echo "$me: $*" >&2; exit 1; }

role=""
host=""
staged_root="/opt/legion/role-files"
target=""

while [ $# -gt 0 ]; do
  case "$1" in
    --role) role="$2"; shift 2 ;;
    --host) host="$2"; shift 2 ;;
    --staged-root) staged_root="$2"; shift 2 ;;
    --target) target="$2"; shift 2 ;;
    --target-dir) target="$2"; shift 2 ;;
    *) refuse "unknown argument: $1" ;;
  esac
done

[ -n "$role" ] || refuse "missing --role"
[ -n "$host" ] || refuse "missing --host"
[ -n "$target" ] || refuse "missing --target; the launcher must supply an absolute path"

case "$target" in
  /*) ;;
  *)  refuse "target must be an absolute path, got: $target" ;;
esac

case "$host" in
  omp|claude|codex) ;;
  *) refuse "unknown host: $host (expected omp, claude or codex)" ;;
esac

case "$role" in
  architect|planner|implementer|tester|reviewer|merger|controller) ;;
  *) refuse "unknown role type: $role; the launcher resolves custom roles to a known type before calling activate-role" ;;
esac

staged_root=$(realpath -m "$staged_root")
staged_dir="$staged_root/$role/$host/skills"
[ -d "$staged_dir" ] || refuse "staged skills not found at $staged_dir; was install-role-files run for role=$role host=$host?"

staged_skills=()
for entry in "$staged_dir"/*/; do
  [ -d "$entry" ] || continue
  name=${entry%/}
  name=${name##*/}
  [ -f "$entry/SKILL.md" ] || continue
  staged_skills+=("$name")
done
[ "${#staged_skills[@]}" -gt 0 ] || refuse "no skills found in $staged_dir"

if [ "$role" != "reviewer" ]; then
  for name in "${staged_skills[@]}"; do
    case "$name" in
      thermonuclear-*)
        refuse "LEAK: staged skill $name found for role=$role; only reviewer should have review skills"
        ;;
    esac
  done
fi

# Claude Code reads its task agents from the directory beside its skills.
agents_dir=""
agents_target=""
staged_agents=()
if [ "$host" = "claude" ]; then
  agents_dir="$staged_root/$role/$host/agents"
  agents_target="$(dirname "$target")/agents"
  for entry in "$agents_dir"/*.md; do
    [ -f "$entry" ] || continue
    staged_agents+=("${entry##*/}")
  done
  [ "${#staged_agents[@]}" -gt 0 ] || refuse "no task agents found in $agents_dir; was the image built with them for role=$role?"
fi

# resolved_link prints the path that a symlink names, whether or not something is there.
resolved_link() {
  local link_target
  link_target=$(readlink "$1")
  case "$link_target" in
    /*) realpath -m "$link_target" ;;
    *)  realpath -m "$(dirname "$1")/$link_target" ;;
  esac
}

# check_links refuses before any change where the directory or a name in it is taken by something that is not ours.
check_links() {
  local into=$1 name dest resolved
  shift
  if [ ! -d "$into" ]; then
    if [ -e "$into" ] || [ -L "$into" ]; then
      refuse "conflict: $into exists and is not a directory; remove it first"
    fi
    return 0
  fi
  for name in "$@"; do
    dest="$into/$name"
    if [ -L "$dest" ]; then
      resolved=$(resolved_link "$dest")
      case "$resolved" in
        "$staged_root/"*) ;;
        *) refuse "conflict: $dest is a symlink to $(readlink "$dest") (resolves to $resolved, outside staged root $staged_root); remove it first" ;;
      esac
    elif [ -e "$dest" ]; then
      refuse "conflict: $dest exists and is not a managed symlink; remove it first"
    fi
  done
}

linked=0
kept=0

# link_staged makes the links of into exactly the named entries of from, and leaves what is not ours.
link_staged() {
  local from=$1 into=$2 name entry resolved source dest existing_real i
  shift 2
  mkdir -p "$into"

  local -a names=("$@") sources=() resolved_sources=() missing=()
  for name in "${names[@]}"; do
    sources+=("$from/$name")
  done
  resolved=$(realpath -m -- "${sources[@]}")
  mapfile -t resolved_sources <<< "$resolved"

  local -A expected_targets=()
  for resolved in "${resolved_sources[@]}"; do
    expected_targets["$resolved"]=1
  done

  for entry in "$into"/*; do
    [ -L "$entry" ] || continue
    resolved=$(resolved_link "$entry")
    case "$resolved" in
      "$staged_root/"*)
        if [ -z "${expected_targets[$resolved]+x}" ]; then
          rm "$entry"
        fi
        ;;
    esac
  done

  for i in "${!names[@]}"; do
    source=${sources[i]}
    dest="$into/${names[i]}"
    if [ -L "$dest" ]; then
      existing_real=$(resolved_link "$dest")
      if [ "$existing_real" = "${resolved_sources[i]}" ]; then
        kept=$((kept + 1))
        continue
      fi
      case "$existing_real" in
        "$staged_root/"*) rm "$dest" ;;
        *) refuse "unexpected unmanaged symlink at $dest -> $(readlink "$dest") (resolves to $existing_real) during link phase; aborting" ;;
      esac
    fi
    missing+=("$source")
  done
  if [ "${#missing[@]}" -gt 0 ]; then
    ln -s -t "$into" -- "${missing[@]}"
    linked=$((linked + ${#missing[@]}))
  fi
}

check_links "$target" "${staged_skills[@]}"
if [ "${#staged_agents[@]}" -gt 0 ]; then
  check_links "$agents_target" "${staged_agents[@]}"
fi

link_staged "$staged_dir" "$target" "${staged_skills[@]}"
if [ "${#staged_agents[@]}" -gt 0 ]; then
  link_staged "$agents_dir" "$agents_target" "${staged_agents[@]}"
fi

echo "$me: activated role=$role host=$host target=$target ($linked linked, $kept kept)"
