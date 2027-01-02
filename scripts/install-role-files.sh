#!/usr/bin/env bash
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
shared_skills=""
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
    --shared-skills) shared_skills="$2"; shift 2 ;;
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

script_dir="$(dirname "${BASH_SOURCE[0]}")"
repo_root="$(cd "$script_dir/.." && pwd -P)"
[ -n "$skills_source" ] || skills_source="$repo_root/skills"
[ -n "$roles_source" ] || roles_source="$repo_root/.legion/roles"

if [ -n "$target_dir" ]; then
  :
elif [ "$host" = "omp" ] || [ "$host" = "codex" ]; then
  target_dir="${HOME}/.agents/skills"
elif [ "$host" = "claude" ]; then
  config_dir="${CLAUDE_CONFIG_DIR:-$HOME/.claude}"
  target_dir="$config_dir/skills"
else
  refuse "unknown host: $host (expected omp, claude or codex)"
fi

[ -n "$skill_table" ] || skill_table="$repo_root/packages/pi-shared/src/role-skills.json"
[ -f "$skill_table" ] || refuse "role-skills.json not found at $skill_table"

row_skills=$(jq -r --arg role "$role" '
  .[$role] // empty
  | ("legion", "superpowers", "compound-engineering") as $key
  | [$key, (.[$key] // [] | .[])] | join(" ")
' "$skill_table" 2>/dev/null) && [ -n "$row_skills" ] ||
  refuse "role \"$role\" not found in $skill_table"

# model_invoked says whether Legion's prompts tell the model to load the skill, as MODEL_INVOKED in
# packages/pi-shared/src/role-skills.ts does.
model_invoked() {
  [ "$1/$2" = "compound-engineering/ce-dogfood" ]
}

# allow_model_invocation takes the line that forbids it out of the skill's front matter.
allow_model_invocation() {
  local file=$1 text
  text=$(awk '
    NR == 1 && $0 == "---" { front = 1; print; next }
    front && $0 == "---" { front = 0 }
    front && $0 == "disable-model-invocation: true" { cut = 1; next }
    { print }
    END { exit !cut }
  ' "$file") || refuse "$file has no disable-model-invocation line in its front matter, and the prompts load the skill"
  printf '%s\n' "$text" > "$file"
}

<<<<<<< 22525e23fb325b87cfcd2f212fcbb461e2cc0444
skill_keys=()
skill_names=()
skill_sources=()
installed=()
while read -r source_key listed; do
  for name in $listed; do
    case "$source_key" in
      legion) source_dir="$skills_source/$name" ;;
      *)
        root="${community_roots[$source_key]:-}"
        [ -n "$root" ] || refuse "no community root for $source_key; use --community-root $source_key=<dir>"
        source_dir="$root/$name"
        ;;
    esac
=======
install_skill() {
  local source_key=$1 name=$2 source_dir
  case "$source_key" in
    legion) source_dir="$skills_source/$name" ;;
    shared) source_dir="$shared_skills/$name" ;;
    *)
      local root="${community_roots[$source_key]:-}"
      [ -n "$root" ] || refuse "no community root for $source_key; use --community-root $source_key=<dir>"
      source_dir="$root/$name"
      ;;
  esac
>>>>>>> 5f7afceaa3d02a1d3a7d61fa4a2dee3478c84e62

    [ -d "$source_dir" ] || refuse "$source_key skill \"$name\" not found at $source_dir"
    [ -f "$source_dir/SKILL.md" ] || refuse "$source_dir/SKILL.md is missing"
    skill_keys+=("$source_key")
    skill_names+=("$name")
    skill_sources+=("$source_dir")
    installed+=("$target_dir/$name")
  done
done <<< "$row_skills"

if [ "${#installed[@]}" -gt 0 ]; then
  mkdir -p "${installed[@]}"
  for source_key in legion superpowers compound-engineering; do
    copies=()
    declare -A copied=()
    for i in "${!skill_keys[@]}"; do
      [ "${skill_keys[i]}" = "$source_key" ] || continue
      [ -z "${copied[${skill_names[i]}]:-}" ] || continue
      copied[${skill_names[i]}]=1
      copies+=("${skill_sources[i]}")
    done
    [ "${#copies[@]}" -eq 0 ] || cp -RH "${copies[@]}" "$target_dir/"
  done
  chmod -R a+rX,go-w "${installed[@]}"

  for i in "${!skill_names[@]}"; do
    if model_invoked "${skill_keys[i]}" "${skill_names[i]}"; then
      allow_model_invocation "${installed[i]}/SKILL.md"
    fi
    echo "$me: installed ${skill_names[i]} to ${installed[i]}"
  done
fi

if [ "$host" = "codex" ] && [ "${#installed[@]}" -gt 0 ]; then
  if [ -f "$script_dir/codex-skill-transform.js" ]; then
    transform_script="$script_dir/codex-skill-transform.js"
  elif [ -f "$script_dir/codex-skill-transform.ts" ]; then
    transform_script="$script_dir/codex-skill-transform.ts"
  elif [ -f "$repo_root/scripts/codex-skill-transform.ts" ]; then
    transform_script="$repo_root/scripts/codex-skill-transform.ts"
  else
    refuse "codex-skill-transform not found beside install-role-files or in $repo_root/scripts"
  fi
  bun "$transform_script" "${installed[@]}"
fi

if [ -n "$shared_skills" ]; then
  [ -d "$shared_skills" ] || refuse "no directory of shared skills at $shared_skills"
  for entry in "$shared_skills"/*/; do
    [ -d "$entry" ] || refuse "$shared_skills holds no skill"
    name=$(basename "$entry")
    case "$role/$name" in
      reviewer/*) ;;
      */thermonuclear-*) continue ;;
    esac
    if jq -e --arg name "$name" 'any(.[]; index($name) != null)' <<< "$row" > /dev/null; then
      refuse "the shared skill $name has the name of a skill in the row of $role"
    fi
    install_skill shared "$name"
  done
fi

role_file="$roles_source/$role.md"
if [ -f "$role_file" ]; then
  [ -n "$role_dest" ] || role_dest="/opt/legion/roles"
  mkdir -p "$role_dest"
  cp "$role_file" "$role_dest/$role.md"
  chmod 0644 "$role_dest/$role.md"
  echo "$me: installed role text to $role_dest/$role.md"
fi

echo "$me: done for role=$role host=$host"
