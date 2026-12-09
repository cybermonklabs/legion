#!/usr/bin/env bash
# Standard-first committed-Git fact producer and thin standard-tool launcher.
# Collect uses private-index Git plumbing, conftest parse --parser yaml, jq --rawfile,
# and the existing dispatch-modules-mode.sh helper.
# Check launches declared standard tools and forwards their status without digest validation,
# full-projection materialization or custom worker scheduling.
set -euo pipefail

SCHEMA=1
OWNER_LINE='lint-inputs schema 1'
CALLER_PATH=${PATH:-/usr/bin:/bin}
SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

die() {
  printf 'lint-inputs: %s\n' "$*" >&2
  exit 2
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    die "neither sha256sum nor shasum is available"
  fi
}

sha256_str() {
  if command -v sha256sum >/dev/null 2>&1; then
    printf '%s' "$1" | sha256sum | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    printf '%s' "$1" | shasum -a 256 | awk '{print $1}'
  else
    die "neither sha256sum nor shasum is available"
  fi
}

abs_existing() {
  local p=$1
  if [ -d "$p" ]; then
    (cd "$p" && pwd -P)
  else
    local dir base
    dir=$(dirname "$p")
    base=$(basename "$p")
    printf '%s/%s\n' "$(cd "$dir" && pwd -P)" "$base"
  fi
}

runfile() {
  local p=$1
  case $p in
    /*) printf '%s\n' "$p"; return 0 ;;
  esac
  local root
  for root in "${RUNFILES_DIR:-}" "${TEST_SRCDIR:-}" "${BASH_SOURCE[0]}.runfiles"; do
    if [ -n "$root" ] && [ -e "$root/$p" ]; then
      printf '%s\n' "$root/$p"
      return 0
    fi
  done
  printf '%s\n' "$p"
}

find_jq() {
  if [ -n "${JQ_BIN:-}" ]; then
    printf '%s\n' "$JQ_BIN"
    return 0
  fi
  local bin
  bin=$(command -v jq 2>/dev/null || true)
  [ -n "$bin" ] || die "jq is required on PATH"
  printf '%s\n' "$bin"
}

find_conftest() {
  if [ -n "${CONFTEST_BIN:-}" ] && [ -x "$CONFTEST_BIN" ]; then
    printf '%s\n' "$CONFTEST_BIN"
    return 0
  fi
  local root candidate
  for root in "${RUNFILES_DIR:-}" "${TEST_SRCDIR:-}" "${BASH_SOURCE[0]}.runfiles"; do
    [ -n "$root" ] || continue
    for candidate in "$root"/+*conftest/dist/conftest "$root"/conftest/dist/conftest; do
      if [ -x "$candidate" ]; then
        printf '%s\n' "$candidate"
        return 0
      fi
    done
  done
  local bin
  bin=$(command -v conftest 2>/dev/null || true)
  [ -n "$bin" ] || die "conftest is required (set CONFTEST_BIN or provide @conftest//:conftest)"
  printf '%s\n' "$bin"
}

is_clean_abs_dir() {
  local p=$1
  [ -n "$p" ] || return 1
  case $p in
    /|/*/) return 1 ;;
    /*) ;;
    *) return 1 ;;
  esac
  case $p in
    *//*|*/.|*/..|*/./*|*/../*) return 1 ;;
  esac
  return 0
}

parse_shell_pins() {
  local conftest_bin=$1 jq_bin=$2 yaml_file=$3 out_file=$4
  local parsed_json="$scratch/conftest-yaml-$$.json"
  local err_file="$scratch/conftest-yaml-$$.err"
  if ! "$conftest_bin" parse --parser yaml "$yaml_file" > "$parsed_json" 2> "$err_file"; then
    local msg
    msg=$(cat "$err_file")
    rm -f "$parsed_json" "$err_file"
    printf 'invalid tool manifest: %s\n' "$msg" >&2
    return 1
  fi
  local parse_status=0
  "$jq_bin" -e '
    if type != "object" then error("tool manifest must contain one YAML document") else . end
    | ((.tools // []) + (.pins // []))
    | if type != "array" then error("invalid tool manifest") else . end
    | [ .[] | select(type == "object" and (.name | type == "string") and (.name | startswith("shellcheck"))) ]
    | if length == 0 then error("manifest has no ShellCheck pin records") else . end
    | reduce .[] as $row ({};
        ($row.name) as $n
        | if has($n) then error("duplicate ShellCheck pin record \($n)") else . end
        | (reduce ["version", "digest", "url", "primary"][] as $field ($row;
            .[$field] as $value
            | if ($value | type) == "number" then
                if ($value != ($value | floor) or $value >= 9007199254740992 or $value <= -9007199254740992)
                then "ShellCheck pin record \($n) field \($field): quote fractional or unsafe numeric values\n" | halt_error(2)
                else . end
              else . end
          ) | del(.name) | with_entries(select(.value != null))) as $fields
        | if (($fields.version // "") == "" or ($fields.digest // "") == "" or (($fields.url // "") == "" and ($fields.primary // "") == ""))
          then error("malformed ShellCheck pin record \($n)")
          else . + {($n): $fields}
          end
      )
  ' "$parsed_json" > "$out_file" 2> "$err_file" || parse_status=$?
  if [ "$parse_status" -ne 0 ]; then
    local msg
    msg=$(cat "$err_file")
    rm -f "$parsed_json" "$err_file"
    printf '%s\n' "$msg" >&2
    return "$parse_status"
  fi
  rm -f "$parsed_json" "$err_file"
  return 0
}

git_clean() {
  local cwd=$1
  shift
  (
    cd "$cwd"
    env -i \
      PATH="$CALLER_PATH" \
      HOME="$scratch/home" \
      XDG_CONFIG_HOME="$scratch/home" \
      LANG=C LC_ALL=C \
      GIT_CONFIG_NOSYSTEM=1 \
      GIT_CONFIG_SYSTEM=/dev/null \
      GIT_CONFIG_GLOBAL=/dev/null \
      GIT_ATTR_NOSYSTEM=1 \
      GIT_NO_LAZY_FETCH=1 \
      GIT_TERMINAL_PROMPT=0 \
      GIT_OPTIONAL_LOCKS=0 \
      GIT_ALLOW_PROTOCOL=file \
      "$git_bin" "$@"
  )
}

git_priv() {
  git_priv_tree "$worktree" "$git_dir/index" "$@"
}

# git_priv_tree <work tree> <index file> <git arguments>: private Git, as git_priv, on another
# work tree and index of the same private repository.
git_priv_tree() {
  local tree=$1 index=$2
  shift 2
  (
    cd "$tree"
    env -i \
      PATH="$CALLER_PATH" \
      HOME="$scratch/home" \
      XDG_CONFIG_HOME="$scratch/home" \
      LANG=C LC_ALL=C \
      GIT_CONFIG_NOSYSTEM=1 \
      GIT_CONFIG_SYSTEM=/dev/null \
      GIT_CONFIG_GLOBAL=/dev/null \
      GIT_ATTR_NOSYSTEM=1 \
      GIT_NO_LAZY_FETCH=1 \
      GIT_TERMINAL_PROMPT=0 \
      GIT_OPTIONAL_LOCKS=0 \
      GIT_ALLOW_PROTOCOL=file \
      GIT_DIR="$git_dir" \
      GIT_WORK_TREE="$tree" \
      GIT_INDEX_FILE="$index" \
      "$git_bin" "$@"
  )
}

resolve_ref() {
  local mode=$1 ref=$2 purpose=$3
  if [ -z "$ref" ] || [[ "$ref" == -* ]]; then
    die "$purpose: empty or invalid commit \"$ref\""
  fi
  local out err_file="$scratch/resolve.err"
  if [ "$mode" = source ]; then
    if ! out=$(git_clean "$source_root" rev-parse --verify --end-of-options "${ref}^{commit}" 2>"$err_file"); then
      die "$purpose object \"$ref\" is not prepared: $(cat "$err_file")"
    fi
  else
    if ! out=$(git_priv rev-parse --verify --end-of-options "${ref}^{commit}" 2>"$err_file"); then
      die "$purpose object \"$ref\" is not prepared: $(cat "$err_file")"
    fi
  fi
  printf '%s\n' "$out"
}

parse_lstree_to_json() {
  local commit=$1 lstree_file=$2 out_json=$3
  "$jq_bin" -n --arg commit "$commit" --rawfile raw "$lstree_file" '
    if $raw == "" then []
    elif ($raw | endswith("\u0000") | not) then error("\($commit): expected NUL-terminated ls-tree output")
    else
      ($raw | rtrimstr("\u0000") | split("\u0000"))
      | map(
          (index("\t")) as $tab
          | if $tab == null then error("\($commit): malformed committed entry \(.)") else . end
          | .[0:$tab] as $meta
          | .[$tab+1:] as $path
          | ($meta | split(" ") | map(select(length > 0))) as $f
          | if (($f | length) != 3 or ($f[0] != "100644" and $f[0] != "100755" and $f[0] != "120000") or $f[1] != "blob")
            then error("\($commit): unsupported or malformed committed entry \(.)")
            else . end
          | if ($path == "" or ($path | startswith("/")) or ($path | startswith("../")) or $path == ".." or $path == "." or ($path | contains("//")) or ($path | endswith("/")) or ($path | test("(^|/)\\.\\.?(/|$)")))
            then error("\($commit): unsafe committed path \($path)")
            else {path: $path, mode: $f[0], blob: $f[2], file: ("sources/blobs/" + $f[2])}
            end
        )
    end
  ' > "$out_json"
}

write_blob() {
  local oid=$1 dest=$2
  mkdir -p "$(dirname "$dest")"
  local type_out err_file="$scratch/blob.err"
  if ! type_out=$(git_priv cat-file -t "$oid" 2>"$err_file") || [ "$type_out" != "blob" ]; then
    die "blob object $oid is not prepared: $(cat "$err_file")"
  fi
  local rc=0
  (
    set -o pipefail
    git_priv cat-file blob "$oid" | cat > "$dest"
  ) 2>"$err_file" || rc=$?
  if [ "$rc" -ne 0 ]; then
    local msg
    # The harness expects lower-case "file too large" for EFBIG. glibc capitalises
    # the kernel error text, but its meaning is case-insensitive.
    msg=$(tr '[:upper:]' '[:lower:]' < "$err_file" 2>/dev/null || true)
    die "blob object $oid write failed: $msg"
  fi
}

# first_unmatched <oid list> <answer lines> <suffix>: the first listed oid, in list order, whose
# answer line is not the oid followed by <suffix>; nothing when every line matches.
first_unmatched() {
  "$jq_bin" -nr --rawfile want "$1" --rawfile got "$2" --arg suffix "$3" '
    ($want | split("\n") | .[:-1]) as $w
    | ($got | split("\n") | .[:-1]) as $g
    | first(range(0; $w | length) | select($g[.] != $w[.] + $suffix) | $w[.]) // empty
  '
}

# write_blobs <oid list> <directory>: writes each blob the list names, one oid a line, to
# <directory>/<oid> with a fixed number of Git processes whatever the count: one type check, one
# checkout from a private index whose entry names are the oids, and one hash of the written files,
# which must give back the list. For that one checkout a private info/attributes unsets every
# attribute that converts bytes, and core.autocrlf is false.
# Git's bulk commands name no OS error, so the first oid at fault is written again by write_blob,
# which dies with that blob's own diagnostic.
write_blobs() {
  local list=$1 dir=$2 index="$scratch/blobs.index" err_file="$scratch/blobs.err" bad rc=0
  mkdir -p "$dir"
  if ! git_priv cat-file --batch-check='%(objectname) %(objecttype)' < "$list" > "$scratch/blobs.types" 2>"$err_file"; then
    die "git cat-file --batch-check failed: $(cat "$err_file")"
  fi
  bad=$(first_unmatched "$list" "$scratch/blobs.types" ' blob') || die "failed to read the blob type check"
  if [ -n "$bad" ]; then
    write_blob "$bad" "$dir/$bad"
    die "blob object $bad is not prepared: $(grep -F "$bad" "$scratch/blobs.types" || true)"
  fi

  awk '{ printf "100644 %s\t%s\n", $0, $0 }' "$list" > "$scratch/blobs.index-info"
  rm -f "$index"
  if ! git_priv_tree "$dir" "$index" update-index --index-info < "$scratch/blobs.index-info" 2>"$err_file"; then
    die "git update-index --index-info failed: $(cat "$err_file")"
  fi
  mkdir -p "$git_dir/info"
  printf '* -text -eol -filter -ident -working-tree-encoding\n' > "$git_dir/info/attributes"
  git_priv_tree "$dir" "$index" -c core.autocrlf=false checkout-index -a 2>"$err_file" || rc=$?
  rm -f "$git_dir/info/attributes"
  git_priv_tree "$dir" "$index" hash-object --no-filters --stdin-paths < "$list" > "$scratch/blobs.hashed" 2>>"$err_file" || rc=$?
  if [ "$rc" -ne 0 ] || ! cmp -s "$list" "$scratch/blobs.hashed"; then
    bad=$(first_unmatched "$list" "$scratch/blobs.hashed" '') || die "failed to read the written blob hashes"
    [ -n "$bad" ] || die "blob checkout failed: $(cat "$err_file")"
    write_blob "$bad" "$dir/$bad"
    die "blob object $bad write failed: $(tr '[:upper:]' '[:lower:]' < "$err_file" 2>/dev/null || true)"
  fi
}

# link_blobs <oid list> <directory>: hard-links sources/blobs/<oid> to <directory>/<oid> for each
# listed oid, in as few ln processes as the argument limit allows. An empty list makes no directory.
link_blobs() {
  local list=$1 dir=$2
  [ -s "$list" ] || return 0
  mkdir -p "$dir"
  if ! (cd "$stage/sources/blobs" && xargs sh -c 'exec ln -- "$@" "$0"' "$dir" < "$list") 2>"$scratch/link.err"; then
    die "failed to link blobs into $dir: $(cat "$scratch/link.err")"
  fi
}

import_blob() {
  local rel_path=$1 oid=$2 purpose=$3
  local dest="$stage/$rel_path"
  if [ ! -e "$dest" ]; then
    mkdir -p "$(dirname "$dest")"
    if [ -e "$stage/sources/blobs/$oid" ]; then
      ln "$stage/sources/blobs/$oid" "$dest"
    else
      write_blob "$oid" "$dest"
    fi
  fi
  printf '%s\t%s\n' "$rel_path" "$purpose" >> "$scratch/manifest_rows.tsv"
}

cmd_collect() {
  local head_ref='' base_ref='' base_set=0 no_base=0 shell_ref='' event='' out='' helper=''
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --head) [ "$#" -ge 2 ] || die "--head requires a value"; head_ref=$2; shift 2 ;;
      --head=*) head_ref=${1#*=}; shift ;;
      --base) [ "$#" -ge 2 ] || die "--base requires a value"; base_ref=$2; base_set=1; shift 2 ;;
      --base=*) base_ref=${1#*=}; base_set=1; shift ;;
      --no-base) no_base=1; shift ;;
      --no-base=true) no_base=1; shift ;;
      --no-base=false) no_base=0; shift ;;
      --shellcheck-base) [ "$#" -ge 2 ] || die "--shellcheck-base requires a value"; shell_ref=$2; shift 2 ;;
      --shellcheck-base=*) shell_ref=${1#*=}; shift ;;
      --event) [ "$#" -ge 2 ] || die "--event requires a value"; event=$2; shift 2 ;;
      --event=*) event=${1#*=}; shift ;;
      --out) [ "$#" -ge 2 ] || die "--out requires a value"; out=$2; shift 2 ;;
      --out=*) out=${1#*=}; shift ;;
      --mode-helper) [ "$#" -ge 2 ] || die "--mode-helper requires a value"; helper=$2; shift 2 ;;
      --mode-helper=*) helper=${1#*=}; shift ;;
      *) die "unknown or unexpected argument: $1" ;;
    esac
  done

  is_clean_abs_dir "$out" || die "--out must name an invocation-owned absolute directory"

  # Invalidate only an output this producer owns, including on invalid recollection.
  if [ -e "$out" ] || [ -L "$out" ]; then
    if [ ! -d "$out" ] || [ -L "$out" ] || [ ! -f "$out/.lint-inputs-owner" ] || [ -L "$out/.lint-inputs-owner" ]; then
      die "refuse to replace unowned directory $out"
    fi
    if ! cmp -s "$out/.lint-inputs-owner" <(printf '%s\n' "$OWNER_LINE"); then
      die "refuse to replace unowned directory $out"
    fi
    rm -rf "$out"
  fi

  if [ -z "$head_ref" ]; then
    die "collect requires --head and exactly one of --base and --no-base"
  fi
  if [ "$base_set" -eq 1 ] && [ -z "$base_ref" ]; then
    die "collect requires --head and exactly one of --base and --no-base"
  fi
  if { [ -n "$base_ref" ] && [ "$no_base" -eq 1 ]; } || { [ -z "$base_ref" ] && [ "$no_base" -eq 0 ]; }; then
    die "collect requires --head and exactly one of --base and --no-base"
  fi

  case "$event" in
    local)
      [ -z "$shell_ref" ] || die "event local fixes ShellCheck S=B. Do not supply --shellcheck-base"
      ;;
    pull_request|merge_group)
      if [ "$no_base" -eq 1 ] || [ -z "$shell_ref" ]; then
        die "event $event requires --base B and --shellcheck-base S"
      fi
      ;;
    workflow_dispatch|schedule|workflow_call) ;;
    *) die "unsupported explicit event \"$event\"" ;;
  esac

  local jq_bin conftest_bin git_bin
  jq_bin=$(find_jq)
  conftest_bin=$(find_conftest)
  git_bin=$(command -v git 2>/dev/null || true)
  [ -n "$git_bin" ] || die "git is required on PATH"
  git_bin=$(abs_existing "$git_bin")

  local source_root=${BUILD_WORKSPACE_DIRECTORY:-$PWD}
  scratch=$(mktemp -d "${TMPDIR:-/tmp}/lint-inputs.XXXXXX")
  stage=""
  trap 'rm -rf "$scratch" ${stage:+"$stage"}' EXIT
  mkdir -p "$scratch/home"
  : > "$scratch/manifest_rows.tsv"

  local object_dir object_format
  object_dir=$(git_clean "$source_root" rev-parse --path-format=absolute --git-path objects) || die "failed to locate Git object directory"
  case "$object_dir" in
    *$'\n'*|*$'\r'*) die "object directory contains a line delimiter" ;;
  esac
  object_format=$(git_clean "$source_root" rev-parse --show-object-format) || die "failed to detect Git object format"

  worktree="$scratch/worktree"
  git_clean "$scratch" init --quiet --template= --object-format="$object_format" "$worktree" || die "git init failed"
  git_dir="$worktree/.git"
  mkdir -p "$git_dir/objects/info"
  printf '%s\n' "$object_dir" > "$git_dir/objects/info/alternates"
  chmod 600 "$git_dir/objects/info/alternates"
  git_priv config core.attributesFile /dev/null
  git_priv config core.ignorecase false
  git_priv config core.precomposeunicode false
  local git_version
  git_version=$(git_priv --version)

  local head base="" shell_base=""
  head=$(resolve_ref source "$head_ref" "head H")
  if [ "$no_base" -eq 0 ]; then
    base=$(resolve_ref source "$base_ref" "census B")
  fi
  if [ "$event" = local ]; then
    shell_base=$base
  elif [ -n "$shell_ref" ]; then
    shell_base=$(resolve_ref source "$shell_ref" "ShellCheck S")
  fi
  if [ "$event" = merge_group ] && [ "$base" != "$shell_base" ]; then
    die "merge_group requires B=S, the main ancestor under the whole group"
  fi

  git_priv update-ref --no-deref HEAD "$head"
  git_priv read-tree "$head"

  git_priv ls-tree -r -z --full-tree "$head" > "$scratch/head.lstree"
  parse_lstree_to_json "$head" "$scratch/head.lstree" "$scratch/head_entries_raw.json"

  mkdir -p "$(dirname "$out")"
  stage=$(mktemp -d "$(dirname "$out")/.lint-inputs-stage.XXXXXX")
  mkdir -p "$stage/sources/blobs"

  # Write and verify every unique H blob once into sources/blobs/<oid>. The projections link
  # the blobs they name from here; no check reads this store, so inputs.json does not list it.
  "$jq_bin" -r '[.[].blob] | unique[]' "$scratch/head_entries_raw.json" > "$scratch/head_blobs"
  write_blobs "$scratch/head_blobs" "$stage/sources/blobs"

  # Attach committed symlink targets (mode 120000).
  local oid link_map="$scratch/symlinks.json"
  printf '{}\n' > "$link_map"
  while IFS= read -r oid; do
    [ -n "$oid" ] || continue
    local blob_file="$stage/sources/blobs/$oid"
    [ -s "$blob_file" ] || die "symlink blob $oid is empty"
    "$jq_bin" --arg oid "$oid" --rawfile target "$blob_file" '.[$oid] = $target' "$link_map" > "$link_map.tmp" || die "symlink blob $oid is not valid UTF-8"
    mv "$link_map.tmp" "$link_map"
  done < <("$jq_bin" -r '[.[] | select(.mode == "120000") | .blob] | unique[]' "$scratch/head_entries_raw.json")

  "$jq_bin" --slurpfile links "$link_map" '
    map(if .mode == "120000" then . + {symlink: $links[0][.blob]} else . end)
  ' "$scratch/head_entries_raw.json" > "$scratch/head_entries.json"

  # Raw Git plumbing outputs for census.
  git_priv ls-files -z > "$scratch/paths"
  local ca_err="$scratch/check-attr.err"
  if ! git_priv check-attr --cached -z --stdin quality-class < "$scratch/paths" > "$scratch/attrs" 2>"$ca_err"; then
    die "git check-attr --cached -z --stdin quality-class failed: $(cat "$ca_err")"
  fi

  # Validate ls-files / check-attr completeness and build path -> quality-class map.
  "$jq_bin" -n \
    --slurpfile entries "$scratch/head_entries.json" \
    --rawfile paths "$scratch/paths" \
    --rawfile attrs "$scratch/attrs" '
    def nul($s; $cmd):
      if $s == "" then []
      elif ($s | endswith("\u0000") | not) then error("\($cmd): expected UTF-8 NUL-terminated Git records")
      else ($s | rtrimstr("\u0000") | split("\u0000"))
      end;
    nul($paths; "ls-files -z") as $p
    | nul($attrs; "check-attr --cached -z --stdin quality-class") as $a
    | ($entries[0] | map({(.path): true}) | add // {}) as $tree_set
    | if ($p | length) != ($entries[0] | length) then error("incomplete tracked inventory") else . end
    | if ($a | length) != (($p | length) * 3) then error("check-attr: incomplete NUL triples") else . end
    | (reduce $p[] as $name ({}; if has($name) then error("ls-files: duplicate path \($name)") elif ($tree_set[$name] | not) then error("ls-files returned uncommitted name \($name)") else . + {($name): true} end)) as $wanted
    | reduce range(0; $a | length; 3) as $i ({};
        $a[$i] as $k | $a[$i+1] as $attr | $a[$i+2] as $val
        | if (($wanted[$k] | not) or has($k) or $attr != "quality-class")
          then error("check-attr: invalid or duplicate tuple for \($k)")
          else . + {($k): $val}
          end
      )
  ' > "$scratch/attr_map.json" || die "invalid ls-files or check-attr output"

  # Read H .gitattributes (required), fallback .gitattributes (required), optional ARCHITECTURE.md.
  local head_ga_blob fallback base_ga_file arch_blob
  head_ga_blob=$("$jq_bin" -r '(.[] | select(.path == ".gitattributes") | .blob) // ""' "$scratch/head_entries.json")
  [ -n "$head_ga_blob" ] || die "required object $head:.gitattributes is absent"
  local head_ga_file="$stage/sources/blobs/$head_ga_blob"

  fallback=${base:-$head}
  if [ "$fallback" = "$head" ]; then
    base_ga_file=$head_ga_file
  else
    git_priv ls-tree -r -z --full-tree "$fallback" > "$scratch/base.lstree"
    parse_lstree_to_json "$fallback" "$scratch/base.lstree" "$scratch/base_entries.json"
    local base_ga_blob
    base_ga_blob=$("$jq_bin" -r '(.[] | select(.path == ".gitattributes") | .blob) // ""' "$scratch/base_entries.json")
    [ -n "$base_ga_blob" ] || die "required object $fallback:.gitattributes is absent"
    base_ga_file="$scratch/base_gitattributes"
    write_blob "$base_ga_blob" "$base_ga_file"
  fi

  arch_blob=$("$jq_bin" -r '(.[] | select(.path == "ARCHITECTURE.md") | .blob) // ""' "$scratch/head_entries.json")

  # Write census.json using jq --rawfile (exact schema version 1).
  if [ -n "$arch_blob" ]; then
    "$jq_bin" -n \
      --argjson schema "$SCHEMA" \
      --arg base "$base" \
      --arg fallback "$fallback" \
      --rawfile paths "$scratch/paths" \
      --rawfile attrs "$scratch/attrs" \
      --rawfile gitattributes "$head_ga_file" \
      --rawfile base_gitattributes "$base_ga_file" \
      --rawfile class_table "$stage/sources/blobs/$arch_blob" \
      --slurpfile entries "$scratch/head_entries.json" '
      {
        schema: $schema,
        comparison: (if $base == "" then {kind: "none", commit: null} else {kind: "commit", commit: $base} end),
        paths: $paths,
        attrs: $attrs,
        nested: ([$entries[0][] | select(.path | endswith("/.gitattributes")) | .path + "\u0000"] | add // ""),
        gitattributes: $gitattributes,
        base_gitattributes: $base_gitattributes,
        base_ref: $fallback,
        class_table: $class_table,
        identities: [$entries[0][] | ({path, mode} + (if has("symlink") then {symlink} else {} end))]
      }
    ' > "$stage/census.json"
  else
    "$jq_bin" -n \
      --argjson schema "$SCHEMA" \
      --arg base "$base" \
      --arg fallback "$fallback" \
      --rawfile paths "$scratch/paths" \
      --rawfile attrs "$scratch/attrs" \
      --rawfile gitattributes "$head_ga_file" \
      --rawfile base_gitattributes "$base_ga_file" \
      --slurpfile entries "$scratch/head_entries.json" '
      {
        schema: $schema,
        comparison: (if $base == "" then {kind: "none", commit: null} else {kind: "commit", commit: $base} end),
        paths: $paths,
        attrs: $attrs,
        nested: ([$entries[0][] | select(.path | endswith("/.gitattributes")) | .path + "\u0000"] | add // ""),
        gitattributes: $gitattributes,
        base_gitattributes: $base_gitattributes,
        base_ref: $fallback,
        identities: [$entries[0][] | ({path, mode} + (if has("symlink") then {symlink} else {} end))]
      }
    ' > "$stage/census.json"
  fi
  printf 'census.json\tcensus\n' >> "$scratch/manifest_rows.tsv"

  # Collect ShellCheck projection.
  local head_manifest_blob
  head_manifest_blob=$("$jq_bin" -r '(.[] | select(.path == ".github/ci-tools.yaml") | .blob) // ""' "$scratch/head_entries.json")
  [ -n "$head_manifest_blob" ] || die "required object $head:.github/ci-tools.yaml is absent"
  parse_shell_pins "$conftest_bin" "$jq_bin" "$stage/sources/blobs/$head_manifest_blob" "$scratch/head_pins.json" || die "failed to parse Head ShellCheck pin records"

  printf '{}\n' > "$scratch/base_attrs_map.json"
  : > "$scratch/shell_changed"
  : > "$scratch/shell_deleted"
  printf 'null\n' > "$scratch/base_pins.json"
  local pin_changed=0

  if [ -n "$shell_base" ]; then
    if [ "$shell_base" = "$fallback" ] && [ "$fallback" != "$head" ]; then
      # The census listing above read the same commit with the same command.
      cp "$scratch/base_entries.json" "$scratch/shell_base_entries.json"
    else
      git_priv ls-tree -r -z --full-tree "$shell_base" > "$scratch/shell_base.lstree"
      parse_lstree_to_json "$shell_base" "$scratch/shell_base.lstree" "$scratch/shell_base_entries.json"
    fi

    # Read all .gitattributes files at S.
    while IFS=$'\t' read -r ga_path ga_blob; do
      [ -n "$ga_blob" ] || continue
      write_blob "$ga_blob" "$scratch/s_ga.blob"
      "$jq_bin" --arg p "$ga_path" --rawfile v "$scratch/s_ga.blob" '.[$p] = $v' "$scratch/base_attrs_map.json" > "$scratch/base_attrs_map.json.tmp"
      mv "$scratch/base_attrs_map.json.tmp" "$scratch/base_attrs_map.json"
    done < <("$jq_bin" -r '.[] | select(.path == ".gitattributes" or (.path | endswith("/.gitattributes"))) | "\(.path)\t\(.blob)"' "$scratch/shell_base_entries.json")

    git_priv diff --name-only --no-renames --diff-filter=d -z "$shell_base" "$head" -- > "$scratch/shell_changed"
    git_priv diff --name-only --no-renames --diff-filter=D -z "$shell_base" "$head" -- > "$scratch/shell_deleted"

    local s_manifest_blob
    s_manifest_blob=$("$jq_bin" -r '(.[] | select(.path == ".github/ci-tools.yaml") | .blob) // ""' "$scratch/shell_base_entries.json")
    if [ -n "$s_manifest_blob" ]; then
      write_blob "$s_manifest_blob" "$scratch/s_manifest.yaml"
      if parse_shell_pins "$conftest_bin" "$jq_bin" "$scratch/s_manifest.yaml" "$scratch/base_pins.json" 2>"$scratch/base_pins.err"; then
        if ! "$jq_bin" -e --slurpfile h "$scratch/head_pins.json" --slurpfile b "$scratch/base_pins.json" '$h[0] == $b[0]' >/dev/null <<<'null'; then
          pin_changed=1
        fi
      else
        local pin_status=$?
        # Unsafe YAML numbers cannot serve as comparison facts, even at S.
        if [ "$pin_status" -eq 2 ]; then
          die "$(cat "$scratch/base_pins.err")"
        fi
        printf 'null\n' > "$scratch/base_pins.json"
        pin_changed=1
      fi
    else
      pin_changed=1
    fi
  fi

  "$jq_bin" -n \
    --argjson schema "$SCHEMA" \
    --arg head "$head" \
    --arg base "$shell_base" \
    --arg event "$event" \
    --argjson pin_changed "$pin_changed" \
    --slurpfile entries "$scratch/head_entries.json" \
    --slurpfile attr_map "$scratch/attr_map.json" \
    --slurpfile base_attrs "$scratch/base_attrs_map.json" \
    --slurpfile head_pins "$scratch/head_pins.json" \
    --slurpfile base_pins "$scratch/base_pins.json" \
    --rawfile changed_raw "$scratch/shell_changed" \
    --rawfile deleted_raw "$scratch/shell_deleted" '
    def nul($s):
      if $s == "" then []
      elif ($s | endswith("\u0000") | not) then error("expected NUL-terminated diff output")
      else ($s | rtrimstr("\u0000") | split("\u0000"))
      end;
    def fixed_defs: [
      ".gitattributes",
      ".github/scripts/BUILD.bazel",
      "bazel/quality/defs.bzl",
      "bazel/quality/repositories.bzl",
      "bazel/tools/defs.bzl",
      "bazel/tools/repositories.bzl",
      ".github/workflows/ci.yaml",
      ".github/ci/configurations.json"
    ];
    def is_def($p):
      ((fixed_defs | index($p)) != null) or ($p | startswith("tools/bazelci/cmd/lint-inputs/"));
    def norm_path($p):
      ($p | split("/") | reduce .[] as $seg ([];
        if $seg == "" or $seg == "." then .
        elif $seg == ".." then
          if length == 0 or .[-1] == ".." then . + [".."] else .[0:-1] end
        else . + [$seg]
        end
      ) | join("/"));
    def dir_of($p):
      ($p | split("/") | if length <= 1 then "" else .[0:-1] | join("/") end);
    def resolve_symlink($e; $by_path; $seen):
      if ($e | has("symlink") | not) then {chain: [], target: $e}
      elif ($seen[$e.path] // false) then error("cyclic committed symlink \($e.path)")
      elif ($e.symlink | startswith("/")) then error("shell symlink \($e.path) leaves the committed tree")
      else
        (dir_of($e.path)) as $d
        | (if $d == "" then $e.symlink else $d + "/" + $e.symlink end | norm_path(.)) as $next_path
        | if ($next_path == ".." or ($next_path | startswith("../"))) then error("shell symlink \($e.path) leaves the committed tree")
          elif ($by_path[$next_path] == null) then error("shell symlink \($e.path) has no committed target \($next_path)")
          else
            resolve_symlink($by_path[$next_path]; $by_path; $seen + {($e.path): true}) as $rest
            | {
                chain: ([{path: $e.path, mode: $e.mode, blob: $e.blob, symlink: $e.symlink}] + $rest.chain),
                target: $rest.target
              }
          end
      end;

    nul($changed_raw) as $changed_list
    | nul($deleted_raw) as $deleted_list
    | ($changed_list | map({(.): true}) | add // {}) as $changed_set
    | ($entries[0] | map({(.path): .}) | add // {}) as $by_path
    | (
        [ $changed_list[] | select(is_def(.)) ]
        + [ $deleted_list[] | select(is_def(.)) ]
        + (if $pin_changed == 1 then ["ShellCheck pin records"] else [] end)
        + (if ($event == "schedule" or $event == "workflow_dispatch") then [$event] else [] end)
      ) as $reasons
    | (if ($reasons | length) > 0 then "full" else "changed" end) as $scope
    | [ $entries[0][] | select($attr_map[0][.path] == "shell") | .path ] as $membership
    | [
        $entries[0][]
        | select($attr_map[0][.path] == "shell" and ($scope == "full" or ($changed_set[.path] // false)))
        | . as $e
        | if has("symlink") then
            resolve_symlink($e; $by_path; {}) as $res
            | $e + {
                file: ("shellcheck/blobs/" + $e.blob),
                content_file: ("shellcheck/blobs/" + $res.target.blob),
                symlink_chain: $res.chain
              }
          else
            $e + {file: ("shellcheck/blobs/" + $e.blob)}
          end
      ] as $selected
    | ([ $entries[0][] | select(is_def(.path)) ]) as $present_defs
    | ($present_defs | map({(.path): true}) | add // {}) as $present_def_set
    | ($present_defs + [ fixed_defs[] | select($present_def_set[.] | not) | {path: ., mode: "", blob: "", file: ""} ]) as $defs
    | {
        schema: $schema,
        head: $head,
        comparison: (if $base == "" then {kind: "none", commit: null} else {kind: "commit", commit: $base} end),
        event: $event,
        scope: $scope,
        membership: $membership,
        selected: $selected,
        sweep_reason: $reasons,
        base_attributes: $base_attrs[0],
        pin_records: $head_pins[0],
        base_pin_records: $base_pins[0],
        definitions: $defs
      }
  ' > "$scratch/shellcheck_pre.json" || die "failed to assemble ShellCheck projection"

  # Import selected blobs, all of them H blobs, and definition blobs into stage.
  "$jq_bin" -r '[.selected[] | .blob, (.content_file // empty | ltrimstr("shellcheck/blobs/"))] | unique[]' "$scratch/shellcheck_pre.json" > "$scratch/shell_blobs"
  link_blobs "$scratch/shell_blobs" "$stage/shellcheck/blobs"
  awk '{ printf "shellcheck/blobs/%s\tshellcheck\n", $0 }' "$scratch/shell_blobs" >> "$scratch/manifest_rows.tsv"

  local def_map="$scratch/def_files.json"
  printf '{}\n' > "$def_map"
  while IFS=$'\t' read -r def_path def_blob; do
    [ -n "$def_blob" ] || continue
    local def_hash def_file
    def_hash=$(sha256_str "$def_path")
    def_file="shellcheck/definitions/$def_hash"
    import_blob "$def_file" "$def_blob" shellcheck
    "$jq_bin" --arg p "$def_path" --arg f "$def_file" '.[$p] = $f' "$def_map" > "$def_map.tmp"
    mv "$def_map.tmp" "$def_map"
  done < <("$jq_bin" -r '.definitions[] | select(.blob != "") | "\(.path)\t\(.blob)"' "$scratch/shellcheck_pre.json")

  "$jq_bin" --slurpfile dmap "$def_map" '
    .definitions |= map(if .blob != "" then .file = $dmap[0][.path] else . end)
  ' "$scratch/shellcheck_pre.json" > "$stage/shellcheck.json"
  printf 'shellcheck.json\tshellcheck\n' >> "$scratch/manifest_rows.tsv"

  # Collect Boundary projection using existing dispatch-modules-mode.sh.
  local parent="" registry_test=false
  : > "$scratch/boundary_outputs"
  : > "$scratch/boundary_manifests"
  printf '[]\n' > "$scratch/parent_facts.json"

  if [ "$event" = pull_request ]; then
    parent=$(resolve_ref priv "${head}^1" "boundary P")
    git_priv ls-tree -r -z --full-tree "$parent" > "$scratch/parent.lstree"
    parse_lstree_to_json "$parent" "$scratch/parent.lstree" "$scratch/parent_entries.json"
    "$jq_bin" '
      [ .[]
        | select(
            .path == "packages/envoy/.golangci-boundaries.yml"
            or .path == "packages/envoy/internal/dispatch/tables/lint-packages.txt"
            or ((.path | startswith("tools/moves/registry/")) and (.path | endswith("/manifest.json")))
          )
        | . + {file: ("boundary/blobs/" + .blob)}
      ]
    ' "$scratch/parent_entries.json" > "$scratch/parent_facts.json"

    while IFS=$'\t' read -r pf_path pf_blob pf_file; do
      [ -n "$pf_blob" ] || continue
      git_priv cat-file -e "$pf_blob" 2>/dev/null || die "boundary P blob $pf_blob (\"$pf_path\") is absent"
      import_blob "$pf_file" "$pf_blob" boundary
    done < <("$jq_bin" -r '.[] | "\(.path)\t\(.blob)\t\(.file)"' "$scratch/parent_facts.json")

    git_priv diff --name-only --no-renames -z "$parent" "$head" -- packages/envoy/.golangci-boundaries.yml packages/envoy/internal/dispatch/tables/lint-packages.txt > "$scratch/boundary_outputs"
    git_priv diff --name-only --no-renames --diff-filter=A -z "$parent" "$head" -- ':(glob)tools/moves/registry/*/manifest.json' > "$scratch/boundary_manifests"
    if "$jq_bin" -e 'any(.[]; .path == "tools/moves/registry/registry_test.go")' "$scratch/head_entries.json" >/dev/null; then
      registry_test=true
    fi
  fi

  if [ -z "$helper" ]; then
    helper=$(runfile "_main/.github/scripts/dispatch-modules-mode.sh")
  fi
  [ -f "$helper" ] || die "declared boundary mode helper not found: $helper"
  helper=$(abs_existing "$helper")
  local helper_sha
  helper_sha=$(sha256_file "$helper")

  local helper_out
  helper_out=$(
    cd "$worktree"
    env -i \
      PATH="$CALLER_PATH" \
      HOME="$scratch/home" \
      XDG_CONFIG_HOME="$scratch/home" \
      LANG=C LC_ALL=C \
      GIT_CONFIG_NOSYSTEM=1 \
      GIT_CONFIG_SYSTEM=/dev/null \
      GIT_CONFIG_GLOBAL=/dev/null \
      GIT_ATTR_NOSYSTEM=1 \
      GIT_NO_LAZY_FETCH=1 \
      GIT_TERMINAL_PROMPT=0 \
      GIT_OPTIONAL_LOCKS=0 \
      GIT_ALLOW_PROTOCOL=file \
      GIT_DIR="$git_dir" \
      GIT_WORK_TREE="$worktree" \
      GIT_INDEX_FILE="$git_dir/index" \
      GITHUB_EVENT_NAME="$event" \
      bash "$helper"
  ) || die "boundary mode helper failed"

  local boundary_mode
  case "$helper_out" in
    "check") boundary_mode="check" ;;
    "check --exact") boundary_mode="check_exact" ;;
    *) die "boundary mode helper returned invalid enum \"$helper_out\"" ;;
  esac

  "$jq_bin" -n \
    --argjson schema "$SCHEMA" \
    --arg event "$event" \
    --arg mode "$boundary_mode" \
    --arg head "$head" \
    --arg parent "$parent" \
    --argjson registry_test "$registry_test" \
    --arg helper_sha "$helper_sha" \
    --rawfile outputs_raw "$scratch/boundary_outputs" \
    --rawfile manifests_raw "$scratch/boundary_manifests" \
    --slurpfile parent_facts "$scratch/parent_facts.json" '
    def nul($s):
      if $s == "" then []
      elif ($s | endswith("\u0000") | not) then error("expected NUL-terminated boundary diff")
      else ($s | rtrimstr("\u0000") | split("\u0000"))
      end;
    {
      schema: $schema,
      comparison: (if $parent == "" then {kind: "none", commit: null} else {kind: "commit", commit: $parent} end),
      event: $event,
      mode: $mode,
      head: $head,
      parent: (if $parent == "" then null else $parent end),
      changed_outputs: nul($outputs_raw),
      added_manifests: nul($manifests_raw),
      registry_test: $registry_test,
      helper_sha256: $helper_sha,
      parent_facts: $parent_facts[0]
    }
  ' > "$stage/boundary.json"
  printf 'boundary.json\tboundary\n' >> "$scratch/manifest_rows.tsv"

  # git archive normally obeys export-ignore/export-subst. This snapshot must
  # contain every committed byte, including Bazel-ignored paths and fixtures.
  # info/attributes is private to this preparation and is never a caller input.
  mkdir -p "$git_dir/info"
  printf '* -export-ignore -export-subst\n' > "$git_dir/info/attributes"
  git_priv -c tar.umask=0022 archive --format=tar "$head" > "$stage/tree.tar"
  cp "$git_dir/index" "$stage/git-index"
  printf '%s\n' "$head" > "$stage/git-head"
  cp "$git_dir/config" "$stage/git-config"
  printf 'tree.tar\ttree\ngit-index\ttree\ngit-head\ttree\ngit-config\ttree\n' >> "$scratch/manifest_rows.tsv"

  # Write sources.json and, below, provenance.json: records of the collection that no check
  # reads, so inputs.json lists neither.
  "$jq_bin" -n \
    --argjson schema "$SCHEMA" \
    --arg head "$head" \
    --arg base "$base" \
    --slurpfile files "$scratch/head_entries.json" '
    {
      schema: $schema,
      head: $head,
      comparison: (if $base == "" then {kind: "none", commit: null} else {kind: "commit", commit: $base} end),
      files: $files[0]
    }
  ' > "$stage/sources.json"

  # Write provenance.json.
  local git_sha
  git_sha=$(sha256_file "$git_bin")
  "$jq_bin" -n \
    --argjson schema "$SCHEMA" \
    --arg head "$head" \
    --arg event "$event" \
    --arg base "$base" \
    --arg shell_base "$shell_base" \
    --arg parent "$parent" \
    --arg git_version "$git_version" \
    --arg git_sha "$git_sha" '
    def comp($c): if $c == "" then {kind: "none", commit: null} else {kind: "commit", commit: $c} end;
    {
      schema: $schema,
      head: $head,
      event: $event,
      comparison: comp($base),
      shellcheck_comparison: comp($shell_base),
      boundary_comparison: comp($parent),
      git: {version: $git_version, sha256: $git_sha}
    }
  ' > "$stage/provenance.json"

  # Write inputs.json (sorted, deduplicated by path with merged purposes).
  "$jq_bin" -Rn --argjson schema "$SCHEMA" '
    [inputs | select(length > 0) | split("\t") | {path: .[0], purpose: .[1]}]
    | group_by(.path)
    | map({path: .[0].path, purposes: ([.[].purpose] | unique)})
    | {schema: $schema, files: .}
  ' < "$scratch/manifest_rows.tsv" > "$stage/inputs.json"

  printf '%s\n' "$OWNER_LINE" > "$stage/.lint-inputs-owner"
  chmod 600 "$stage/.lint-inputs-owner"
  mv "$stage" "$out"
  stage=""
}

run_shellcheck_launcher() {
  local projection=$1 inputs_root=$2 tool=$3
  local jq_bin
  jq_bin=$(find_jq) || die "preparation error: cannot resolve jq. No checker ran"
  [ -r "$projection" ] || die "preparation error: cannot read projection $projection"

  local tool_abs
  tool_abs=$(abs_existing "$tool") || die "preparation error: cannot resolve ShellCheck $tool. No checker ran"

  local check_meta
  if ! check_meta=$("$jq_bin" -r '
    def objid: (type == "string") and ((length == 40) or (length == 64)) and test("^[0-9a-f]+$");
    def valid_comp:
      (type == "object")
      and (keys | sort == ["commit", "kind"])
      and ((.kind == "none" and .commit == null) or (.kind == "commit" and (.commit | objid)));
    def valid_rel:
      (type == "string") and (length > 0) and (startswith("/") | not) and (contains("\\") | not)
      and (contains("\u0000") | not) and (. != "..") and (startswith("../") | not)
      and (test("(^|/)\\.\\.?(/|$)") | not) and (contains("//") | not) and (endswith("/") | not);

    if (type != "object")
       or (.schema != 1)
       or (.head | objid | not)
       or (.comparison | valid_comp | not)
       or ((.scope != "full") and (.scope != "changed"))
       or (.membership | type != "array")
       or (.selected | type != "array")
       or (.sweep_reason | type != "array")
       or (.base_attributes | type != "object")
       or (.pin_records | type != "object") or ((.pin_records | length) == 0)
       or (.definitions | type != "array")
    then error("preparation error: malformed ShellCheck projection")
    else . end
    | if (.event == "local" or .event == "workflow_call") then
        if (.comparison.kind == "none" and (.scope != "changed" or (.selected | length) != 0 or (.sweep_reason | length) != 0))
        then error("preparation error: absent comparison cannot select a broader scan")
        else . end
      elif (.event == "pull_request" or .event == "merge_group") then
        if .comparison.kind != "commit" then error("preparation error: CI comparison S is absent") else . end
      elif (.event == "schedule" or .event == "workflow_dispatch") then
        if .scope != "full" then error("preparation error: full event has changed scope") else . end
      else error("preparation error: unknown ShellCheck event")
      end
    | if (.scope == "changed" and .comparison.kind == "none") then
        error("ShellCheck missing-base incomplete: changed-file scope requires comparison S. No checker ran")
      else . end
    | if (.membership | length) == 0 then
        error("UNKNOWN: the shell class lists no tracked file")
      else . end
    | (reduce .membership[] as $m ({}; if ($m | type != "string") or $m == "" or has($m) then error("preparation error: duplicate or empty shell membership") else . + {($m): true} end)) as $mset
    | (reduce .selected[] as $e ({};
        ($e.path) as $p
        | (if ($e | has("symlink")) and ($e.symlink != null) then $e.content_file else $e.file end) as $cf
        | if (($mset[$p] | not) or has($p) or ($e.file | valid_rel | not) or ($cf | valid_rel | not) or ($p | type != "string") or $p == "" or ($p | startswith("/")) or ($p | startswith("../")))
          then error("preparation error: invalid selected shell file \($p)")
          else . + {($p): $cf}
          end
      )) as $sel
    | if (.scope == "full" and (($sel | length) != ($mset | length))) then
        error("preparation error: full scope omitted shell membership")
      else . end
    | .scope
  ' "$projection" 2>&1); then
    printf 'lint-inputs: %s\n' "$check_meta" >&2
    exit 2
  fi

  local scope=$check_meta
  local work
  work=$(mktemp -d "${TMPDIR:-/tmp}/shellcheck-files.XXXXXX") || die "preparation error: cannot create the ShellCheck work directory. No checker ran"
  trap 'rm -rf "$work"' EXIT
  local tree="$work/tree" listing="$work/selected"
  mkdir "$tree" || die "preparation error: cannot create $tree. No checker ran"

  # The selection is listed whole into a file, and jq's status is read before any path is used:
  # a failed or signalled listing stops here, never read as an empty or a shortened selection.
  local list_status=0
  "$jq_bin" -j '
    .selected[]
    | .path, "\u0000", (if has("symlink") and .symlink != null then .content_file else .file end), "\u0000"
  ' "$projection" > "$listing" || list_status=$?
  [ "$list_status" -eq 0 ] || die "preparation error: jq exited $list_status listing the selected shell files of $projection. No checker ran"

  local -a relpaths=()
  local rel content src_abs
  while IFS= read -r -d '' rel && IFS= read -r -d '' content; do
    src_abs="$inputs_root/$content"
    [ -r "$src_abs" ] || die "unreadable selected file \"$rel\": $src_abs"
    src_abs=$(abs_existing "$src_abs") || die "preparation error: cannot resolve selected shell file $rel. No checker ran"
    mkdir -p "$tree/$(dirname "$rel")" || die "preparation error: cannot prepare selected shell file $rel. No checker ran"
    ln -s "$src_abs" "$tree/$rel" || die "preparation error: cannot prepare selected shell file $rel. No checker ran"
    relpaths+=("$rel")
  done < "$listing"

  printf 'ShellCheck reads %d shell-class file(s), scope=%s\n' "${#relpaths[@]}" "$scope"

  local highest=0 rc=0 p
  # Bash before 4.4, macOS's /bin/bash 3.2 among them, calls "${relpaths[@]}" of an empty array an
  # unbound variable under set -u, though it counts that array as 0, so an empty selection runs no loop.
  if [ "${#relpaths[@]}" -gt 0 ]; then
    for p in "${relpaths[@]}"; do
      rc=0
      (
        cd "$tree" || exit 2
        env -i PATH="$PATH" LD_LIBRARY_PATH="${LD_LIBRARY_PATH:-}" LANG=C LC_ALL=C "$tool_abs" --norc --severity=error --format=gcc -- "$p"
      ) || rc=$?
      if [ "$rc" -gt 128 ]; then
        printf '%s: no process status was recorded: signal %d\n' "$tool_abs" "$((rc - 128))" >&2
        rc=2
      fi
      if [ "$rc" -gt 1 ]; then
        printf 'ShellCheck exited %d on %s\n' "$rc" "$p" >&2
      fi
      if [ "$rc" -gt "$highest" ]; then
        highest=$rc
      fi
    done
  fi

  printf 'check-shellcheck: ShellCheck read %d file(s), and the highest status it exited with is %d\n' "${#relpaths[@]}" "$highest"
  exit "$highest"
}

cmd_check() {
  local spec_path='' result_path=''
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --spec) [ "$#" -ge 2 ] || die "--spec requires a value"; spec_path=$2; shift 2 ;;
      --spec=*) spec_path=${1#*=}; shift ;;
      --result) [ "$#" -ge 2 ] || die "--result requires a value"; result_path=$2; shift 2 ;;
      --result=*) result_path=${1#*=}; shift ;;
      *) die "unknown or unexpected argument: $1" ;;
    esac
  done
  [ -n "$spec_path" ] || die "check requires --spec FILE"

  local jq_bin
  jq_bin=$(find_jq)
  spec_path=$(runfile "$spec_path")
  [ -r "$spec_path" ] || die "cannot read check specification $spec_path"

  local check_kind projection tool fixtures md_reader bun_bin bun_install
  check_kind=$("$jq_bin" -r '.check // ""' "$spec_path")
  projection=$("$jq_bin" -r '.projection // ""' "$spec_path")
  tool=$(runfile "$("$jq_bin" -r '.tool // ""' "$spec_path")")
  fixtures=$("$jq_bin" -r '.fixtures // ""' "$spec_path")
  md_reader=$("$jq_bin" -r '.markdown_reader // ""' "$spec_path")
  bun_bin=$("$jq_bin" -r '.bun // ""' "$spec_path")
  bun_install=$("$jq_bin" -r '.bun_install // ""' "$spec_path")

  [ -n "$tool" ] || die "missing declared tool executable"
  tool=$(abs_existing "$tool")

  # Fail cleanly if the watched repository exposed preparation-error.json.
  local prep_err_src
  prep_err_src=$("$jq_bin" -r '.files["preparation-error.json"] // ""' "$spec_path")
  if [ -n "$prep_err_src" ]; then
    prep_err_src=$(runfile "$prep_err_src")
    die "preparation error: $(cat "$prep_err_src" 2>/dev/null || printf 'unprepared lint_inputs repository')"
  fi

  local scratch
  scratch=$(mktemp -d "${TMPDIR:-/tmp}/lint-check.XXXXXX")
  trap 'rm -rf "$scratch"' EXIT
  mkdir -p "$scratch/home"

  local status=0
  case "$check_kind" in
    shellcheck)
      local proj_src inputs_dir
      proj_src=$("$jq_bin" -r --arg p "$projection" '.files[$p] // ""' "$spec_path")
      [ -n "$proj_src" ] || die "missing declared projection $projection"
      proj_src=$(abs_existing "$(runfile "$proj_src")")
      inputs_dir=$(dirname "$proj_src")
      ( run_shellcheck_launcher "$proj_src" "$inputs_dir" "$tool" ) || status=$?
      ;;
    census_policy|census)
      [ -n "$fixtures" ] || die "missing census fixtures"
      fixtures=$(abs_existing "$(runfile "$fixtures")")
      local policy_dir="$scratch/policy"
      mkdir -p "$policy_dir"
      local pfile
      while IFS= read -r pfile; do
        [ -n "$pfile" ] || continue
        ln -s "$(abs_existing "$(runfile "$pfile")")" "$policy_dir/$(basename "$pfile")"
      done < <("$jq_bin" -r '.policy[]' "$spec_path")

      local verify_rc=0
      env -i PATH="$PATH" LD_LIBRARY_PATH="${LD_LIBRARY_PATH:-}" HOME="$scratch/home" TMPDIR="$scratch" LANG=C LC_ALL=C NO_COLOR=1 \
        "$tool" verify --policy "$policy_dir" --data "$fixtures" || verify_rc=$?
      status=$verify_rc

      if [ "$check_kind" = census ]; then
        local proj_src
        proj_src=$("$jq_bin" -r --arg p "$projection" '.files[$p] // ""' "$spec_path")
        [ -n "$proj_src" ] || die "missing declared projection $projection"
        proj_src=$(abs_existing "$(runfile "$proj_src")")

        local md_json="$scratch/census-markdown.json"
        if [ -z "$md_reader" ]; then
          md_reader="$SCRIPT_DIR/census-markdown.ts"
        else
          md_reader=$(runfile "$md_reader")
        fi
        md_reader=$(abs_existing "$md_reader")

        if [ -n "$bun_bin" ]; then
          bun_bin=$(abs_existing "$(runfile "$bun_bin")")
        else
          bun_bin=$(command -v bun 2>/dev/null || true)
          [ -n "$bun_bin" ] || die "bun is required to run census-markdown.ts"
        fi

        local md_run_dir="$scratch/md"
        mkdir -p "$md_run_dir"
        if [ -n "$bun_install" ]; then
          tar -xf "$(abs_existing "$(runfile "$bun_install")")" -C "$md_run_dir"
        elif [ -n "${MDAST_NODE_MODULES:-}" ]; then
          ln -s "$MDAST_NODE_MODULES" "$md_run_dir/node_modules"
        fi
        cp "$md_reader" "$md_run_dir/census-markdown.ts"

        local md_rc=0
        (
          cd "$md_run_dir"
          "$bun_bin" "$md_run_dir/census-markdown.ts" "$proj_src" "$md_json"
        ) || md_rc=$?
        [ "$md_rc" -eq 0 ] || die "standard mdast class-table reader failed (exit $md_rc)"

        local test_rc=0
        env -i PATH="$PATH" LD_LIBRARY_PATH="${LD_LIBRARY_PATH:-}" HOME="$scratch/home" TMPDIR="$scratch" LANG=C LC_ALL=C NO_COLOR=1 \
          "$tool" test --parser json --policy "$policy_dir" --data "$md_json" "$proj_src" || test_rc=$?
        if [ "$test_rc" -gt "$status" ]; then
          status=$test_rc
        fi
      fi
      ;;
    *)
      die "invalid check kind \"$check_kind\""
      ;;
  esac

  if [ -n "$result_path" ] && [ "$status" -eq 0 ]; then
    mkdir -p "$(dirname "$result_path")"
    printf '{"schema":%d,"status":0}\n' "$SCHEMA" > "$result_path"
  fi
  exit "$status"
}

payload_tool() {
  local file
  file=$(jq -er --arg role "$1" '.tools[$role]' "$payload_spec") || return
  printf '%s/%s\n' "$payload_root" "$file"
}

# payload_scratch_base: the first of TMPDIR and /tmp whose path, as given and resolved, holds no
# name of Biome's DEFAULT_SCANNER_IGNORE_ENTRIES (crates/biome_configuration/src/lib.rs). Biome's
# scanner skips every path under such a name and loads no nested biome.json there, so a workspace
# below Bazel's default Linux output root, ~/.cache/bazel, would check packages/claude-envoy and
# packages/test-fixtures with the root configuration alone.
payload_scratch_base() {
  local base physical
  for base in "${TMPDIR:-}" /tmp; do
    case "$base" in /*) ;; *) continue ;; esac
    physical=$(cd "$base" 2>/dev/null && pwd -P) || continue
    case "$base/:$physical/" in
      */.cache/* | */.git/* | */.hg/* | */.netlify/* | */.output/* | */.svn/* | */.yarn/* | \
        */.timestamp/* | */.turbo/* | */.vercel/* | */.DS_Store/*) continue ;;
    esac
    printf '%s\n' "$base"
    return 0
  done
  die "native payload: neither TMPDIR nor /tmp is a directory whose path Biome's scanner reads whole"
}

cmd_payload() {
  [ "$#" -eq 1 ] || die "payload requires SPEC"
  local payload_root=$PWD payload_spec="$PWD/$1"
  local payload_shell
  payload_shell="$payload_root/$(jq -er '.shell' "$payload_spec")"
  local kind tree scratch install
  kind=$(jq -er '.check' "$payload_spec")
  tree=$(jq -er '.files["tree.tar"]' "$payload_spec")
  local scratch_base
  scratch_base=$(payload_scratch_base) || exit 2
  scratch=$(mktemp -d "$scratch_base/native-payload.XXXXXX")
  # The EXIT trap runs after this function's locals are gone, so it reads a global copy.
  payload_scratch=$scratch
  trap 'rm -rf -- "$payload_scratch"' EXIT
  mkdir -p "$scratch/workspace" "$scratch/home" "$scratch/tmp"
  tar -xf "$payload_root/$tree" -C "$scratch/workspace"
  export HOME="$scratch/home" TMPDIR="$scratch/tmp"
  export BUN_INSTALL_CACHE_DIR="$scratch/bun-cache"
  install=$(jq -r '.bun_install' "$payload_spec")
  if [ "$kind" = guides ]; then
    tar -xf "$payload_root/$install" -C "$scratch/workspace"
  fi
  # Only H's prepared index/HEAD/config is imported, never caller Git state.
  mkdir -p "$scratch/workspace/.git/objects" "$scratch/workspace/.git/refs"
  local part source
  for part in index head config; do
    source=$(jq -er --arg name "git-$part" '.files[$name]' "$payload_spec")
    case "$part" in head) part=HEAD ;; esac
    cp "$payload_root/$source" "$scratch/workspace/.git/$part"
  done
  cd "$scratch/workspace"
  case "$kind" in
    biome)
      local bun node biome native
      bun=$(payload_tool bun)
      node=$(payload_tool node)
      biome=$(payload_tool biome)
      native=$(jq -er '.biome_native' "$payload_spec")
      export BIOME_BINARY="$payload_root/$native"
      "$bun" --version
      # The retained wrapper executes the actual patched launcher with Node. Its interpreter line
      # names the configured platform shell by its own path, which fits the about 125 bytes of a
      # #! line gVisor reads; the runfiles path of bin/bash in a sandbox does not.
      local system_shell
      system_shell=$(jq -er '.system_shell | select(type == "string" and startswith("/"))' "$payload_spec") ||
        die "biome preparation: the spec names no absolute platform shell"
      mkdir -p node_modules/.bin
      rm -f node_modules/.bin/biome
      printf '#!%s\nexec %q %q "$@"\n' "$system_shell" "$node" "$biome" > node_modules/.bin/biome
      chmod +x node_modules/.bin/biome
      "$payload_shell" .github/scripts/check-biome-tree.sh
      ;;
    gofmt)
      local gofmt unformatted
      gofmt=$(payload_tool gofmt)
      unformatted=$("$gofmt" -l packages/daemon tools \
        packages/pi-legion/scripts/skill-scenarios/daemon-pane.go \
        packages/pi-legion/scripts/skill-scenarios/testdata/daemon-pane_test.go \
        .github/scripts/ci_citations_code.go)
      if [ -n "$unformatted" ]; then
        printf 'gofmt -l lists files that are not formatted:\n%s\n' "$unformatted" >&2
        return 1
      fi
      printf 'gofmt -l lists no unformatted file\n'
      ;;
    boundary)
      local go dispatch golangci modules resolution expected mode status=0 rc patterns
      go=$(payload_tool go)
      dispatch=$(payload_tool dispatch_modules)
      golangci=$(payload_tool golangci_lint)
      modules=$(jq -er '.modules' "$payload_spec")
      gzip -dc "$payload_root/$modules" | tar -xf - -C "$scratch"
      export GOROOT="${go%/bin/go}" GOPATH="$scratch/gopath"
      export GOMODCACHE="$scratch/gomodcache" GOCACHE="$scratch/gocache"
      export GOTMPDIR="$TMPDIR" GOWORK="$scratch/workspace/go.work"
      resolution=$(jq -er '.resolutions.golangci_lint' "$payload_spec")
      expected=$(jq -er '.version | select(type == "string" and length > 0)' "$payload_root/$resolution") \
        || die "boundary preparation: missing golangci-lint resolution version"
      source=$(jq -er '.files["boundary.json"]' "$payload_spec")
      mode=$(jq -er '.mode | select(. == "check" or . == "check_exact")' "$payload_root/$source") \
        || die "boundary preparation: missing or invalid normalized mode"
      cd packages/envoy
      rc=0
      if [ "$mode" = check_exact ]; then
        "$dispatch" check --exact || rc=$?
      else
        "$dispatch" check || rc=$?
      fi
      printf 'dispatch-modules check: exit %d\n' "$rc"
      [ "$rc" -eq 0 ] || status=1
      rc=0
      "$dispatch" prove --golangci-lint "$golangci" --expected-version "$expected" || rc=$?
      printf 'dispatch-modules prove: exit %d\n' "$rc"
      [ "$rc" -eq 0 ] || status=1
      rc=0
      patterns=$("$dispatch" patterns) || rc=$?
      printf 'dispatch-modules patterns: exit %d\n' "$rc"
      local -a package_patterns=()
      while IFS= read -r part; do
        [ -z "$part" ] || package_patterns+=("$part")
      done <<< "$patterns"
      if [ "$rc" -ne 0 ] || [ "${#package_patterns[@]}" -eq 0 ]; then
        printf 'dispatch-modules patterns failed or printed no pattern; no lint pass\n' >&2
        status=1
      else
        rc=0
        "$golangci" run -c .golangci-boundaries.yml "${package_patterns[@]}" || rc=$?
        printf 'golangci-lint boundaries: exit %d\n' "$rc"
        [ "$rc" -eq 0 ] || status=1
      fi
      return "$status"
      ;;
    actionlint)
      local actionlint shellcheck
      actionlint=$(payload_tool actionlint)
      shellcheck=$(payload_tool shellcheck)
      [ -x "$shellcheck" ] || die "actionlint's declared ShellCheck helper is absent"
      "$shellcheck" --version
      local -a workflows=()
      [ -d .github/workflows ] || die "workflow inventory is absent"
      while IFS= read -r -d '' part; do workflows+=("$part"); done \
        < <(find .github/workflows -type f \( -name '*.yml' -o -name '*.yaml' \) -print0)
      [ "${#workflows[@]}" -gt 0 ] || die "workflow inventory is empty"
      "$actionlint" -config-file .github/actionlint.yaml \
        "-shellcheck=$shellcheck" -pyflakes= -verbose "${workflows[@]}"
      ;;
    guides)
      local bun report
      bun=$(payload_tool bun)
      report=$(jq -er '.report' "$payload_spec")
      "$bun" test scripts/semantic-line-breaks.guides.test.ts \
        --reporter=junit "--reporter-outfile=$payload_root/$report"
      [ -s "$payload_root/$report" ] || die "Bun wrote no guide test report"
      ;;
    *) die "unknown native payload $kind" ;;
  esac
}

[ "$#" -gt 0 ] || die "usage: lint-inputs collect|check|payload [flags]"
subcmd=$1
shift
case "$subcmd" in
  collect) cmd_collect "$@" ;;
  check) cmd_check "$@" ;;
  payload) cmd_payload "$@" ;;
  *) die "unknown command \"$subcmd\"" ;;
esac
