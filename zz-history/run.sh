#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(git rev-parse --show-toplevel) || exit 70
cd "$root" || exit 70
pmdoc=packages/envoy/internal/dispatch/pmdoc
answers=$pmdoc/testdata/engine-answers.json
work=$(mktemp -d)
base=$work/base
bad=0

step() {
	local name=$1 want=$2 got=$3
	echo "STEP $name: want $want, got $got"
	[[ $got == "$want" ]] || bad=1
}
note() { echo "NOTE $*"; }
top() { sed -n "s/^--- $1: \([^ ]*\).*/\1/p" "$2" | sort; }
problems() { grep -vE '^(=== |\s*--- (PASS|SKIP))' "$1" | cut -c1-500 | head -"${2:-40}"; }
gotest() {
	local dir=$1 out=$2
	shift 2
	(cd "$dir/packages/envoy" && go test -tags testhooks -count=1 -v "$@" ./internal/dispatch/pmdoc/ </dev/null) >"$out" 2>&1
}

git config user.email x@example.com
git config user.name x
for file in comment_trials_test.go update_runs_test.go update.go testdata/engine-answers.json gen/comment-trials.ts; do
	cmp -s "$here/files/$pmdoc/$file" "$pmdoc/$file" || { note "laid over the checkout: $file"; cp "$here/files/$pmdoc/$file" "$pmdoc/$file"; }
done
mkdir -p packages/envoy/scripts
cp -p "$here/files/packages/envoy/scripts/comment-trials.sh" packages/envoy/scripts/comment-trials.sh

git worktree add --quiet --detach "$base" HEAD
cp "$here/extra/update.before.go" "$base/$pmdoc/update.go"
rm -f "$base/$pmdoc/update_runs_test.go"
git -C "$base" add -A -- packages
git -C "$base" commit --quiet --allow-empty -m 'the writer before the change'
step base-tree "another commit" "$([[ $(git -C "$base" rev-parse HEAD) != $(git rev-parse HEAD) ]] && echo another commit || echo the same commit)"

echo "== 1. the fixture"
npm=()
[[ -x /work/bin/rt-npm-cache ]] && npm=(/work/bin/rt-npm-cache)
"${npm[@]}" bun install --frozen-lockfile --ignore-scripts >"$work/install.log" 2>&1
step bun-install 0 $?
((bad == 0)) || sed -n '1,30p' "$work/install.log"
cp "$answers" "$work/answers.given.json"
(cd "$pmdoc" && bash gen/engine-answers.sh --run '^(TestUpdateAppliesMarksToInsertedTextAtRunBoundary|TestUpdateRewritesEmojiThatShareHalfOfAPair|TestUpdatePreservesMarksAcrossAstralEdit)$') >"$work/fixture.log" 2>&1
step fixture 0 $?
tail -5 "$work/fixture.log"
(cd "$work" && diff -u --label a/$answers --label b/$answers answers.given.json "$root/$answers") >"$work/answers.diff"
step fixture-lines "+1 -0" "+$(grep -c '^+  ' "$work/answers.diff") -$(grep -c '^-  ' "$work/answers.diff")"
others=$(git status --short -- $pmdoc/testdata $pmdoc/schema | grep -v " $answers\$" | tr '\n' ' ')
step fixture-other-files none "${others:-none}"
sha256sum "$work/answers.given.json" "$answers"
if (($(wc -l <"$work/answers.diff") <= 60)); then
	echo "-----BEGIN DIFF engine-answers.json-----"
	cat "$work/answers.diff"
	echo "-----END DIFF engine-answers.json-----"
fi
echo "-----BEGIN DIFF engine-answers.json gzip base64-----"
gzip -9nc "$work/answers.diff" | base64 -w 120
echo "-----END DIFF engine-answers.json gzip base64-----"

echo "== 2. the package"
gotest "$root" "$work/head.log" -timeout 60m
rc=$?
gotest "$base" "$work/base.log" -timeout 60m
base_rc=$?
top FAIL "$work/head.log" >"$work/head.failed"
top FAIL "$work/base.log" >"$work/base.failed"
note "head: exit $rc, passed $(top PASS "$work/head.log" | wc -l), failed $(wc -l <"$work/head.failed"), skipped: $(top SKIP "$work/head.log" | tr '\n' ' ')"
note "before the change: exit $base_rc, passed $(top PASS "$work/base.log" | wc -l), failed: $(tr '\n' ' ' <"$work/base.failed")"
step package 0 $rc
new=$(comm -23 "$work/head.failed" "$work/base.failed" | tr '\n' ' ')
step package-fails-only-with-the-change none "${new:-none}"
if [[ -s $work/head.failed ]]; then
	(cd packages/envoy && go test -tags testhooks -count=1 -timeout 60m -run "^($(paste -sd'|' "$work/head.failed"))\$" ./internal/dispatch/pmdoc/ </dev/null) 2>&1 | cut -c1-500 | head -200
elif ((rc != 0)); then
	tail -80 "$work/head.log" | cut -c1-500
fi

echo "== 3. the trials"
counts() {
	awk -v set="$2" '/^set / && /trials: base/ {on = ($2 == set ",")} on && /^  base [0-9]+, head/ {gsub(",", ""); line = line sep $2 "/" $4; sep = " "} END {print line}' "$1"
}
undone() {
	awk -v set="$2" '/^set / && /trials: base/ {on = ($2 == set ",")} on && /^  without what the page undid/ {gsub(",", ""); line = line sep $(NF - 2) "/" $NF; sep = " "} END {print line}' "$1"
}
trials() {
	local name=$1 out=$work/$1
	RT_SECOND_ROOT=$base OUT=$out bash packages/envoy/scripts/comment-trials.sh >"$out.log" 2>&1
	step "trials-$name" 0 $?
	cat "$out.log"
	(cd "$out" && sha256sum ./*.json && wc -c ./*.json)
}
time trials designed
note "each pair is before the change / with it, in the order of the rows: typed word, text, comment, comment of one side, text after an undo, other mark, typed word inside, page and server differ, letter twice"
step counts-first "0/0 0/0 184/149 178/174 6/7 625/636 0/0 0/0 0/0" "$(counts "$work/designed.log" first)"
step counts-first-not-undone "173/138 615/625" "$(undone "$work/designed.log" first)"
for set in edges second; do
	note "counts of $set: $(counts "$work/designed.log" $set); without what the page undid: $(undone "$work/designed.log" $set)"
done
note "wanted for edges: comment 173/167, other mark 833/909; for second: comment 239/203, other mark 788/834; no typed word inside in either"

cp $pmdoc/comment_trials_test.go "$work/comment_trials_test.go"
sed -i -E 's/^(\tcommentTrialStream +)= 7364$/\1= 8591/; s/Seed: seed\}/Seed: seed + 6000}/' $pmdoc/comment_trials_test.go
step other-seeds-edit 2 "$(diff "$work/comment_trials_test.go" $pmdoc/comment_trials_test.go | grep -c '^>')"
time trials other-seeds
for set in first edges second; do
	note "counts of $set with other seeds: $(counts "$work/other-seeds.log" $set); without what the page undid: $(undone "$work/other-seeds.log" $set)"
done
cp "$work/comment_trials_test.go" $pmdoc/comment_trials_test.go
cp "$work/comment_trials_test.go" "$base/$pmdoc/comment_trials_test.go"

echo "== 4. the controls"
edges='TestAWordTypedAtAnEdgeStandsOutsideTheNewText'
runs='TestUpdateWritesEachRunWithItsMarks'
control() {
	local name=$1 patch=$2 want=$3 out=$work/control-$1.log rc broke ran expected_rc=1
	if [[ $patch != - ]] && ! git apply "$here/controls/$patch"; then
		step "control-$name" "breaks $want" "the patch does not apply"
		return
	fi
	gotest "$root" "$out" -run "^($edges|$runs)\$"
	rc=$?
	broke=$(top FAIL "$out" | paste -sd' ')
	if grep -q 'build failed\|setup failed' "$out"; then broke='the build'; fi
	step "control-$name" "breaks $want" "breaks ${broke:-nothing}"
	[[ $want != nothing ]] || expected_rc=0
	step "control-$name-exit" "$expected_rc" "$rc"
	ran=$({ top RUN "$out"; top PASS "$out"; top FAIL "$out"; } | sort -u | paste -sd' ')
	step "control-$name-ran" "$edges $runs" "$ran"
	((rc == 0)) || { grep -- '--- FAIL' "$out"; problems "$out" 40; }
	if [[ $patch != - ]]; then
		git apply -R "$here/controls/$patch"
		step "control-$name-restored" 0 $?
	fi
}
control none - nothing
control unchanged-writer unchanged-writer.patch "$runs"
control delete-first delete-first.patch "$edges $runs"
control no-walk no-walk.patch "$edges"
control first-mark-alone first-mark-alone.patch "$edges"
control next-character-marks next-character-marks.patch "$edges"

git apply "$here/controls/delete-first.patch"
(cd packages/envoy && go test -c -tags testhooks -o "$work/delete-first.test" ./internal/dispatch/pmdoc)
git apply -R "$here/controls/delete-first.patch"
(cd $pmdoc && COMMENT_TRIALS_OUT=$work/delete-first.json COMMENT_TRIALS_COMMIT=delete-first COMMENT_TRIALS_SET=first "$work/delete-first.test" -test.run '^TestCommentTrialWrites$' -test.timeout=60m)
judge() { (cd $pmdoc && bun run gen/comment-trials.ts "$@") >"$work/judge.log" 2>&1; }
judge "$work/designed/first-base.json" "$work/delete-first.json"
rc=$? inside=$(counts "$work/judge.log" first | cut -d' ' -f7)
step control-trials-see-delete-first "exit 1 with typed words inside" "exit $rc with $([[ $inside == 0/[1-9]* ]] && echo typed || echo no typed) words inside"
note "delete first, set first: $(counts "$work/judge.log" first)"

one=$work/designed/first-base.json two=$work/designed/first-head.json
judge "$one" "$one"; step control-one-commit-twice 2 $?; tail -1 "$work/judge.log"
bun -e 'const [from, to] = process.argv.slice(1); const file = await Bun.file(from).json(); file.trials.pop(); await Bun.write(to, JSON.stringify(file))' "$two" "$work/short.json"
judge "$one" "$work/short.json"; step control-one-trial-short 2 $?; tail -1 "$work/judge.log"
bun -e 'const [from, to] = process.argv.slice(1); const file = await Bun.file(from).json(); file.cases[7].client += 1; await Bun.write(to, JSON.stringify(file))' "$two" "$work/client.json"
judge "$one" "$work/client.json"; step control-another-client-id 2 $?; tail -1 "$work/judge.log"
judge "$one" "$two" 6000; step control-unknown-seed 2 $?; tail -1 "$work/judge.log"
judge "$one" "$two" 20 26; step seeds-alone-are-no-result 0 $?; tail -1 "$work/judge.log"
bun -e 'const [from, to] = process.argv.slice(1); const file = await Bun.file(from).json(); file.rewritten[0].paragraphs[3][0].text += "x"; await Bun.write(to, JSON.stringify(file))' "$two" "$work/rewritten.json"
judge "$one" "$work/rewritten.json" 20; step control-rewritten-state-reads-otherwise 1 $?; grep 'after 50 rewrites' "$work/judge.log"

echo "== 5. many rewrites of one place"
cp "$here/extra/zz_many_test.go" $pmdoc/zz_many_test.go
cp "$here/extra/zz_many_test.go" $pmdoc/update_runs_test.go "$base/$pmdoc/"
for side in base root; do
	gotest "${!side}" "$work/many-$side.log" -timeout 30m -run '^TestZZManyRewrites$'
	step "many-rewrites-$side" 0 $?
	grep 'rewrites: state' "$work/many-$side.log" || problems "$work/many-$side.log"
done
rm $pmdoc/zz_many_test.go

echo "== 6. the checks that the pod had no memory for"
(cd packages/contracts && bun scripts/gen-api.ts) >"$work/api.log" 2>&1
step generated-api 0 $?
(cd packages/envoy && bun x --no-install tsgo --noEmit -p internal/dispatch/pmdoc/gen) >"$work/types.log" 2>&1
step types 0 $?
head -20 "$work/types.log"
bun x --no-install biome check --diagnostic-level=warn $pmdoc/gen/comment-trials.ts >"$work/biome.log" 2>&1
step biome 0 $?
head -60 "$work/biome.log"
(cd $pmdoc/gen && bun run gen.ts --check) >"$work/check.log" 2>&1
step gen-check 0 $?
tail -5 "$work/check.log"
unformatted=$(gofmt -l $pmdoc/update.go $pmdoc/update_runs_test.go $pmdoc/comment_trials_test.go)
step gofmt none "${unformatted:-none}"

git worktree remove --force "$base"
echo "RUN done, bad=$bad"
exit $bad
