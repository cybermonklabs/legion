# After setup.sh: the list of //... at the commit, in the form `merge-bot-check build-shadow --query-dir`
# reads: <commit>.jsonl from bazel query --output=streamed_jsonproto //..., and <commit>.json with that
# query's commit, exit and count of RULE rows. Both go to $OUT, which --artifacts stores.
# Then the tests of the list (RULE rows whose class ends in _test, not tagged manual), split as the merge
# bot's build plan splits them (mergebot/build_command/common.sh): those the native platform can run, those
# only the Arm platform can run, and those neither can. Each list is printed between markers.
# The platforms come from rehearsal2.py's --native-platform and --arm-platform.
NATIVE=__NATIVE__
ARM=__ARM__
set +e
"$BAZEL" query --output=streamed_jsonproto '//...' >"$OUT/$HEAD_SHA.jsonl"
query_exit=$?
set -e
python3 -I - "$OUT/$HEAD_SHA.jsonl" "$HEAD_SHA" "$query_exit" "$OUT/$HEAD_SHA.json" "$S/tests.txt" "$S/tags.tsv" <<'PY'
import json, sys
listing, commit, exit_code, record, tests_out, tags_out = sys.argv[1:7]
rules, tests, tags = 0, [], []
for line in open(listing):
    if not line.strip():
        continue
    row = json.loads(line)
    if row.get("type") != "RULE":
        continue
    rules += 1
    rule = row["rule"]
    label = rule["name"].removeprefix("@@")
    rule_tags = [v for a in rule.get("attribute", []) if a.get("name") == "tags" for v in a.get("stringListValue", [])]
    if rule.get("ruleClass", "").endswith("_test") and "manual" not in rule_tags:
        tests.append(label)
        tags.append(f"{label}\t{','.join(rule_tags)}\n")
open(record, "w").write(json.dumps({"commit": commit, "exit": int(exit_code), "targets": rules}) + "\n")
open(tests_out, "w").write("".join(f"{t}\n" for t in sorted(tests)))
open(tags_out, "w").write("".join(sorted(tags)))
print("MBR_QUERY rules", rules, "tests", len(tests), "exit", exit_code)
PY
echo "MBR_QUERY_RECORD $(cat "$OUT/$HEAD_SHA.json")"
echo "MBR_QUERY_SHA256 $(sha256sum "$OUT/$HEAD_SHA.jsonl" | cut -d' ' -f1)"
[[ $query_exit == 0 ]] || exit "$query_exit"
compatible() {
	{
		printf 'set('
		sed 's/.*/"&"/' "$1" | tr '\n' ' '
		printf ')\n'
	} >"$1.cquery"
	[[ -s $1 ]] || return 0
	"$BAZEL" cquery --config=ci "--platforms=$2" --query_file="$1.cquery" --output=starlark \
		--starlark:expr='"" if "IncompatiblePlatformProvider" in providers(target) else str(target.label)' |
		sed -E -e 's/^@{1,2}//' -e '/^$/d' | LC_ALL=C sort -u
}
compatible "$S/tests.txt" "$NATIVE" >"$OUT/tests-native.txt"
LC_ALL=C comm -23 "$S/tests.txt" "$OUT/tests-native.txt" >"$S/tests-other.txt"
compatible "$S/tests-other.txt" "$ARM" >"$OUT/tests-arm.txt"
LC_ALL=C comm -23 "$S/tests-other.txt" "$OUT/tests-arm.txt" >"$OUT/tests-neither.txt"
cp "$S/tags.tsv" "$OUT/tests-tags.tsv"
for list in native arm neither; do
	echo "MBR_BEGIN_TESTS_$list"
	cat "$OUT/tests-$list.txt"
	echo "MBR_END_TESTS_$list"
done
echo MBR_BEGIN_TAGS
cat "$OUT/tests-tags.tsv"
echo MBR_END_TAGS
(cd "$OUT" && sha256sum ./* | tee sums.sha256)
