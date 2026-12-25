#!/usr/bin/env bash
# gitchecks.sh HEAD OUTDIR [CTLFILE]: the git-only parts of the checks at HEAD, each beside its controls.
#   c-scope: git diff --stat BASE HEAD; the two git grep counts at BASE and HEAD; the forbidden paths; pass when
#     no forbidden path changed and each HEAD line occurs at BASE with a count at least as high. Controls:
#     scope-msg (from CTLFILE) and scope-holdrecord (#6707's internal/holdrecord carried onto HEAD by rule).
#   c-list's cmp of sites.json and release-r.json at HEAD, and at the list-release-byte control.
# Writes each output under OUTDIR and prints one PASS/FAIL line per run.
set -u
R=/legion/workspaces/cybermonklabs/legion/infra-9444
H=$1 o=$2 ctl=${3:-}
mkdir -p "$o"
B=$(git -C "$R" merge-base origin/main "$H")
FORBID='^packages/envoy/(infra/writerhold|internal/holdrecord|internal/streamset|infra/streams|internal/cipher|cmd/cipherd)/'
c() { awk -v n="$1" '$1==n{print $2}' "$ctl"; }
scope() { # scope NAME REV
  local n=$1 r=$2
  git -C "$R" diff --stat "$B" "$r" > "$o/$n-diffstat.txt"
  git -C "$R" diff --name-only "$B" "$r" | grep -E "$FORBID" > "$o/$n-forbidden.txt"
  for rev in "$B" "$r"; do
    git -C "$R" grep -h -e 'envoy-infra streams' -e 'ForCallout' -e 'BROKER_NATS_STREAMS_OPERATOR_MADE' "$rev" -- packages/envoy docs | sort | uniq -c > "$o/$n-g1-$rev.txt"
    git -C "$R" grep -h -e holdrecord -e streamset -e writerhold "$rev" -- packages/envoy/internal/bus packages/envoy/cmd/listener packages/envoy/cmd/dispatch packages/envoy/internal/mergestate packages/envoy/internal/dispatch/redeliver | sort | uniq -c > "$o/$n-g2-$rev.txt"
  done
  python3 - "$o" "$n" "$B" "$r" <<'EOF'
import sys
o, n, b, h = sys.argv[1:]
def counts(p):
    d = {}
    for l in open(p):
        l = l.rstrip('\n')
        if l.strip():
            k, _, text = l.strip().partition(' ')
            d[text] = d.get(text, 0) + int(k)
    return d
bad = []
for g in ('g1', 'g2'):
    base, head = counts('%s/%s-%s-%s.txt' % (o, n, g, b)), counts('%s/%s-%s-%s.txt' % (o, n, g, h))
    bad += ['%s: %r x%d at HEAD, x%d at BASE' % (g, t, k, base.get(t, 0)) for t, k in head.items() if base.get(t, 0) < k]
forbidden = [l.strip() for l in open('%s/%s-forbidden.txt' % (o, n)) if l.strip()]
stat = open('%s/%s-diffstat.txt' % (o, n)).read().strip().splitlines()
print('%s c-scope %s: %s; forbidden %d; lines not at BASE %d %s' % (
    n, 'FAIL' if bad or forbidden else 'PASS', stat[-1].strip() if stat else 'no diff', len(forbidden), len(bad), ' | '.join(bad)[:400]))
EOF
}
scope head "$H"
if [ -n "$ctl" ]; then
  scope scope-msg "$(c scope-msg)"
  tmp=$(mktemp -d); export GIT_INDEX_FILE=$tmp/index
  git -C "$R" read-tree "$H"
  # holdrecord-tree.tsv: type, blob and path of each file of internal/holdrecord at #6707's head 6e42cc4e, whose
  # blobs were read through GitHub's API (a fetch of that branch outlasts 200 s in this clone).
  while IFS=$'\t' read -r type sha path; do
    [ "$type" = file ] && git -C "$R" cat-file -e "$sha" 2>/dev/null && git -C "$R" update-index --add --cacheinfo "100644,$sha,$path"; done < "$TMPDIR/tester9444/holdrecord-tree.tsv"
  hr=$(git -C "$R" -c user.name=tester -c user.email=tester@invalid commit-tree "$(git -C "$R" write-tree)" -p "$H" -m "scratch: tester control scope-holdrecord (INFRA-9444, never merge)")
  unset GIT_INDEX_FILE; rm -rf "$tmp"
  echo "scope-holdrecord $hr" > "$o/scope-holdrecord.sha"
  [ -n "$(git -C "$R" diff --name-only "$H" "$hr")" ] || { echo "scope-holdrecord INVALID: the control changes nothing"; exit 1; }
  scope scope-holdrecord "$hr"
fi
cmpat() { # cmpat NAME REV
  git -C "$R" show "$2:packages/envoy/internal/storesites/sites.json" > "$o/$1-sites.json"
  git -C "$R" show "$2:packages/envoy/internal/storesites/release-r.json" > "$o/$1-release-r.json"
  cmp "$o/$1-sites.json" "$o/$1-release-r.json" > "$o/$1-cmp.txt" 2>&1
  local rc=$?
  echo "$1 c-list cmp $([ $rc = 0 ] && echo PASS || echo FAIL) exit=$rc $(head -c 200 "$o/$1-cmp.txt")"
}
cmpat head "$H"
[ -n "$ctl" ] && cmpat list-release-byte "$(c list-release-byte)"
echo "BASE $B HEAD $H"
