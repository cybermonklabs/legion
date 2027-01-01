#!/usr/bin/env bash
# people-reconcile-use.sh: broker reconcile-service-ends as an operator runs it, on two migrated databases of its own, with right and wrong input
set -uo pipefail
export GOMAXPROCS=8
W=$(mktemp -d)
mkdir -p packages/envoy/cmd/zz-reconcile-stand
cat > packages/envoy/cmd/zz-reconcile-stand/main.go <<'GO'
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

func main() {
	st, err := store.Open(context.Background(), os.Args[1])
	if err != nil {
		panic(err)
	}
	defer st.Close()
	for _, sql := range os.Args[3:] {
		if os.Args[2] == "read" {
			break
		}
		if _, err := st.Pool.Exec(context.Background(), sql); err != nil {
			panic(err)
		}
	}
	if os.Args[2] == "migrate" {
		if err := st.Migrate(context.Background()); err != nil {
			panic(err)
		}
	}
	if os.Args[2] == "migrate-login" {
		login, err := logindb.Open(context.Background(), "BROKER_NATS_LOGIN_DATABASE_URL", os.Args[1], time.Minute)
		if err != nil {
			panic(err)
		}
		if err := login.Migrate(context.Background()); err != nil {
			panic(err)
		}
	}
	if os.Args[2] == "read" {
		rows, err := st.Pool.Query(context.Background(), os.Args[3])
		if err != nil {
			panic(err)
		}
		for rows.Next() {
			values, _ := rows.Values()
			fmt.Println("USE   row:", values)
		}
		return
	}
	fmt.Println("USE stand:", os.Args[2])
}
GO
go -C packages/envoy build -o "$W/broker" ./cmd/cipherd && go -C packages/envoy build -o "$W/stand" ./cmd/zz-reconcile-stand || exit 1
urlof() { python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/"+sys.argv[2])))' "$BROKER_TEST_DATABASE_URL" "$1"; }
a="reconcile_use_broker_$$" b="reconcile_use_login_$$" c="reconcile_use_empty_$$"
"$W/stand" "$BROKER_TEST_DATABASE_URL" create "create database $a" "create database $b" "create database $c" || exit 1
broker=$(urlof "$a") login=$(urlof "$b") empty=$(urlof "$c")
"$W/stand" "$broker" migrate && "$W/stand" "$login" migrate-login || exit 1
cd "$W" || exit 1
printf 'secret\n' > signin-secret; chmod 600 signin-secret
S=(BROKER_SECRETS_KMS_KEY_ARN=arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab BROKER_SECRETS_PREFIX=example/agent-secrets/ BROKER_SIGNIN_ISSUER=https://signin.example BROKER_SIGNIN_CLIENT_ID=broker-client "BROKER_SIGNIN_CLIENT_SECRET_FILE=$W/signin-secret" BROKER_SIGNIN_DOMAIN=example.com BROKER_LISTEN_ADDR=127.0.0.1:0 BROKER_PUBLIC_URL=http://127.0.0.1:9)
use() {
  local want=$1; shift
  printf 'USE $ broker %s\n' "$*"
  env -i "${S[@]}" "${E[@]}" ./broker "$@" > out 2> err; local rc=$?
  sed 's/^/USE   out: /' out; grep -v '"severity":"INFO"' err | sed -E 's#(postgres(ql)?://)[^@/ ]*@#\1...@#; s/^/USE   err: /'
  printf 'USE   exit %d, want %d\n' "$rc" "$want"; [ "$rc" = "$want" ] || bad=1
}
ends() { printf 'USE the ends at the login:\n'; "$W/stand" "$login" read "select kind, record, ended_at::text, reason from nats_ended order by 1, 2"; printf 'USE the ends at the broker:\n'; "$W/stand" "$broker" read "select kind, record, ended_at::text, reason from service_ends order by 1, 2"; printf 'USE connections to cut:\n'; "$W/stand" "$login" read "select kind, record, cause from nats_cuts order by number"; }
bad=0
E=("BROKER_DATABASE_URL=$broker" "BROKER_NATS_LOGIN_DATABASE_URL=$login")
use 2 reconcile-service-ends now
use 0 reconcile-service-ends
"$W/stand" "$login" fill "insert into nats_ended (kind, record, ended_at, reason, ended_by) values ('pod', 'pod-of-the-login', '2026-05-01 10:00Z', 'its token leaked', 'ada'), ('service', 'pool@example.com', '2026-05-01 10:00Z', 'first', 'ada')" || exit 1
"$W/stand" "$broker" fill "insert into service_ends (kind, record, ended_at, reason, ended_by) values ('pod', 'pod-of-the-broker', '2026-05-02 10:00Z', 'its token leaked', 'ada'), ('service', 'pool@example.com', '2026-05-03 10:00Z', 'second', 'ada')" \
  "insert into launcher_credentials select (jsonb_populate_record(null::launcher_credentials, jsonb_build_object('id', gen_random_uuid(), 'host', 'example-host', 'service', 'example-daemon', 'key_thumbprint', 'tp', 'public_jwk', '{}'::jsonb, 'created_at', now(), 'expires_at', now() + interval '1 hour', 'pod_uid', 'pod-of-the-login', 'subject', 'system:serviceaccount:example-ns:example-daemon'))).*" || exit 1
use 0 reconcile-service-ends
ends
use 0 reconcile-service-ends
"$W/stand" "$login" refuse "insert into nats_ended (kind, record, ended_at, reason, ended_by) values ('pod', 'refused', '2026-05-04 10:00Z', 'its token leaked', 'ada'), ('pod', 'taken', '2026-05-04 10:00Z', 'its token leaked', 'ada')" || exit 1
"$W/stand" "$broker" refuse "alter table service_ends add constraint refused check (record <> 'refused')" || exit 1
use 1 reconcile-service-ends
"$W/stand" "$broker" allow "alter table service_ends drop constraint refused" || exit 1
use 0 reconcile-service-ends
E=("BROKER_DATABASE_URL=$broker" "BROKER_NATS_LOGIN_DATABASE_URL=$empty")
use 3 reconcile-service-ends
E=("BROKER_DATABASE_URL=$broker" "BROKER_NATS_LOGIN_DATABASE_URL=postgres://nobody@127.0.0.1:1/none?connect_timeout=2")
use 3 reconcile-service-ends
E=("BROKER_DATABASE_URL=postgres://nobody@127.0.0.1:1/none?connect_timeout=2")
use 3 reconcile-service-ends
E=("BROKER_DATABASE_URL=$broker" "BROKER_NATS_LOGIN_DATABASE_URL=$login$([[ $login == *\?* ]] && echo '&' || echo '?')search_path=one,two")
use 2 reconcile-service-ends
E=()
use 2 reconcile-service-ends
printf 'USE_EXIT %d\n' "$bad"; exit "$bad"
