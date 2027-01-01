#!/usr/bin/env bash
# people-accounts-server.sh COMMAND...: runs COMMAND with the NATS server of go.mod changed by SERVER_CHANGE, which the caller
# has to give from outside (gzip, then base64), with SERVER_SUMS, the sha256sum list of the files it changes (base64).
# It runs nothing if the change is missing, does not apply whole, or leaves one file with another sum.
stop() { echo "people-accounts-server.sh: $1; no test ran" >&2; exit 90; }
[ -n "$SERVER_CHANGE" ] && [ -n "$SERVER_SUMS" ] || stop "SERVER_CHANGE or SERVER_SUMS is missing"
root=$PWD; m=github.com/nats-io/nats-server/v2; w=$(mktemp -d) || stop "no directory"
(cd packages/envoy && go mod download "$m") || stop "the server's module is not there"
from=$(cd packages/envoy && go list -m -f '{{.Dir}}' "$m") && [ -d "$from" ] || stop "the server's module has no directory"
cp -r "$from" "$w/server" && chmod -R u+w "$w/server" || stop "the copy failed"
base64 -d <<<"$SERVER_CHANGE" | gunzip > "$w/change" && [ -s "$w/change" ] || stop "the change cannot be read"
base64 -d <<<"$SERVER_SUMS" > "$w/sums" && [ -s "$w/sums" ] || stop "the sums cannot be read"
(cd "$w/server" && git apply --whitespace=nowarn "$w/change") || stop "the change does not apply whole"
[ "$(grep -c '^+++ ' "$w/change")" = "$(wc -l < "$w/sums")" ] || stop "the sums and the change name another number of files"
(cd "$w/server" && sha256sum --strict -c "$w/sums") || stop "a changed file has another sum"
sed "s#^\t\./#\t$root/#" go.work > "$w/go.work" && cp go.work.sum "$w/go.work.sum" || stop "the workspace cannot be copied"
echo "replace $m => $w/server" >> "$w/go.work"; export GOWORK="$w/go.work"
seen=$(cd packages/envoy && go list -m -f '{{.Replace.Path}}' "$m"); [ "$seen" = "$w/server" ] || stop "go takes the server from $seen"
echo "server under test: $(cd packages/envoy && go run "$m" --version), changed from outside, sums $(sha256sum < "$w/sums" | cut -c1-16)"
"$@"
