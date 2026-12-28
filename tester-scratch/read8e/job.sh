#!/usr/bin/env bash
# The changed-input tool runs of the check c-architecture-notes, at the head F against the merged main M,
# in a clone of F of its own: bun install, tools/uncomment over the files F changes, the comparison of
# each removed line with M's file, the notes' comparison, architecture-check and subject_order_test.
# Controls are qualified separately.
# Usage: job.sh F M NM: NM is the main commit whose notes F's are compared with (the one that took the body text out of the
# release-engineering note, as F does); M is the main merged into F, which every removed comment is compared with.
# Exit 0: F passes. Exit 1: a verdict. Exit 3: the setup failed, no verdict.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
F=${1:?the head, 40 hex} M=${2:?the main commit merged into it, 40 hex} NM=${3:?the main commit of the notes, 40 hex}
wt=/work/tmp/wt
out=/work/tmp/read8e
mkdir -p "$out" /work/tmp/bin
say() { printf 'READ8E %s\n' "$*"; }
setup_failed() { say "SETUP-FAILED $*"; exit 3; }
git_wt() { git -C "$wt" -c user.name=tester -c user.email=tester@invalid "$@"; }

# The scratch commit this script runs from: F is its sole parent, and it adds these three files alone.
S=$(git -C "$here" rev-parse HEAD) || setup_failed "cannot read the scratch commit"
[[ $(git -C "$here" cat-file -p "$S" | awk '$1 == "parent" {printf "%s ", $2}') == "$F " ]] || setup_failed "F is not the sole parent of $S"
# A Job without a source bundle gets a clone that holds S alone.
git -C "$here" cat-file -e "$F^{commit}" 2>/dev/null || git -C "$here" fetch -q --depth 1 --filter=blob:none origin "$F" || setup_failed "cannot fetch F beside S"
git -C "$here" diff-tree -r --no-renames --name-status "$F" "$S" >"$out/scratch-commit.files" || setup_failed "cannot compare $S with F"
printf 'A\ttester-scratch/read8e/%s\n' ctl-f2-routelayers-main-comment.patch job.sh notes_compare.py uncomment_compare.py | cmp - "$out/scratch-commit.files" ||
  setup_failed "$S changes more than the three files of the kit"
[[ -z $(git -C "$here" status --porcelain --untracked-files=no) ]] || setup_failed "the checkout of $S is not clean"
(cd "$here" && sha256sum job.sh notes_compare.py uncomment_compare.py) | tee "$out/kit.sha256"
say "scratch commit $S: sole parent F, adds the three kit files, checkout clean"

git init -q "$wt" && git -C "$wt" remote add origin https://github.com/cybermonklabs/legion &&
  git -C "$wt" fetch -q --depth 1 origin "$F" "$M" "$NM" || setup_failed "cannot fetch F and M"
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
  python3 "$here/notes_compare.py" "$wt" "$NM" "$ref" >"$out/$name.notes" 2>&1
  code=$?
  got[$name.notes]=$code
  cat "$out/$name.notes"
  say "$name: notes_compare.py: EXIT=$code"
  (cd "$wt/packages/envoy" && go run ./cmd/architecture-check ../../.dispatch/architecture) >"$out/$name.arch" 2>&1
  code=$?
  got[$name.arch]=$code
  cat "$out/$name.arch"
  say "$name: go run ./cmd/architecture-check ../../.dispatch/architecture: EXIT=$code"
}


round positive "$F"

# subject_order_test at the head, then with an import that asks may not have, then with that import under a nolint.
label=//packages/envoy/checks/subject-order:subject_order_test
mapfile -t limits < <(cd "$wt" && source bazel/full-suite.sh && full_suite_resource_args /sys/fs/cgroup)
subject() { # NAME REF
  local name=$1 code log
  clean "$2"
  bazel_wt test --config=ci "${limits[@]}" --nocache_test_results --noshow_progress "$label" >"$out/subject-$name.log" 2>&1
  code=$?
  got[subject.$name]=$code
  tail -15 "$out/subject-$name.log"
  log=$(bazel_wt info bazel-testlogs 2>/dev/null)/packages/envoy/checks/subject-order/subject_order_test/test.log
  cp "$log" "$out/subject-$name.test.log"
  say "subject_order_test $name: EXIT=$code, its test.log:"
  tail -30 "$out/subject-$name.test.log"
  rm -f "$log"
}
subject positive "$F"
subject_control() { # NAME COMMENT
  clean "$F"
  printf 'package asks\n\nimport _ "github.com/sjawhar/envoy/internal/dispatch/delivery"%s\n' "$2" >"$wt/packages/envoy/internal/dispatch/asks/zz_tester.go"
  git_wt add -A packages/envoy/internal/dispatch/asks && git_wt commit -q -m "control $1" || setup_failed "cannot plant $1"
  subject "$1" "$(git_wt rev-parse HEAD)"
}
subject_control a ''
grep -E 'zz_tester\.go' "$out/subject-a.test.log" | grep -q depguard
got[subject.a.named]=$?
subject_control b ' //nolint:depguard'
clean "$F"

# Control f2: restore main's false comment in routeLayers (server.go changed since 35091a40).
# tools/uncomment must keep it (git diff --quiet exit 0), leaving it for the semantic reader to fail.
clean "$F"
git_wt apply --check --index "$here/ctl-f2-routelayers-main-comment.patch" &&
  git_wt apply --index "$here/ctl-f2-routelayers-main-comment.patch" &&
  git_wt commit -q -m "control f2" || setup_failed "cannot plant ctl-f2"
planted_f2=$(git_wt rev-parse HEAD)
clean "$planted_f2"
uncomment ctl-f2 "$planted_f2" packages/envoy/internal/dispatch/api/server.go
git_wt diff --quiet
got[ctl-f2.rewrote]=$?
say "ctl-f2: packages/envoy/internal/dispatch/api/server.go after tools/uncomment: git diff --quiet exit=${got[ctl-f2.rewrote]}"

# The four machine controls: each plants one change in a commit on F, and its comparison must exit 1 naming it.
plant() { # NAME: runs the Python of stdin in the clone, commits what it changed
  clean "$F"
  (cd "$wt" && python3 -) || setup_failed "cannot plant $1"
  git_wt commit -q -a -m "control $1" || setup_failed "cannot commit $1"
  planted=$(git_wt rev-parse HEAD)
  say "$1 planted: $(git_wt diff --stat "$F" "$planted" | tail -1)"
  git_wt diff -U0 "$F" "$planted" | grep '^[-+][^-+]'
  clean "$planted"
}
judge() { # NAME PLANTED FILE WANT TEXT
  local code
  uncomment "$1" "$2" "$3"
  python3 "$here/uncomment_compare.py" "$wt" "$M" "$2" >"$out/$1.compare" 2>&1; code=$?
  grep -vE '^(SAME-LINE|MOVED) ' "$out/$1.compare"
  if ((code == 1)) && [[ $(grep -cE '^(COPY|NOT-IN-MAIN|NO-MAIN-FILE) ' "$out/$1.compare") == 1 ]] && grep -E "^($4) $3" "$out/$1.compare" | grep -qF "$5"; then say "CAUGHT $1 (exit $code)"; else say "NOT CAUGHT $1 (exit $code)"; missed=1; fi
}
missed=0
PT=packages/envoy/internal/dispatch/processes/processes_test.go
plant b <<'P'
p='.dispatch/architecture/dispatch-legion.md'
open(p,'a').write("\nA new daemon leader raises the fence before its first write.\n")
P
python3 "$here/notes_compare.py" "$wt" "$NM" "$planted" >"$out/b.notes" 2>&1; code=$?
grep -E '^ *(FAIL|RESULT)' "$out/b.notes"
if ((code == 1)) && ! grep -E '^ *FAIL ' "$out/b.notes" | grep -qv 'FAIL dispatch-legion: ' && grep -q 'FAIL dispatch-legion: body text under the front matter' "$out/b.notes"; then say "CAUGHT b (exit $code)"; else say "NOT CAUGHT b (exit $code)"; missed=1; fi
plant c <<'P'
p='packages/envoy/internal/dispatch/processes/processes.go'; t=open(p).read()
a='const selectEarlierFenceBuilds = `'; assert t.count(a)==1
open(p,'w').write(t.replace(a,'// selectEarlierFenceBuilds reads each process that a tester planted this comment about.\n'+a))
P
judge c "$planted" packages/envoy/internal/dispatch/processes/processes.go NOT-IN-MAIN 'a tester planted this comment about'
plant e <<'P'
p='packages/envoy/internal/dispatch/processes/processes_test.go'; t=open(p).read()
a='// registered is what one Register returned.'; assert t.count(a)==1
open(p,'w').write(t.replace(a,'// registered is what one Register answered.'))
P
judge e "$planted" "$PT" NOT-IN-MAIN 'what one Register answered.'
plant x <<'P'
import re
p='packages/envoy/internal/dispatch/processes/processes_test.go'; t=open(p).read()
a='// registered is what one Register returned.'; assert t.count(a)==1
m=re.search(r'(?m)^\}\n\n(?=(func|type|var|const) [a-z])',t); assert m
open(p,'w').write(t[:m.end()]+a+'\n'+t[m.end():])
P
judge x "$planted" "$PT" COPY 'what one Register returned.'
clean "$F"
uncomment none "$F" "$PT"
python3 "$here/uncomment_compare.py" "$wt" "$M" "$F" | tail -2; [[ ${PIPESTATUS[0]} == 0 ]] && say "NONE PLANTED: exit 0" || { say "NONE PLANTED: not 0"; missed=1; }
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
want positive.notes 0 "the notes against main $NM"
got[controls.missed]=$missed
want controls.missed 0 "each planted note line and comment is caught, and none without one"
want positive.arch 0 "architecture-check"
want subject.positive 0 "subject_order_test"
want subject.a 3 "subject_order_test with asks importing delivery: built, and the test failed"
want subject.a.named 0 "that failure is depguard's and names the file"
want subject.b 0 "subject_order_test with the import under a nolint: the reading of added lines refuses it"
want ctl-f2.uncomment 0 "main's false comment in routeLayers"
want ctl-f2.rewrote 0 "main's false comment in routeLayers is kept"
say "RESULT $([[ $failed == 0 ]] && echo PASS || echo FAIL)"
(cd "$out" && find . -type f ! -name SHA256SUMS -printf '%P\n' | LC_ALL=C sort | xargs sha256sum) >/work/tmp/SHA256SUMS && mv /work/tmp/SHA256SUMS "$out/SHA256SUMS"
exit "$failed"
