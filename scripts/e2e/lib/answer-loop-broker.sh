# shellcheck shell=bash disable=SC2154 # work, evidence and project are the caller's
# The proof runs this checkout's real cipherd. Only the Kubernetes token issuer is a fixture:
# it supplies the projected identities a tmux rig cannot get from a kubelet.
answer_broker_pid=
answer_broker_issuer_pid=
answer_broker_url=
answer_broker_dispatch_env=()

# The replacement is outside the checkout. Change only the predicate in resolveAnswers;
# an absent, moved or duplicated predicate must stop the fixture build.
answer_broker_overlay() {
  local source=$1 dir=$2 replacement=$2/answers-fixture.go
  awk '
    /^func resolveAnswers\(/ { in_resolve = 1 }
    /^}/ { in_resolve = 0 }
    $0 == "\tif cfg.DispatchTokenBroker && cfg.Runtime.Name == \"tmux\" {" {
      matches++
      if (in_resolve) {
        matched_resolve++
        $0 = "\tif false && " substr($0, 5)
      }
    }
    { print }
    END { if (matches != 1 || matched_resolve != 1) exit 1 }
  ' "$source" >"$replacement" || {
    printf '%s\n' "answer broker overlay: expected exactly one tmux broker gate in resolveAnswers ($source)" >&2
    return 1
  }
  jq -cn --arg source "$source" --arg replacement "$replacement" \
    '{Replace: {($source): $replacement}}' >"$dir/overlay.json"
}

answer_broker_ready() {
  # The fixture registers with the primary broker audience, not a second audience.
  jq -Rse --argjson pairs "$2" '
    (split("\n") | map(fromjson?)) as $lines
    | any($lines[]; .message == "token exchange" and .state == "on" and .kubernetes == true)
      and any($lines[]; .message == "pod-session registrars" and .entries == $pairs)
      and all($lines[]; .message != "pod-session registrar cannot log in")
  ' "$1" >/dev/null
}

answer_broker_start() {
  local store_name key daemon worker issuer port pairs=0 account=system:serviceaccount:answer-proof:dispatch
  local log=$evidence/logs/answer_broker.log
  local ready_pattern='broker listening.*"addr":"127\.0\.0\.1:'
  local accounts='' registrars='' logins=''
  local -a identity_args=(--token "answer-proof-broker=$account=$work/broker-dispatch")
  for store_name in $stores a13; do
    case "$store_name" in
      files | postgres) key="AL${store_name:0:1}$run_tag"; key=${key^^} ;;
      a13) key=A13B$run_tag ;;
      *) fail "unknown answer proof store: $store_name" ;;
    esac
    daemon=system:serviceaccount:answer-proof:daemon-${key,,}
    worker=system:serviceaccount:answer-proof:worker-${key,,}
    accounts+=" $daemon=$key=smoke@example.test=legion-daemon:$key $worker=$key=smoke@example.test"
    registrars+=" $daemon=$worker"
    logins+=" legion-daemon=$daemon"
    pairs=$((pairs + 1))
    identity_args+=(--token "answer-proof-exchange=$daemon=$work/broker-daemon-$key"
      --token "answer-proof-broker=$daemon=$work/broker-registrar-$key"
      --token "answer-proof-broker=$worker=$work/broker-worker-$key")
  done
  start_with_settings answer_broker_issuer -- "$work/bin/dev-oidc-issuer" "${identity_args[@]}"
  await_start answer_broker_issuer "$answer_broker_issuer_pid" 60 'the broker test issuer' \
    grep -q 'issuer listening url=' "$evidence/logs/answer_broker_issuer.log"
  issuer=$(sed -n 's/.*issuer listening url=\([^ ]*\).*/\1/p' "$evidence/logs/answer_broker_issuer.log")
  [ -s "$work/broker-dispatch" ] && [ -n "$issuer" ] || fail 'the broker test issuer wrote no Dispatch account token or URL'
  printf '%s\n' '{"secrets":[]}' >"$work/broker-secrets.json"
  start_with_settings answer_broker \
    "BROKER_DATABASE_URL=postgres://postgres@127.0.0.1:$port_pg/answer_broker?sslmode=disable" \
    BROKER_LISTEN_ADDR=127.0.0.1:0 BROKER_PUBLIC_URL=http://127.0.0.1:0 BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 \
    BROKER_DRAIN_SECONDS=0 BROKER_SIGNIN=off BROKER_SECRETS_STORE=memory BROKER_SECRETS_PREFIX=answer-proof/ \
    "BROKER_MEMORY_SECRETS_FILE=$work/broker-secrets.json" \
    "BROKER_K8S_OIDC_ISSUER=$issuer" BROKER_K8S_OIDC_AUDIENCE=answer-proof-broker \
    BROKER_EXCHANGE_K8S_AUDIENCE=answer-proof-exchange "BROKER_API_ACCOUNTS=dispatch=$account" \
    "BROKER_EXCHANGE_ACCOUNTS=${accounts# }" "BROKER_POD_REGISTRARS=${registrars# }" \
    "BROKER_SERVICE_LOGINS=${logins# }" -- "$work/branch/envoy-broker"
  await_start answer_broker "$answer_broker_pid" 120 'cipherd to report its port' \
    report_port "$log" "$ready_pattern"
  port=$(report_port "$log" "$ready_pattern") || fail 'cipherd did not report its port'
  answer_broker_url=http://127.0.0.1:$port
  await_start answer_broker "$answer_broker_pid" 30 'cipherd health check' \
    curl -fsS --max-time 5 -o /dev/null "$answer_broker_url/healthz"
  await_start answer_broker "$answer_broker_pid" 30 'cipherd token exchange and all registrar accounts' \
    answer_broker_ready "$log" "$pairs"
  # Consumed by answer-loop.sh when it starts Dispatch.
  # shellcheck disable=SC2034
  answer_broker_dispatch_env=("DISPATCH_AGENT_SECRETS_URL=$answer_broker_url"
    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$work/broker-dispatch")
  note "controlled fixture: real cipherd at $answer_broker_url, with $pairs project registrar pairs and Kubernetes token exchange on"
}

# The fixture registrar registers the actual session ID returned by Legion. The worker's signed,
# pod-bound identity records the account and issuer in the permanent registration. The tmux panes
# use the scratch Dispatch bearer; the daemon later trades its own identity for a delegation.
answer_broker_register() {
  [ "$mode" = workflow ] || return 0
  local session=$1 record
  [ -n "$session" ] && [ "$session" != null ] || fail 'cannot register a missing answer session ID'
  record=$({ printf 'Authorization: Bearer '; cat "$work/broker-registrar-$project"; printf '\n'; } |
    curl -fsS --max-time 10 -H @- -H 'content-type: application/json' \
      --data-binary @"/dev/fd/3" "$answer_broker_url/v1/oauth/exchange/pod-sessions" \
      3< <(jq -cn --rawfile token "$work/broker-worker-$project" --arg session "$session" \
        '{session:$session, pod_token:($token | rtrimstr("\n"))}')) ||
    fail "cipherd refused the registration of $session for $project; see answer_broker.log"
  jq -ce --arg session "$session" --arg project "$project" --arg store "$store" '
    select(.session == $session and (.pod_uid | strings | length > 0) and (.expires_at | strings | length > 0))
    | {project: $project, store: $store, session, pod_uid, expires_at}
  ' <<<"$record" >>"$evidence/broker-registrations.jsonl" ||
    fail "cipherd did not record $session for $project"
  note "cipherd registered $session with the daemon account for $project"
}
