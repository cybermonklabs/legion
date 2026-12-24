#!/usr/bin/env bash
# render/cpage.sh <line>: one of c-page's 23 timed queue lines (c1-c5, i1-i5, k3c-k9i, p, v25ct,
# v25cn, v25it, v25in, v25w10c, v25w10i) as fzsubmit.sh renders it, written to $OUT; creates
# nothing. Its preamble is M9's (fz-M9-<line>.pre: the line's plan, made by prepare-H.py and
# prepare-v25.sh) with HEAD_SHA set to CPAGE_HEAD (the c-page harness at the frozen head), BASE_SHA
# to BASE, FROZEN_HEAD to HEAD, and each control's commit to the one CPAGE_CONTROLS names
# ("ctl<n> <commit>" lines).
# render/cpage.sh shard|ctl7 renders the queue's two Bazel lines: the first-drawing row in
# e2e_full_shard_32 and control 7's query, as submit-hx-shard18.sh and ctl7-query-hx.sh do with DRY=1.
set -euo pipefail
line=${1:?usage: cpage.sh <line>|shard|ctl7}
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${CPAGE_HEAD:?}" "${BASE:?}" "${CPAGE_CONTROLS:?CPAGE_CONTROLS names the control commits}" "${CPAGE_POOL_IDLE:?CPAGE_POOL_IDLE is production or harness}"
case $CPAGE_POOL_IDLE in production | harness) ;; *) echo "cpage.sh: CPAGE_POOL_IDLE is production or harness, not $CPAGE_POOL_IDLE" >&2; exit 1 ;; esac
frozen=$(cd "$(dirname "$0")/.." && pwd)
dir=${CPAGE_DIR:-$frozen/inputs/step2-m9/page}
R=$frozen/inputs/legion-remote-test.sh
prefix=${OUT%.json}
case $line in
  shard)
    "$R" --ref "$CPAGE_HEAD" --browser --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 60Gi --artifacts /work/shard-out \
      --title "INFRA-7290 frozen c-page shard 32 row at $CPAGE_HEAD" --dry-run --out "$prefix.rt.log" --sh "$(cat "$dir/shard32.sh")"
    cp "$prefix.rt.job.json" "$OUT"
    exit
    ;;
  ctl7)
    ctl7=$(awk '$1 == "ctl7" { print $2 }' "$CPAGE_CONTROLS")
    [[ $ctl7 =~ ^[0-9a-f]{40}$ ]] || { echo "cpage.sh: no ctl7 in $CPAGE_CONTROLS" >&2; exit 1; }
    q='B="npx --yes @bazel/bazelisk"; query() { echo "== $1 $(git rev-parse HEAD)"; $B query --output=build //packages/dispatch:e2e_full_shard_32 2> /tmp/query-$1.err | grep -E "^  (name|tags) =|backlink-count-first-drawing" | sed "s/^/CTL7-QUERY $1 /"; echo "CTL7-QUERY-EXIT $1 ${PIPESTATUS[0]}"; }; query ctl7'
    q="$q; git fetch -q --depth 1 https://github.com/cybermonklabs/legion $CPAGE_HEAD && git checkout -q $CPAGE_HEAD && query head"
    "$R" --ref "$ctl7" --browser --class build-nosandbox-spot --cpus 4 --mem 16Gi \
      --title "INFRA-7290 frozen c-page control 7 tags at $CPAGE_HEAD" --dry-run --out "$prefix.rt.log" --sh "$q"
    cp "$prefix.rt.job.json" "$OUT"
    exit
    ;;
esac
template=$dir/fz-M9-$line.pre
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
echo "POOL_IDLE=$CPAGE_POOL_IDLE" >> "$pre"
echo "FROZEN_HEAD=$HEAD" >> "$pre"
bash -n "$dir/cpagefz.sh"
payload=$(cat "$pre" "$dir/kept-settle.sh" "$dir/cpagefz.sh" | gzip -9 | base64 -w0)
cmd="run=\$(mktemp) && echo $payload | base64 -d | gunzip > \"\$run\" && bash \"\$run\""
"$R" --ref "$CPAGE_HEAD" --second-ref "$BASE" --browser \
  --class build-nosandbox --cpus 12 --mem 24Gi --postgres-cpus 1 --postgres-mem 2Gi --postgres-data-disk 2Gi \
  --work-disk 80Gi --request-limits --deadline 14400 --expect-secs 9000 \
  --title "INFRA-7290 frozen c-page $line" --dry-run --out "$prefix.rt.log" --sh "$cmd"
jq '.spec.template.spec.containers |= map(if .name == "test" then .env += [{name: "NODE_NAME", valueFrom: {fieldRef: {fieldPath: "spec.nodeName"}}}] else . end)' \
  "$prefix.rt.job.json" > "$OUT"
