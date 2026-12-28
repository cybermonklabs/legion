#!/usr/bin/env bash
# Install role files (skills and role text) for a host program.
#
# Usage:
#   install-role-files.sh --role <role> --host <omp|claude|codex> \
#     [--target-dir <dir>] [--skills-source <dir>] [--roles-source <dir>] \
#     [--role-dest <dir>] [--skill-table <path>] [--community-root <source>=<dir>]
#
# Skills are written to the target directory, one subdirectory per skill name:
#   Default (no --target-dir):
#     omp:   $HOME/.agents/skills/
#     claude: $CLAUDE_CONFIG_DIR/skills/ (CLAUDE_CONFIG_DIR defaults to ~/.claude)
#     codex: $HOME/.agents/skills/
#   With --target-dir: <target-dir>/
#
# Role text from .legion/roles/<role>.md is written to <role-dest>/<role>.md
# when --roles-source names a directory containing the file.
#
# Community skills come from --community-root entries. The script refuses when
# a role needs community skills and no root is supplied for that source.
#
# On codex, skills with disable-model-invocation: true in their frontmatter
# get the line stripped and an agents/openai.yaml added with
# allow_implicit_invocation: false. This uses the shared codex-skill-transform.ts
# — the same code path as generateRoleFiles() in the TS layer.
#
# This is the one source of installation logic, called by the Dockerfile for
# per-role staging and by launch-time helpers for host discovery.
set -euo pipefail

me=install-role-files
refuse() { echo "$me: $*" >&2; exit 1; }

role=""
host=""
skills_source=""
roles_source=""
role_dest=""
skill_table=""
target_dir=""
declare -A community_roots

while [ $# -gt 0 ]; do
  case "$1" in
    --role) role="$2"; shift 2 ;;
    --host) host="$2"; shift 2 ;;
    --target-dir) target_dir="$2"; shift 2 ;;
    --skills-source) skills_source="$2"; shift 2 ;;
    --roles-source) roles_source="$2"; shift 2 ;;
    --role-dest) role_dest="$2"; shift 2 ;;
    --skill-table) skill_table="$2"; shift 2 ;;
    --community-root)
      key="${2%%=*}"
      value="${2#*=}"
      community_roots["$key"]="$value"
      shift 2 ;;
    *) refuse "unknown argument: $1" ;;
  esac
done

[ -n "$role" ] || refuse "missing --role"
[ -n "$host" ] || refuse "missing --host"

# Default source directories (from script location when in-tree)
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
[ -n "$skills_source" ] || skills_source="$repo_root/skills"
[ -n "$roles_source" ] || roles_source="$repo_root/.legion/roles"

# Determine target skills directory
if [ -n "$target_dir" ]; then
  : # Use the explicit target
elif [ "$host" = "omp" ] || [ "$host" = "codex" ]; then
  target_dir="${HOME}/.agents/skills"
elif [ "$host" = "claude" ]; then
  config_dir="${CLAUDE_CONFIG_DIR:-$HOME/.claude}"
  target_dir="$config_dir/skills"
else
  refuse "unknown host: $host (expected omp, claude or codex)"
fi

# Read skill list from role-skills.json
[ -n "$skill_table" ] || skill_table="$repo_root/packages/pi-shared/src/role-skills.json"
[ -f "$skill_table" ] || refuse "role-skills.json not found at $skill_table"

# Extract the role's skills using jq
row=$(jq -e --arg role "$role" '.[$role] // empty' "$skill_table" 2>/dev/null) ||
  refuse "role \"$role\" not found in $skill_table"

# Install skills for each source
install_skill() {
  local source_key=$1 name=$2 source_dir
  case "$source_key" in
    legion) source_dir="$skills_source/$name" ;;
    *)
      local root="${community_roots[$source_key]:-}"
      [ -n "$root" ] || refuse "no community root for $source_key; use --community-root $source_key=<dir>"
      source_dir="$root/$name"
      ;;
  esac

  [ -d "$source_dir" ] || refuse "$source_key skill \"$name\" not found at $source_dir"
  [ -f "$source_dir/SKILL.md" ] || refuse "$source_dir/SKILL.md is missing"

  local dest="$target_dir/$name"
  mkdir -p "$dest"
  cp -R "$source_dir/." "$dest/"
  chmod -R a+rX,go-w "$dest"

  # Codex explicit-only transform: delegate to the shared TS implementation.
  # This is the same code path generateRoleFiles() uses, so the image and the
  # generator always produce the same form.  In the Docker image the script is
  # bundled to .js (includes the yaml dependency); in the repo it is .ts.
  if [ "$host" = "codex" ]; then
    local transform_script
    local script_dir
    script_dir="$(dirname "${BASH_SOURCE[0]}")"
    # Prefer bundled .js (Docker image), then source .ts (repo).
    if [ -f "$script_dir/codex-skill-transform.js" ]; then
      transform_script="$script_dir/codex-skill-transform.js"
    elif [ -f "$script_dir/codex-skill-transform.ts" ]; then
      transform_script="$script_dir/codex-skill-transform.ts"
    elif [ -f "$repo_root/scripts/codex-skill-transform.ts" ]; then
      transform_script="$repo_root/scripts/codex-skill-transform.ts"
    else
      refuse "codex-skill-transform not found beside install-role-files or in $repo_root/scripts"
    fi
    bun "$transform_script" "$dest"
  fi

  echo "$me: installed $name to $dest"
}

# Process each source
for source_key in legion superpowers compound-engineering; do
  names=$(jq -r --arg key "$source_key" '.[$key] // [] | .[]' <<< "$row")
  for name in $names; do
    install_skill "$source_key" "$name"
  done
done

# Install role text
role_file="$roles_source/$role.md"
if [ -f "$role_file" ]; then
  [ -n "$role_dest" ] || role_dest="/opt/legion/roles"
  mkdir -p "$role_dest"
  cp "$role_file" "$role_dest/$role.md"
  chmod 0644 "$role_dest/$role.md"
  echo "$me: installed role text to $role_dest/$role.md"
fi

echo "$me: done for role=$role host=$host"
