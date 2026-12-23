# Sourced only by prepare-case.sh after it verifies its disposable kubeconfig.

wait_fixture_health() {
  local origin=$1
  for ((i=0; i<120; i++)); do
    if curl --silent --fail --max-time 2 --cacert "$row/fixture-ca.pem" "$origin/healthz" >/dev/null 2>&1; then return; fi
    sleep 1
  done
  fail "backend $origin did not reach real /healthz"
}

record_backend_status() {
  kf get pod fence-proof-services fence-proof-proxy -o json 2>/dev/null |
    jq -r '
      .items[] | . as $pod | .spec.containers[] | .name as $name
      | ([ $pod.status.containerStatuses[]? | select(.name == $name) ][0] // null) as $status
      | if $status == null then [$name, "missing", "-"]
        elif $status.state.waiting then [$name, "waiting", $status.state.waiting.reason]
        elif $status.state.terminated then [$name, "terminated", $status.state.terminated.reason]
        elif $status.ready then [$name, "ready", "-"]
        else [$name, "unready", "-"] end
      | @tsv' >"$row/backend-status.tsv"
}

start_fence_backends() {
  local service section
  stage backend-trust
  openssl req -new -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=fence-proof-local-ca \
    -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign,cRLSign \
    -keyout "$row/ca.key" -out "$row/service-ca.pem" >/dev/null 2>&1
  cat "$row/service-ca.pem" "$row/kube-ca.pem" >"$row/fixture-ca.pem"
  kf create configmap fence-proof-trust --from-file="ca.pem=$row/fixture-ca.pem" >/dev/null
  stage backend-secrets
  for service in broker dispatch proxy; do
    openssl req -new -newkey rsa:2048 -nodes -subj "/CN=fence-proof-$service" \
      -keyout "$row/$service.key" -out "$row/$service.csr" >/dev/null 2>&1
    printf 'basicConstraints=critical,CA:FALSE\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:fence-proof-%s,IP:127.0.0.1\n' "$service" >"$row/$service.ext"
    openssl x509 -req -days 1 -CA "$row/service-ca.pem" -CAkey "$row/ca.key" -CAcreateserial \
      -in "$row/$service.csr" -extfile "$row/$service.ext" -out "$row/$service.crt" >/dev/null 2>&1
    kf create secret tls "fence-proof-$service-tls" --cert="$row/$service.crt" --key="$row/$service.key" >/dev/null
  done
  kf create secret generic fence-proof-nats-seeds --from-file="$row/nats/service.seed" \
    --from-file="$row/nats/issuer.seed" --from-file="$row/nats/xkey.seed" >/dev/null
  openssl rand -hex 32 >"$row/proxy-control.token"
  kf create secret generic fence-proof-proxy-control --from-file="token=$row/proxy-control.token" >/dev/null
  printf '{"secrets":[]}\n' >"$row/secrets.json"
  kf create secret generic fence-proof-postgres --from-file="password=$row/pg-password" >/dev/null
  kf create configmap fence-proof-broker-store --from-file="$row/secrets.json" >/dev/null
  printf 'create database proof_broker;\ncreate database proof_dispatch;\n' >"$row/init.sql"
  kf create configmap fence-proof-postgres-init --from-file="$row/init.sql" >/dev/null
  stage backend-config
  for section in broker dispatch; do
    jq -er --arg section "$section" '.[$section] | to_entries[] | "\(.key)=\(.value)"' "$row/backend-env.json" >"$row/$section.env"
    kf create configmap "fence-proof-$section-env" --from-env-file="$row/$section.env" >/dev/null
  done

  # Both verifiers read public discovery using normal HTTPS, without an API
  # bearer. Expose only the genuine public API documents on this new kind.
  stage backend-issuer-access
  k create clusterrole fence-proof-discovery --verb=get \
    --non-resource-url=/.well-known/openid-configuration --non-resource-url=/openid/v1/jwks >/dev/null
  k create clusterrolebinding fence-proof-discovery --clusterrole=fence-proof-discovery --user=system:anonymous >/dev/null
  stage backend-pods
  python3 "$kit/backend-workloads.py" backends "$ns" "$tree" | k create -f - >/dev/null
  python3 "$kit/backend-workloads.py" fault "$ns" "$tree" | k create -f - >/dev/null
  stage backend-readiness
  if ! kf wait --for=condition=Ready pod/fence-proof-services pod/fence-proof-proxy --timeout=150s; then
    record_backend_status || true
    fail 'backend Pods did not become ready'
  fi
  stage backend-forwards
  forward pod/fence-proof-services 18380 4341
  forward pod/fence-proof-services 18443 4342
  forward pod/fence-proof-services 18777 18777
  forward pod/fence-proof-services 15432 5432
  forward pod/fence-proof-proxy 18444 4340
  stage backend-health
  wait_fixture_health https://127.0.0.1:18380
  wait_fixture_health https://127.0.0.1:18443
  stage backend-seed
  local database
  for database in proof_broker proof_dispatch; do
    [ "$(pg -d "$database" -c 'select current_database()')" = "$database" ] || fail 'connected to the wrong database'
    printf 'postgres://postgres:%s@127.0.0.1:15432/%s?sslmode=disable\n' "$(<"$row/pg-password")" "$database" >"$row/$database.dsn"
  done
  pg -d proof_dispatch <<'SQL'
insert into people (email, name, member_kind) values ('fence-proof@example.invalid', 'Fixture Person', 'full');
insert into projects (key, name, default_assignee, owner) values
  ('PP', 'Fixture P', 'fence-proof@example.invalid', 'fence-proof@example.invalid'),
  ('QQ', 'Fixture Q', 'fence-proof@example.invalid', 'fence-proof@example.invalid');
SQL
  stage backend-front-door
  # A host-forward client and the listeners use only the TLS front door. Verify
  # the unauthenticated sign-in and the mint are not mounted on that door.
  for route in '/auth/_dev/signin?login=fence-proof@example.invalid' '/api/v1/me/agent-tokens'; do
    [ "$(curl --silent --show-error --max-time 5 --cacert "$row/fixture-ca.pem" -o /dev/null -w '%{http_code}' "https://127.0.0.1:18443$route")" = 404 ] ||
      fail 'fixture TLS frontend exposed a local identity route'
  done
}

create_fence_case_config() {
  local target pod name p_uid= q_uid=
  target=$(kf get pod -l app=fence-proof-target -o json | jq -er '.items | if length == 1 then .[0].metadata.name else error("expected one exact target Pod") end')
  kf exec "$target" -c listener -- cat /fixture-auth/broker >"$row/publisher-http.token"
  kf exec "$target" -c listener -- cat /fixture-auth/nats >"$row/wrong-dispatch-audience.token"
  pod=$(kf get pod -l app=fence-proof-survivor -o json | jq -er '.items | if length == 1 then .[0].metadata.name else error("expected one exact survivor Pod") end')
  kf exec "$pod" -c listener -- cat /fixture-auth/dispatch >"$row/dispatch-privacy.token"

  if [ "$transport" = nats ]; then
    python3 "$kit/backend-workloads.py" actors "$ns" "$tree" | k create -f - >/dev/null
    kf wait --for=condition=Ready pod/fence-proof-registrar pod/fence-proof-approver pod/fence-proof-actor-p pod/fence-proof-actor-q --timeout=90s
    for name in registrar approver; do
      kf exec "fence-proof-$name" -c identity -- cat /fixture-auth/broker >"$row/$name.token"
    done
    for name in actor-p actor-q; do
      kf exec "fence-proof-$name" -c identity -- cat /fixture-auth/enrol >"$row/$name-enrol.token"
      kf exec "fence-proof-$name" -c identity -- cat /fixture-auth/exchange >"$row/$name-exchange.token"
    done
    p_uid=$(kf get pod fence-proof-actor-p -o jsonpath='{.metadata.uid}')
    q_uid=$(kf get pod fence-proof-actor-q -o jsonpath='{.metadata.uid}')
    [ -n "$p_uid" ] && [ -n "$q_uid" ] && [ "$p_uid" != "$q_uid" ] || fail 'expected separate bound actor Pods'
  fi
  jq -n --arg p "$p_uid" --arg q "$q_uid" '
    def actor($name; $projects): {Session:("ses_"+$name), Projects:$projects};
    def pod($name; $project; $account; $uid): actor($name; [$project]) + {PodUID:$uid, PodAccount:$account};
    [actor("target_a"; ["PP","QQ"]), pod("target_b"; "PP"; "actor-p"; $p),
     actor("target_writer"; ["PP","QQ"]), pod("survivor_a"; "QQ"; "actor-q"; $q),
     pod("survivor_b"; "PP"; "actor-p"; $p), actor("survivor_writer"; ["PP","QQ"])]
  ' >"$row/actors.json"
  SSL_CERT_FILE="$row/fixture-ca.pem" LISTENER_FENCE_ACTOR_DIR="$row" LISTENER_FENCE_TRANSPORT="$transport" \
    "$bins/listenerfence-fixture" actors
  jq -e --arg row "$row" --arg kube "$config" --arg context "$context" --arg ns "$ns" --arg transport "$transport" --arg scenario "$scenario" '
    def side($port; $prefix): {
      Listener:("http://127.0.0.1:"+$port), Hub:"nats://127.0.0.1:14222",
      AuditSeedFile:($row+"/nats/observer.seed"), Project:"PP", OtherProject:"QQ",
      BrokerDatabaseURLFile:($row+"/proof_broker.dsn"), A:.[("ses_"+$prefix+"_a")],
      B:.[("ses_"+$prefix+"_b")], Writer:.[("ses_"+$prefix+"_writer")]};
    {Target:side("18081"; "target"), Survivor:side("18082"; "survivor"), Transport:$transport,
     Case:(if $scenario == "restart" or $scenario == "recipient-ack-red" then "graceful" else $scenario end),
     RestartBeforeFence:($scenario == "restart"), ControlURL:"https://127.0.0.1:18444",
     ControlTokenFile:($row+"/proxy-control.token"), PublisherHTTPTokenFile:($row+"/publisher-http.token"),
     DispatchURL:"https://127.0.0.1:18443", DispatchTokenFile:($row+"/dispatch-privacy.token"),
     DispatchDatabaseURLFile:($row+"/proof_dispatch.dsn"), Kubeconfig:$kube, Context:$context, Namespace:$ns,
     FencerPod:"fence-proof-fencer", FencerContainer:"fencer", FencerBroker:"https://fence-proof-broker", FencerToken:"/fixture-auth/broker"}
  ' "$row/credentials.json" >"$row/fixture.json"
}

check_fence_dispatch_front() {
  local code path method
  # This projected bearer is accepted by the real privacy-state route.
  # A missing bearer would be refused before the frontend's path allowlist.
  code=$(printf 'Authorization: Bearer %s\n' "$(<"$row/dispatch-privacy.token")" |
    curl --silent --show-error --max-time 5 --cacert "$row/fixture-ca.pem" \
      -H @- -o /dev/null -w '%{http_code}' 'https://127.0.0.1:18443/api/v2/projects/PP/privacy-state')
  [ "$code" = 200 ] || fail 'fixture front door refused the real privacy bearer'
  for method in GET POST; do
    if [ "$method" = GET ]; then
      path='/auth/_dev/signin?login=fence-proof@example.invalid'
    else
      path='/api/v1/me/agent-tokens'
    fi
    code=$(printf 'Authorization: Bearer %s\n' "$(<"$row/dispatch-privacy.token")" |
      curl --silent --show-error --max-time 5 --cacert "$row/fixture-ca.pem" \
        -X "$method" -H @- -o /dev/null -w '%{http_code}' "https://127.0.0.1:18443$path")
    [ "$code" = 404 ] || fail 'fixture TLS frontend forwarded a local identity route'
  done
}
