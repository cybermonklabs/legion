#!/usr/bin/env bash
# bazel/go/deletion-check.sh, and the same three changes of a directory against @legion_go_tags in the real tree.
set -uo pipefail
work=$(mktemp -d "${RUNNER_TEMP:-/work}/del.XXXXXX")
curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 &&
  echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c - && chmod +x "$work/bazel" || exit 3
export BAZELISK_HOME=$work/bazelisk PATH=$work:$PATH
BAZEL=$work/bazel bash bazel/go/deletion-check.sh; echo "RESULT deletion-check exit $?"
fetch() { bazel build --config=ci --nobuild @legion_go_tags//:BUILD.bazel > "$work/log" 2>&1; }
lists() { grep -c "\"$1\"" "$(bazel info --config=ci output_base 2> /dev/null)"/external/*+legion_go_tags/package_tags.json; }
result=0
for gone in packages/envoy/natsversion packages/envoy/internal/cipher; do
  for how in same-server shutdown file; do
    fetch || { echo "RESULT $gone $how: the first fetch failed"; tail -n 20 "$work/log"; exit 1; }
    before=$(lists "$gone"); [[ $gone == */cipher ]] && before=$(lists "$gone/jws")
    mv "$gone" "$work/kept"
    [[ $how != shutdown ]] || bazel shutdown > /dev/null 2>&1
    [[ $how != file ]] || : > "$gone"
    if fetch; then after=$(lists "$gone"); [[ $gone == */cipher ]] && after=$(lists "$gone/jws"); echo "RESULT $gone $how: fetched; listed $before before and $after after"; [[ $before != 0 && $after == 0 ]] || result=1
    else echo "RESULT $gone $how: FAILED"; grep -E 'ERROR|Error' "$work/log" | cut -c1-400 | head -5; result=1; fi
    rm -f "$gone"; mv "$work/kept" "$gone"
  done
done
fetch; echo "RESULT restored, exit $?, clean: $(git status --porcelain | wc -l) changed files"
exit $result
