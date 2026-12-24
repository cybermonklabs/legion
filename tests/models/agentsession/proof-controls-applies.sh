#!/usr/bin/env bash
# Every proof-control patch must apply without breaking any registered fault patch's context, and
# each hunk of either that git places away from its stated line must land in the scope its header
# names.
set -euo pipefail
repo=$PWD
model=tests/models/agentsession
control_dir=$model/proof-controls
entry=$(jq -ce '.models[] | select(.id == "agentsession")' tests/models/manifest.json)
preserve=$(jq -er '[.depths.ci.legs[] | select(.part == "inductive" and .obligation == "preserve") | .name] | select(length > 0)[]' <<<"$entry")
registered=$(jq -er '[.faults[].patch] | select(length > 0)[]' <<<"$entry")
mapfile -t preservation <<<"$preserve"
mapfile -t faults <<<"$registered"
shopt -s nullglob
patches=("$control_dir"/*.patch)
(( ${#patches[@]} == ${#preservation[@]} + 1 )) || {
  echo 'proof-controls: expected one patch per preservation part and one implication control' >&2
  exit 1
}
for name in "${preservation[@]}"; do
  if [[ ! -f $control_dir/$name.patch ]]; then
    printf 'proof-controls: missing preservation mutation %s\n' "$name" >&2
    exit 1
  fi
done
for patch in "${patches[@]}"; do
  name=${patch##*/}
  name=${name%.patch}
  if ! jq -e --arg name "$name" '.depths.ci.legs | any(.name == $name and .part == "inductive" and (.obligation == "preserve" or .obligation == "implies"))' <<<"$entry" >/dev/null; then
    printf 'proof-controls: %s names no preservation or implication part\n' "$name" >&2
    exit 1
  fi
done
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/proof-controls.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
export GIT_CEILING_DIRECTORIES=${scratch%/*}
mkdir -p -- "$scratch/$model"
# in_scope PATCH LOG: LOG is `git apply -v` of PATCH in $scratch, not yet applied. A hunk git placed
# away from its stated line must land in the scope its header names. The scope at a line is the
# line git writes as the header: the nearest line above it that starts with a letter, `_` or `$`.
# A header names each scope whose line starts with it, as git cuts it at 80 bytes. A moved hunk
# with no header is refused, as nothing says where it aims.
in_scope() {
  LC_ALL=C awk -v root="$scratch" -v name="${1##*/}" '
    function refuse(why) {
      printf "proof-controls: %s %s\n", name, why > "/dev/stderr"
      bad = 1
    }
    function load(file,   line, n, got) {
      loaded[file] = 1
      while ((got = (getline line < (root "/" file))) > 0) {
        text[file, ++n] = line
      }
      close(root "/" file)
      if (got < 0) {
        refuse("names " file ", which this check cannot read")
      }
    }
    FNR == NR {
      if (old > 0 || new > 0) {
        c = substr($0, 1, 1)
        if (c == "-") {
          old--
        } else if (c == "+") {
          new--
        } else if (c != "\\") {
          old--
          new--
        }
        next
      }
      if (substr($0, 1, 4) == "+++ ") {
        file = substr($0, 5)
        sub(/\t.*/, "", file)
        sub(/^b\//, "", file)
        hunks = 0
      } else if (match($0, /^@@ -[0-9]+(,[0-9]+)? \+[0-9]+(,[0-9]+)? @@/)) {
        split(substr($0, 4, RLENGTH - 6), ranges, " ")
        o = split(substr(ranges[1], 2), from, ",")
        w = split(substr(ranges[2], 2), to, ",")
        hunks++
        start[file, hunks] = from[1] + 0
        header[file, hunks] = substr($0, RLENGTH + 2)
        old = o > 1 ? from[2] + 0 : 1
        new = w > 1 ? to[2] + 0 : 1
      }
      next
    }
    /^Checking patch .*\.\.\.$/ {
      file = substr($0, 16, length($0) - 18)
      next
    }
    /^Hunk #[0-9]+ succeeded at [0-9]+ \(offset -?[0-9]+ lines?\)\.$/ {
      split($0, word, " ")
      hunk = substr(word[2], 2) + 0
      offset = word[7] + 0
      if (!((file, hunk) in start)) {
        refuse("has git place hunk #" hunk " of " file ", which this check cannot find")
        next
      }
      at = start[file, hunk] + offset
      if (!(file in loaded)) {
        load(file)
      }
      scope = ""
      for (i = at - 1; i >= 1; i--) {
        if (text[file, i] ~ /^[A-Za-z_$]/) {
          scope = text[file, i]
          break
        }
      }
      sub(/[ \t\r]+$/, "", scope)
      if (header[file, hunk] == "") {
        refuse(sprintf("hunk #%d of %s lands at line %d, %d lines from its stated line, and has no header to name its scope", hunk, file, at, offset))
      } else if (index(scope, header[file, hunk]) != 1) {
        refuse(sprintf("hunk #%d of %s lands at line %d, %d lines from its stated line, in `%s`, outside `%s`, the scope its header names", hunk, file, at, offset, scope, header[file, hunk]))
      }
      next
    }
    /offset|succeeded/ {
      refuse("has a git line this check cannot read: " $0)
    }
    END {
      exit bad
    }
  ' "$repo/$1" - <<<"$2"
}
for patch in "${patches[@]}"; do
  name=${patch##*/}
  cp -- "$model"/*.qnt "$scratch/$model/"
  if ! log=$(git -C "$scratch" apply --check -v -- "$repo/$patch" 2>&1); then
    printf 'proof-controls: %s does not apply\n' "$name" >&2
    exit 1
  fi
  in_scope "$patch" "$log" || exit 1
  git -C "$scratch" apply -- "$repo/$patch"
  for fault in "${faults[@]}"; do
    if ! log=$(git -C "$scratch" apply --check -v -- "$repo/$fault" 2>&1); then
      printf 'proof-controls: %s invalidates registered fault %s\n' "$name" "$fault" >&2
      exit 1
    fi
    in_scope "$fault" "$log" || exit 1
  done
  printf 'proof-controls: %s applies and preserves all %s registered fault patches, each in the scope its hunk headers name\n' "$name" "${#faults[@]}"
done
