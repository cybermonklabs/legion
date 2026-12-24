# shellcheck shell=bash
# shellcheck disable=SC2154 # dotfiles and work are the gate's

release_commit() {
  tag="$1-v$2"
  mkdir -p "$work/tags"
  if [ -s "$work/tags/$tag" ]; then
    tag_commit=$(<"$work/tags/$tag")
    return 0
  fi
  tag_commit=$(gh api "repos/cybermonklabs/legion/commits/refs/tags/$tag" --jq .sha 2>"$work/err") || return 1
  if ! [[ $tag_commit =~ ^[0-9a-f]{40}$ ]]; then
    echo "GitHub answered $tag_commit, which is no commit id" >"$work/err"
    return 1
  fi
  printf '%s' "$tag_commit" >"$work/tags/$tag"
}

readonly release_version='^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*)(\.(0|[1-9][0-9]*|[0-9]*[A-Za-z-][0-9A-Za-z-]*))*)?$'

# shellcheck disable=SC2016 # JavaScript, kept as text
readonly spec_type_js='
const path = require("path");
const npa = require(require.resolve("npm-package-arg", { paths: [path.dirname(process.env.npm_execpath)] }));
try {
  process.stdout.write(npa(process.env.GATE_SPEC).type + "\n");
} catch (error) {
  process.stderr.write(String(error.message).split("\n")[0] + "\n");
  process.exit(1);
}'

judge_release() {
  local label=$1 package=$2 version=$3 note=${4:-}
  if ! [[ $version =~ $release_version ]]; then
    printf 'UNKNOWN: %s: %s %s is no exact release version\n' "$label" "$package" "$(printable "$version")"
    unknown=$((unknown + 1))
    return
  fi
  if ! release_commit "$package" "$version"; then
    printf 'UNKNOWN: %s: %s %s has no release tag %s in cybermonklabs/legion: %s\n' "$label" "$package" "$version" "$tag" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  compare_revision "$label" "$package $version from $tag at $tag_commit" "$tag_commit" "$note"
}

installed_claude_envoy() {
  gate_python "$1" "${@:2}" <<'PY'
import json
import os
import re
import sys

name_of = sys.argv[1]
config = os.path.realpath(sys.argv[2]) if len(sys.argv) > 2 else None
try:
    with open(name_of) as handle:
        record = json.load(handle)
except (OSError, ValueError) as error:
    sys.exit(f"{name_of} cannot be read as JSON: {error}")
if not isinstance(record, dict) or not isinstance(record.get("plugins"), dict):
    sys.exit(f"{name_of} holds no plugins object")
for name, installs in record["plugins"].items():
    if not name.startswith("claude-envoy@"):
        continue
    if not re.fullmatch(r"claude-envoy@[A-Za-z0-9][A-Za-z0-9._-]*", name):
        sys.exit(f"{name_of} records a plugin named {json.dumps(name)}, which is no plugin name this gate can read")
    installs = [installs] if isinstance(installs, dict) else installs
    if not isinstance(installs, list) or not installs:
        sys.exit(f"{name_of} records {name} as no install")
    for install in installs:
        version = install.get("version") if isinstance(install, dict) else None
        if not isinstance(version, str) or not version.isprintable():
            sys.exit(f"{name_of} records an install of {name} with no version")
        if config is None:
            print(f"{name}\t{version}")
            continue
        path = install.get("installPath")
        if not isinstance(path, str) or not path:
            sys.exit(f"{name_of} records an install of {name} with no installPath")
        real = os.path.realpath(path)
        if not real.startswith(config + os.sep):
            sys.exit(f"{name_of} records an install of {name} at {path}, outside {config}")
        try:
            with open(os.path.join(real, "package.json")) as handle:
                manifest = json.load(handle)
        except (OSError, ValueError) as error:
            sys.exit(f"{name_of} records an install of {name} at {path}, whose package.json cannot be read: {error}")
        installed = manifest.get("version") if isinstance(manifest, dict) else None
        if not isinstance(manifest, dict) or manifest.get("name") != "@sjawhar/claude-envoy" or not isinstance(installed, str) or not installed.isprintable():
            sys.exit(f"{name_of} records an install of {name} at {path}, which holds no @sjawhar/claude-envoy manifest with a version")
        print(f"{name}\t{installed}" + ("" if installed == version else f"\t{version}"))
PY
}

entry_state() {
  if ! gate_reader_call state "$1" || [ "${reader_answer[0]-}" != ok ]; then
    printf 'unknown %s: the gate'"'"'s path reader did not answer\n' "$1"
    return 0
  fi
  printf '%s\n' "${reader_answer[1]}"
}

utf8() {
  gate_reader_call utf8 "$1" && [ "${reader_answer[0]-}" = yes ]
}

unresolved() {
  why=
  gate_reader_call unresolved "$1" || return 1
  case ${reader_answer[0]-} in
    no) ;;
    yes) why=${reader_answer[1]} ;;
    *) return 1 ;;
  esac
}

plugin_trees() {
  local tree failed=0 trees=()
  : >"$1"
  if ! gate_reader_call trees "$HOME"; then
    echo "the gate's path reader did not answer" >&2
    return 1
  fi
  if [ "${reader_answer[0]}" = ok ]; then
    trees=("${reader_answer[@]:1}")
  else
    failed=1
    trees=("${reader_answer[@]:2}")
  fi
  for tree in "${trees[@]}"; do
    printf '%s\0' "$tree" >>"$1"
  done
  [ "$failed" = 1 ] || return 0
  printf '%s\n' "${reader_answer[1]}" >&2
  return 1
}

dotfiles_clients() {
  if [ -z "${HOME:-}" ]; then
    echo "UNKNOWN: dotfiles: HOME is not set, so this box's plugin trees (~/.omp, ~/.claude) cannot be found"
    unknown=$((unknown + 1))
    return
  fi
  local root=$dotfiles tree state own home outside="" unread="" pin installed label problem name path why
  for name in HOME "the dotfiles directory" CLAUDE_CONFIG_DIR; do
    case "$name" in
      HOME) path=$HOME ;;
      CLAUDE_CONFIG_DIR) path=${CLAUDE_CONFIG_DIR:-} ;;
      *) path=$root ;;
    esac
    if [ -n "$path" ] && ! utf8 "$path"; then
      if [ "${reader_answer[0]-}" = no ]; then
        printf 'UNKNOWN: dotfiles: %s is no UTF-8, so a python3 or jq that reads its arguments as text may read another path: %s\n' "$name" "$(printable "$path")"
      else
        printf 'UNKNOWN: dotfiles: the gate'"'"'s path reader did not answer whether %s is UTF-8: %s\n' "$name" "$(printable "$path")"
      fi
      unknown=$((unknown + 1))
      return
    fi
  done
  local package="$root/omp/plugins/node_modules/@sjawhar/pi-envoy"
  label="dotfiles omp/plugins/package.json"
  home=$(readlink -f "$root" || true)
  own=$(readlink -f "$package" || true)
  state=$(entry_state "$package")
  if [ "$state" = present ] && ! unresolved "$package"; then
    unread="$package: the gate's path reader did not answer"
  elif [ "$state" = present ] && [ -n "$why" ]; then
    outside="$root/omp/plugins, a link to $(readlink "$package"), which $why"
  elif [ "$state" = present ] && [[ $own != "$home"/* ]]; then
    outside="$root/omp/plugins, a link to ${own:-a path that does not resolve}"
  elif [ "$state" != present ] && [ "$state" != absent ]; then
    unread="${state#unknown }"
  fi
  if ! plugin_trees "$work/trees" 2>"$work/err"; then
    unread+="${unread:+, }$(last_line "$work/err")"
  fi
  while IFS= read -r -d '' tree; do
    state=$(entry_state "$tree/node_modules/@sjawhar/pi-envoy")
    case "$state" in
      absent) ;;
      present)
        if [ ! -e "$tree/node_modules/@sjawhar/pi-envoy/package.json" ] ||
          [ "$(readlink -f "$tree/node_modules/@sjawhar/pi-envoy" || true)" != "$own" ]; then
          outside+="${outside:+, }$tree"
        fi
        ;;
      *) unread+="${unread:+, }${state#unknown }" ;;
    esac
  done <"$work/trees"
  if [ -n "$unread" ]; then
    printf 'UNKNOWN: %s: cannot tell whether @sjawhar/pi-envoy is installed: %s\n' "$label" "$(printable "$unread")"
    unknown=$((unknown + 1))
  elif [ -n "$outside" ]; then
    printf 'UNKNOWN: %s: @sjawhar/pi-envoy is installed outside %s, in %s\n' "$label" "$(printable "$root")" "$(printable "$outside")"
    unknown=$((unknown + 1))
  elif ! pin=$(jq -er '.dependencies["@sjawhar/pi-envoy"] | strings' "$root/omp/plugins/package.json" 2>"$work/err"); then
    problem=$(first_line "$work/err")
    printf 'UNKNOWN: %s: it pins no @sjawhar/pi-envoy version this gate can read%s\n' "$label" "${problem:+: $problem}"
    unknown=$((unknown + 1))
  else
    judge_release "$label" pi-envoy "$pin"
    if [ -e "$package" ]; then
      label="dotfiles omp/plugins installed @sjawhar/pi-envoy"
      if ! installed=$(jq -er 'select(.name == "@sjawhar/pi-envoy") | .version | strings' "$package/package.json" 2>/dev/null); then
        printf 'UNKNOWN: %s: %s/package.json is no @sjawhar/pi-envoy manifest with a version\n' "$label" "$(printable "$package")"
        unknown=$((unknown + 1))
      elif [ "$installed" != "$pin" ]; then
        judge_release "$label" pi-envoy "$installed" "; the pin names $(printable "$pin")"
      fi
    fi
  fi
  dotfiles_claude_envoy "$root"
}

dotfiles_claude_envoy() {
  local root=$1 label="dotfiles .claude/settings.json" record state own_record=absent name version enabled others marketplace repo ref query plugin range packed served
  local extra blank_key unread_value file shown_file shown_range shown_plugin registry kind
  local marketplace_source marketplace_types path_ok path_json plugin_source plugin_package registry_type
  local -a registry_args=()
  for record in "$HOME/.claude/plugins/installed_plugins.json" ${CLAUDE_CONFIG_DIR:+"$CLAUDE_CONFIG_DIR/plugins/installed_plugins.json"} "$root/.claude/plugins/installed_plugins.json"; do
    state=$(entry_state "$record")
    if [ "$state" = absent ]; then
      continue
    elif [ "$state" != present ]; then
      printf 'UNKNOWN: %s: cannot tell whether a Claude Code plugin record is there: %s\n' "$label" "$(printable "${state#unknown }")"
      unknown=$((unknown + 1))
      return
    fi
    if [ "$record" = "$root/.claude/plugins/installed_plugins.json" ]; then
      own_record=present
      continue
    fi
    if [ -e "$record" ] && [ "$(readlink -f "$record")" = "$(readlink -f "$root/.claude/plugins/installed_plugins.json" || true)" ]; then
      continue
    fi
    if ! installed_claude_envoy "$work/claude.outside" "$record"; then
      printf 'UNKNOWN: %s: %s\n' "$label" "$(last_line "$work/err")"
      unknown=$((unknown + 1))
      return
    fi
    if [ -s "$work/claude.outside" ]; then
      printf 'UNKNOWN: %s: claude-envoy is installed outside %s, in %s\n' "$label" "$(printable "$root")" "$(printable "$(dirname "$record")")"
      unknown=$((unknown + 1))
      return
    fi
  done
  if ! enabled=$(jq -r '.enabledPlugins["claude-envoy@legion-plugins"] // false | tostring' "$root/.claude/settings.json" 2>"$work/err") ||
    ! others=$(jq -r '.enabledPlugins // {} | to_entries | map(select(.key | startswith("claude-envoy@")) | select(.key != "claude-envoy@legion-plugins") | select(.value != false) | .key) | join(", ")' "$root/.claude/settings.json" 2>"$work/err"); then
    printf 'UNKNOWN: %s: cannot read it: %s\n' "$label" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  if [ -n "$others" ]; then
    printf 'UNKNOWN: %s: it enables %s, from a marketplace this gate does not read\n' "$label" "$(printable "$others")"
    unknown=$((unknown + 1))
    return
  fi
  if [ "$own_record" = present ]; then
    if ! installed_claude_envoy "$work/claude.installed" "$root/.claude/plugins/installed_plugins.json" "$root/.claude"; then
      printf 'UNKNOWN: %s: %s\n' "$label" "$(last_line "$work/err")"
      unknown=$((unknown + 1))
      return
    fi
    while IFS=$'\t' read -r name version recorded; do
      if [ "$name" != claude-envoy@legion-plugins ]; then
        printf 'UNKNOWN: %s: %s is installed, from a marketplace this gate does not read\n' "$label" "$name"
        unknown=$((unknown + 1))
      else
        judge_release "dotfiles .claude/plugins installed claude-envoy" claude-envoy "$version" "${recorded:+; the plugin record says $recorded}"
      fi
    done <"$work/claude.installed"
  fi
  if [ "$enabled" != true ]; then
    printf 'SKIPPED: %s enables no claude-envoy@legion-plugins\n' "$label"
    return
  fi
  if ! marketplace=$(jq -c '.extraKnownMarketplaces["legion-plugins"].source // {}' "$root/.claude/settings.json" 2>"$work/err"); then
    printf 'UNKNOWN: %s: cannot read the marketplace legion-plugins it names: %s\n' "$label" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  local jq_fields='
    # Start only at the first newline of a run to avoid rescanning it.
    def shell_value: if type == "string" then split("\u0000") | join("") | sub("(?<!\n)\n+\\z"; "") else . end;
    def field: shell_value, "\u0000";
    def changed_by_shell: . != shell_value;
    def unread_value($keys):
      first($keys[] as $key | .[$key] | strings | select(changed_by_shell) | "\($key) \(tojson)") // "";
    def extra_key($known):
      (keys_unsorted - $known | first) |
      if . == null or shell_value == "" then "" else . end;
    def blank_key($known):
      (keys_unsorted - $known | first) |
      if . != null and shell_value == "" then tojson else "" end;
  '
  if ! {
    IFS= read -r -d '' marketplace_source &&
      IFS= read -r -d '' repo &&
      IFS= read -r -d '' marketplace_types &&
      IFS= read -r -d '' unread_value &&
      IFS= read -r -d '' extra &&
      IFS= read -r -d '' blank_key &&
      IFS= read -r -d '' path_ok &&
      IFS= read -r -d '' path_json &&
      IFS= read -r -d '' ref &&
      IFS= read -r -d '' file
  } < <(jq -j "$jq_fields"'
    (.source // "" | field),
    (if type == "object" then
      ["source", "repo", "ref", "path"] as $known |
      (.ref // "") as $ref | (.path // ".claude-plugin/marketplace.json") as $path |
      (.repo | strings // "" | field),
      ($ref | type == "string" and ($path | type == "string") | field),
      (unread_value(["source", "repo", "ref"]) | field),
      (extra_key($known) | field),
      (blank_key($known) | field),
      ($path | if type == "string" then
        (changed_by_shell | not) and length > 0 and (split("/") | all(. != "" and . != "." and . != ".."))
      else false end | field),
      (.path | tojson | field),
      ($ref | field),
      ($path | field)
    else empty end)
  ' <<<"$marketplace") ||
    [ "$marketplace_source" != github ] ||
    ! [[ $repo =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
    [ "$marketplace_types" != true ]; then
    printf 'UNKNOWN: %s: the marketplace legion-plugins it names is %s, which is no GitHub repository this gate reads\n' "$label" "$(printable "$marketplace")"
    unknown=$((unknown + 1))
    return
  fi
  if [ -n "$extra" ]; then
    printf 'UNKNOWN: %s: the marketplace legion-plugins it names sets %s, which this gate does not read\n' "$label" "$(printable "$extra")"
    unknown=$((unknown + 1))
    return
  fi
  if [ "$path_ok" != true ]; then
    printf 'UNKNOWN: %s: the marketplace legion-plugins it names sets path %s, which is no plain path inside its repository\n' "$label" "$(printable "$path_json")"
    unknown=$((unknown + 1))
    return
  fi
  if [ -n "$unread_value" ]; then
    printf "UNKNOWN: %s: the marketplace legion-plugins it names sets %s, which ends in a newline or holds a NUL that this gate's read would drop\n" "$label" "$(printable "$unread_value")"
    unknown=$((unknown + 1))
    return
  fi
  if [ -n "$blank_key" ]; then
    printf 'UNKNOWN: %s: the marketplace legion-plugins it names sets %s, which this gate does not read\n' "$label" "$(printable "$blank_key")"
    unknown=$((unknown + 1))
    return
  fi
  shown_file=$(printable "$file")
  query=""
  [ -z "$ref" ] || query="?ref=$(jq -rn --arg ref "$ref" '$ref | @uri')"
  if ! gh api -H "Accept: application/vnd.github.raw+json" "repos/$repo/contents/$(jq -rn --arg file "$file" '$file | split("/") | map(@uri) | join("/")')${query}" >"$work/marketplace.json" 2>"$work/err"; then
    printf 'UNKNOWN: %s: cannot read %s %s%s: %s\n' "$label" "$repo" "$shown_file" "${ref:+ at $(printable "$ref")}" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  if ! plugin=$(jq -ec '[.plugins[] | select(.name == "claude-envoy")] | if length == 1 then .[0].source else error("\(length) entries name claude-envoy") end' "$work/marketplace.json" 2>"$work/err") ||
    ! {
      IFS= read -r -d '' plugin_source &&
        IFS= read -r -d '' plugin_package &&
        IFS= read -r -d '' registry_type &&
        IFS= read -r -d '' unread_value &&
        IFS= read -r -d '' extra &&
        IFS= read -r -d '' blank_key &&
        IFS= read -r -d '' range &&
        IFS= read -r -d '' registry
    } < <(jq -j "$jq_fields"'
      objects |
      ["source", "package", "version", "registry"] as $known |
      (.source // "" | field),
      (.package // "" | field),
      (.registry // "" | type == "string" | field),
      (unread_value($known) | field),
      (extra_key($known) | field),
      (blank_key($known) | field),
      (.version // "latest" | field),
      (.registry // "" | field)
    ' <<<"$plugin") ||
    [ "$plugin_source" != npm ] ||
    [ "$plugin_package" != "@sjawhar/claude-envoy" ] ||
    [ "$registry_type" != true ]; then
    if [ -n "$plugin" ]; then shown_plugin=$(printable "$plugin"); else shown_plugin=$(first_line "$work/err"); fi
    printf 'UNKNOWN: %s: %s %s serves claude-envoy as %s, not as one entry of the npm package @sjawhar/claude-envoy\n' "$label" "$repo" "$shown_file" "$shown_plugin"
    unknown=$((unknown + 1))
    return
  fi
  if [ -n "$extra" ]; then
    printf 'UNKNOWN: %s: %s %s serves claude-envoy with %s, which this gate does not read\n' "$label" "$repo" "$shown_file" "$(printable "$extra")"
    unknown=$((unknown + 1))
    return
  fi
  shown_range=$(printable "$range")
  registry_args=()
  if [ -n "$registry" ] && ! [[ $registry =~ ^https://[^[:space:]]+$ ]]; then
    printf 'UNKNOWN: %s: %s %s serves claude-envoy from registry %s, which is no https URL\n' "$label" "$repo" "$shown_file" "$(printable "$registry")"
    unknown=$((unknown + 1))
    return
  fi
  [ -z "$registry" ] || registry_args=("--registry=$registry")
  # shellcheck disable=SC2016 # npm exec's shell expands them, with the values npm gives it
  if ! kind=$(cd "$work" && env GATE_SPEC="@sjawhar/claude-envoy@$range" GATE_SPEC_TYPE="$spec_type_js" \
    npm exec --offline --yes=false -c '"$npm_node_execpath" -e "$GATE_SPEC_TYPE"' 2>"$work/err"); then
    printf 'UNKNOWN: %s: npm cannot parse @sjawhar/claude-envoy@%s: %s\n' "$label" "$shown_range" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  case "$kind" in
    range | version | tag) ;;
    *)
      printf 'UNKNOWN: %s: legion-plugins serves claude-envoy as @sjawhar/claude-envoy@%s, a %s spec, which npm builds from its source and no release names\n' \
        "$label" "$shown_range" "$(printable "$kind")"
      unknown=$((unknown + 1))
      return
      ;;
  esac
  if [ -n "$unread_value" ]; then
    printf "UNKNOWN: %s: %s %s serves claude-envoy with %s, which ends in a newline or holds a NUL that this gate's read would drop\n" "$label" "$repo" "$shown_file" "$(printable "$unread_value")"
    unknown=$((unknown + 1))
    return
  fi
  if [ -n "$blank_key" ]; then
    printf 'UNKNOWN: %s: %s %s serves claude-envoy with %s, which this gate does not read\n' "$label" "$repo" "$shown_file" "$(printable "$blank_key")"
    unknown=$((unknown + 1))
    return
  fi
  if ! packed=$(cd "$work" && npm pack "@sjawhar/claude-envoy@$range" --dry-run --ignore-scripts --json "${registry_args[@]}" 2>"$work/err"); then
    printf 'UNKNOWN: %s: npm cannot resolve @sjawhar/claude-envoy@%s: %s\n' "$label" "$shown_range" "$(first_line "$work/err")"
    unknown=$((unknown + 1))
    return
  fi
  if ! served=$(jq -er 'if type == "array" and length == 1 and (.[0] | type == "object")
      and .[0].name == "@sjawhar/claude-envoy" then .[0].version | strings else empty end' <<<"$packed" 2>/dev/null); then
    printf 'UNKNOWN: %s: npm answers no version of @sjawhar/claude-envoy for %s\n' "$label" "$shown_range"
    unknown=$((unknown + 1))
    return
  fi
  judge_release "$label" claude-envoy "$served" "; the version legion-plugins serves for $shown_range"
}
