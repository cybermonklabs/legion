# shellcheck shell=bash disable=SC2154,SC2034

answer_browser_broker_start() {
  local issuer port log=$evidence/logs/answer_broker.log
  local dispatch_account=system:serviceaccount:answer-proof:dispatch
  local listener_account=system:serviceaccount:answer-proof:listener
  local daemon=system:serviceaccount:answer-proof:daemon-${project,,}
  local worker=system:serviceaccount:answer-proof:worker-${project,,}
  local ready_pattern='broker listening.*"addr":"127\.0\.0\.1:'
  start_with_settings answer_broker_issuer -- "$bin/dev-oidc-issuer" \
    --token "answer-proof-broker=$dispatch_account=$work/broker-dispatch" \
    --token "answer-proof-broker=$listener_account=$work/broker-listener" \
    --token "answer-proof-exchange=$daemon=$work/broker-daemon" \
    --token "answer-proof-broker=$daemon=$work/broker-registrar" \
    --token "answer-proof-exchange=$worker=$work/broker-worker-exchange" \
    --token "answer-proof-broker=$worker=$work/broker-worker"
  await_start answer_broker_issuer "$answer_broker_issuer_pid" 60 'the test broker issuer' \
    grep -q 'issuer listening url=' "$evidence/logs/answer_broker_issuer.log"
  issuer=$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' "$evidence/logs/answer_broker_issuer.log")
  [[ $issuer =~ ^http://127\.0\.0\.1:[1-9][0-9]*$ ]] || fail 'the broker test issuer did not report a loopback URL'
  printf '%s\n' '{"secrets":[]}' >"$work/broker-secrets.json"
  start_with_settings answer_broker \
    "BROKER_DATABASE_URL=$pg_base/answer_broker?sslmode=disable" \
    BROKER_LISTEN_ADDR=127.0.0.1:0 BROKER_PUBLIC_URL=http://127.0.0.1:0 BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 \
    BROKER_DRAIN_SECONDS=0 BROKER_SIGNIN=off BROKER_SECRETS_STORE=memory BROKER_SECRETS_PREFIX=answer-proof/ \
    "BROKER_MEMORY_SECRETS_FILE=$work/broker-secrets.json" \
    "BROKER_K8S_OIDC_ISSUER=$issuer" BROKER_K8S_OIDC_AUDIENCE=answer-proof-broker \
    BROKER_EXCHANGE_K8S_AUDIENCE=answer-proof-exchange "BROKER_API_ACCOUNTS=dispatch=$dispatch_account listener=$listener_account" \
    "BROKER_EXCHANGE_ACCOUNTS=$daemon=$project=smoke@example.test=legion-daemon:$project $worker=$project=smoke@example.test" \
    "BROKER_POD_REGISTRARS=$daemon=$worker" "BROKER_SERVICE_LOGINS=legion-daemon=$daemon" -- "$bin/cipherd"
  await_start answer_broker "$answer_broker_pid" 120 'cipherd to report its port' \
    report_port "$log" "$ready_pattern"
  port=$(report_port "$log" "$ready_pattern") || fail 'cipherd did not report its port'
  answer_broker_url=http://127.0.0.1:$port
  await_start answer_broker "$answer_broker_pid" 30 'cipherd health check' \
    curl -fsS --max-time 5 -o /dev/null "$answer_broker_url/healthz"
  await_start answer_broker "$answer_broker_pid" 30 'cipherd token exchange and project registrar' \
    jq -Rse 'split("\n") | map(fromjson?) |
      any(.[]; .message == "token exchange" and .state == "on" and .kubernetes == true) and
      any(.[]; .message == "pod-session registrars" and .entries == 1) and
      all(.[]; .message != "pod-session registrar cannot log in")' "$log"
}

answer_browser_broker_register() {
  local session=$1 record
  record=$({ printf 'Authorization: Bearer '; cat "$work/broker-registrar"; printf '\n'; } |
    curl -fsS --max-time 10 -H @- -H 'Content-Type: application/json' \
      --data-binary @/dev/fd/3 "$answer_broker_url/v1/oauth/exchange/pod-sessions" \
      3< <(jq -cn --rawfile token "$work/broker-worker" --arg session "$session" \
        '{session:$session, pod_token:($token | rtrimstr("\n"))}')) ||
    fail "cipherd refused the registration of $session for $project; see answer_broker.log"
  jq -ce --arg session "$session" --arg project "$project" '
    select(.session == $session and (.pod_uid | strings | length > 0) and (.expires_at | strings | length > 0))
    | {project: $project, session, pod_uid, expires_at}
  ' <<<"$record" >>"$evidence/broker-registrations.jsonl" ||
    fail "cipherd did not record $session for $project"
}
