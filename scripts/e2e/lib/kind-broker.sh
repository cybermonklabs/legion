# shellcheck shell=bash
# shellcheck disable=SC2154 # kind_node and kind_cluster are lib/kind-sandbox.sh's, which the caller sources first.
# The secrets broker of a kind proof: packages/dispatch/e2e/fake-broker.ts, whose pod exchange
# (packages/dispatch/e2e/fake-broker-exchange.ts) serves the daemon's registrations of its pods'
# sessions and each pod's trade of its exchange identity, and whose launcher routes
# (packages/dispatch/e2e/fake-broker-launcher.ts) serve the daemon's token login and its
# enrolments of its pods' keys, run in the proof's kind cluster over https under a CA of the run's
# own. The daemon on dispatch_token_broker trades its own Dispatch token at its driver's broker, as
# every proof's daemon does; this broker is its runtime.kubernetes.agent_secrets. Sourced by the
# entry script after lib/kind-sandbox.sh, never run. The entry script defines `note MESSAGE` and
# `fail MESSAGE` before it calls a function here.
#
# kind_broker_start ROOT WORK IMAGE, after kind_sandbox_load_image IMAGE and
# kind_sandbox_internal_kubeconfig: bundles the fake with bun from the checkout ROOT (installing its
# packages first), makes the run's CA and a server certificate for the node's address on the kind
# network with openssl, and runs the bundle on IMAGE's bun (the worker image, which the node already
# holds) as the Deployment fake-broker of the namespace legion-broker, behind the NodePort Service
# fake-broker on kind_broker_node_port, so the daemon in its container on the kind network and the
# pods reach it at one address. It makes the ServiceAccounts legion-daemon and legion-worker in the
# legion namespace, and writes a token the cluster issues legion-daemon for the broker's audience,
# the daemon's own, which logs in and registers pods: an hour long, since the broker refuses a token
# that lives longer, and written again every 20 minutes for as long as the entry script runs, as a
# kubelet renews a projected token. It puts the CA in WORK/broker/ca/ca.pem and in the legion
# namespace's ConfigMap legion-broker-ca, which every pod mounts (role_profile_config_test.go's
# kindBroker), and every pod runs as legion-worker (kindBrokerPodAccount there); checks the broker
# answers over https under the CA and refuses a client without it; and sets kind_broker_url,
# kind_broker_ca_dir (the directory SSL_CERT_DIR names for the daemon) and kind_broker_token_file.
# kind_broker_registrations prints how many registrations the broker wrote, read from its log.
# kind_broker_logs FILE writes the broker's log to FILE; nothing before kind_broker_start.

kind_broker_namespace=legion-broker
kind_broker_node_port=30443
# The broker's audiences: runtime.kubernetes.agent_secrets' default audience, of the daemon's own
# token and of the pod token a registration carries, and the exchange_audience the proofs' files
# name (kindBrokerExchangeAudience), of the token each pod trades.
kind_broker_audience=cipher
kind_broker_exchange_audience=legion-broker-exchange
# The daemon's account, which logs in as legion-daemon and registers, and the account every pod of
# the proofs runs as (kindBrokerPodAccount), which legion-daemon launches and which trades. A
# namespace's default account would do neither: the broker refuses it in every setting, since every
# pod of the namespace that names no account runs as it. Its one exchange entry names the project
# KIND. Only the Dispatch of upgrade-row-kind.sh reads back a token a pod trades, at this broker,
# and every write a pod makes there (a Send's acceptance, its receipts, its replies and its held
# reports) is its session's, which Dispatch holds to that session and to no project. The scratch
# Dispatch of first-message-pod-kind.sh reads broker tokens back only at the driver's own broker,
# and the Dispatch front of role-profile-kind.sh, claude-plugin-layout-kind.sh,
# automatic-upgrade-kind.sh and gateway-class-kind.sh answers no pane's call.
kind_broker_registrar=system:serviceaccount:legion:legion-daemon
kind_broker_pod_account=system:serviceaccount:legion:legion-worker
# The namespaces whose legion-worker account the broker serves: `legion` alone unless the entry
# script set more before it calls kind_broker_start (gateway-class-kind.sh runs its controls in
# namespaces of their own). Each gets a legion-worker ServiceAccount and the run's CA, and one
# service entry.
kind_broker_pod_namespaces=${kind_broker_pod_namespaces:-legion}
kind_broker_url=
kind_broker_ca_dir=
kind_broker_token_file=

kind_broker_start() {
  local root=$1 work=$2 image=$3 dir node_ip ns subject svc
  # One service, exchange account and registrar pair per pod namespace. For `legion` alone the lists
  # hold one entry each; a proof with control namespaces of its own (gateway-class-kind.sh) adds one
  # entry each.
  kind_broker_pod_registrars='' kind_broker_exchange_accounts='' kind_broker_services='' kind_broker_service_enrollers=''
  for ns in $kind_broker_pod_namespaces; do
    subject=system:serviceaccount:$ns:legion-worker
    [ "$ns" = legion ] && svc=legion-worker || svc=legion-worker-$ns
    kind_broker_pod_registrars="${kind_broker_pod_registrars:+$kind_broker_pod_registrars }$kind_broker_registrar=$subject"
    kind_broker_exchange_accounts="${kind_broker_exchange_accounts:+$kind_broker_exchange_accounts }$subject=KIND=kind-proof-operator@example.com"
    kind_broker_services="${kind_broker_services:+$kind_broker_services }$svc=$subject"
    kind_broker_service_enrollers="${kind_broker_service_enrollers:+$kind_broker_service_enrollers }legion-daemon=$svc"
  done
  dir=$work/broker
  mkdir -p "$dir/ca"
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$dir/bun-install.log" 2>&1 ||
    fail "bun install failed; see $dir/bun-install.log"
  bun build "$root/packages/dispatch/e2e/fake-broker.ts" --target=bun --minify --outfile "$dir/fake-broker.js" >"$dir/bun-build.log" 2>&1 ||
    fail "bun could not bundle packages/dispatch/e2e/fake-broker.ts; see $dir/bun-build.log"
  node_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$kind_node")
  [ -n "$node_ip" ] || fail "docker names no address of $kind_node on the kind network"
  printf 'subjectAltName=IP:%s\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' "$node_ip" >"$dir/server.ext"
  if ! {
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj "/CN=kind proof broker CA $kind_cluster" \
      -keyout "$dir/ca.key" -out "$dir/ca/ca.pem" &&
      openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$node_ip" -keyout "$dir/tls.key" -out "$dir/tls.csr" &&
      openssl x509 -req -in "$dir/tls.csr" -CA "$dir/ca/ca.pem" -CAkey "$dir/ca.key" -CAcreateserial -days 2 \
        -extfile "$dir/server.ext" -out "$dir/tls.crt"
  } 2>"$dir/openssl.log"; then
    fail "openssl could not make the run's CA and the broker's certificate; see $dir/openssl.log"
  fi
  kind_k create namespace "$kind_broker_namespace" >/dev/null || fail "could not create the namespace $kind_broker_namespace"
  kind_k -n "$kind_broker_namespace" create secret tls fake-broker-tls --cert="$dir/tls.crt" --key="$dir/tls.key" >/dev/null ||
    fail "could not store the broker's certificate"
  kind_k -n "$kind_broker_namespace" create configmap fake-broker --from-file=fake-broker.js="$dir/fake-broker.js" >/dev/null ||
    fail "could not store the broker's bundle"
  kind_k apply -f - >/dev/null <<YAML || fail "could not apply the broker's Deployment and Service"
apiVersion: apps/v1
kind: Deployment
metadata: {name: fake-broker, namespace: $kind_broker_namespace}
spec:
  replicas: 1
  selector: {matchLabels: {app: fake-broker}}
  template:
    metadata: {labels: {app: fake-broker}}
    spec:
      automountServiceAccountToken: false
      containers:
        - name: broker
          image: $image
          imagePullPolicy: IfNotPresent
          command: [bun, /broker/fake-broker.js]
          env:
            - {name: FAKE_BROKER_HOSTNAME, value: 0.0.0.0}
            - {name: FAKE_BROKER_PORT, value: "8443"}
            - {name: FAKE_BROKER_TLS_CERT, value: /tls/tls.crt}
            - {name: FAKE_BROKER_TLS_KEY, value: /tls/tls.key}
            - {name: FAKE_BROKER_POD_AUDIENCE, value: $kind_broker_audience}
            - {name: FAKE_BROKER_EXCHANGE_AUDIENCE, value: $kind_broker_exchange_audience}
            - {name: FAKE_BROKER_POD_REGISTRARS, value: "$kind_broker_pod_registrars"}
            - {name: FAKE_BROKER_EXCHANGE_ACCOUNTS, value: "$kind_broker_exchange_accounts"}
            - {name: FAKE_BROKER_SERVICE_LOGINS, value: "legion-daemon=$kind_broker_registrar"}
            - {name: FAKE_BROKER_SERVICES, value: "$kind_broker_services"}
            - {name: FAKE_BROKER_SERVICE_ENROLLERS, value: "$kind_broker_service_enrollers"}
          ports: [{containerPort: 8443}]
          readinessProbe: {httpGet: {path: /healthz, port: 8443, scheme: HTTPS}, periodSeconds: 2}
          resources: {requests: {cpu: 50m, memory: 64Mi}}
          volumeMounts:
            - {name: bundle, mountPath: /broker, readOnly: true}
            - {name: tls, mountPath: /tls, readOnly: true}
      volumes:
        - {name: bundle, configMap: {name: fake-broker}}
        - {name: tls, secret: {secretName: fake-broker-tls}}
---
apiVersion: v1
kind: Service
metadata: {name: fake-broker, namespace: $kind_broker_namespace}
spec:
  type: NodePort
  selector: {app: fake-broker}
  ports: [{port: 8443, targetPort: 8443, nodePort: $kind_broker_node_port}]
YAML
  kind_k -n "$kind_broker_namespace" rollout status deployment/fake-broker --timeout=300s >/dev/null ||
    fail "the broker did not become ready within 300s: $(kind_k -n "$kind_broker_namespace" get pods -o wide 2>&1 | tail -n 3)"
  kind_k -n legion create serviceaccount legion-daemon >/dev/null || fail "could not create the daemon's ServiceAccount"
  for ns in $kind_broker_pod_namespaces; do
    [ "$ns" = legion ] || kind_k create namespace "$ns" >/dev/null 2>&1 || true
    kind_k -n "$ns" create configmap legion-broker-ca --from-file=ca.pem="$dir/ca/ca.pem" >/dev/null ||
      fail "could not store the run's CA for the pods of $ns"
    kind_k -n "$ns" create serviceaccount legion-worker >/dev/null || fail "could not create the pods' ServiceAccount in $ns"
  done
  kind_broker_token_file=$dir/daemon-token
  kind_broker_write_token || fail "the cluster issued no token of legion-daemon for $kind_broker_audience"
  kind_broker_renew_tokens "$$" &
  kind_broker_url=https://$node_ip:$kind_broker_node_port
  local answered=''
  for _ in $(seq 1 30); do
    answered=$(curl -fsS --max-time 5 --cacert "$dir/ca/ca.pem" "$kind_broker_url/healthz" 2>&1) && break
    sleep 1
  done
  [ "$answered" = '{"ok":true}' ] || fail "the broker did not answer $kind_broker_url/healthz under the run's CA within 30s: $answered"
  ! curl -fsS --max-time 5 "$kind_broker_url/healthz" >/dev/null 2>&1 ||
    fail "a client without the run's CA reached $kind_broker_url, so the broker is not serving the run's certificate"
  kind_broker_ca_dir=$dir/ca
  note "the broker serves $kind_broker_url under the run's CA ($kind_broker_ca_dir/ca.pem), and refuses a client without it; the daemon's token is $kind_broker_token_file, an hour long and written again every 20 minutes"
}

# kind_broker_write_token: one token of legion-daemon for the broker's audience, an hour long, into
# kind_broker_token_file by a rename, so the daemon, which reads the file at each use, never reads
# half of one.
kind_broker_write_token() {
  (umask 077 && kind_k -n legion create token legion-daemon --audience "$kind_broker_audience" --duration 1h >"$kind_broker_token_file.next") &&
    mv -f "$kind_broker_token_file.next" "$kind_broker_token_file"
}

# kind_broker_renew_tokens PID: writes the token again every 20 minutes while PID, the entry
# script, runs, and ends within 30 seconds of it.
kind_broker_renew_tokens() {
  local since=0
  while kill -0 "$1" 2>/dev/null; do
    sleep 30
    since=$((since + 30))
    if [ "$since" -ge 1200 ]; then
      kind_broker_write_token || echo "kind-broker: the cluster issued no fresh token of legion-daemon; the last stays until it expires" >&2
      since=0
    fi
  done
}

kind_broker_logs() {
  [ -n "$kind_broker_url" ] || return 0
  kind_k -n "$kind_broker_namespace" logs deployment/fake-broker --tail=-1 >"$1" 2>&1 || true
}

kind_broker_registrations() {
  kind_k -n "$kind_broker_namespace" logs deployment/fake-broker --tail=-1 2>/dev/null | grep -c '^fake broker: registered pod ' || true
}
