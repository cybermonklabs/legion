#!/usr/bin/env bash
# Scratch probe, never merged: the Go sources that each rule of bazel/go/as_written_check.py reads,
# with //bazel/go:record off and on. A rule's outputs say nothing of what it read, save for go_srcs,
# whose outputs are the sources, so each rule is read where it names them:
#   go_srcs                the files it reports
#   go_notices             the manifest it writes, <name>.files
#   cipher_reference       the manifest it writes, <name>.inputs
#   cipher_refusals_test   the root symlinks of its runfiles
# The control makes AS_WRITTEN pass the setting through, in the one place all four take it from:
# each rule's reading under the setting must then lose files, and with the setting off lose none.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
work=$RUNNER_TEMP/gosrcs
mkdir -p "$work"
rules="go_srcs go_notices cipher_reference cipher_refusals_test"
status=0

for rule in $rules; do
  bazel query "kind(\"^$rule rule\$\", //...)" 2>"$work/$rule.err" | sort > "$work/$rule.targets"
  echo "PROBE $rule: $(wc -l < "$work/$rule.targets") targets"
  [ -s "$work/$rule.targets" ] || { echo "PROBE UNKNOWN: the query named no $rule target"; head -3 "$work/$rule.err"; exit 1; }
done

read_rule() { # <rule> <setting> <arm>
  local rule=$1 setting=$2 out=$work/$1.$3 set code
  set="set($(tr '\n' ' ' < "$work/$rule.targets"))"
  local flags=(--config=ci "--//bazel/go:record=$setting")
  case $rule in
  go_srcs)
    bazel cquery "${flags[@]}" --output=files "$set" > "$out.raw" 2> "$out.err"
    code=$?
    ;;
  cipher_refusals_test)
    bazel cquery "${flags[@]}" --output=starlark \
      --starlark:expr='"\n".join([s.path for s in providers(target)["DefaultInfo"].default_runfiles.root_symlinks.to_list()])' "$set" > "$out.raw" 2> "$out.err"
    code=$?
    ;;
  *)
    bazel aquery "${flags[@]}" --output=jsonproto --include_file_write_contents "mnemonic(\"FileWrite\", $set)" > "$out.json" 2> "$out.err"
    code=$?
    python3 - "$out.json" > "$out.raw" <<'EOF' || code=1
import base64, json, sys
for action in json.load(open(sys.argv[1])).get("actions", []):
    text = action.get("fileContents", "")
    try:
        text = base64.b64decode(text, validate=True).decode()
    except ValueError:
        pass
    for line in text.splitlines():
        print(line.split("\t")[0])
EOF
    ;;
  esac
  sed -E 's|bazel-out/[^/]+/|bazel-out/CFG/|' "$out.raw" | grep '\.go$' | sort -u > "$out"
  echo "PROBE   $rule $3: exit $code, $(wc -l < "$out") Go files, $(grep -c '^bazel-out/' "$out") generated"
  [ "$code" = 0 ] || { echo "PROBE UNKNOWN: $rule $3 was not read"; grep -m3 -E '^ERROR' "$out.err" | cut -c1-400; status=1; }
}

for rule in $rules; do read_rule "$rule" false off; read_rule "$rule" true on; done

python3 - <<'EOF' || { echo "PROBE UNKNOWN: the control does not apply to record.bzl"; exit 1; }
import pathlib
path = pathlib.Path("bazel/go/record.bzl")
text = path.read_text()
for old, new in (
    ("def _as_written_impl(_settings, _attr):\n    return {RECORD_FLAG: False}",
     "def _as_written_impl(settings, _attr):\n    return {RECORD_FLAG: settings[RECORD_FLAG]}"),
    ("transition(implementation = _as_written_impl, inputs = [], ",
     "transition(implementation = _as_written_impl, inputs = [RECORD_FLAG], "),
):
    assert text.count(old) == 1, old
    text = text.replace(old, new)
path.write_text(text)
EOF
for rule in $rules; do read_rule "$rule" false control-off; read_rule "$rule" true control-on; done
git checkout -- bazel/go/record.bzl

for rule in $rules; do
  differ() { diff "$work/$rule.$1" "$work/$rule.$2" | grep -c '^[<>]'; }
  verdict=ok
  [ -s "$work/$rule.off" ] || verdict="UNKNOWN: it read no Go file"
  [ "$(differ off on)" = 0 ] || verdict="FAIL: the setting changes what it reads"
  [ "$(differ on control-on)" != 0 ] || verdict="UNKNOWN: the control did not fire"
  [ "$(differ off control-off)" = 0 ] || verdict="UNKNOWN: the control changes the ordinary reading"
  [ "$verdict" = ok ] || status=1
  echo "PROBE $rule: off/on differ in $(differ off on) lines; without the transition in $(differ on control-on): $verdict"
done
echo "PROBE verdict $status"
exit "$status"
