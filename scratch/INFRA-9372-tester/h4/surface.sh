#!/usr/bin/env bash
# Tester's throwaway: drive a head build of cmd/dispatch over HTTP on the guard, an owned comment and the
# no-route answer; then apply the guard-off control ($RT_INPUTS/guardoff.patch), build again and drive the
# same requests on a fresh database. Runs on a build Job at the repository root.
set -u
printf "\nSURFACE HEAD "; git rev-parse HEAD
root=$PWD
BASE="${DISPATCH_TEST_DATABASE_URL:-postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable}"
dsn_of() { python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$BASE" "$1"; }

mismatches=0
obs() { # name got want
  if [ "$2" = "$3" ]; then printf "OBS %s got=%s OK\n" "$1" "$2"; else printf "OBS %s got=%s want=%s MISMATCH\n" "$1" "$2" "$3"; mismatches=$((mismatches+1)); fi
}

run_round() { # label db port
  local label=$1 db=$2 port=$3 home url
  mismatches=0
  printf "\n=== ROUND %s\n" "$label"
  (cd "$root/packages/envoy" && go build -o "/tmp/dispatch-$label" ./cmd/dispatch) || { echo "BUILD FAILED $label"; return 3; }
  psql "$BASE" -qc "create database $db" || return 3
  home=$(mktemp -d); mkdir -p "$home/web"; agent_token=$(python3 -c 'import secrets; print(secrets.token_hex(16))')
  env -i PATH="$PATH" HOME="$home" XDG_CONFIG_HOME="$home" XDG_DATA_HOME="$home" TMPDIR=/tmp \
    DATABASE_URL="$(dsn_of "$db")" DISPATCH_AGENT_TOKEN="$agent_token" DISPATCH_IDENTITY=header:X-Dispatch-User \
    DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$port" DISPATCH_WEB_DIST="$home/web" \
    DISPATCH_NATS_DISABLED=1 "/tmp/dispatch-$label" > "/tmp/dispatch-$label.log" 2>&1 &
  local pid=$!
  url="http://127.0.0.1:$port"
  for _ in $(seq 180); do curl -fsS -o /dev/null "$url/healthz" 2>/dev/null && break; sleep 1; done
  curl -fsS -o /dev/null "$url/healthz" || { echo "NOT HEALTHY $label"; tail -40 "/tmp/dispatch-$label.log"; kill $pid; return 3; }

  local A=(-H "X-Dispatch-User: alice" -H "Content-Type: application/json")
  req() { curl -sS -o /tmp/body -D /tmp/head -w '%{http_code}' "$@"; }
  code_of() { python3 -c 'import json; print(json.load(open("/tmp/body")).get("code",""))' 2>/dev/null; }

  obs project "$(req "${A[@]}" -X POST "$url/api/v1/projects" -d '{"key":"SURF","name":"Surface"}')" 201
  obs issue "$(req "${A[@]}" -X POST "$url/api/v1/issues" -d '{"project":"SURF","title":"Surface issue"}')" 201
  issue=$(python3 -c 'import json; print(json.load(open("/tmp/body"))["key"])')
  obs owned-create "$(req "${A[@]}" -X POST "$url/api/v1/issues/$issue/comments" -d '{"body":"Owned marker Heronfield."}')" 201
  owned=$(python3 -c 'import json; print(json.load(open("/tmp/body"))["id"])')
  obs owned-get "$(req "${A[@]}" "$url/api/v1/comments/$owned")" 200
  grep -q Heronfield /tmp/body && obs owned-get-text yes yes || obs owned-get-text no yes

  psql "$(dsn_of "$db")" -qc "alter table comments drop constraint if exists comments_one_owner" || return 3
  ownerless=$(psql "$(dsn_of "$db")" -qtAc "insert into comments (id, issue_key, artifact_id, author, body) select gen_random_uuid(), null, null, author, 'Ownerless marker Quillmere.' from comments where id = '$owned' returning id")
  echo "ownerless id: $ownerless"

  got=$(req "${A[@]}" "$url/api/v1/comments/$ownerless"); obs ownerless-get-v1 "$got $(code_of)" "403 THREAD_FORBIDDEN"
  grep -q Quillmere /tmp/body && obs ownerless-get-v1-text leaked none || obs ownerless-get-v1-text none none
  got=$(req "${A[@]}" -X PUT "$url/api/v2/comments/$ownerless/state" -d '{"state":"open"}'); obs ownerless-state-v2 "$got $(code_of)" "403 THREAD_FORBIDDEN"
  got=$(req "${A[@]}" -X PATCH "$url/api/v1/comments/$ownerless" -d '{"body":"An edit."}'); obs ownerless-patch-v1 "$got $(code_of)" "403 THREAD_FORBIDDEN"
  got=$(req "${A[@]}" -X DELETE "$url/api/v1/comments/$ownerless"); obs ownerless-delete-v1 "$got $(code_of)" "403 THREAD_FORBIDDEN"
  body_after=$(psql "$(dsn_of "$db")" -qtAc "select body || '|' || (deleted_at is null) from comments where id = '$ownerless'")
  obs ownerless-row-unchanged "$body_after" "Ownerless marker Quillmere.|t"
  got=$(req -H "Content-Type: application/json" "$url/api/v1/comments/$ownerless"); obs ownerless-no-credential "$got" 401
  got=$(req "${A[@]}" "$url/api/v1/comments/$(python3 -c 'import uuid; print(uuid.uuid4())')"); obs absent-id "$got" 404
  got=$(req "${A[@]}" -X PATCH "$url/api/v1/comments/$owned" -d '{"body":"Owned marker Heronfield, edited."}'); obs owned-patch "$got" 200

  got=$(req "${A[@]}" "$url/api/v1/does-not-exist"); obs noroute-v1 "$got $(code_of) $(grep -ic '^connection: close' /tmp/head)" "404 NOT_FOUND 1"
  got=$(req "${A[@]}" "$url/api/v2/does-not-exist"); obs noroute-v2 "$got $(code_of) $(grep -ic '^connection: close' /tmp/head)" "404 NO_ROUTE 1"
  got=$(curl -sS -o /dev/null -o /dev/null -w '%{http_code}:%{num_connects} ' "${A[@]}" "$url/api/v1/does-not-exist" "$url/api/v1/does-not-exist"); obs noroute-reconnects "$got" "404:1 404:1 "
  got=$(curl -sS -o /dev/null -o /dev/null -w '%{http_code}:%{num_connects} ' "${A[@]}" "$url/api/v1/comments/$owned" "$url/api/v1/comments/$owned"); obs served-keepalive "$got" "200:1 200:0 "

  printf "=== ROUND %s MISMATCHES=%s\n" "$label" "$mismatches"
  kill $pid; wait $pid 2>/dev/null
}

run_round head surface_head 18093
git apply "$RT_INPUTS/guardoff.patch" || { echo "APPLY FAILED"; exit 3; }
git diff --stat
run_round guardoff surface_guardoff 18094
git apply -R "$RT_INPUTS/guardoff.patch"
