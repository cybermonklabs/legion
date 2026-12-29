#!/usr/bin/env bash
# Runs each line of plan.txt beside this script: <name>|<patch or ->|<pass or fail>|<go package>|<test regex>[|extra go test flags], with a tab for each |
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd) root=$(git rev-parse --show-toplevel) bad=0
cd "$root"
git config user.email x@example.com; git config user.name x
while IFS=$'\t' read -r name patch want pkg run extra; do
	[[ -n $name && $name != \#* ]] || continue
	if [[ $patch != - ]] && ! git apply "$here/$patch"; then echo "CONTROL $name: the patch does not apply"; bad=1; continue; fi
	out=$(mktemp)
	# shellcheck disable=SC2086
	(cd packages/envoy && go test -tags testhooks -count=1 -v $extra -run "$run" "$pkg" </dev/null) >"$out" 2>&1; rc=$?
	got=pass; ((rc == 0)) || got=fail
	if grep -q 'build failed\|setup failed' "$out"; then got='build failed'; fi
	ran=$(grep -c '^=== RUN' "$out") skipped=$(grep -c -- '--- SKIP' "$out")
	echo "CONTROL $name: want $want, got $got (ran $ran, skipped $skipped)"
	[[ $got == "$want" && $ran != 0 && $skipped == 0 ]] || bad=1
	grep -E -- '^\s*--- (FAIL|SKIP)|^(ok|FAIL|panic)|excerpts and [0-9]+ bytes' "$out" | head -40
	if [[ $got != pass ]]; then grep -vE '^(=== |\s*--- PASS)' "$out" | cut -c1-400 | head -30; fi
	if [[ $got != "$want" ]]; then tail -60 "$out" | cut -c1-600; fi
	git checkout -q -- packages && git clean -fdq -- packages
done <"$here/plan.txt"
echo "CONTROLS done, bad=$bad"
exit $bad
