#!/bin/bash
# reads an older version, which another writer spelled, from the server of the parent commit and of this one
set -u
root=$PWD; tmp=$(mktemp -d); dsn=${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}
which psql jq curl; echo "dsn: $(echo "$dsn" | sed 's#//[^@]*@#//#')"
db=live_$$; psql "$dsn" -qc "create database $db" || exit 1
url=$(echo "$dsn" | sed -E "s#(//[^/]*/)[^?]*#\1$db#")
git worktree add -q -f $tmp/base HEAD~2 || exit 1
(cd packages/envoy && go build -o $tmp/seed ./cmd/dispatch-seed && go build -o $tmp/head.bin ./cmd/dispatch) || exit 1
(cd $tmp/base/packages/envoy && go build -o $tmp/base.bin ./cmd/dispatch) || exit 1
$tmp/seed --database-url "$url" --scale 0.01 > $tmp/seed.out 2>&1 || { tail -5 $tmp/seed.out; exit 1; }
q() { psql "$url" -qtAX -F' ' -c "$1"; }
set -- $(q "select v.artifact_id, v.number from artifact_versions v join artifacts a on a.id = v.artifact_id where a.kind = 'doc' and v.markdown is not null and v.number < (select max(number) from artifact_versions n where n.artifact_id = v.artifact_id) order by v.artifact_id, v.number limit 1")
[ $# = 2 ] || { echo "no document with two versions"; exit 1; }
id=$1 number=$2; echo "document $id version $number"
cat > $tmp/other.md <<'M'
Title
=====

* **Strong** words
* _Weak_ ones

:::callout{#c1 kind="note" title="T"}
Inside.
:::

After.
M
psql "$url" -qX -v text="$(cat $tmp/other.md)
" -v id="$id" -v number=$number <<'S'
update artifact_versions set markdown = :'text', renderer_version = 1, sha256 = encode(sha256(convert_to(:'text', 'UTF8')), 'hex'), size = octet_length(:'text') where artifact_id = :'id' and number = :number;
S
psql "$url" -qtAX -c "select markdown from artifact_versions where artifact_id = '$id' and number = $number" > $tmp/stored
echo "-- stored"; head -c 300 $tmp/stored; echo
for side in base head; do
  port=$((18000 + RANDOM % 2000))
  env DATABASE_URL="$url" DISPATCH_AGENT_TOKEN=local DISPATCH_DEV_SIGNIN=1 DISPATCH_SERVER_URL=http://127.0.0.1:$port DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=$port PORT=$port DISPATCH_INSECURE_COOKIE=1 DISPATCH_NATS_DISABLED=1 $tmp/$side.bin > $tmp/$side.log 2>&1 &
  pid=$!
  for i in $(seq 60); do
    at=$(grep -oE '127\.0\.0\.1:[0-9]+' $tmp/$side.log | tail -1)
    [ -n "$at" ] && curl -sf http://$at/healthz > /dev/null && break; kill -0 $pid 2>/dev/null || break; sleep 1
  done
  echo "-- $side at ${at:-nowhere}"; [ -n "${at:-}" ] || tail -5 $tmp/$side.log | cut -c1-400
  for include in '' '?include=blocks'; do
    curl -s -H 'Authorization: Bearer local' "http://$at/api/v2/artifacts/$id/versions/$number$include" > $tmp/answer
    jq -r .markdown $tmp/answer > $tmp/text 2>/dev/null
    if cmp -s $tmp/text $tmp/stored; then same='the stored text'; else same='OTHER BYTES than the stored text'; fi
    echo "$side versions/$number$include: $same, $(jq '.blocks | length' $tmp/answer) blocks"; [ "$same" = 'the stored text' ] || head -c 300 $tmp/answer; echo
  done
  jq -rj '.markdown as $m | .blocks[0:3][] | ($m | explode | length | tostring) + " " + (.from|tostring) + "-" + (.to|tostring) + " " + .type + "\n"' $tmp/answer
  python3 - $tmp/answer <<'P' 2>/dev/null || true
import json,sys
d=json.load(open(sys.argv[1])); m=d["markdown"].encode()
print("each block's range starts with ::: and ends with :::", all(m[b["from"]:b["to"]].startswith(b":::") and m[b["from"]:b["to"]].rstrip().endswith(b":::") for b in d["blocks"]))
P
  kill $pid; wait $pid 2>/dev/null
done
psql "$dsn" -qc "drop database $db with (force)"; git worktree remove --force $tmp/base
