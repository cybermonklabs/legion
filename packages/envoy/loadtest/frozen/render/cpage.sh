#!/usr/bin/env bash
# render/cpage.sh <line>: one of c-page's 27 timed queue lines (c1-c5, i1-i5, k3c-k9i, p, v25ct,
# v25cn, v25it, v25in, v25fct, v25fcn, v25fit, v25fin, v25w10c, v25w10i), one of its four trace lines
# (trc1, trc2, tri1, tri2) or a Job of the larger sample (trm<n>) as fzsubmit.sh renders it,
# written to $OUT; creates no Jobs. FROZEN_REMOTE_TEST_DIR must name the external pinned runner
# directory. Each invocation writes <OUT without .json>.remote-test.receipt beside the render.
# Its preamble uses CPAGE_HEAD for HEAD_SHA, BASE for BASE_SHA, HEAD for FROZEN_HEAD, and the
# control commits in CPAGE_CONTROLS ("ctl<n> <commit>" lines).
# v25fct, v25fcn, v25fit and v25fin run the plans of v25ct, v25cn, v25it and v25in under labels of
# their own (..._status_first), and they and control 10 (v25w10c, v25w10i) decide the status move's
# first-save bound alone (JUDGES=first-save). Both of their servers close a connection idle for
# CPAGE_FIRST_SAVE_POOL_IDLE, which is less than the pause between paced runs, so that the timed
# window holds first saves; under CPAGE_POOL_IDLE=production, every other line's setting, they fall
# in the warm-ups.
# The trace lines run acts of today's page whose requests race in main's own page, untimed: their
# runs join the act's in the request gate and decide nothing else (JUDGES=requests). trc1, trc2
# (1440 px), tri1 and tri2 (390 px) trace the comment edit, 600 runs a side at each width. Each
# trm<n> traces Reject at 1440 px and Request changes at 390 px under labels numbered as it is, in as
# many turns as bring each act to the larger sample's 400 runs of each server over CPAGE_SAMPLE_JOBS
# such Jobs and the 20 of the act's own pair in c2 or i2.
# render/cpage.sh shard|ctl7 renders the queue's two Bazel lines: the first-drawing row in its shard
# and control 7's query of that shard's tags, as submit-hx-shard18.sh and ctl7-query-hx.sh do with
# DRY=1. The row's shard is the one full-lane shard target (//packages/dispatch:e2e_full_shard_<n>)
# whose declared specs, the words after the last "--" of its command, hold the row's spec at
# CPAGE_HEAD; the render prints it and stops if no target or more than one holds the spec.
set -euo pipefail
line=${1:?usage: FROZEN_REMOTE_TEST_DIR=<external directory> cpage.sh <line>|shard|ctl7}
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${CPAGE_HEAD:?}" "${BASE:?}" "${CPAGE_CONTROLS:?CPAGE_CONTROLS names the control commits}" "${CPAGE_POOL_IDLE:?CPAGE_POOL_IDLE is production or harness}" "${CPAGE_FIRST_SAVE_POOL_IDLE:?CPAGE_FIRST_SAVE_POOL_IDLE is a count of seconds such as 15s}"
case $CPAGE_POOL_IDLE in production | harness) ;; *) echo "cpage.sh: CPAGE_POOL_IDLE is production or harness, not $CPAGE_POOL_IDLE" >&2; exit 1 ;; esac
[[ $CPAGE_FIRST_SAVE_POOL_IDLE =~ ^[1-9][0-9]*s$ ]] || { echo "cpage.sh: CPAGE_FIRST_SAVE_POOL_IDLE is a count of seconds such as 15s, not $CPAGE_FIRST_SAVE_POOL_IDLE" >&2; exit 1; }
frozen=$(cd "$(dirname "$0")/.." && pwd)
dir=${CPAGE_DIR:-$frozen/inputs/step2-m9/page}
. "$frozen/runtime/frozen-remote-test.sh"
frozen_remote_test_select
prefix=${OUT%.json}
row_spec=e2e/backlink-count-first-drawing.e2e.ts
# row_shard <commit>: the row's shard at <commit>. No Bazel runs at render time, so its
# packages/dispatch BUILD.bazel and the package's own .bzl files run as Python, with Bazel's glob
# and Starlark's hash (Java's String.hashCode), every other loaded or called name recorded.
row_shard() {
  local tree holders
  tree=$(mktemp -d)
  /usr/bin/git --git-dir="${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}" archive "$1" packages/dispatch | tar -x -C "$tree"
  holders=$(python3 -B - "$tree/packages/dispatch" "$row_spec" << 'PY'
import builtins, fnmatch, os, re, sys

pkg, spec = sys.argv[1], sys.argv[2]
calls = []


class Recorded:
    def __init__(self, name):
        self._name = name

    def __call__(self, *args, **kwargs):
        calls.append(kwargs)
        return Recorded(self._name + "()")

    def __getattr__(self, name):
        if name.startswith("__"):
            raise AttributeError(name)
        return Recorded(self._name + "." + name)

    def __getitem__(self, key):
        return Recorded(f"{self._name}[{key!r}]")

    def __add__(self, other):
        return self

    __radd__ = __or__ = __ror__ = __add__

    def __iter__(self):
        return iter(())

    def __str__(self):
        return self._name


def java_hash(s):
    units = s.encode("utf-16-be")
    h = 0
    for i in range(0, len(units), 2):
        h = (31 * h + int.from_bytes(units[i:i + 2], "big")) & 0xFFFFFFFF
    return h - (1 << 32) if h >= 1 << 31 else h


def fail(*args, **kwargs):
    sys.exit("fail(): " + " ".join(str(a) for a in args))


files = []
for top, dirs, names in os.walk(pkg):
    rel = os.path.relpath(top, pkg)
    if rel != "." and {"BUILD", "BUILD.bazel"} & set(names):
        dirs[:] = []
        continue
    files += [os.path.normpath(os.path.join(rel, n)) for n in names]
files.sort()


def match(pattern, path):
    def walk(p, s):
        if not p:
            return not s
        if p[0] == "**":
            return any(walk(p[1:], s[i:]) for i in range(len(s) + 1))
        return bool(s) and fnmatch.fnmatchcase(s[0], p[0]) and walk(p[1:], s[1:])
    return walk(pattern.split("/"), path.split("/"))


def glob(include, exclude=[], **_):
    return [f for f in files if any(match(p, f) for p in include) and not any(match(p, f) for p in exclude)]


known = vars(builtins) | {"hash": java_hash, "fail": fail, "glob": glob}


class Scope(dict):
    def __missing__(self, name):
        return known[name] if name in known else Recorded(name)


def run(path):
    scope = Scope()

    def load(label, *names, **aliases):
        own = label[1:] if label.startswith(":") else label.split(":", 1)[1] if label.startswith("//packages/dispatch:") else None
        loaded = run(os.path.join(pkg, own)) if own else Scope()
        for alias, name in [(n, n) for n in names] + list(aliases.items()):
            scope[alias] = loaded[name]

    scope["load"] = load
    exec(compile(open(path, encoding="utf-8").read(), path, "exec"), scope)
    return scope


run(os.path.join(pkg, "BUILD.bazel"))
for kwargs in calls:
    name, command = kwargs.get("name"), kwargs.get("command")
    if isinstance(name, str) and re.fullmatch(r"e2e_full_shard_\d+", name) and isinstance(command, list) and "--" in command:
        if spec in command[len(command) - command[::-1].index("--"):]:
            print(name)
PY
  ) || { rm -rf "$tree"; echo "cpage.sh: cannot read the shard targets of $1" >&2; return 1; }
  rm -rf "$tree"
  holders=$(sort -u <<< "$holders" | sed '/^$/d')
  [ "$(grep -c . <<< "$holders")" = 1 ] ||
    { echo "cpage.sh: at $1 the full-lane shard targets whose declared specs hold $row_spec are [$(paste -sd' ' <<< "$holders")], not one" >&2; return 1; }
  echo "//packages/dispatch:$holders"
}
case $line in
  shard)
    label=$(row_shard "$CPAGE_HEAD")
    echo "cpage.sh: the first-drawing row's shard at $CPAGE_HEAD is $label" >&2
    sh=$(cat "$frozen/runtime/browser-provider.sh" "$dir/shard32.sh")
    frozen_remote_test "$prefix.remote-test.receipt" --ref "$CPAGE_HEAD" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 60Gi --artifacts /work/shard-out \
      --title "INFRA-7290 frozen c-page shard ${label##*_} row at $CPAGE_HEAD" --dry-run --out "$prefix.rt.log" --sh "${sh//e2e_full_shard_32/${label#*:}}"
    cp "$prefix.rt.job.json" "$OUT"
    exit
    ;;
  ctl7)
    ctl7=$(awk '$1 == "ctl7" { print $2 }' "$CPAGE_CONTROLS")
    [[ $ctl7 =~ ^[0-9a-f]{40}$ ]] || { echo "cpage.sh: no ctl7 in $CPAGE_CONTROLS" >&2; exit 1; }
    label=$(row_shard "$CPAGE_HEAD")
    echo "cpage.sh: the first-drawing row's shard at $CPAGE_HEAD is $label" >&2
    q=$(cat "$frozen/runtime/browser-provider.sh")
    q+=$'\n''set -uo pipefail; setup=$(mktemp -d "${TMPDIR:?}/cpage-query.XXXXXXXX") || exit 3; frozen_browser_bazel "$PWD" "$setup" || exit 3; query() { local status=0; echo "== $1 $(git rev-parse HEAD)"; "$BAZEL" query --output=build '"$label"' > "$setup/query-$1.build" 2> "$setup/query-$1.err" || status=$?; cat "$setup/query-$1.err" >&2; grep -E "^  (name|tags) =|backlink-count-first-drawing" "$setup/query-$1.build" | sed "s/^/CTL7-QUERY $1 /"; echo "CTL7-QUERY-EXIT $1 $status"; return "$status"; }; status=0; query ctl7 || status=1'
    q="$q; git fetch -q --depth 1 https://github.com/cybermonklabs/legion $CPAGE_HEAD && git checkout -q $CPAGE_HEAD && query head || status=1; exit \"\$status\""
    frozen_remote_test "$prefix.remote-test.receipt" --ref "$ctl7" --class build-nosandbox-spot --cpus 4 --mem 16Gi \
      --title "INFRA-7290 frozen c-page control 7 tags at $CPAGE_HEAD" --dry-run --out "$prefix.rt.log" --sh "$q"
    cp "$prefix.rt.job.json" "$OUT"
    exit
    ;;
esac
judges=all pool_idle=$CPAGE_POOL_IDLE plan=$line
case $line in
  v25fct | v25fcn | v25fit | v25fin) judges=first-save plan=v25${line#v25f} ;;
  v25w10c | v25w10i) judges=first-save ;;
  trc[12] | tri[12]) judges=requests ;;
  trm*)
    [[ $line =~ ^trm[1-9]$ ]] || { echo "cpage.sh: a Job of the larger sample is trm1 to trm9, not $line" >&2; exit 1; }
    [[ ${CPAGE_SAMPLE_JOBS:-} =~ ^[1-9]$ ]] || { echo "cpage.sh: CPAGE_SAMPLE_JOBS is the number of the larger sample's Jobs, 1 to 9, not '${CPAGE_SAMPLE_JOBS:-}'" >&2; exit 1; }
    judges=requests plan=trm
    ;;
esac
[ "$judges" != first-save ] || pool_idle=$CPAGE_FIRST_SAVE_POOL_IDLE
template=$dir/fz-M9-$plan.pre
[ -f "$template" ] || { echo "cpage.sh: no preamble $template" >&2; exit 1; }
pre=$prefix.pre
awk -v head="$CPAGE_HEAD" -v base="$BASE" -v controls="$CPAGE_CONTROLS" '
  BEGIN { while ((getline l < controls) > 0) { split(l, f, " "); if (f[1] ~ /^ctl[0-9]+$/) sha[f[1]] = f[2] } }
  /^HEAD_SHA=/ { print "HEAD_SHA=" head; next }
  /^BASE_SHA=/ { print "BASE_SHA=" base; next }
  {
    out = ""; s = $0
    while (match(s, /ctl[0-9]+ [0-9a-f]{40}/)) {
      name = substr(s, RSTART, RLENGTH - 41)
      if (!(name in sha)) { print "no commit for " name > "/dev/stderr"; exit 1 }
      out = out substr(s, 1, RSTART - 1) name " " sha[name]
      s = substr(s, RSTART + RLENGTH)
    }
    print out s
  }' "$template" > "$pre"
grep -q "^HEAD_SHA=$CPAGE_HEAD\$" "$pre" && grep -q "^BASE_SHA=$BASE\$" "$pre" || { echo "cpage.sh: $pre names no HEAD_SHA or BASE_SHA" >&2; exit 1; }
if [ "$plan" = trm ]; then
  turns=$(((400 - 20 + CPAGE_SAMPLE_JOBS - 1) / CPAGE_SAMPLE_JOBS))
  sed -i "s/_tr|/_tr${line#trm}|/; s/|cpage|/|cpage$turns|/" "$pre"
elif [ "$plan" != "$line" ]; then
  sed -i 's/_status_v25|/_status_first|/' "$pre"
  [ "$(grep -c '|[ci]_[tn]_status_first|' "$pre")" = 1 ] || { echo "cpage.sh: $template gives $line no one _status_first pair" >&2; exit 1; }
fi
printf '%s\n' "POOL_IDLE=$pool_idle" "JUDGES=$judges" >> "$pre"
echo "FROZEN_HEAD=$HEAD" >> "$pre"
[[ ${SEED_TREE:-} =~ ^[0-9a-f]{40}$ ]] || { echo "cpage.sh: SEED_TREE '${SEED_TREE:-}' is no full commit id of the tree whose seeder writes the corpus" >&2; exit 1; }
echo "SEED_TREE=$SEED_TREE" >> "$pre"
bash -n "$dir/cpagefz.sh"
payload=$(cat "$pre" "$frozen/runtime/browser-provider.sh" "$dir/kept-settle.sh" "$dir/cpagefz.sh" | gzip -9 | base64 -w0)
cmd="run=\$(mktemp) && echo $payload | base64 -d | gunzip > \"\$run\" && bash \"\$run\""
frozen_remote_test "$prefix.remote-test.receipt" --ref "$CPAGE_HEAD" --second-ref "$BASE" \
  --class build-nosandbox --cpus 12 --mem 24Gi \
  --work-disk 80Gi --request-limits --deadline 14400 --expect-secs 9000 \
  --title "INFRA-7290 frozen c-page $line" --dry-run --out "$prefix.rt.log" --sh "$cmd"
jq '.spec.template.spec.containers |= map(if .name == "test" then .env += [{name: "NODE_NAME", valueFrom: {fieldRef: {fieldPath: "spec.nodeName"}}}] else . end)' \
  "$prefix.rt.job.json" > "$OUT"
