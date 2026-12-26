#!/usr/bin/env bash
# tests/self-contained-test.sh <commit> <head> <extra params> <live run dir>: checks that a commit of
# the frozen tools runs the smoke's dry run without proof inputs from the issue's scratch tree
# (/legion/scratch/tmp/i7290). FROZEN_REMOTE_TEST_DIR must name the external pinned runner directory.
# It fetches <commit> into a new repository under $TMPDIR, builds tests/open-log.c, and with
# it preloaded (each path under /legion/scratch/tmp/i7290/ that a process opens, stats, executes,
# lists or enters is logged) runs, from the clone:
#   rebuild-on.sh params-frozen.conf <head> (no push); <extra params> appended to its params;
#   new-run.sh --smoke; submitter.sh --dry-run.
# It passes when nothing was logged, the rebuild's REBUILT, REBUILT-REF and V1SAME-ROUTES lines are
# those of <live run dir>'s run.conf, and the dry run's DRYRUN lines and each part's Job file are
# <live run dir>'s, once each run's own names are taken out: run ids, times, the random suffix of a
# refused Job's name, the tools' and the runs' directories; a base64 gzip payload is compared by the
# sha256 of what it unpacks to (gzip stamps its time in the header). A refusal is compared up to
# "is invalid": which of the manager's admission policies the server names for one Job varies from
# one dry run to the next, and the Job files themselves are compared. Prints PASS or each FAIL.
set -uo pipefail
commit=${1:?usage: self-contained-test.sh <commit> <head> <extra params> <live run dir>}
head=${2:?usage} extra=${3:?usage} live=$(cd "${4:?usage}" && pwd)
here=$(cd "$(dirname "$0")" && pwd)
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
C=$T/clone
/usr/bin/git init -q "$C"
/usr/bin/git -C "$C" remote add origin "${ORIGIN_URL:-https://github.com/cybermonklabs/legion}"
/usr/bin/git -C "$C" sparse-checkout set packages/envoy/loadtest/frozen
/usr/bin/git -C "$C" fetch -q --depth 1 --filter=blob:none origin "$commit" || { echo "FAIL fetch of $commit"; exit 1; }
/usr/bin/git -C "$C" checkout -q FETCH_HEAD || { echo "FAIL checkout of $commit"; exit 1; }
F=$C/packages/envoy/loadtest/frozen
echo "clone $(/usr/bin/git -C "$C" rev-parse HEAD) at $F: $(find "$F" -type f | wc -l) files"
gcc -shared -fPIC -O2 -o "$T/open-log.so" "$F/tests/open-log.c" -ldl || { echo "FAIL open-log.c does not build"; exit 1; }
: > "$T/scratch-reads.log"
guarded() {
  (cd "$T" && env -u FROZEN -u STEP1_DIR -u CPAGE_DIR -u CWRITE_JOBS -u CLOUDLOG -u CPAGE_ANALYZER -u GATE_RECORD -u INPUTS_SOURCE \
    LD_PRELOAD="$T/open-log.so" OPEN_LOG_PREFIX=/legion/scratch/tmp/i7290/ OPEN_LOG_FILE="$T/scratch-reads.log" "$@")
}
mkdir -p "$T/rebuild"
guarded bash "$F/rebuild-on.sh" "$F/params-frozen.conf" "$head" "$T/rebuild/params.conf" > "$T/rebuild.out" 2>&1 ||
  f "rebuild: exit $? ($(grep -E '^(STOP|rebuild-on.sh)' "$T/rebuild.out" | head -3 | paste -sd'|'))"
lines() { grep -E '^# (REBUILT|REBUILT-REF|V1SAME-ROUTES) ' "$1" | sed -E 's|/[^ ]*/params\.conf|PARAMS|'; }
[ "$(lines "$T/rebuild/params.conf")" = "$(lines "$live/run.conf")" ] ||
  f "rebuild: its REBUILT lines are not the live run's: $(diff <(lines "$T/rebuild/params.conf") <(lines "$live/run.conf") | grep '^[<>]' | head -2 | cut -c1-200 | paste -sd'|')"
cat "$T/rebuild/params.conf" "$extra" > "$T/params.conf"
guarded bash "$F/new-run.sh" "$T/run" "$T/params.conf" --smoke > "$T/new-run.out" 2>&1 || f "new-run: exit $? ($(tail -1 "$T/new-run.out"))"
guarded timeout 1800 bash "$F/submitter.sh" "$T/run" --dry-run > "$T/run/dryrun.out" 2>&1
echo "dry run exit $?: $(grep '^DRYRUN done' "$T/run/dryrun.out")"
dryrun() { grep '^DRYRUN' "$1" | sed -E 's/[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z/TIME/g; s/(not-a-reading|reading)-[a-z0-9]{5}"/\1-XXXXX"/g; s/( is invalid):.*/\1/'; }
[ "$(dryrun "$T/run/dryrun.out")" = "$(dryrun "$live/dryrun.out")" ] ||
  f "dry run: its DRYRUN lines are not the live run's: $(diff <(dryrun "$T/run/dryrun.out") <(dryrun "$live/dryrun.out") | grep '^[<>]' | head -2 | cut -c1-200 | paste -sd'|')"
norm() { # norm <spec> <tools root> <run dir>
  python3 - "$@" << 'PY'
import base64, gzip, hashlib, re, sys
path, tools, run = sys.argv[1:]
def plain(text):
    text = text.replace(run, "RUNDIR").replace(tools, "TOOLS")
    text = re.sub(r"\d{8}T\d{6}Z-[0-9a-f]{12}-[0-9a-f]{4}", "RUNID", text)
    return re.sub(r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?Z", "TIME", text)
def unpack(m):
    try:
        body = gzip.decompress(base64.b64decode(m.group(0))).decode("utf-8", "replace")
    except Exception:
        return m.group(0)
    return "GZ:" + hashlib.sha256(plain(body).encode()).hexdigest()
print(re.sub(r"H4sI[A-Za-z0-9+/]+=*", unpack, plain(open(path, encoding="utf-8").read())))
PY
}
n=0
for s in "$live"/specs/*.json; do
  b=$(basename "$s")
  case $b in *.rendered.json | *.rt.job.json) continue ;; esac
  n=$((n + 1))
  [ -f "$T/run/specs/$b" ] || { f "specs: no $b from the clone"; continue; }
  if [ "$(norm "$T/run/specs/$b" "$F" "$T/run")" != "$(norm "$s" "$(cd "$here/.." && pwd)" "$live")" ]; then
    f "specs: $b differs: $(diff <(norm "$T/run/specs/$b" "$F" "$T/run" | tr ',' '\n') <(norm "$s" "$(cd "$here/.." && pwd)" "$live" | tr ',' '\n') | grep '^[<>]' | head -2 | cut -c1-160 | paste -sd'|')"
  fi
done
[ "$n" -gt 0 ] || f "specs: $live/specs holds no Job file"
if [ -s "$T/scratch-reads.log" ]; then
  f "scratch: the run read $(awk '{ print $2 }' "$T/scratch-reads.log" | sort -u | wc -l) paths under /legion/scratch/tmp/i7290: $(awk '{ print $1, $2 }' "$T/scratch-reads.log" | sort -u | head -5 | paste -sd'|')"
fi
if [ "${#fails[@]}" = 0 ]; then
  echo "PASS self-contained-test: from a fetch of $commit, no read under /legion/scratch/tmp/i7290; the rebuild's lines, $(dryrun "$T/run/dryrun.out" | grep -c '^DRYRUN [0-9]') DRYRUN lines and $n Job files as the live run's"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
