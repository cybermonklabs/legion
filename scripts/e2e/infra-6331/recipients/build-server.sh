#!/usr/bin/env bash
# c-write-recipients (INFRA-6331): build envoy-dispatch from the checkout, each server mutant the
# controls need (a go build -overlay of one changed copy of one source file, api/core/write_recipients.go
# unless the mutant names another), and natsd.
# Run at the repository root. RECEIVER_BIN_ROOT names the output directory (bin/, mut/).
# Each mutant's pattern must occur exactly once at the checkout, or the build stops (exit 9).
set -euo pipefail
out=${RECEIVER_BIN_ROOT:?}
mkdir -p "$out/bin" "$out/mut"
root=$(pwd)
f=packages/envoy/internal/dispatch/api/core/write_recipients.go
git rev-parse HEAD | tee "$out/head.txt"
go version | tee "$out/go-version.txt"
sha256sum "$f" | tee "$out/source.sha256"
mutate() { # name from to [file]
  local name=$1 from=$2 to=$3 file=${4:-$f} src count new
  src=$(<"$file")
  count=$(grep -cF -- "$from" "$file" || true)
  [ "$count" = 1 ] || { echo "MUTANT $name: pattern count $count, want 1" >&2; exit 9; }
  new=${src/"$from"/"$to"}
  printf '%s\n' "$new" >"$out/mut/$name.go"
  diff -u "$file" "$out/mut/$name.go" >"$out/mut/$name.diff" || true
  printf '{"Replace":{"%s":"%s"}}\n' "$root/$file" "$out/mut/$name.go" >"$out/mut/$name.overlay.json"
  echo "MUTANT $name diff:"
  cat "$out/mut/$name.diff"
}
# A server that leaves the recipients out of its answer to an object write.
mutate no-recipients 'WriteJSON(w.ResponseWriter, status, RecipientJSON{Body: encoded, Recipients: recipients})' \
  'WriteJSON(w.ResponseWriter, status, body)'
# A server that omits a session whose interest Envoy says the event's subject reaches.
mutate omit-subscriber 'add(model.WriteRecipient{Kind: "session", ID: interest.SessionID, State: "subscribed"})' \
  '_ = interest'
# A server that names every session with any interest, whatever subject the event went on.
mutate extra-interest 'interests, err := s.Deps.Envoy.ListInterests(limited, subject)' \
  'interests, err := s.Deps.Envoy.ListInterests(limited, "")'
# A server that wraps every object answer as {value, write_recipients}, a form the older command never asked for.
mutate wrap-object 'WriteJSON(w.ResponseWriter, status, RecipientJSON{Body: encoded, Recipients: recipients})' \
  'WriteJSON(w.ResponseWriter, status, writeValueResponse{Value: json.RawMessage(encoded), writeRecipientFields: writeRecipientFields{Recipients: recipients}})'
# A server that reads each comment delivery attempt without its session: a role is named without the holder Dispatch knows.
mutate no-holder 'select target, session_id, state, attempt, delivery from comment_deliveries where comment_id = $1' \
  'select target, null::text, state, attempt, delivery from comment_deliveries where comment_id = $1'
# A server that delivers a role mention but writes no holder into the delivery record: the listener
# resolves and sends to the role's holder, and comment_deliveries.session_id stays empty ($11 stays
# referenced, through nullif, so PostgreSQL can still type the parameter).
mutate record-no-holder 'session_id = case when $10::boolean then $11::text else d.session_id end,' \
  'session_id = case when $10::boolean then nullif($11::text, $11::text) else d.session_id end,' \
  packages/envoy/internal/dispatch/api/conversations/relay_comment_intent.go
cd packages/envoy
start=$(date -u +%s)
go build -o "$out/bin/envoy-dispatch" ./cmd/dispatch
echo "BUILD head $(($(date -u +%s) - start))s"
for name in no-recipients omit-subscriber extra-interest wrap-object no-holder record-no-holder; do
  start=$(date -u +%s)
  go build -overlay "$out/mut/$name.overlay.json" -o "$out/bin/envoy-dispatch-$name" ./cmd/dispatch
  echo "BUILD $name $(($(date -u +%s) - start))s"
done
go build -o "$out/bin/natsd" ./internal/testnats/cmd/natsd
cd "$out/bin"
sha256sum -- * | tee "$out/binaries.sha256"
go version -m "$out/bin/envoy-dispatch" | awk 'NR <= 20' >"$out/envoy-dispatch.version-m.txt"
echo BUILD_DONE
