#!/usr/bin/env bash
# rt.sh <out name> '<shell command run in packages/envoy>' [more runner options...]
set -u
out=$1 cmd=$2; shift 2
C=${REF:-$(jj -R /legion/workspaces/cybermonklabs/legion/infra-10590.switch --ignore-working-copy log -r 'remote_bookmarks(exact:"legion/INFRA-10590.switch", exact:"origin")' --no-graph -T 'commit_id')}
echo "ref $C"
exec "$LEGION_REMOTE_TEST" --ref "$C" --tail 5 --out "$TMPDIR/rt-$out.log" --cpus 14 --mem 40Gi --project infra "$@" --sh "set -o pipefail; cd packages/envoy && $cmd"
