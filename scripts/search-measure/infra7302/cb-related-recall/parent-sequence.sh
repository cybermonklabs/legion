#!/usr/bin/env bash
set -uo pipefail
umask 077
export LC_ALL=C PYTHONDONTWRITEBYTECODE=1
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
mode=${1:-} head=${2:-}
[[ $# == 2 && ($mode == checks || $mode == measure || $mode == controls) && $head =~ ^[0-9a-f]{40}$ ]] || {
	printf 'usage: parent-sequence.sh checks|measure|controls <40-hex head>\n' >&2
	exit 64
}
: "${RECALL_PARENT_OUT:?RECALL_PARENT_OUT must name a new private directory on the issue volume}"
export RECALL_REPO=${RECALL_REPO:-/legion/repos/github.com/cybermonklabs/legion}
export RECALL_BUILD_LOCK=/legion/scratch/tmp/pod.lock
mkdir -p -m 700 "$RECALL_PARENT_OUT" || exit 2
out=$(cd "$RECALL_PARENT_OUT" && pwd)
if [[ $mode == checks ]]; then
	[[ ! -e $out/head.sha ]] || { printf '%s already holds a sequence\n' "$out" >&2; exit 2; }
	printf '%s\n' "$head" >"$out/head.sha"
fi
[[ $(cat "$out/head.sha" 2>/dev/null) == "$head" ]] || { printf '%s holds no builds of this head: run checks first\n' "$out" >&2; exit 2; }
record() {
	local name=$1 rc
	shift
	[[ ! -e $out/$name.command ]] || { printf 'step %s already has a record\n' "$name" >&2; return 2; }
	{ printf '%q ' "$@"; printf '\n'; } >"$out/$name.command"
	printf 'start=%s\n' "$(date -u +%FT%TZ)" >"$out/$name.times"
	"$@" >"$out/$name.log" 2>&1
	rc=$?
	printf '%d\n' "$rc" >"$out/$name.exit"
	printf 'end=%s\n' "$(date -u +%FT%TZ)" >>"$out/$name.times"
	printf '%s exit %d; %s/%s.log\n' "$name" "$rc" "$out" "$name"
	return "$rc"
}

if [[ $mode == checks ]]; then
	record parser python3 "$here/summary_test.py" || exit 2
	for script in recall.sh store-export.sh parent-sequence.sh; do
		record "syntax-$script" bash -n "$here/$script" || exit 2
	done
	for variant in head recency omit-target-markdown; do
		control=()
		[[ $variant == head ]] || control=(--control "$variant")
		record "vet-$variant" env RECALL_OUT="$out/vet-$variant" bash "$here/recall.sh" vet "${control[@]}" "$head" || exit 2
		record "build-$variant" env RECALL_OUT="$out/build-$variant" bash "$here/recall.sh" build "${control[@]}" "$head" || exit 2
	done
	exit 0
fi

: "${DISPATCH_TEST_DATABASE_URL:?Name the owned PostgreSQL 18 server at 127.0.0.1:5499}"
: "${DISPATCH_RECALL_CORPUS:?Name the retained export restored by the parent}"
: "${DISPATCH_RECALL_TEMPLATE:?Name the kept load on that server}"
export DISPATCH_RECALL_MAIN_RATIO=133/138
unset DISPATCH_RECALL_MAIN_COUNT DISPATCH_RECALL_LOAD_OPEN DISPATCH_TEST_DATABASE_URL_FROM
for variant in head recency omit-target-markdown; do
	[[ -f $out/build-$variant/build-key.txt ]] || { printf 'build-%s has not completed\n' "$variant" >&2; exit 2; }
done
if [[ $mode == measure ]]; then
	record load env RECALL_OUT="$out/load" RECALL_BUILD_OUT="$out/build-head" bash "$here/recall.sh" load "$head" || exit 2
	record census bash "$here/recall.sh" census "$DISPATCH_RECALL_TEMPLATE" || exit 2
	record head env RECALL_OUT="$out/head" RECALL_BUILD_OUT="$out/build-head" bash "$here/recall.sh" run "$head"
	head_exit=$?
	((head_exit == 0 || head_exit == 1)) || exit 2
	[[ -f $out/head/main-count.txt ]] || { printf 'head produced no M; controls cannot be judged\n' >&2; exit 1; }
	printf 'Baseline M: %s/head/main-count.txt. Post M, census and harness diff before controls; a changed M requires the INFRA-7165 architect to read it before use.\n' "$out"
	printf 'Controls have not run. The parent may invoke controls only after authorizing use of this M.\n'
	exit "$head_exit"
fi
[[ -f $out/head/main-count.txt ]] || { printf 'head produced no M; controls cannot be judged\n' >&2; exit 1; }
export DISPATCH_RECALL_MAIN_COUNT
DISPATCH_RECALL_MAIN_COUNT=$(cat "$out/head/main-count.txt")
[[ $DISPATCH_RECALL_MAIN_COUNT =~ ^[0-9]+$ ]] || exit 2
printf 'measured M=%s on template %s\n' "$DISPATCH_RECALL_MAIN_COUNT" "$DISPATCH_RECALL_TEMPLATE"
for variant in recency omit-target-markdown; do
	record "$variant" env RECALL_OUT="$out/$variant" RECALL_BUILD_OUT="$out/build-$variant" \
		bash "$here/recall.sh" run --control "$variant" "$head"
	rc=$?
	((rc == 0 || rc == 1)) || exit 2
done
python3 - "$out" <<'PY'
import json
from pathlib import Path
import sys
out = Path(sys.argv[1])
results = {name: json.loads((out / name / "summary.json").read_text()) for name in ("head", "recency", "omit-target-markdown")}
for name, result in results.items():
    print(name, "counts", result["counts"], "verdict", result["verdict"], "control", result["control_outcome"])
print("No check pass is recorded: the census, fresh-load M and both controls require the architect's reading.")
ok = results["head"]["verdict"] == "PASS" and all(results[name]["control_outcome"] == "caught" for name in ("recency", "omit-target-markdown"))
sys.exit(0 if ok else 1)
PY
