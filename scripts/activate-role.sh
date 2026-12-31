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
  name=$(basename "$entry")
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

if [ -d "$target" ]; then
  for name in "${staged_skills[@]}"; do
    dest="$target/$name"
    if [ -L "$dest" ]; then
      link_target=$(readlink "$dest")
      case "$link_target" in
        /*) resolved=$(realpath -m "$link_target") ;;
        *)  resolved=$(realpath -m "$(dirname "$dest")/$link_target") ;;
      esac
      case "$resolved" in
        "$staged_root/"*) ;;
        *) refuse "conflict: $dest is a symlink to $link_target (resolves to $resolved, outside staged root $staged_root); remove it first" ;;
      esac
    elif [ -e "$dest" ]; then
      refuse "conflict: $dest exists and is not a managed symlink; remove it first"
    fi
  done
fi

mkdir -p "$target"

declare -A expected_targets
for name in "${staged_skills[@]}"; do
  expected_targets["$(realpath -m "${staged_dir}/${name}")"]=1
done

for entry in "$target"/*; do
  [ -e "$entry" ] || [ -L "$entry" ] || continue
  [ -L "$entry" ] || continue
  link_target=$(readlink "$entry")
  case "$link_target" in
    /*) resolved=$(realpath -m "$link_target") ;;
    *)  resolved=$(realpath -m "$(dirname "$entry")/$link_target") ;;
  esac
  case "$resolved" in
    "$staged_root/"*)
      if [ -z "${expected_targets[$resolved]+x}" ]; then
        rm "$entry"
      fi
      ;;
  esac
done

linked=0
kept=0
for name in "${staged_skills[@]}"; do
  source="${staged_dir}/${name}"
  source_real=$(realpath -m "$source")
  dest="$target/$name"
  if [ -L "$dest" ]; then
    existing=$(readlink "$dest")
    case "$existing" in
      /*) existing_real=$(realpath -m "$existing") ;;
      *)  existing_real=$(realpath -m "$(dirname "$dest")/$existing") ;;
    esac
    if [ "$existing_real" = "$source_real" ]; then
      kept=$((kept + 1))
      continue
    fi
    case "$existing_real" in
      "$staged_root/"*) rm "$dest" ;;
      *) refuse "unexpected unmanaged symlink at $dest -> $existing (resolves to $existing_real) during link phase; aborting" ;;
    esac
  fi
  ln -s "$source" "$dest"
  linked=$((linked + 1))
done

echo "$me: activated role=$role host=$host target=$target ($linked linked, $kept kept)"

# INFRA-6469 one-job stress: do not merge.
