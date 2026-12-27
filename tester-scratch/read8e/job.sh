#!/usr/bin/env bash
# The changed-input tool runs of the check c-architecture-notes, at the head F against the merged main M,
# in a clone of F of its own: bun install, tools/uncomment over the files F changes, the comparison of
# each removed line with M's file, and the notes' comparison. It plants no control and runs neither
# architecture-check nor dispatch-modules: the tester carries those results from an earlier head.
# Usage: job.sh F M
# Exit 0: F passes. Exit 1: a verdict. Exit 3: the setup failed, no verdict.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
F=${1:?the head, 40 hex} M=${2:?the main commit merged into it, 40 hex}
wt=/work/tmp/wt
out=/work/tmp/read8e
mkdir -p "$out" /work/tmp/bin
say() { printf 'READ8E %s\n' "$*"; }
setup_failed() { say "SETUP-FAILED $*"; exit 3; }
git_wt() { git -C "$wt" -c user.name=tester -c user.email=tester@invalid "$@"; }

# The scratch commit this script runs from: F is its sole parent, and it adds these three files alone.
S=$(git -C "$here" rev-parse HEAD) || setup_failed "cannot read the scratch commit"
[[ $(git -C "$here" cat-file -p "$S" | awk '$1 == "parent" {printf "%s ", $2}') == "$F " ]] || setup_failed "F is not the sole parent of $S"
git -C "$here" diff-tree -r --no-renames --name-status "$F" "$S" >"$out/scratch-commit.files" || setup_failed "cannot compare $S with F"
printf 'A\ttester-scratch/read8e/%s\n' job.sh notes_compare.py uncomment_compare.py | cmp - "$out/scratch-commit.files" ||
  setup_failed "$S changes more than the three files of the kit"
[[ -z $(git -C "$here" status --porcelain --untracked-files=no) ]] || setup_failed "the checkout of $S is not clean"
(cd "$here" && sha256sum job.sh notes_compare.py uncomment_compare.py) | tee "$out/kit.sha256"
say "scratch commit $S: sole parent F, adds the three kit files, checkout clean"

git init -q "$wt" && git -C "$wt" remote add origin https://github.com/cybermonklabs/legion &&
  git -C "$wt" fetch -q --depth 1 origin "$F" "$M" || setup_failed "cannot fetch F and M"
git_wt -c advice.detachedHead=false checkout -q --detach "$F" || setup_failed "cannot check out F"
say "HEAD=$(git_wt rev-parse HEAD) M=$(git_wt rev-parse "$M^{commit}") F-parents=$(git_wt cat-file -p "$F" | awk '$1 == "parent" {printf "%s ", $2}')"
say "tree of HEAD=$(git_wt rev-parse 'HEAD^{tree}') tree of M=$(git_wt rev-parse "$M^{tree}")"

# The Bazel that F's .bazelversion names, the row `bazel` of F's .github/ci-tools.yaml.
version=$(tr -d '[:space:]' <"$wt/.bazelversion")
row() { awk -v key="$1:" '/^  - name: / {on = ($3 == "bazel")} on && $1 == key {print $2; exit}' "$wt/.github/ci-tools.yaml"; }
[[ $(row version) == "$version" ]] || setup_failed "the bazel row is $(row version), .bazelversion $version"
curl -fsSL --retry 5 --retry-all-errors -o /work/tmp/bin/bazel "$(row primary)" || setup_failed "cannot download Bazel"
echo "$(row digest)  /work/tmp/bin/bazel" | sha256sum -c --quiet || setup_failed "Bazel's digest differs"
chmod 0755 /work/tmp/bin/bazel
bazel_wt() { (cd "$wt" && /work/tmp/bin/bazel --output_user_root=/work/tmp/bazel --host_jvm_args=-Xmx2g "$@"); }
run_flags=(--jobs=4 --spawn_strategy=processwrapper-sandbox,local --noshow_progress)

install=(bun install --frozen-lockfile)
[[ ! -x /work/bin/rt-npm-cache ]] || install=(/work/bin/rt-npm-cache "${install[@]}")
(cd "$wt" && "${install[@]}") >"$out/bun-install.log" 2>&1
code=$?
say "bun install --frozen-lockfile at the root: EXIT=$code"
tail -4 "$out/bun-install.log"
((code == 0)) || setup_failed "bun install"
[[ -x $wt/node_modules/.bin/biome ]] || setup_failed "no node_modules/.bin/biome after bun install"

declare -A got
git_wt diff --quiet "$M" "$F" -- tools/uncomment
got[positive.tool]=$?
say "tools/uncomment at F against M: diff exit=${got[positive.tool]} trees F=$(git_wt rev-parse "$F:tools/uncomment") M=$(git_wt rev-parse "$M:tools/uncomment")"
git_wt diff --quiet "$M" "$F" -- .dispatch/architecture
say ".dispatch/architecture at F against M: diff exit=$?"

bazel_wt build "${run_flags[@]}" //tools/uncomment >"$out/build.log" 2>&1
code=$?
say "bazel build //tools/uncomment: EXIT=$code"
tail -8 "$out/build.log"
((code == 0)) || setup_failed "the build of tools/uncomment"

# clean REF: the clone is at REF with no tracked change.
clean() {
  git_wt checkout -q -f --detach "$1" || setup_failed "cannot check out $1"
  [[ $(git_wt rev-parse HEAD) == "$1" && -z $(git_wt status --porcelain --untracked-files=no) ]] || setup_failed "the clone is not clean at $1"
}
# uncomment NAME REF FILE...: bazel run //tools/uncomment over the files, then what it rewrote.
uncomment() {
  local name=$1 ref=$2 code
  shift 2
  bazel_wt run "${run_flags[@]}" //tools/uncomment -- "$@" >"$out/$name.stdout" 2>"$out/$name.stderr"
  code=$?
  got[$name.uncomment]=$code
  say "$name: bazel run //tools/uncomment -- <$# files>: EXIT=$code, files it rewrote: $(wc -l <"$out/$name.stdout")"
  cat "$out/$name.stdout"
  if ((code != 0)); then
    tail -20 "$out/$name.stderr"
    setup_failed "$name: bazel run //tools/uncomment exited $code"
  fi
}
round() {
  local name=$1 ref=$2 files code
  say "==== $name at $ref (subject: $(git_wt log -1 --format=%s "$ref"))"
  clean "$ref"
  mapfile -t files < <(git_wt diff --name-only "$M" "$ref")
  say "$name: git diff --name-only M $ref: ${#files[@]} files, sha256 $(printf '%s\n' "${files[@]}" | sha256sum | cut -c1-16)"
  printf '%s\n' "${files[@]}" >"$out/$name.files"
  git_wt diff --raw --no-abbrev --no-renames "$M" "$ref" >"$out/$name.blobs"
  (cd "$wt" && sha256sum -- "${files[@]}") >"$out/$name.sha256.before" || setup_failed "cannot hash the files of $ref"
  uncomment "$name" "$ref" "${files[@]}"
  (cd "$wt" && sha256sum -- "${files[@]}") >"$out/$name.sha256.after" || setup_failed "cannot hash the rewritten files"
  git_wt status --porcelain >"$out/$name.status"
  git_wt diff --numstat >"$out/$name.numstat"
  git_wt diff --no-color --full-index >"$out/$name.rewrite.diff"
  cmp <(sort "$out/$name.stdout") <(git_wt diff --name-only | sort)
  got[$name.listed]=$?
  say "$name: the files the tool names against git diff --name-only: cmp exit=${got[$name.listed]}"
  python3 "$here/uncomment_compare.py" "$wt" "$M" "$ref" >"$out/$name.compare" 2>&1
  code=$?
  got[$name.compare]=$code
  cat "$out/$name.compare"
  say "$name: uncomment_compare.py: EXIT=$code"
  say "$name: the rewrite, git diff -U0, begins"
  git_wt diff -U0 --no-color
  say "$name: the rewrite ends"
  clean "$ref"
  python3 "$here/notes_compare.py" "$wt" "$M" "$ref" >"$out/$name.notes" 2>&1
  code=$?
  got[$name.notes]=$code
  cat "$out/$name.notes"
  say "$name: notes_compare.py: EXIT=$code"
}

round positive "$F"
bazel_wt shutdown
clean "$F"
[[ $(git -C "$here" rev-parse HEAD) == "$S" && -z $(git -C "$here" status --porcelain --untracked-files=no) ]] || setup_failed "the checkout of $S changed during the run"
say "at the end: the clone is at $(git_wt rev-parse HEAD) with no tracked change, the scratch checkout at $S, clean"

failed=0
want() { # KEY VALUE WHAT
  if [[ ${got[$1]:-none} == "$2" ]]; then say "OK $1=${got[$1]} ($3)"; else say "WRONG $1=${got[$1]:-none}, want $2 ($3)"; failed=1; fi
}
want positive.tool 0 "tools/uncomment is the merged main's"
want positive.uncomment 0 "bazel run //tools/uncomment"
want positive.listed 0 "the tool names each file it rewrote"
want positive.compare 0 "main holds each removed comment"
want positive.notes 0 "the notes against the merged main"
say "RESULT $([[ $failed == 0 ]] && echo PASS || echo FAIL)"
(cd "$out" && find . -type f ! -name SHA256SUMS -printf '%P\n' | LC_ALL=C sort | xargs sha256sum) >/work/tmp/SHA256SUMS && mv /work/tmp/SHA256SUMS "$out/SHA256SUMS"
exit "$failed"
