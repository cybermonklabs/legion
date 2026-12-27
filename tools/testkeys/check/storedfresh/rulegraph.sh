#!/usr/bin/env bash
# The rule graph of each commit of the window: what every public test target of packages/envoy
# declares it runs.
#
#   tools/testkeys/check/storedfresh/rulegraph.sh <commit>...
#
# filters.py reads the `<label>_inner` go_test_binary rules, and the Go macros keep the args off
# the inner for a sharded target and for shared_inner (bazel/go/defs.bzl, keep_inner_args), so 38
# labels of each commit of this window declare their filter where that answer cannot see it. The
# same answer holds no `<name>_shard_2…<name>_shard_N` and no shared part, since a part has no
# inner of its own. All three are in the rule graph of the public rules, which is the instrument
# tools/inventory already uses (bazel/bazel_patterns.py, RuleGraph: `bazel query //...
# --output=streamed_jsonproto`, each select() flattened, each rule's inputs and outputs, and the
# attributes that file names). This runs that query at each commit and keeps the answer.
#
# It is read by labels.py, which writes the label and filter lists the judge takes its expected
# tests from.
#
# A --script pod holds no Bazel, so this installs bazelisk and the Bazel that .bazelversion names
# from the commit's own .github/ci-tools.yaml, each held to that file's sha256, as
# .github/actions/setup-bazel does on a runner. One checkout serves every commit, so Bazel keeps
# one output base and loads each commit against the packages of the one before it.
#
# Environment: SF_RULES_OUT (default $TMPDIR/storedfresh-rules: in a build Job /work is root's and
# the command runs as uid 1000, so the run writes under TMPDIR, which the pod sets to /work/tmp),
# SF_RULES_PATTERN (default //packages/envoy/...), SF_QUERY_TIMEOUT (default 2400 seconds).
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../.." && pwd)
(($#)) || { echo "usage: rulegraph.sh <commit>..." >&2; exit 64; }

W=${SF_RULES_OUT:-${TMPDIR:-/tmp}/storedfresh-rules}
PATTERN=${SF_RULES_PATTERN:-//packages/envoy/...}
QUERY_TIMEOUT=${SF_QUERY_TIMEOUT:-2400}
mkdir -p "$W"/{bin,out,logs,cache} ||
	{ echo "FATAL: cannot make $W; give SF_RULES_OUT a directory this user can write" >&2; exit 70; }
exec > >(tee -a "$W/logs/rulegraph.log") 2>&1
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }

# publish: each commit's answer and each stage reach the run's store as they are made, so a caller
# reads how far a Job that holds its output has come (--store-key, as controls.sh does).
publish() { # NAME FILE
	[ -n "${RT_STORE:-}" ] && [ -x "${RT_STORE:-}" ] || return 0
	"$RT_STORE" put "$2" "$1" >/dev/null 2>&1 || say "could not store $1; the log still holds its summary"
}
stage() { # NAME TEXT
	say "STAGE $1: $2"
	printf '%s\t%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1" "$2" >"$W/logs/stage-$1.txt"
	publish "stage-$1.txt" "$W/logs/stage-$1.txt"
}

say "commits $*, pattern $PATTERN, out $W"
stage 00-start "the checkout and the tools"

git -C "$root" fetch --no-tags --no-write-fetch-head -q origin "$@" >"$W/logs/fetch.out" 2>&1 ||
	say "WARNING: the fetch of the commits failed; git will fetch each object on demand"
if [ ! -e "$W/tree/.git" ]; then
	git -C "$root" worktree add -f --detach -q "$W/tree" "$1" ||
		{ say "FATAL: cannot make the worktree"; exit 70; }
fi

# row: one field of one row of .github/ci-tools.yaml. The file is a list of rows, each a `- name:`
# and its fields; this reads the first row of the name and prints the field, or nothing.
row() { # NAME FIELD
	python3 - "$W/tree/.github/ci-tools.yaml" "$1" "$2" <<-'PY'
		import re, sys
		path, want, field = sys.argv[1:4]
		name = None
		for line in open(path):
		    if re.match(r"\s*-\s+name:\s*", line):
		        name = line.split("name:", 1)[1].strip()
		        continue
		    if name != want:
		        continue
		    match = re.match(r"\s+%s:\s*(.*)$" % re.escape(field), line)
		    if match:
		        print(match.group(1).strip().strip('"').strip("'"))
		        break
	PY
}

# fetch_to: the file at URL, held to its sha256, or nonzero. A file already there with that digest
# is kept, so a second commit with the same pins downloads nothing.
fetch_to() { # URL SHA PATH
	local url=$1 sha=$2 path=$3
	if [ -f "$path" ] && [ "$(sha256sum "$path" | cut -d' ' -f1)" = "$sha" ]; then return 0; fi
	timeout -k 10 300 curl -fsSL --retry 3 -o "$path.part" "$url" || { say "FATAL: cannot download $url"; return 1; }
	local got
	got=$(sha256sum "$path.part" | cut -d' ' -f1)
	[ "$got" = "$sha" ] || { say "FATAL: $url is sha256 $got, and the row says $sha"; rm -f "$path.part"; return 1; }
	mv "$path.part" "$path" && chmod 0755 "$path"
}

# install_bazel: bazelisk as $W/bin/bazel and the Bazel that .bazelversion names in bazelisk's own
# cache, laid out as bazelisk reads it, so bazelisk downloads nothing. Each file is held to the
# sha256 of its row at this commit, and the bazel row must be .bazelversion's version, or bazelisk
# would pass its binary over.
install_bazel() {
	local bzurl bzsha baurl basha version pinned cache
	bzurl=$(row bazelisk primary) bzsha=$(row bazelisk digest)
	baurl=$(row bazel primary) basha=$(row bazel digest) version=$(row bazel version)
	pinned=$(tr -d '[:space:]' <"$W/tree/.bazelversion")
	[[ $bzurl =~ ^https:// && $bzsha =~ ^[0-9a-f]{64}$ && $baurl =~ ^https:// && $basha =~ ^[0-9a-f]{64}$ ]] ||
		{ say "FATAL: .github/ci-tools.yaml here has no bazelisk and bazel rows with an https address and a sha256"; return 1; }
	[ "$pinned" = "$version" ] ||
		{ say "FATAL: .bazelversion pins $pinned and the bazel row is $version"; return 1; }
	cache=$W/cache/bazelisk/downloads
	mkdir -p "$cache/sha256/$basha/bin" "$cache/metadata/bazelbuild" || return 1
	fetch_to "$bzurl" "$bzsha" "$W/bin/bazel" || return 1
	fetch_to "$baurl" "$basha" "$cache/sha256/$basha/bin/bazel" || return 1
	printf '%s' "$basha" >"$cache/metadata/bazelbuild/bazel-$version-linux-x86_64" || return 1
	export BAZELISK_HOME=$W/cache/bazelisk BAZELISK_VERIFY_SHA256=$basha
	say "bazelisk $(row bazelisk version) (sha256 ${bzsha:0:12}…) and Bazel $version (sha256 ${basha:0:12}…), the rows of .github/ci-tools.yaml at this commit"
}

failed=0
for commit in "$@"; do
	stage "10-$commit" "the rule graph of this commit"
	git -C "$W/tree" checkout --detach -q "$commit" ||
		{ say "$commit: FATAL: cannot check it out"; failed=$((failed + 1)); continue; }
	got=$(git -C "$W/tree" rev-parse HEAD)
	[ "$got" = "$commit" ] || { say "$commit: the worktree holds $got"; failed=$((failed + 1)); continue; }
	install_bazel || { failed=$((failed + 1)); continue; }
	out=$W/out/$commit.rules.jsonl
	start=$(date -u +%s)
	# The query, its flags and its attributes are the commit's own (bazel/bazel_patterns.py,
	# RuleGraph), so this answer is the one that file's readers take.
	(cd "$W/tree" && BAZEL=$W/bin/bazel timeout -k 30 "$QUERY_TIMEOUT" python3 - "$PATTERN" "$out" <<-'PY'
		import sys
		sys.path.insert(0, "bazel")
		from bazel_patterns import RuleGraph, query_lines
		pattern, out = sys.argv[1:3]
		with open(out, "w") as answer:
		    for line in query_lines(pattern, "streamed_jsonproto", RuleGraph.FLAGS):
		        answer.write(line + "\n")
	PY
	) >"$W/logs/$commit.query.out" 2>&1
	status=$?
	echo "$status" >"$W/out/$commit.status"
	if [ "$status" != 0 ] || [ ! -s "$out" ]; then
		say "$commit: the query failed (exit $status; 124 is the ${QUERY_TIMEOUT}s bound); its last lines:"
		tail -n 15 "$W/logs/$commit.query.out"
		publish "$commit.query.out" "$W/logs/$commit.query.out"
		failed=$((failed + 1))
		continue
	fi
	gzip -nf9 -c "$out" >"$out.gz" || { say "$commit: cannot compress the answer"; failed=$((failed + 1)); continue; }
	say "$commit: $(wc -l <"$out") rule(s) in $(($(date -u +%s) - start))s, $(du -h "$out.gz" | cut -f1) packed"
	publish "$commit.rules.jsonl.gz" "$out.gz"
done

say "rulegraph: $# commit(s), $failed without an answer"
printf '%s commit(s), %s without an answer\n' "$#" "$failed" >"$W/logs/result.txt"
publish result.txt "$W/logs/result.txt"
exit $((failed > 0))
