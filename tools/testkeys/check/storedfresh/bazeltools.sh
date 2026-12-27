#!/usr/bin/env bash
# Bazel in a --script pod, from the commit's own pins. Sourced by rulegraph.sh and bazelleg.sh.
#
# A --script pod holds no Bazel, so this installs bazelisk and the Bazel that .bazelversion names
# from the commit's own .github/ci-tools.yaml, each held to that file's sha256, as
# .github/actions/setup-bazel does on a runner.
#
# The caller sets BZ_TREE (the checkout to read the pins from) and BZ_HOME (a directory this user
# can write), and uses $BZ_HOME/bin/bazel afterwards.

# row: one field of one row of .github/ci-tools.yaml. The file is a list of rows, each a `- name:`
# and its fields; this reads the first row of the name and prints the field, or nothing.
row() { # NAME FIELD
	python3 - "$BZ_TREE/.github/ci-tools.yaml" "$1" "$2" <<-'PY'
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
	timeout -k 10 300 curl -fsSL --retry 3 -o "$path.part" "$url" || { echo "FATAL: cannot download $url" >&2; return 1; }
	local got
	got=$(sha256sum "$path.part" | cut -d' ' -f1)
	[ "$got" = "$sha" ] || { echo "FATAL: $url is sha256 $got, and the row says $sha" >&2; rm -f "$path.part"; return 1; }
	mv "$path.part" "$path" && chmod 0755 "$path"
}

# install_bazel: bazelisk as $BZ_HOME/bin/bazel and the Bazel that .bazelversion names in
# bazelisk's own cache, laid out as bazelisk reads it, so bazelisk downloads nothing. Each file is
# held to the sha256 of its row at this commit, and the bazel row must be .bazelversion's version,
# or bazelisk would pass its binary over.
install_bazel() {
	local bzurl bzsha baurl basha version pinned cache
	bzurl=$(row bazelisk primary) bzsha=$(row bazelisk digest)
	baurl=$(row bazel primary) basha=$(row bazel digest) version=$(row bazel version)
	pinned=$(tr -d '[:space:]' <"$BZ_TREE/.bazelversion")
	[[ $bzurl =~ ^https:// && $bzsha =~ ^[0-9a-f]{64}$ && $baurl =~ ^https:// && $basha =~ ^[0-9a-f]{64}$ ]] ||
		{ echo "FATAL: .github/ci-tools.yaml here has no bazelisk and bazel rows with an https address and a sha256" >&2; return 1; }
	[ "$pinned" = "$version" ] ||
		{ echo "FATAL: .bazelversion pins $pinned and the bazel row is $version" >&2; return 1; }
	cache=$BZ_HOME/cache/bazelisk/downloads
	mkdir -p "$BZ_HOME/bin" "$cache/sha256/$basha/bin" "$cache/metadata/bazelbuild" || return 1
	fetch_to "$bzurl" "$bzsha" "$BZ_HOME/bin/bazel" || return 1
	fetch_to "$baurl" "$basha" "$cache/sha256/$basha/bin/bazel" || return 1
	printf '%s' "$basha" >"$cache/metadata/bazelbuild/bazel-$version-linux-x86_64" || return 1
	export BAZELISK_HOME=$BZ_HOME/cache/bazelisk BAZELISK_VERIFY_SHA256=$basha
	echo "bazelisk $(row bazelisk version) (sha256 ${bzsha:0:12}…) and Bazel $version (sha256 ${basha:0:12}…), the rows of .github/ci-tools.yaml at this commit"
}
