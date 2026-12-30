platform=$MB_NATIVE_PLATFORM
if [[ $MB_ARCH == arm64 ]]; then
	platform=$MB_ARM_PLATFORM
fi
bazel_args+=("--platforms=$platform")

awk -v part="$MB_PART" '$1 == part { print $2 }' "$out/split" >"$out/share"
jq -n --arg commit "$MB_COMMIT" --arg base "$MB_BASE" --arg options "$MB_BAZEL_OPTIONS" --arg sha "$(cat "$out/targets.sha256")" \
	--slurpfile files "$out/base-files.json" --rawfile share "$out/share" --argjson part "$MB_PART" --arg arch "$MB_ARCH" '
	{commit: $commit, base: $base, bazel_options: ($options | split(" ") | map(select(. != ""))), base_files: $files[0],
	 targets_sha256: $sha, part: $part, arch: $arch, share: ($share | split("\n") | map(select(. != "")))}' >"$out/part.json"
mkdir -p "$out/testlogs"
printf '{}\n' >"$out/target-tags.json"
testlogs=""
if [[ -s $out/share ]]; then
	awk 'NR == FNR { share[$0] = 1; next } $1 ~ /_test$/ && share[$NF] { print $NF }' \
		"$out/share" "$out/label-kinds" >"$out/tests"
	if [[ -s $out/tests ]]; then
		{ printf 'set('; awk '{ printf "\"%s\" ", $0 }' "$out/tests"; printf ')\n'; } >"$out/test-tags.query"
		bazel query --query_file="$out/test-tags.query" --output=streamed_jsonproto |
			jq -s '[.[] | select(.type == "RULE") | .rule |
				{key: (.name | sub("^@@"; "")), value: ([.attribute[]? | select(.name == "tags") | .stringListValue[]?])}] | from_entries' \
			>"$out/target-tags.json"
		testlogs=$(bazel info "${bazel_args[@]}" bazel-testlogs) || testlogs=""
	fi
fi
: >"$out/bep.json"
exit_code=4
if [[ -s $out/share ]]; then
	exit_code=0
	mapfile -t share <"$out/share"
	output_base=''
	if [[ -n ${MB_WRITER_URL:-} ]]; then
		if [[ -z $testlogs ]]; then
			testlogs=$(bazel info "${bazel_args[@]}" bazel-testlogs) || testlogs=''
		fi
		output_base=$(bazel info "${bazel_args[@]}" output_base) || output_base=''
	fi
	read -r machine_before cgroup_before <<<"$(mb_oom_counts)"
	mb_check_checkout
	bazel test "${bazel_args[@]}" "${base_metadata[@]}" "--remote_download_regex=.*testlogs/.*/(test[.](xml|log)|test_attempts/attempt_[0-9]+[.](xml|log))$" "--build_event_json_file=$out/bep.json" "--build_metadata=COMMIT_SHA=$MB_COMMIT" -- "${share[@]}" || exit_code=$?
	oom_after=$(mb_oom_counts)
fi
printf '%s\n' "$exit_code" >"$out/group.exit"
if [[ -n $testlogs ]]; then
	python3 - "$out" "$testlogs" "$MB_MAX_OBJECT_BYTES" "$MB_MAX_RUN_BYTES" <<'PY'
import hashlib
import json
import re
import stat
import sys
from collections import defaultdict
from pathlib import Path
from urllib.parse import unquote, urlsplit
from xml.etree import ElementTree

out = Path(sys.argv[1])
testlogs = Path(sys.argv[2]).resolve()
object_limit, run_limit = map(int, sys.argv[3:])
tags = json.loads((out / "target-tags.json").read_text())
attempts = defaultdict(list)
with (out / "bep.json").open() as events:
    for line in events:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        result = event.get("testResult")
        key = event.get("id", {}).get("testResult", {})
        label = key.get("label", "").removeprefix("@@")
        if result is None or label not in tags:
            continue
        run, shard = (key.get(field) or 1 for field in ("run", "shard"))
        outputs = [f.get("uri", "") for f in result.get("testActionOutput", []) if f.get("name") == "test.xml"]
        attempts[label, run, shard].append(outputs)

position = re.compile(r"(?:(?:shard_([1-9][0-9]*)_of_[1-9][0-9]*)(?:_|$))?(?:run_([1-9][0-9]*)_of_[1-9][0-9]*)?")
attempt_file = re.compile(r"attempt_[0-9]+[.]xml")
blob = re.compile(r".*/blobs/([0-9a-f]{64})/([0-9]+)")

def read_candidate(root, source, run, shard):
    try:
        relative = source.resolve().relative_to(root)
        if relative.name == "test.xml":
            folder = relative.parent
        elif relative.parent.name == "test_attempts" and attempt_file.fullmatch(relative.name):
            folder = relative.parent.parent
        else:
            return None
        match = position.fullmatch("" if folder == Path(".") else str(folder))
        if match is None or str(folder).endswith("_") or (int(match[2] or 1), int(match[1] or 1)) != (run, shard):
            return None
        st = source.stat()
        if not stat.S_ISREG(st.st_mode) or not 0 < st.st_size <= object_limit:
            return None
        with source.open("rb") as stream:
            data = stream.read(object_limit + 1)
        if len(data) <= object_limit:
            return folder, data
    except (OSError, RuntimeError, ValueError):
        return None
    return None

def read_output(uri, root, run, shard):
    parsed = urlsplit(uri)
    if parsed.scheme == "file" and not parsed.netloc:
        return read_candidate(root, Path(unquote(parsed.path)), run, shard)
    match = blob.fullmatch(parsed.path) if parsed.scheme == "bytestream" else None
    if match is None or int(match[2]) > object_limit:
        return None
    # Bazel materializes cached XML through its gRPC cache download regex.
    candidates = (root / "test.xml", *root.glob("*/test.xml"),
                  *root.glob("test_attempts/attempt_*.xml"), *root.glob("*/test_attempts/attempt_*.xml"))
    for source in candidates:
        found = read_candidate(root, source, run, shard)
        if found and len(found[1]) == int(match[2]) and hashlib.sha256(found[1]).hexdigest() == match[1]:
            return found
    return None

remaining = run_limit
for (label, run, shard), output_lists in sorted(attempts.items()):
    pkg, colon, target = label.removeprefix("//").partition(":")
    relative = Path(pkg) / target
    if not label.startswith("//") or not colon or not target or relative.is_absolute() or ".." in relative.parts:
        continue
    root = (testlogs / relative).resolve()
    if not root.is_relative_to(testlogs) or root == testlogs:
        continue
    folder = None
    documents = []
    size = 0
    for uris in output_lists:
        if len(uris) != 1:
            break
        try:
            found = read_output(uris[0], root, run, shard)
            if found is None or (folder is not None and folder != found[0]):
                break
            folder, data = found
            size += len(data)
            if size > min(object_limit, remaining):
                break
            document = ElementTree.fromstring(data)
            # The checker (internal/junit) takes the root's namespace as the report's and ignores the case of names.
            space, _, local = document.tag[1:].rpartition("}") if document.tag.startswith("{") else ("", "", document.tag)
            kind = local.lower()
            if kind not in ("testsuite", "testsuites") or documents and documents[0][2] != space:
                break
            documents.append((data, document, space, kind))
        except (OSError, ValueError, ElementTree.ParseError):
            break
    else:
        if len(documents) == 1:
            data = documents[0][0]
        else:
            # The checker reads Bazel's run/shard paths. Keep every retry in one JUnit file at that path.
            # The joined root cannot keep a retry's suite-list attributes, which the checker judges,
            # so such retries are not joined, and the target has no XML.
            if any(kind == "testsuites" and document.attrib for _, document, _, kind in documents):
                continue
            space = documents[0][2]
            suites = ElementTree.Element(f"{{{space}}}testsuites" if space else "testsuites")
            for _, document, _, kind in documents:
                suites.extend(document if kind == "testsuites" else [document])
            data = ElementTree.tostring(suites, encoding="utf-8")
        if len(data) <= min(object_limit, remaining):
            destination = out / "testlogs" / relative / folder / "test.xml"
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_bytes(data)
            remaining -= len(data)
PY
fi
mb_check_checkout
mb_put target-tags.json "$out/target-tags.json"
while IFS= read -r -d '' report; do
	mb_put "${report#"$out"/}" "$report"
done < <(find "$out/testlogs" -type f -name test.xml -print0 | sort -z)
mb_put part.json "$out/part.json"
mb_put bep.json "$out/bep.json"
mb_put group.exit "$out/group.exit"
if [[ $exit_code == 1 || $exit_code == 3 ]]; then
	if mb_failed_targets; then
		mb_put failed-targets.json "$out/failed-targets.json"
	else
		echo 'merge-bot: could not write failed-target evidence for this part' >&2
	fi
fi
mb_manifest
