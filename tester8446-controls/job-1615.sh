#!/usr/bin/env bash
# INFRA-8446 Step 7, row 1615's form-2 control: 3 runs of forced-1615.sh per side, from the repository
# root of the control commit (Q plus tester8446-controls/1615/ alone), with RT_STORE naming the store
# command and RT_ARTIFACTS the output root. Each run's log and keep dir go to the store as they end.
set -u
src=$PWD
row=$src/tester8446-controls/1615
art=${RT_ARTIFACTS:?}
trees=${RT_TREES:?}
mkdir -p "$art/logs" "$trees"
summary=$art/summary.tsv
misses=0
record() { printf '%s\texit=%s\tseconds=%s\t%s\n' "$1" "$2" "$3" "$4" | tee -a "$summary"; }
store() { "$RT_STORE" put "$1" "step7-1615/${1#"$art"/}" || misses=$((misses + 1)); }
{ echo "head $(git -C "$src" rev-parse HEAD), start $(date -u +%FT%TZ), $(go version), bun $(bun --version 2>/dev/null || echo none)"; echo "parent $(git -C "$src" rev-parse HEAD^)"; echo "files outside tester8446-controls/: $(git -C "$src" diff --name-only HEAD^ HEAD | grep -v '^tester8446-controls/' | tr '\n' ' ')"; sha256sum "$row/forced-1615.sh"; } | tee "$art/head.txt"
for arm in base head; do
	commit=$(awk -F'\t' -v a="$arm" '$1 == 1615 && $2 == a {print $3}' "$row/manifest.tsv")
	ref=$commit
	[ "$arm" = head ] && ref=refs/pull/9987/head
	dir=$trees/${commit:0:12}
	if [ ! -d "$dir" ]; then
		git -C "$src" fetch -q --depth 1 origin "$ref" && git -C "$src" worktree add -q --detach "$dir" FETCH_HEAD ||
			{ record "tree $arm" 2 0 "fetch of $ref failed"; misses=$((misses + 1)); continue; }
	fi
	got=$(git -C "$dir" rev-parse HEAD)
	[ "$got" = "$commit" ] || { record "tree $arm" 2 0 "worktree at $got, want $commit"; misses=$((misses + 1)); continue; }
	want=$([ "$arm" = base ] && echo 1 || echo 0)
	for n in 1 2 3; do
		keep=$art/logs/1615.$arm.$n
		log=$keep.log
		start=$SECONDS
		bash "$row/forced-1615.sh" "$arm" "$dir" "$keep" >"$log" 2>&1
		code=$?
		[ "$code" = "$want" ] || misses=$((misses + 1))
		record "control 1615 $arm run $n" "$code" "$((SECONDS - start))" "want=$want; $(tail -1 "$log")"
		store "$log"
		[ -d "$keep" ] && tar -czf "$keep.tar.gz" -C "$(dirname "$keep")" "$(basename "$keep")" && store "$keep.tar.gz"
	done
done
record end "$misses" "$SECONDS" "results other than wanted: $misses"
store "$summary"
[ "$misses" = 0 ]
