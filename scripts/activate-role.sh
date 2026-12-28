#!/usr/bin/env bash
# Activate a single role's pre-staged skills for a host program at launch time.
#
# Called by the launcher before every session start, after mounts.
#
# Usage:
#   activate-role --role <type> --host <omp|claude|codex> --target <abs-dir> \
#     [--staged-root <dir>]
#
# --role     The resolved role type (architect planner implementer tester
#            reviewer merger controller). Custom roles are resolved by the
#            launcher before this script runs (e.g. joiner -> implementer).
# --host     The host program: omp, claude, or codex.
# --target   Absolute path to the host's skill discovery directory. Required.
#            No HOME or config-dir fallback; the launcher always supplies this.
# --staged-root  Root of pre-staged skills (default /opt/legion/role-files).
#
# Lifecycle:
#   1. Preflight: validate inputs, staged source, leak guard, and conflicts.
#      No files are changed during preflight. If preflight fails, the target
#      directory is untouched.
#   2. Cleanup: remove managed links (symlinks pointing into the staged root),
#      including dangling ones. Unrelated entries are preserved.
#   3. Link: create symlinks. If a link already points to the correct target,
#      it is kept (inode preserved). This makes repeat invocations for the
#      same role+host a no-op and heals interrupted switches.
#
# Managed link convention: a symlink whose readlink target starts with the
# staged root path is "managed". Only managed links are ever removed.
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
    --target-dir) target="$2"; shift 2 ;; # back-compat alias
    *) refuse "unknown argument: $1" ;;
  esac
done

# --- INPUT VALIDATION ---

[ -n "$role" ] || refuse "missing --role"
[ -n "$host" ] || refuse "missing --host"
[ -n "$target" ] || refuse "missing --target; the launcher must supply an absolute path"

# Refuse relative or empty target
case "$target" in
  /*) ;; # absolute: good
  *)  refuse "target must be an absolute path, got: $target" ;;
esac

# Validate host
case "$host" in
  omp|claude|codex) ;;
  *) refuse "unknown host: $host (expected omp, claude or codex)" ;;
esac

# Validate role type (resolved types only; custom names are resolved by launcher)
case "$role" in
  architect|planner|implementer|tester|reviewer|merger|controller) ;;
  *) refuse "unknown role type: $role; the launcher resolves custom roles to a known type before calling activate-role" ;;
esac

# --- PREFLIGHT (no mutations) ---

# 1. Validate staged source exists and has skills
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

# 2. Reviewer leak guard: check BEFORE any mutation
if [ "$role" != "reviewer" ]; then
  for name in "${staged_skills[@]}"; do
    case "$name" in
      thermonuclear-*)
        refuse "LEAK: staged skill $name found for role=$role; only reviewer should have review skills"
        ;;
    esac
  done
fi

# 3. Check for conflicts: unrelated entries at names we need to link
if [ -d "$target" ]; then
  for name in "${staged_skills[@]}"; do
    dest="$target/$name"
    if [ -L "$dest" ]; then
      link_target=$(readlink "$dest")
      case "$link_target" in
        "$staged_root/"*) ;; # Managed: will be replaced or kept
        *) refuse "conflict: $dest is a symlink to $link_target (outside staged root $staged_root); remove it first" ;;
      esac
    elif [ -e "$dest" ]; then
      refuse "conflict: $dest exists and is not a managed symlink; remove it first"
    fi
  done
fi

# --- MUTATIONS ---

# 4. Cleanup: remove managed links that do NOT point to the current role's
#    staged skills. This removes previous-role and previous-image links,
#    including dangling ones. Links already correct for the current activation
#    are kept (inode preserved).
mkdir -p "$target"

# Build a set of expected targets for quick lookup
declare -A expected_targets
for name in "${staged_skills[@]}"; do
  expected_targets["${staged_dir}/${name}"]=1
done

for entry in "$target"/*; do
  [ -e "$entry" ] || [ -L "$entry" ] || continue
  [ -L "$entry" ] || continue
  link_target=$(readlink "$entry")
  case "$link_target" in
    "$staged_root/"*)
      # Managed link: keep only if it points to a skill in the current activation
      if [ -z "${expected_targets[$link_target]+x}" ]; then
        rm "$entry"
      fi
      ;;
  esac
done

# 5. Link: create symlinks. Skip if the link already points to the correct
#    target (idempotent: preserves inode on repeat, heals interrupted switch).
linked=0
kept=0
for name in "${staged_skills[@]}"; do
  source="${staged_dir}/${name}"
  dest="$target/$name"
  if [ -L "$dest" ]; then
    existing=$(readlink "$dest")
    if [ "$existing" = "$source" ]; then
      kept=$((kept + 1))
      continue
    fi
    # Stale managed link at this name (shouldn't happen after cleanup, but heal)
    rm "$dest"
  fi
  ln -s "$source" "$dest"
  linked=$((linked + 1))
done

echo "$me: activated role=$role host=$host target=$target ($linked linked, $kept kept)"
