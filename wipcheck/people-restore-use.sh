#!/usr/bin/env bash
# people-restore-use.sh: the compiled command as an operator runs it, on a migrated database of its own, with right and wrong input
set -uo pipefail
export GOMAXPROCS=8
W=$(mktemp -d)
mkdir -p packages/envoy/cmd/zz-restored-stand
cat > packages/envoy/cmd/zz-restored-stand/main.go <<'GO'
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

func main() {
	st, err := store.Open(context.Background(), os.Args[1])
	if err != nil {
		panic(err)
	}
	defer st.Close()
	for _, sql := range os.Args[3:] {
		if _, err := st.Pool.Exec(context.Background(), sql); err != nil {
			panic(err)
		}
	}
	if os.Args[2] == "migrate" {
		if err := st.Migrate(context.Background()); err != nil {
			panic(err)
		}
	}
	fmt.Println("USE stand:", os.Args[2])
}
GO
go -C packages/envoy build -o "$W/broker" ./cmd/cipherd && go -C packages/envoy build -o "$W/stand" ./cmd/zz-restored-stand || exit 1
db="restored_use_$$"
"$W/stand" "$BROKER_TEST_DATABASE_URL" create "create database $db" || exit 1
url=$(python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$BROKER_TEST_DATABASE_URL" "$db")
"$W/stand" "$url" migrate || exit 1
cd "$W" || exit 1
key=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
printf '{"message":"person sign-in revocation relayed","person":"ada@example.com","signin":"x","thumbprint":"%s","tokens_ended":2}\n{"message":"person sign-in revocation relayed","person":"hopper@example.com","signin":"y","tokens_ended":0}\n' "$key" > revoked.jsonl
printf '{"message":"broker listening"}\n' > other.jsonl
use() {
  local want=$1; shift
  printf 'USE $ broker %s\n' "$*"
  env -i "${E[@]}" ./broker "$@" > out 2> err; local rc=$?
  sed 's/^/USE   out: /' out; sed -E 's#(postgres(ql)?://)[^@/ ]*@#\1...@#; s/^/USE   err: /' err
  printf 'USE   exit %d, want %d\n' "$rc" "$want"; [ "$rc" = "$want" ] || bad=1
}
bad=0
E=("BROKER_DATABASE_URL=$url")
use 2 end-restored-rights
use 2 end-restored-rights absent.jsonl
use 2 end-restored-rights other.jsonl
"$W/stand" "$url" fill "insert into browser_sessions (secret_hash, login, expires_at) values (sha256('cookie'), 'ada@example.com', now() + interval '1 hour')" \
  "insert into broker_serving (process, last_serving_at, not_serving_after) values ('example-broker-0', clock_timestamp(), interval '1 minute')" || exit 1
use 1 end-restored-rights revoked.jsonl
"$W/stand" "$url" lapse "update broker_serving set last_serving_at = clock_timestamp() - interval '2 minutes'" || exit 1
use 0 end-restored-rights revoked.jsonl
use 0 end-restored-rights revoked.jsonl
use 0 end-restored-rights --no-revoked-signins
E=()
use 2 end-restored-rights revoked.jsonl
E=("BROKER_DATABASE_URL=postgres://nobody@127.0.0.1:1/none?connect_timeout=2")
use 3 end-restored-rights revoked.jsonl
use 2 end-restored-right revoked.jsonl
printf 'USE_EXIT %d\n' "$bad"; exit "$bad"
