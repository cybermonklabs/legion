#!/usr/bin/env bash
# INFRA-8446 control series. RUNS selects the repetitions per arm (1 for a pilot,
# 3 for a recording series); ARMS is an extended regexp over "<id> <arm>".
# RT_ROOT names the control commit's checkout, RT_CONTROLS its control inputs,
# RT_TREES the directory of commit-named worktrees, and RT_ARTIFACTS the output root.
# RT_FETCH=0 uses prepared worktrees without network operations.
#
# manifest.tsv holds one control arm a line: id, arm, tree (the commit it runs on), ref (what to
# fetch for that commit: a tag, or the commit for one the final head reaches), package, test,
# timeout, guard (guard | no-guard), env (- or NAME=VALUE words), goflags (FORCED_RUN_GOFLAGS),
# want (the forced-run.sh exit the arm expects), the recorded text and the Bazel label of the test.
# inputs.tsv holds one overlay file a line: id, arm, its path in the tree, the tree file's sha256
# (absent for a file the overlay adds), its copy here and the copy's sha256. Each run's log prints
# the target's settings, FORCED_RUN_GOFLAGS, the process GOFLAGS and `go env GOFLAGS`: cmdtest builds
# a child listener with this process's environment, so GOFLAGS stays unset and only
# FORCED_RUN_GOFLAGS carries -race.
#
# Each command's log is stored as the command ends, so a Job cut off keeps every result it reached.
# summary.tsv holds a line per run: its exit, its seconds, the test's own time and its race reports.
set -u
src=${RT_ROOT:-$PWD}
here=${RT_CONTROLS:-$src/tester8446-controls}
head=$(<"$here/final-head.txt")
art=${RT_ARTIFACTS:?set RT_ARTIFACTS to the output directory}
trees=${RT_TREES:?set RT_TREES to the worktree directory}
fetch=${RT_FETCH:-1}
runs=${RUNS:-3}
export CGO_ENABLED=1
unset GOFLAGS ENVOY_TEST_BINARIES ENVOY_TEST_GO_OVERLAY
summary=$art/summary.tsv
misses=0
mkdir -p "$art/logs/controls" "$art/overlays" "$trees"

store() {
	if ! "$RT_STORE" put "$1" "go/${1#"$art"/}"; then
		echo "tester8446: the store of $1 failed" >&2
		misses=$((misses + 1))
	fi
}
record() { # <what> <exit> <seconds> <detail>
	printf '%s\texit=%s\tseconds=%s\t%s\n' "$@" | tee -a "$summary"
	store "$summary"
}
tree_dir() { printf '%s/%s' "$trees" "${1:0:12}"; }

# fetch_tree <commit> <ref>: a worktree of <commit>, fetched as <ref> from origin.
fetch_tree() {
	local dir got n
	dir=$(tree_dir "$1")
	if [ "$fetch" = 0 ]; then
		[ -d "$dir" ] && [ "$(git -C "$dir" rev-parse HEAD)" = "$1" ]
		return
	fi
	for n in 1 2 3; do
		git -C "$src" fetch -q --depth 1 origin "$2" && break
		[ "$n" = 3 ] && return 1
		sleep 15
	done
	got=$(git -C "$src" rev-parse 'FETCH_HEAD^{commit}') || return 1
	[ "$got" = "$1" ] || { echo "tester8446: $2 is $got, not $1"; return 1; }
	[ -d "$dir" ] || git -C "$src" worktree add -q --detach "$dir" "$1" || return 1
	[ "$(git -C "$dir" rev-parse HEAD)" = "$1" ]
}

# overlay <id> <arm> <tree dir>: checks each input of the arm against the tree and its copy here,
# and writes the arm's overlay JSON; prints its path. Exit 1 when an input does not match.
overlay() {
	local json=$art/overlays/$1/$2/$1.json bad=0 sep='' i a path want copy copysum got
	mkdir -p "${json%/*}"
	{
		printf '{\n  "Replace": {'
		while IFS=$'\t' read -r i a path want copy copysum; do
			[ "$i" = "$1" ] && [ "$a" = "$2" ] || continue
			if [ "$want" = absent ]; then
				[ ! -e "$3/$path" ] || { echo "tester8446: $1 $2: the tree holds $path, which the overlay adds" >&2; bad=1; }
			else
				got=$(sha256sum <"$3/$path" | cut -d' ' -f1)
				[ "$got" = "$want" ] || { echo "tester8446: $1 $2: $path has sha256 $got, want $want" >&2; bad=1; }
			fi
			got=$(sha256sum <"$here/$copy" | cut -d' ' -f1)
			[ "$got" = "$copysum" ] || { echo "tester8446: $1 $2: $copy has sha256 $got, want $copysum" >&2; bad=1; }
			printf '%s\n    "%s": "%s"' "$sep" "$3/$path" "$here/$copy"
			sep=','
		done < <(tail -n +2 "$here/inputs.tsv")
		printf '\n  }\n}\n'
	} >"$json"
	echo "$json"
	return "$bad"
}

# control <manifest fields>: the arm's runs.
control() {
	local id=$1 arm=$2 tree=$3 pkg=$5 test=$6 timeout=$7 guard=$8 env=$9 goflags=${10} want=${11} text=${12} label=${13}
	local dir json flags envs n log start code line
	dir=$(tree_dir "$tree")
	if ! json=$(overlay "$id" "$arm" "$dir" 2>>"$art/logs/controls/inputs.txt"); then
		store "$art/logs/controls/inputs.txt"
		record "control $id $arm" input 0 "an overlay input does not match its tree (logs/controls/inputs.txt); the arm did not run"
		misses=$((misses + runs))
		return
	fi
	store "$art/logs/controls/inputs.txt"
	store "$json"
	flags=(--timeout "$timeout")
	[ "$guard" = no-guard ] && flags=(--no-guard "${flags[@]}")
	envs=()
	[ "$env" = - ] || read -r -a envs <<<"$env"
	# An env value @overlay names the arm's own overlay, for a plant that must reach a child listener.
	envs=("${envs[@]//@overlay/$json}")
	for n in $(seq 1 "$runs"); do
		log=$art/logs/controls/$id.$arm.$n.log
		start=$SECONDS
		{
			printf 'start %s, pod %s, tree %s\n' "$(date -u +%FT%TZ)" "$(hostname)" "$(git -C "$dir" rev-parse HEAD)"
			printf 'target %s: race = "on", gotags none, env_inherit none%s\n' "$label" "$( [ "${label##*:}" = bus_test ] || printf ', env ENVOY_TEST_BINARIES (Bazel'"'"'s declared child binaries, race = "off"; unset here, so cmdtest builds each child with this process'"'"'s GOFLAGS)')"
			printf 'ci test_env lines the test reads: none (GITHUB_ACTIONS is read only by testnats.RequireSocketQueues, which this test does not call)\n'
			printf 'FORCED_RUN_GOFLAGS=%s\n' "$goflags"
			printf 'arm env words: %s\n' "${envs[*]:--}"
			# What the go test call receives: the process environment with the arm's env words.
			(cd "$dir/packages/envoy" && env "${envs[@]}" bash -c '
				printf "GOFLAGS=%s\n" "${GOFLAGS-<unset>}"
				printf "go env GOFLAGS=%s\n" "$(go env GOFLAGS)"
				printf "ENVOY_TEST_BINARIES=%s\n" "${ENVOY_TEST_BINARIES-<unset>}"
				printf "ENVOY_TEST_GO_OVERLAY=%s\n" "${ENVOY_TEST_GO_OVERLAY-<unset>}"
				printf "CGO_ENABLED=%s; go env CGO_ENABLED=%s\n" "${CGO_ENABLED-<unset>}" "$(go env CGO_ENABLED)"')
			printf 'FORCED_CMD, from %s (%s): ' "$dir" "$tree"
			printf '%q ' env "${envs[@]}" FORCED_RUN_GOFLAGS="$goflags" bash "$here/forced-run.sh" "${flags[@]}" packages/envoy "$pkg" "$test" "$text" "$json"
			printf '\n'
			(cd "$dir" && env "${envs[@]}" FORCED_RUN_GOFLAGS="$goflags" bash "$here/forced-run.sh" "${flags[@]}" packages/envoy "$pkg" "$test" "$text" "$json")
			code=$?
			printf 'end %s\n' "$(date -u +%FT%TZ)"
		} >"$log" 2>&1
		line=$(grep '^forced-run: exit ' "$log" | tail -n 1)
		[ "$code" = "$want" ] || misses=$((misses + 1))
		store "$log"
		own=$(grep -E -- "^--- (PASS|FAIL): $test \([0-9.]+s\)" "$log" | tail -n 1 | sed -n 's/.*(\([0-9.]*s\))$/\1/p')
		races=$(grep -c '^WARNING: DATA RACE$' "$log")
		record "control $id $arm run $n" "$code" "$((SECONDS - start))" "want=$want; test=${own:-none}; timeout=$timeout; races=$races; $line"
	done
}

parent=$(git -C "$src" cat-file -p HEAD | sed -n 's/^parent //p')
if [ "$fetch" = 0 ] || git -C "$src" fetch -q --depth 1 origin "$head"; then
	outside=$(git -C "$src" diff --name-only "$head" HEAD | grep -v '^tester8446-controls/')
else
	outside="(the fetch of $head failed)"
fi
{
	echo "head $(git -C "$src" rev-parse HEAD), start $(date -u +%FT%TZ), $(go version)"
	echo "the control commit's parent: $parent"
	echo "its files outside tester8446-controls/: ${outside:-none}"
	echo "forced-run.sh sha256 $(sha256sum <"$here/forced-run.sh" | cut -d' ' -f1)"
	echo "runs per arm: $runs; CGO_ENABLED=$CGO_ENABLED; GOFLAGS ${GOFLAGS-<unset>}; ARMS ${ARMS:-all}"
	echo "DISPATCH_TEST_DATABASE_URL is $([ -n "${DISPATCH_TEST_DATABASE_URL:-}" ] && echo set || echo unset)"
} | tee "$art/head.txt"
store "$art/head.txt"
[ "$parent" = "$head" ] && [ -z "$outside" ] || { echo "tester8446: the control commit is not $head plus tester8446-controls/ alone"; exit 2; }

trees_ok=1
while IFS=$'\t' read -r tree ref; do
	if fetch_tree "$tree" "$ref" >>"$art/logs/trees.txt" 2>&1; then
		echo "tree $tree ($ref): $(tree_dir "$tree")" | tee -a "$art/logs/trees.txt"
	else
		echo "tree $tree ($ref): NOT FETCHED" | tee -a "$art/logs/trees.txt"
		trees_ok=0
	fi
done < <(tail -n +2 "$here/manifest.tsv" | cut -f 3,4 | sort -u)
store "$art/logs/trees.txt"
[ "$trees_ok" = 1 ] || misses=$((misses + 1))

while IFS=$'\t' read -r -a row; do
	[ -n "${ARMS:-}" ] && ! grep -qxE -- "$ARMS" <<<"${row[0]} ${row[1]}" && continue
	control "${row[@]}"
done < <(tail -n +2 "$here/manifest.tsv")

record "end $(date -u +%FT%TZ)" "$misses" "$SECONDS" "results other than wanted: $misses"
[ "$misses" = 0 ]
