#!/usr/bin/env bash
command_environment=()
[[ ${BASHOPTS@a} != *x* ]] || command_environment+=("BASHOPTS=$BASHOPTS")
[[ ${SHELLOPTS@a} != *x* ]] || command_environment+=("SHELLOPTS=$SHELLOPTS")

set -euo pipefail

programs_source="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/red-at-base"
readonly programs_source

usage() {
  cat <<'EOF'
usage: bash scripts/red-at-base.sh --base <commit> --list <file>

Runs each test of the list at the base commit, and prints RED, BUILD-FAILED, GREEN or NO-TEST for
each line. A line is <kind> <dir> <test regex or case> <file>..., its kind one of go, bun and e2e,
or cmd <dir> <name> [<file>...] -- <command> [<argument>...].
Each file of a line comes from the checkout or, if missing there, from its last version on
HEAD's first-parent history. A missing file with no version in that history is refused.
exit: 0 every line is red (RED or BUILD-FAILED), 1 a line is not, 2 a refused argument or list
EOF
}

refuse() {
  echo "red-at-base.sh: $*" >&2
  exit 2
}

base=''
list=''
while (($# > 0)); do
  case $1 in
  --base | --list)
    (($# >= 2)) || {
      usage >&2
      refuse "$1 needs a value"
    }
    if [[ $1 == --base ]]; then base=$2; else list=$2; fi
    shift 2
    ;;
  -h | --help)
    usage
    exit 0
    ;;
  *)
    usage >&2
    refuse "$1 is no argument of this tool"
    ;;
  esac
done
[[ -n $base ]] || {
  usage >&2
  refuse 'no --base: name the commit to run the tests at'
}
[[ -n $list ]] || {
  usage >&2
  refuse 'no --list: name the file of the tests to run'
}
[[ -f $list && -r $list ]] || refuse "the list $list is no readable file"
[[ $base != -* ]] || refuse "--base $base names no commit"

repo="$(git rev-parse --show-toplevel 2>/dev/null)" || refuse 'the current directory is in no git checkout'
readonly repo
base_commit="$(git -C "$repo" rev-parse --verify --quiet "${base}^{commit}")" ||
  refuse "--base $base names no commit of this checkout"
readonly base_commit

safe_path() {
  [[ -n $2 && $2 != /* && /$2/ != */../* ]] || refuse "line $1 of $list: $2 is no path inside the checkout"
}

at_base() {
  [[ "$(git -C "$repo" cat-file -t "${base_commit}:$2" 2>/dev/null)" == "$1" ]]
}

last_file() {
  local path=$1 commit=HEAD entry=
  entry=$(git --literal-pathspecs -C "$repo" ls-tree --format='%(objectmode) %(objectname)' "$commit" -- "$path") ||
    return 1
  if [[ -z $entry ]]; then
    commit=$(git --literal-pathspecs -C "$repo" rev-list --first-parent -1 HEAD -- "$path") ||
      return 1
    [[ -n $commit ]] || return 1
    commit=$commit^1
    entry=$(git --literal-pathspecs -C "$repo" ls-tree --format='%(objectmode) %(objectname)' "$commit" -- "$path" 2>/dev/null) ||
      return 1
  fi
  [[ $entry =~ ^100(644|755)\ [0-9a-f]+$ ]] || return 1
  printf '%s\n' "$entry"
}

declare -A historical_files=()
line_numbers=()
kinds=()
dirs=()
tests=()
line_files=()
bun_tests=()
commands=()
number=0
while IFS= read -r raw || [[ -n $raw ]]; do
  number=$((number + 1))
  read -r -a field <<<"$raw"
  ((${#field[@]} > 0)) || continue
  [[ ${field[0]} != \#* ]] || continue
  ((${#field[@]} >= 4)) ||
    refuse "line $number of $list has ${#field[@]} fields; a line is <kind> <dir> <test regex or case> <file>..."
  kind=${field[0]}
  dir=${field[1]%/}
  test=${field[2]}
  files=("${field[@]:3}")
  command_words=()
  if [[ $kind == cmd ]]; then
    [[ $test != -- ]] || refuse "line $number of $list: a cmd line names itself before its field --"
    files=()
    for ((at = 3; at < ${#field[@]}; at++)); do
      [[ ${field[at]} != -- ]] || break
      files+=("${field[at]}")
    done
    ((at < ${#field[@]})) ||
      refuse "line $number of $list: a cmd line is cmd <dir> <name> [<file>...] -- <command> [<argument>...], and this one has no field --"
    command_words=("${field[@]:at+1}")
    ((${#command_words[@]} > 0)) || refuse "line $number of $list: nothing follows the field --, so the line names no command"
  fi
  safe_path "$number" "$dir"
  case $kind in
  go | bun | cmd)
    [[ -d ${repo}/${dir} ]] || at_base tree "$dir" ||
      refuse "line $number of $list: $dir is no directory of the checkout, nor of the base $base_commit"
    ;;
  e2e)
    [[ $dir == *.sh ]] || refuse "line $number of $list: $dir is no e2e script (a .sh file)"
    if [[ ! -f ${repo}/${dir} && " ${files[*]} " != *" $dir "* ]]; then
      files+=("$dir")
    fi
    [[ $test =~ ^[A-Za-z0-9._-]+(,[A-Za-z0-9._-]+)*$ ]] ||
      refuse "line $number of $list: $test is no case name, nor several with commas between them"
    ;;
  *)
    refuse "line $number of $list: $kind is no kind; a kind is go, bun, e2e or cmd"
    ;;
  esac
  for path in "${files[@]}"; do
    safe_path "$number" "$path"
    if [[ ! -f ${repo}/${path} ]]; then
      historical_files[$path]=$(last_file "$path") ||
        refuse "line $number of $list: $path has no regular file in the checkout or its first-parent history"
    fi
  done
  bun_files=''
  if [[ $kind == bun ]]; then
    for path in "${files[@]}"; do
      relative=$path
      if [[ $dir != . ]]; then
        [[ $path == "$dir"/* ]] || continue
        relative=${path#"$dir"/}
      fi
      case ${relative##*/} in
      *.test.* | *_test.* | *.spec.* | *_spec.*)
        case ${relative##*.} in
        ts | tsx | js | jsx | mjs | cjs | mts | cts) bun_files+=" ./${relative}" ;;
        esac
        ;;
      esac
    done
    [[ -n $bun_files ]] ||
      refuse "line $number of $list: no file of the line under $dir is a test file bun runs (such as a.test.ts)"
  fi
  line_numbers+=("$number")
  kinds+=("$kind")
  dirs+=("$dir")
  tests+=("$test")
  line_files+=("${files[*]}")
  bun_tests+=("${bun_files# }")
  commands+=("${command_words[*]}")
done <"$list"
((${#kinds[@]} > 0)) || refuse "the list $list holds no line to run, and a run over nothing proves nothing"

removed_tests=()
while IFS= read -r -d '' removed_path; do
  [[ $removed_path == *_test.go ]] || continue
  removed_tests+=("$removed_path")
done < <(git -C "$repo" diff -z --no-renames --diff-filter=D --name-only "${base_commit}...HEAD" 2>/dev/null)

tmp="$(mktemp -d "${TMPDIR:-/tmp}/red-at-base.XXXXXX")"
readonly tmp
case "$(realpath "$tmp")/" in
"$(realpath "$repo")"/*)
  rmdir -- "$tmp"
  refuse "TMPDIR (${TMPDIR:-/tmp}) is inside the checkout, and the tool writes nothing there"
  ;;
esac
readonly wt="${tmp}/base"
readonly log="${tmp}/run.log"
admin=''
admin_gitdir=''
wt_real=''

drop_worktree() {
  if [[ -e $wt ]]; then
    git -C "$repo" worktree remove --force "$wt" >/dev/null 2>&1 || true
  fi
  if [[ -e $wt ]]; then
    chmod -R u+w -- "$wt" 2>/dev/null || true
    rm -rf -- "$wt"
  fi
  if [[ -n $admin && -f ${admin}/gitdir && "$(<"${admin}/gitdir")" == "$admin_gitdir" ]]; then
    rm -rf -- "$admin"
    rmdir -- "$(dirname -- "$admin")" 2>/dev/null || true
  fi
  admin=''
}

# shellcheck disable=SC2329 # the EXIT trap calls it
cleanup() {
  drop_worktree
  rm -rf -- "$tmp"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

make_worktree() {
  git -C "$repo" worktree add --detach --quiet "$wt" "$base_commit" >&2 ||
    refuse "git worktree add of $base_commit at $wt failed"
  admin="$(git -C "$wt" rev-parse --absolute-git-dir)"
  admin_gitdir="$(<"${admin}/gitdir")"
  wt_real="$(realpath "$wt")"
}

inside() {
  local resolved
  resolved="$(realpath -m -- "$1")"
  [[ $resolved == "$wt_real" || $resolved == "$wt_real"/* ]]
}

copy_files() {
  local number=$1 path mode blob
  shift
  for path in "$@"; do
    inside "${wt}/${path}" ||
      refuse "line $number of $list: $path leads out of the worktree of the base, through a symlink of the base"
    mkdir -p -- "$(dirname -- "${wt}/${path}")"
    if [[ -n ${historical_files[$path]:-} ]]; then
      read -r mode blob <<<"${historical_files[$path]}"
      if [[ -L ${wt}/${path} ]]; then
        rm -- "${wt}/${path}"
      fi
      git -C "$repo" cat-file blob "$blob" >"${wt}/${path}" ||
        refuse "line $number of $list: cannot read $path from history"
      chmod "${mode#100}" -- "${wt}/${path}"
      echo "   copied $path from history ($blob)" >&2
    else
      cp -p -- "${repo}/${path}" "${wt}/${path}"
      echo "   copied $path" >&2
    fi
  done
}

parent_directory() {
  local parent=${1%/*}
  [[ $parent != "$1" ]] || parent=.
  printf '%s' "$parent"
}

remove_changed_tests() {
  local path directory
  ((${#removed_tests[@]} > 0)) || return 0
  for path in "${removed_tests[@]}"; do
    [[ -e ${wt}/${path} || -L ${wt}/${path} ]] || continue
    for directory in "$@"; do
      [[ "$(parent_directory "$path")" == "$directory" ]] || continue
      inside "${wt}/${path}" || continue
      rm -f -- "${wt}/${path}"
      echo "   removed $path, a test file the change removes from $directory" >&2
      break
    done
  done
}

mirror_dir() {
  local from=$1 to=$2 entry name
  mkdir -- "$to"
  for entry in "$from"/* "$from"/.[!.]* "$from"/..?*; do
    [[ -e $entry || -L $entry ]] || continue
    name=${entry##*/}
    if [[ -L $entry ]]; then
      cp -P -- "$entry" "${to}/${name}"
    elif [[ -d $entry && ($name == @* || $name == .bin) ]]; then
      mirror_dir "$entry" "${to}/${name}"
    elif [[ -d $entry && ($name != .* || $name == .bun) ]]; then
      ln -s -- "$entry" "${to}/${name}"
    elif [[ -f $entry ]]; then
      cp -p -- "$entry" "${to}/${name}"
    fi
  done
}

mirror_installed_packages() {
  local manifest directory
  while IFS= read -r -d '' manifest; do
    directory="$(dirname -- "$manifest")"
    [[ -d ${repo}/${directory}/node_modules && -d ${wt}/${directory} ]] || continue
    [[ ! -e ${wt}/${directory}/node_modules && ! -L ${wt}/${directory}/node_modules ]] || continue
    inside "${wt}/${directory}/node_modules" || continue
    mirror_dir "${repo}/${directory}/node_modules" "${wt}/${directory}/node_modules"
  done < <(git -C "$repo" ls-files -z -- package.json '*/package.json')
}

status=0
run_in() {
  local directory=$1
  shift
  {
    printf '   run in %s:' "$directory"
    printf ' %q' "$@"
    echo
  } >&2
  status=0
  rm -f -- "$log"
  (cd -- "$directory" && exec "$@") </dev/null >"$log" 2>&1 || status=$?
}

run_logged() {
  run_in "$@"
  cat -- "$log" >&2
  echo "   exit $status" >&2
}

first_error() {
  awk '/^[^ \t#].*:[0-9]+:[0-9]+: / { print; found = 1; exit }
    first == "" && NF { first = $0 }
    END { if (!found) print first }' "$log"
}

readonly programs="${tmp}/programs"
readonly go_reader="${programs}/bin/go-verdict"
readonly command_launcher="${programs}/bin/command-launch"
build_program() {
  [[ -d $programs ]] || cp -R -- "$programs_source" "$programs" ||
    refuse "the tool could not copy its Go programs from $programs_source"
  run_logged "$programs" env -u GOFLAGS GOWORK=off GOTOOLCHAIN=local GOPROXY=off go build -o "${programs}/bin/$1" "./$1"
  ((status == 0)) || refuse "the tool could not build its $2 (its build is above)"
}

stamp_flags() {
  local helper=${wt}/packages/envoy/scripts/nats-server-stamp.sh
  [[ ! -f $helper ]] || "$helper"
}

module_tags() {
  local dir=$1 tags
  shift
  tags=$(IFS=,; printf '%s' "$*")
  case ${dir#./}/ in
  packages/envoy/infra/*) ;;
  packages/envoy/*) tags=${tags:+$tags,}testhooks ;;
  esac
  [[ -z $tags ]] || printf '%s\n' -tags "$tags"
}

check_base_package() {
  local dir=$1 files with=''
  shift
  (($# == 0)) || with=" with $*"
  [[ -d ${wt}/${dir} ]] || return 0
  run_logged "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" list -e "$@" \
    -f '{{len .GoFiles}} {{len .CgoFiles}} {{len .TestGoFiles}} {{len .XTestGoFiles}}' .
  files="$(awk '/^[0-9]+ [0-9]+ [0-9]+ [0-9]+$/ { print $1 + $2 + $3 + $4; exit }' "$log")"
  if ((status == 0)) && [[ $files == 0 ]]; then
    echo "   the base builds no Go file in $dir$with, so the line's files are the package there" >&2
    return 0
  fi
  run_logged "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" test -c $(stamp_flags) "$@" -o /dev/null .
  ((status == 0)) ||
    result="NO-TEST"$'\t'"the base does not build in $dir$with without the line's files, so no failure there would be the test's: $(first_error)"
}

e2e_packages() {
  local path package seen=$'\n'
  for path in "$@"; do
    [[ $path == *.go ]] || continue
    package="$(dirname -- "$path")"
    [[ $seen != *$'\n'"$package"$'\n'* ]] || continue
    seen+="$package"$'\n'
    printf '%s\n' "$package"
  done
}

missing_symbols() {
  awk '
    function short(type, n, part) {
      gsub(/"/, "", type)
      sub(/^\*/, "", type)
      n = split(type, part, "/")
      return part[n]
    }
    function add(name) {
      if (name in seen) return
      seen[name] = 1
      out = out (out == "" ? "" : ", ") name
    }
    /: undefined: / {
      name = $0; sub(/.*: undefined: /, "", name); sub(/[ \t].*/, "", name)
      add(name)
    }
    / has no field or method / {
      type = $0; sub(/.*\(type /, "", type); sub(/ has no field or method .*/, "", type)
      name = $0; sub(/.* has no field or method /, "", name); sub(/[^A-Za-z0-9_].*/, "", name)
      add(short(type) "." name)
    }
    /unknown field .* in struct literal of type / {
      name = $0; sub(/.*unknown field /, "", name); sub(/ in struct literal.*/, "", name)
      type = $0; sub(/.* in struct literal of type /, "", type); sub(/[ ,)].*/, "", type)
      add(short(type) "." name)
    }
    END { print out }' "$log"
}

check_line_driver() {
  local dir=$1 lacks tags
  mapfile -t tags < <(module_tags "$dir" e2e)
  run_logged "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" test -c $(stamp_flags) "${tags[@]}" -gcflags=-e -o /dev/null .
  ((status != 0)) || return 0
  if grep -q -E 'redeclared|other declaration of' -- "$log"; then
    result="NO-TEST"$'\t'"the e2e driver in $dir declares one name twice, which no list of files can avoid: $(first_error)"
    return 0
  fi
  lacks="$(missing_symbols)"
  ((${#lacks} <= 600)) || lacks="${lacks:0:600}..."
  result="BUILD-FAILED"$'\t'"the e2e driver in $dir (go test -c ${tags[*]}) does not build with the line's files${lacks:+; what the base lacks: $lacks}: $(first_error)"
}

bun_verdict() {
  RUN_STATUS=$1 awk '
    BEGIN { status = ENVIRON["RUN_STATUS"] + 0 }
    NF == 2 && $1 ~ /^[0-9]+$/ && $2 ~ /^(pass|fail|skip|todo|error|errors)$/ {
      count[$2 == "errors" ? "error" : $2] = $1 + 0
    }
    /matched 0 tests|had no matches/ && nomatch == "" { nomatch = $0 }
    /Cannot find package/ && missing == "" { missing = $0 }
    /^\(fail\) \(unnamed\)/ { hooks++; if (hook == "") hook = error_line; next }
    /^\(fail\) / && fail == "" { fail = $0 }
    /^(error|[A-Za-z]*Error): / { error_line = $0; if (error == "") error = $0 }
    first == "" && NF && !/^bun test v/ { first = $0 }
    END {
      named = count["fail"] - count["error"] - hooks
      if (nomatch != "") { print "NO-TEST\t" nomatch; exit }
      if (missing != "") { print "NO-TEST\ta package the test imports is not installed for the base: " missing; exit }
      if (count["error"] > 0 && count["pass"] + count["skip"] + count["todo"] + hooks + (named > 0 ? named : 0) == 0) {
        print "BUILD-FAILED\tthe file does not load at the base: " (error != "" ? error : "an error outside any test")
        exit
      }
      if (named > 0) { print "RED\t" (fail != "" ? fail : named " fail"); exit }
      if (hooks > 0) {
        print "RED\ta hook failed, which bun counts as a failed test named (unnamed): " (hook != "" ? hook : "no error line")
        exit
      }
      if (count["fail"] > 0) { print "RED\ta failure outside any test, in a file that loaded: " (error != "" ? error : first); exit }
      if (status != 0) { print "NO-TEST\tbun test failed with no test result (exit " status "): " (error != "" ? error : first); exit }
      if (count["pass"] > 0) { print "GREEN\t" count["pass"] " pass"; exit }
      print "NO-TEST\tno test the regex names ran to a pass or a fail (" count["skip"] + 0 " skip, " count["todo"] + 0 " todo)"
    }' "$log"
}

most_red() {
  local rank_of_first rank_of_second
  rank_of_first="$(verdict_rank "$1")"
  rank_of_second="$(verdict_rank "$2")"
  if ((rank_of_second > rank_of_first)); then printf '%s' "$2"; else printf '%s' "$1"; fi
}
verdict_rank() {
  case ${1%%$'\t'*} in
  RED) echo 4 ;;
  BUILD-FAILED) echo 3 ;;
  GREEN) echo 2 ;;
  NO-TEST) echo 1 ;;
  *) echo 0 ;;
  esac
}

e2e_verdict() {
  RUN_CASES=$1 RUN_STATUS=$2 awk '
    function says(word, c) { return $0 == word " " c || index($0, word " " c " ") == 1 }
    BEGIN { n = split(ENVIRON["RUN_CASES"], want, ","); status = ENVIRON["RUN_STATUS"] + 0 }
    {
      for (i = 1; i <= n; i++) {
        if (says("==", want[i])) began[i] = 1
        else if (says("ok", want[i])) passed[i] = 1
        else if (!(i in failed) && (says("FAIL", want[i]) || index($0, "FAIL " want[i] ":") == 1)) failed[i] = $0
      }
    }
    END {
      for (i = 1; i <= n; i++) if (i in failed) { print "RED\t" failed[i]; exit }
      if (status != 0)
        for (i = 1; i <= n; i++)
          if ((i in began) && !(i in passed)) { print "RED\texit " status " after == " want[i] ", with no ok " want[i]; exit }
      for (i = 1; i <= n; i++) {
        if (!(i in began)) never = never (never == "" ? "" : ",") want[i]
        else if (!(i in passed)) silent = silent (silent == "" ? "" : ",") want[i]
        else started++
      }
      if (never == "" && silent == "") {
        print "GREEN\tok " ENVIRON["RUN_CASES"] (status != 0 ? ", and then the script exited " status : "")
        exit
      }
      if (silent != "") { print "NO-TEST\t" silent " started and printed no ok: it skipped, or reported no result (exit " status ")"; exit }
      if (started) { print "NO-TEST\tthe script never started " never " (exit " status ")"; exit }
      print "NO-TEST\tno line == <case> for " ENVIRON["RUN_CASES"] ": the script started no case of the line (exit " status ")"
    }' "$log"
}

remove_tree() {
  [[ -e $1 ]] || return 0
  chmod -R u+w -- "$1" 2>/dev/null || true
  rm -rf -- "$1"
}

readonly command_tmp="${tmp}/cmd-tmp"
readonly start_mark="${tmp}/cmd-start"

start_failure=''
run_command() {
  local directory=$1
  shift
  rm -f -- "$start_mark"
  remove_tree "$command_tmp"
  mkdir -- "$command_tmp"
  {
    printf '   run in %s, with TMPDIR %s:' "$directory" "$command_tmp"
    printf ' %q' "$@"
    echo
  } >&2
  status=0
  rm -f -- "$log"
  TMPDIR="$command_tmp" env GOWORK=off GOPROXY=off "${command_environment[@]}" \
    "$command_launcher" "$start_mark" "$directory" "$@" </dev/null >"$log" 2>&1 || status=$?
  [[ -f $start_mark ]] || refuse "the command launcher recorded no start outcome (exit $status): $(last_lines)"
  start_failure="$(<"$start_mark")"
  cat -- "$log" >&2
  echo "   exit $status" >&2
}

last_lines() {
  awk 'NF { sub(/^[ \t]+/, ""); line[++n] = $0 }
    END { for (i = (n > 3 ? n - 2 : 1); i <= n; i++) printf "%s%s", (i > (n > 3 ? n - 2 : 1) ? " | " : ""), line[i] }' "$log"
}

command_is_line_file() {
  local directory=$1 program=$2 resolved path
  shift 2
  [[ $program == */* ]] || return 1
  resolved="$(realpath -m -- "${directory}/${program}")"
  for path in "$@"; do
    [[ "$(realpath -m -- "${wt}/${path}")" != "$resolved" ]] || return 0
  done
  return 1
}

command_verdict() {
  local last
  last="$(last_lines)"
  ((${#last} <= 600)) || last="...${last: -600}"
  if [[ $start_failure != '' && $3 == BUILD-FAILED ]]; then
    printf 'BUILD-FAILED\tthe command, a file of the line, never started: %s%s' "$start_failure" "${last:+: $last}"
  elif [[ -n $start_failure ]]; then
    printf 'NO-TEST\tthe command never started, and it is no file of the line, so nothing of the base ran: %s%s' \
      "$start_failure" "${last:+: $last}"
  elif (($2 == 0)); then
    printf 'GREEN\texit 0 from %s%s' "$1" "${last:+: $last}"
  else
    printf 'RED\texit %s from %s%s' "$2" "$1" "${last:+: $last}"
  fi
}

echo "red-at-base.sh: ${#kinds[@]} lines of $list, at the base $base ($base_commit), from the checkout $repo" >&2
for kind in "${kinds[@]}"; do
  case $kind in
  go) [[ -x $go_reader ]] || build_program go-verdict "reader of go test's stream" ;;
  cmd) [[ -x $command_launcher ]] || build_program command-launch "command launcher" ;;
  esac
done
red=0
build_failed=0
green=0
no_test=0
for i in "${!kinds[@]}"; do
  number=${line_numbers[i]}
  kind=${kinds[i]}
  dir=${dirs[i]}
  test=${tests[i]}
  read -r -a files <<<"${line_files[i]}"
  {
    echo
    echo "== line $number: $kind $dir $test ${line_files[i]}"
  } >&2
  make_worktree
  result=''
  drivers=()
  if [[ $kind == go ]]; then
    remove_changed_tests "$dir"
    mapfile -t line_tags < <(module_tags "$dir")
    check_base_package "$dir" "${line_tags[@]}"
  elif [[ $kind == e2e ]]; then
    mapfile -t drivers < <(e2e_packages "${files[@]}")
    remove_changed_tests "${drivers[@]}"
    for driver in "${drivers[@]}"; do
      [[ -z $result ]] || break
      mapfile -t driver_tags < <(module_tags "$driver" e2e)
      check_base_package "$driver" "${driver_tags[@]}"
    done
  fi
  if [[ -z $result ]]; then
    copy_files "$number" "${files[@]}"
    mirror_installed_packages
    case $kind in
    go)
      run_in "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" test $(stamp_flags) -json -count=1 "${line_tags[@]}" -run "$test" .
      result="$("$go_reader" "$test" "$status" <"$log")" || result=''
      echo "   exit $status" >&2
      ;;
    bun)
      read -r -a bun_files <<<"${bun_tests[i]}"
      for bun_file in "${bun_files[@]}"; do
        run_logged "${wt}/${dir}" bun test --no-install "$bun_file" -t "$test"
        file_result="$(bun_verdict "$status")"
        if ((${#bun_files[@]} > 1)); then
          file_result="${file_result%%$'\t'*}"$'\t'"${dir}/${bun_file#./}: ${file_result#*$'\t'}"
        fi
        result="$(most_red "$result" "$file_result")"
      done
      ;;
    e2e)
      for driver in "${drivers[@]}"; do
        [[ -z $result ]] || break
        check_line_driver "$driver"
      done
      if [[ -z $result ]]; then
        name=${dir##*/}
        name=${name%.sh}
        name=${name^^}
        run_logged "$wt" env GOWORK=off GOPROXY=off "${name//[^A-Z0-9]/_}_E2E_CASES=${test}" bash "$dir"
        result="$(e2e_verdict "$test" "$status")"
      fi
      ;;
    cmd)
      read -r -a command_line <<<"${commands[i]}"
      run_command "${wt}/${dir}" "${command_line[@]}"
      start_verdict=NO-TEST
      ! command_is_line_file "${wt}/${dir}" "${command_line[0]}" "${files[@]}" || start_verdict=BUILD-FAILED
      result="$(command_verdict "${commands[i]}" "$status" "$start_verdict")"
      ;;
    esac
  fi
  drop_worktree
  remove_tree "$command_tmp"
  [[ -n $result ]] || result="NO-TEST"$'\t'"the tool could not read the run's log"
  verdict=${result%%$'\t'*}
  case $verdict in
  RED) red=$((red + 1)) ;;
  BUILD-FAILED) build_failed=$((build_failed + 1)) ;;
  GREEN) green=$((green + 1)) ;;
  *) no_test=$((no_test + 1)) ;;
  esac
  printf '%s line %s: %s %s %s -- %s\n' "$verdict" "$number" "$kind" "$dir" "$test" "${result#*$'\t'}"
done

{
  echo
  echo "red-at-base.sh: $((red + build_failed)) of ${#kinds[@]} lines are red at $base_commit" \
    "(RED $red, BUILD-FAILED $build_failed, GREEN $green, NO-TEST $no_test)"
} >&2
if ((red + build_failed == ${#kinds[@]})); then
  exit 0
fi
exit 1
