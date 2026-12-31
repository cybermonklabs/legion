# The first half of each pod command of rehearsal2.py, run by legion-remote-test --sh at the commit
# under test, which does not hold this file: rehearsal2.py sends its text, with __HEAD__, __BASE__ and
# __PART__ replaced, followed by enumerate.sh, build-part.sh or test-part.sh.
# It checks that the pod runs the commit asked for, fetches the base, writes setup-bazel's home rc as
# ci does, and fetches ci's pinned Bazel, held to its digest by ci-tools.sh.
set -euo pipefail
WANT_HEAD=__HEAD__
BASE=__BASE__
PART=__PART__
S=/work/tmp/mbr
OUT=/work/tmp/mbrout
mkdir -p "$S/bin" "$S/h2" "$OUT"
HEAD_SHA=$(git rev-parse HEAD)
echo "MBR_HEAD $HEAD_SHA MBR_BASE $BASE MBR_PART $PART"
[[ $HEAD_SHA == "$WANT_HEAD" ]] || {
	echo "MBR_WRONG_HEAD want $WANT_HEAD"
	exit 9
}
# ci's "Find the comparison base" fetches the whole history without files; //tools/moves/registry needs it.
git -c protocol.version=2 fetch -q --no-tags --unshallow --filter=blob:none origin "$HEAD_SHA" "$BASE" ||
	git -c protocol.version=2 fetch -q --no-tags --filter=blob:none origin "$HEAD_SHA" "$BASE"
git cat-file -e "$BASE^{commit}"
echo "MBR_TREE $(git rev-parse 'HEAD^{tree}') MBR_BASE_TREE $(git rev-parse "$BASE^{tree}")"
cp "$HOME/.bazelrc" "$S/runner.bazelrc" 2>/dev/null || : >"$S/runner.bazelrc"
HOME=$S/h2 RUNNER_TEMP=$S TESTED_SHA=$HEAD_SHA bash .github/actions/setup-bazel/home-rc.sh
sed -i "s#/tmp/legion-bazel#$S/legion-bazel#" "$S/h2/.bazelrc"
{
	cat "$S/h2/.bazelrc"
	cat "$S/runner.bazelrc"
	echo 'startup --host_jvm_args=-Xmx8g'
} >"$S/merged.bazelrc"
cp "$S/merged.bazelrc" "$HOME/.bazelrc"
echo "MBR_HOME_RC"
sed 's/^/  /' "$HOME/.bazelrc"
# shellcheck disable=SC1091
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$S/bin/bazel"
chmod +x "$S/bin/bazel"
export PATH="$S/bin:$PATH" BAZEL=$S/bin/bazel
"$BAZEL" --version
