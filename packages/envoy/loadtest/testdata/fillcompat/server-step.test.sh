#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/tree/packages/envoy/loadtest/testdata/fillcompat" "$work/bin"
cp "$here/server-step.sh" "$work/tree/packages/envoy/loadtest/testdata/fillcompat/"
git -C "$work/tree" init -q
cat >"$work/bin/go" <<'SH'
#!/usr/bin/env bash
for ((i=1;i<=$#;i++)); do
  if [[ ${!i} == -o ]]; then j=$((i+1)); cp "$FAKE_LOADGEN" "${!j}"; chmod +x "${!j}"; exit 0; fi
done
exit 1
SH
cat >"$work/loadgen" <<'SH'
#!/usr/bin/env bash
out=
while (($#)); do case $1 in -out) out=$2; shift 2;; *) shift;; esac; done
if [[ ${FAIL_STEP:-0} == 1 ]]; then exit 1; fi
mkdir -p "$out/tree"
printf 'complete\n' >"$out/SHA256SUMS"
exit 3
SH
cat >"$work/tree/packages/envoy/loadtest/testdata/fillcompat/regenerate.sh" <<'SH'
#!/usr/bin/env bash
mkdir -p "$FILL_COMPAT_OUT/${1:0:7}" "$FILL_COMPAT_OUT/${2:0:7}"
[[ -z ${EXPECT_PREVIOUS:-} || $2 == "$EXPECT_PREVIOUS" ]] || exit 1
SH
chmod +x "$work/bin/go"
export PATH="$work/bin:$PATH" FAKE_LOADGEN="$work/loadgen"
server=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
previous=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
cd "$work/tree"
set +e
bash packages/envoy/loadtest/testdata/fillcompat/server-step.sh "$server" --previous "$previous" --out "$work/open"
rc=$?
set -e
[[ $rc == 3 && -f $work/open/SHA256SUMS ]] || { echo "open decisions: exit $rc, complete output absent" >&2; exit 1; }
set +e
FAIL_STEP=1 bash packages/envoy/loadtest/testdata/fillcompat/server-step.sh "$server" --previous "$previous" --out "$work/failed"
rc=$?
set -e
[[ $rc == 1 && ! -e $work/failed ]] || { echo "unfinished: exit $rc, output directory exists" >&2; exit 1; }
set +e
bash packages/envoy/loadtest/testdata/fillcompat/server-step.sh invalid --out "$work/wrong"
rc=$?
set -e
[[ $rc == 1 && ! -e $work/wrong ]] || { echo "wrong input: exit $rc, output directory exists" >&2; exit 1; }
mkdir -p packages/envoy/loadtest
printf '{"server_commit":"%s","migrations":[{"version":1}]}\n' "$previous" >packages/envoy/loadtest/copy-ledger-a.json
printf '{"server_commit":"%s","migrations":[{"version":3}]}\n' "$server" >packages/envoy/loadtest/copy-ledger-b.json
newest=cccccccccccccccccccccccccccccccccccccccc
printf '{"server_commit":"%s","migrations":[{"version":2}]}\n' "$newest" >packages/envoy/loadtest/copy-ledger-c.json
set +e
EXPECT_PREVIOUS=$newest bash packages/envoy/loadtest/testdata/fillcompat/server-step.sh --out "$work/default" "$server"
rc=$?
set -e
[[ $rc == 3 && -f $work/default/SHA256SUMS ]] || { echo "default previous: exit $rc" >&2; exit 1; }
mkdir -p "$work/compare-first" "$work/compare-second"
printf '[{"value":"one"}]\n' >"$work/compare-first/search-items.json"
printf 'database\n' >"$work/compare-first/database.sql.gz"
cp "$work/compare-first/"* "$work/compare-second/"
bash "$here/compare.sh" "$work/compare-first" "$work/compare-second"
printf '[{"value":"two"}]\n' >"$work/compare-second/search-items.json"
rc=0
message=$(bash "$here/compare.sh" "$work/compare-first" "$work/compare-second" 2>&1) || rc=$?
[[ $rc == 1 && $message == 'fixture generations differ: search-items.json' ]] || {
  printf 'changed JSON control: exit %s, message %s\n' "$rc" "$message" >&2; exit 1;
}
printf 'independent JSON generations: changed value refused by file name\n'
printf 'server-step shell: open=3 complete, unfinished=1 absent, wrong-input=1 absent\n'
