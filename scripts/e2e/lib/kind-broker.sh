# shellcheck shell=bash
# shellcheck disable=SC2154 # kind_node and kind_cluster are lib/kind-sandbox.sh's, which the caller sources first.
# The secrets broker of a kind proof, run in the proof's kind cluster over https under a CA of the
# run's own: packages/dispatch/e2e/fake-broker.ts (kind_broker_start), whose pod exchange
# (packages/dispatch/e2e/fake-broker-exchange.ts) serves the daemon's registrations of its pods'
# sessions and each pod's trade of its exchange identity, and whose launcher routes
# (packages/dispatch/e2e/fake-broker-launcher.ts) serve the daemon's token login and its
# enrolments of its pods' keys; or the real broker, packages/envoy's cmd/cipherd
# (kind_broker_start_cipherd), which verifies every token against the cluster's own issuer. The
# daemon on dispatch_token_broker trades its own Dispatch token at its driver's broker, as every
# proof's daemon does, or at the real broker; this broker is its runtime.kubernetes.agent_secrets.
# Sourced by the entry script after lib/kind-sandbox.sh, never run. The entry script defines
# `note MESSAGE` and `fail MESSAGE` before it calls a function here.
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
#
# kind_broker_start_cipherd ROOT WORK IMAGE BINARY SETTINGS does the same with the real broker:
# BINARY, cmd/cipherd built static, copied into the node and run on IMAGE as the Deployment broker,
# whose plain http on the pod's loopback lib/kind-broker-front.ts serves over https under the run's
# CA, as a deployment's load balancer does. Every token it verifies is checked against the issuer
# the cluster's discovery document names, which the broker reads from inside the cluster as a
# caller with no credential. SETTINGS is the caller's own broker settings, one NAME=value a line:
# the database (BROKER_DATABASE_URL) and the exchange entries (BROKER_EXCHANGE_ACCOUNTS and what
# goes beside them). It also writes, and renews with the daemon's token, Dispatch's own token for the
# broker's introspection (kind_broker_dispatch_token_file, the account dispatch of legion-broker) and
# the daemon's own exchange identity (kind_broker_exchange_token_file), a token of legion-daemon
# for the exchange audience bound to the pod legion-daemon-identity, which runs as that account so
# a daemon off the cluster trades as a daemon pod does.
#
# kind_broker_registrations prints how many registrations the broker wrote, read from its log.
# kind_broker_logs FILE writes the broker's log to FILE; nothing before a start.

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
# pod of the namespace that names no account runs as it. The fake's one exchange entry for it names
# the project KIND. Only the Dispatch of upgrade-row-kind.sh reads back a token a pod trades, at this
# broker, and every write a pod makes there (a Send's acceptance, its receipts, its replies and its
# held reports) is its session's, which Dispatch holds to that session and to no project. The
# scratch Dispatch of first-message-pod-kind.sh and round-read-full-checkout-kind.sh reads broker
# tokens back only at the driver's own broker, and the Dispatch front of role-profile-kind.sh,
# claude-plugin-layout-kind.sh, automatic-upgrade-kind.sh and gateway-class-kind.sh answers no
# pane's call. The real broker's entries are the caller's.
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
# The real broker's: Dispatch's token for the introspection, and the daemon's own exchange
# identity, bound to the pod kind_broker_daemon_pod (kind_broker_start_cipherd).
kind_broker_dispatch_token_file=
kind_broker_exchange_token_file=
kind_broker_daemon_pod=legion-daemon-identity
kind_broker_daemon_pod_uid=
# The Deployment the started broker runs as, and the line its log writes for each registration.
kind_broker_deployment=
kind_broker_registered=

# kind_broker_lists sets the broker's per-namespace lists: one service, exchange account and
# registrar pair per pod namespace. For `legion` alone the lists hold one entry each; a proof with
# control namespaces of its own (gateway-class-kind.sh) adds one entry each.
kind_broker_lists() {
  local ns subject svc
  kind_broker_pod_registrars='' kind_broker_exchange_accounts='' kind_broker_services='' kind_broker_service_enrollers=''
  for ns in $kind_broker_pod_namespaces; do
    subject=system:serviceaccount:$ns:legion-worker
    [ "$ns" = legion ] && svc=legion-worker || svc=legion-worker-$ns
    kind_broker_pod_registrars="${kind_broker_pod_registrars:+$kind_broker_pod_registrars }$kind_broker_registrar=$subject"
    kind_broker_exchange_accounts="${kind_broker_exchange_accounts:+$kind_broker_exchange_accounts }$subject=KIND=kind-proof-operator@example.com"
    kind_broker_services="${kind_broker_services:+$kind_broker_services }$svc=$subject"
    kind_broker_service_enrollers="${kind_broker_service_enrollers:+$kind_broker_service_enrollers }legion-daemon=$svc"
  done
}

# kind_broker_certificate DIR makes the run's CA, DIR/ca/ca.pem, and a server certificate it signs
# for the node's address on the kind network alone, DIR/tls.crt and DIR/tls.key, and stores the pair
# as the Secret NAME of the broker's namespace, which it makes. It sets kind_broker_node_ip.
kind_broker_certificate() {
  local dir=$1 name=$2
  mkdir -p "$dir/ca"
  kind_broker_node_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$kind_node")
  [ -n "$kind_broker_node_ip" ] || fail "docker names no address of $kind_node on the kind network"
  printf 'subjectAltName=IP:%s\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' "$kind_broker_node_ip" >"$dir/server.ext"
  if ! {
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj "/CN=kind proof broker CA $kind_cluster" \
      -keyout "$dir/ca.key" -out "$dir/ca/ca.pem" &&
      openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$kind_broker_node_ip" -keyout "$dir/tls.key" -out "$dir/tls.csr" &&
      openssl x509 -req -in "$dir/tls.csr" -CA "$dir/ca/ca.pem" -CAkey "$dir/ca.key" -CAcreateserial -days 2 \
        -extfile "$dir/server.ext" -out "$dir/tls.crt"
  } 2>"$dir/openssl.log"; then
    fail "openssl could not make the run's CA and the broker's certificate; see $dir/openssl.log"
  fi
  kind_k create namespace "$kind_broker_namespace" >/dev/null || fail "could not create the namespace $kind_broker_namespace"
  kind_k -n "$kind_broker_namespace" create secret tls "$name" --cert="$dir/tls.crt" --key="$dir/tls.key" >/dev/null ||
    fail "could not store the broker's certificate"
}

# kind_broker_accounts DIR makes the daemon's ServiceAccount and, in each pod namespace, the pods'
# ServiceAccount and the ConfigMap of the run's CA, then writes the tokens (kind_broker_write_tokens)
# and renews them while the entry script runs.
kind_broker_accounts() {
  local dir=$1 ns
  kind_k -n legion create serviceaccount legion-daemon >/dev/null || fail "could not create the daemon's ServiceAccount"
  for ns in $kind_broker_pod_namespaces; do
    [ "$ns" = legion ] || kind_k create namespace "$ns" >/dev/null 2>&1 || true
    kind_k -n "$ns" create configmap legion-broker-ca --from-file=ca.pem="$dir/ca/ca.pem" >/dev/null ||
      fail "could not store the run's CA for the pods of $ns"
    kind_k -n "$ns" create serviceaccount legion-worker >/dev/null || fail "could not create the pods' ServiceAccount in $ns"
  done
}

# kind_broker_answers PATH WANT checks that the broker answers PATH with WANT under the run's CA
# within 30 seconds, and that a client without the CA is refused; it sets kind_broker_ca_dir.
kind_broker_answers() {
  local path=$1 want=$2 dir=$3 answered=''
  for _ in $(seq 1 30); do
    answered=$(curl -fsS --max-time 5 --cacert "$dir/ca/ca.pem" "$kind_broker_url$path" 2>&1) && break
    sleep 1
  done
  [ "$answered" = "$want" ] || fail "the broker did not answer $kind_broker_url$path under the run's CA within 30s: $answered"
  ! curl -fsS --max-time 5 "$kind_broker_url$path" >/dev/null 2>&1 ||
    fail "a client without the run's CA reached $kind_broker_url, so the broker is not serving the run's certificate"
  kind_broker_ca_dir=$dir/ca
}

kind_broker_start() {
  local root=$1 work=$2 image=$3 dir
  kind_broker_lists
  dir=$work/broker
  mkdir -p "$dir/ca"
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$dir/bun-install.log" 2>&1 ||
    fail "bun install failed; see $dir/bun-install.log"
  bun build "$root/packages/dispatch/e2e/fake-broker.ts" --target=bun --minify --outfile "$dir/fake-broker.js" >"$dir/bun-build.log" 2>&1 ||
    fail "bun could not bundle packages/dispatch/e2e/fake-broker.ts; see $dir/bun-build.log"
  kind_broker_certificate "$dir" fake-broker-tls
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
  kind_broker_deployment=fake-broker kind_broker_registered='^fake broker: registered pod '
  kind_k -n "$kind_broker_namespace" rollout status deployment/fake-broker --timeout=300s >/dev/null ||
    fail "the broker did not become ready within 300s: $(kind_k -n "$kind_broker_namespace" get pods -o wide 2>&1 | tail -n 3)"
  kind_broker_accounts "$dir"
  kind_broker_token_file=$dir/daemon-token
  kind_broker_write_tokens || fail "the cluster issued no token of legion-daemon for $kind_broker_audience"
  kind_broker_renew_tokens "$$" &
  kind_broker_url=https://$kind_broker_node_ip:$kind_broker_node_port
  kind_broker_answers /healthz '{"ok":true}' "$dir"
  note "the broker serves $kind_broker_url under the run's CA ($kind_broker_ca_dir/ca.pem), and refuses a client without it; the daemon's token is $kind_broker_token_file, an hour long and written again every 20 minutes"
}

kind_broker_start_cipherd() {
  local root=$1 work=$2 image=$3 binary=$4 settings=$5 dir issuer discovery
  kind_broker_lists
  dir=$work/broker
  mkdir -p "$dir"
  kind_broker_certificate "$dir" broker-tls
  # The cluster's issuer, as its tokens name it, and the discovery document and key set the API
  # server serves for it, which the broker reads with no credential, as it reads a managed
  # cluster's public issuer: Kubernetes serves them to a caller with no credential only where a
  # binding lets it.
  discovery=$(kind_k get --raw /.well-known/openid-configuration) || fail "the API server serves no discovery document"
  issuer=$(jq -er .issuer <<<"$discovery") || fail "the cluster's discovery document names no issuer: $discovery"
  printf '%s\n' "$discovery" >"$dir/openid-configuration.json"
  kind_k create clusterrolebinding kind-broker-issuer-discovery --clusterrole=system:service-account-issuer-discovery \
    --group=system:unauthenticated >/dev/null || fail "could not let a caller with no credential read the cluster's issuer"
  docker exec "$kind_node" mkdir -p /opt/kind-broker || fail "could not make the broker's directory on $kind_node"
  docker cp "$binary" "$kind_node:/opt/kind-broker/cipherd" >/dev/null || fail "could not copy the broker into $kind_node"
  kind_k -n "$kind_broker_namespace" create configmap broker-front --from-file=kind-broker-front.ts="$root/scripts/e2e/lib/kind-broker-front.ts" >/dev/null ||
    fail "could not store the broker's https front"
  kind_k -n "$kind_broker_namespace" create configmap broker-memory --from-literal=memory.json='{"secrets":[]}' >/dev/null ||
    fail "could not store the broker's empty secrets file"
  kind_k -n "$kind_broker_namespace" create serviceaccount dispatch >/dev/null || fail "could not create Dispatch's ServiceAccount"
  kind_broker_url=https://$kind_broker_node_ip:$kind_broker_node_port
  # The settings reach the broker through a Secret made from a file only this user reads, never
  # through an argument.
  (
    umask 077
    {
      printf 'BROKER_LISTEN_ADDR=127.0.0.1:8080\nBROKER_PUBLIC_URL=%s\nBROKER_METRICS_LISTEN_ADDR=127.0.0.1:0\n' "$kind_broker_url"
      printf 'BROKER_DRAIN_SECONDS=0\nBROKER_SECRETS_STORE=memory\nBROKER_MEMORY_SECRETS_FILE=/broker-memory/memory.json\n'
      printf 'BROKER_SECRETS_PREFIX=example/kind/\nBROKER_SIGNIN=off\n'
      printf 'BROKER_K8S_OIDC_ISSUER=%s\nBROKER_K8S_OIDC_AUDIENCE=%s\nBROKER_EXCHANGE_K8S_AUDIENCE=%s\n' "$issuer" "$kind_broker_audience" "$kind_broker_exchange_audience"
      printf 'BROKER_API_ACCOUNTS=dispatch=system:serviceaccount:%s:dispatch\n' "$kind_broker_namespace"
      printf 'BROKER_SERVICE_LOGINS=legion-daemon=%s\n' "$kind_broker_registrar"
      printf 'BROKER_POD_REGISTRARS=%s\nBROKER_SERVICES=%s\nBROKER_SERVICE_ENROLLERS=%s\n' \
        "$kind_broker_pod_registrars" "$kind_broker_services" "$kind_broker_service_enrollers"
      cat "$settings"
    } >"$dir/settings.env"
  ) || fail "could not write the broker's settings"
  kind_k -n "$kind_broker_namespace" create secret generic broker-settings --from-env-file="$dir/settings.env" >/dev/null ||
    fail "could not store the broker's settings"
  kind_k apply -f - >/dev/null <<YAML || fail "could not apply the broker's Deployment and Service"
apiVersion: apps/v1
kind: Deployment
metadata: {name: broker, namespace: $kind_broker_namespace}
spec:
  replicas: 1
  selector: {matchLabels: {app: broker}}
  template:
    metadata: {labels: {app: broker}}
    spec:
      automountServiceAccountToken: false
      containers:
        - name: broker
          image: $image
          imagePullPolicy: IfNotPresent
          command: [/opt/kind-broker/cipherd]
          envFrom: [{secretRef: {name: broker-settings}}]
          env:
            - {name: SSL_CERT_FILE, value: /kube-ca/ca.crt}
          resources: {requests: {cpu: 100m, memory: 128Mi}}
          volumeMounts:
            - {name: binary, mountPath: /opt/kind-broker, readOnly: true}
            - {name: memory, mountPath: /broker-memory, readOnly: true}
            - {name: kube-ca, mountPath: /kube-ca, readOnly: true}
        - name: front
          image: $image
          imagePullPolicy: IfNotPresent
          command: [bun, /front/kind-broker-front.ts]
          env:
            - {name: KIND_BROKER_FRONT_PORT, value: "8443"}
            - {name: KIND_BROKER_FRONT_UPSTREAM, value: "http://127.0.0.1:8080"}
            - {name: KIND_BROKER_FRONT_TLS_CERT, value: /tls/tls.crt}
            - {name: KIND_BROKER_FRONT_TLS_KEY, value: /tls/tls.key}
          ports: [{containerPort: 8443}]
          readinessProbe: {httpGet: {path: /healthz, port: 8443, scheme: HTTPS}, periodSeconds: 2}
          resources: {requests: {cpu: 50m, memory: 64Mi}}
          volumeMounts:
            - {name: front, mountPath: /front, readOnly: true}
            - {name: tls, mountPath: /tls, readOnly: true}
      volumes:
        - {name: binary, hostPath: {path: /opt/kind-broker, type: Directory}}
        - {name: memory, configMap: {name: broker-memory}}
        - {name: kube-ca, configMap: {name: kube-root-ca.crt}}
        - {name: front, configMap: {name: broker-front}}
        - {name: tls, secret: {secretName: broker-tls}}
---
apiVersion: v1
kind: Service
metadata: {name: broker, namespace: $kind_broker_namespace}
spec:
  type: NodePort
  selector: {app: broker}
  ports: [{port: 8443, targetPort: 8443, nodePort: $kind_broker_node_port}]
YAML
  kind_broker_deployment=broker kind_broker_registered='broker: registered a pod to write under a session name'
  kind_k -n "$kind_broker_namespace" rollout status deployment/broker --timeout=300s >/dev/null ||
    fail "the broker did not become ready within 300s: $(kind_k -n "$kind_broker_namespace" get pods -o wide 2>&1 | tail -n 3)"
  kind_broker_accounts "$dir"
  # The daemon off the cluster trades its own Dispatch token as a daemon pod does, with a token of
  # its account bound to a pod of that account: the broker refuses an exchange token bound to no
  # pod.
  kind_k apply -f - >/dev/null <<YAML || fail "could not apply the pod the daemon's exchange identity is bound to"
apiVersion: v1
kind: Pod
metadata: {name: $kind_broker_daemon_pod, namespace: legion}
spec:
  serviceAccountName: legion-daemon
  automountServiceAccountToken: false
  containers:
    - name: identity
      image: $image
      imagePullPolicy: IfNotPresent
      command: [sleep, infinity]
      resources: {requests: {cpu: 10m, memory: 16Mi}}
YAML
  kind_k -n legion wait --for=condition=Ready "pod/$kind_broker_daemon_pod" --timeout=300s >/dev/null ||
    fail "the pod $kind_broker_daemon_pod did not become ready within 300s"
  kind_broker_daemon_pod_uid=$(kind_k -n legion get pod "$kind_broker_daemon_pod" -o jsonpath='{.metadata.uid}') && [ -n "$kind_broker_daemon_pod_uid" ] ||
    fail "the API server names no uid of $kind_broker_daemon_pod"
  kind_broker_token_file=$dir/daemon-token
  kind_broker_dispatch_token_file=$dir/dispatch-token
  kind_broker_exchange_token_file=$dir/daemon-exchange-token
  kind_broker_write_tokens || fail "the cluster issued no token of legion-daemon, of dispatch or of legion-daemon's pod"
  kind_broker_renew_tokens "$$" &
  kind_broker_answers /healthz '{"status":"ok"}' "$dir"
  note "the real broker serves $kind_broker_url under the run's CA ($kind_broker_ca_dir/ca.pem) and refuses a client without it; it reads the cluster's issuer $issuer; the daemon's login token is $kind_broker_token_file, its exchange identity $kind_broker_exchange_token_file (bound to the pod $kind_broker_daemon_pod) and Dispatch's $kind_broker_dispatch_token_file, each an hour long and written again every 20 minutes"
}

# kind_broker_write_tokens: one token of legion-daemon for the broker's audience, an hour long, into
# kind_broker_token_file, and, where kind_broker_start_cipherd named them, one of dispatch for the
# same audience into kind_broker_dispatch_token_file and one of legion-daemon for the exchange
# audience, bound to kind_broker_daemon_pod, into kind_broker_exchange_token_file; each by a
# rename, so a reader, which reads the file at each use, never reads half of one.
kind_broker_write_tokens() {
  (umask 077 && kind_k -n legion create token legion-daemon --audience "$kind_broker_audience" --duration 1h >"$kind_broker_token_file.next") &&
    mv -f "$kind_broker_token_file.next" "$kind_broker_token_file" || return 1
  if [ -n "$kind_broker_dispatch_token_file" ]; then
    (umask 077 && kind_k -n "$kind_broker_namespace" create token dispatch --audience "$kind_broker_audience" --duration 1h >"$kind_broker_dispatch_token_file.next") &&
      mv -f "$kind_broker_dispatch_token_file.next" "$kind_broker_dispatch_token_file" || return 1
  fi
  if [ -n "$kind_broker_exchange_token_file" ]; then
    (umask 077 && kind_k -n legion create token legion-daemon --audience "$kind_broker_exchange_audience" --duration 1h \
      --bound-object-kind Pod --bound-object-name "$kind_broker_daemon_pod" --bound-object-uid "$kind_broker_daemon_pod_uid" \
      >"$kind_broker_exchange_token_file.next") &&
      mv -f "$kind_broker_exchange_token_file.next" "$kind_broker_exchange_token_file" || return 1
  fi
}

# kind_broker_renew_tokens PID: writes the tokens again every 20 minutes while PID, the entry
# script, runs, and ends within 30 seconds of it.
kind_broker_renew_tokens() {
  local since=0
  while kill -0 "$1" 2>/dev/null; do
    sleep 30
    since=$((since + 30))
    if [ "$since" -ge 1200 ]; then
      kind_broker_write_tokens || echo "kind-broker: the cluster issued no fresh token; the last stays until it expires" >&2
      since=0
    fi
  done
}

kind_broker_logs() {
  [ -n "$kind_broker_url" ] && [ -n "$kind_broker_deployment" ] || return 0
  if [ "$kind_broker_deployment" = broker ]; then
    # The real broker's pod runs the broker and its https front: each line names its container.
    kind_k -n "$kind_broker_namespace" logs "deployment/$kind_broker_deployment" --all-containers --prefix --tail=-1 >"$1" 2>&1 || true
  else
    kind_k -n "$kind_broker_namespace" logs "deployment/$kind_broker_deployment" --tail=-1 >"$1" 2>&1 || true
  fi
}

kind_broker_registrations() {
  kind_k -n "$kind_broker_namespace" logs "deployment/$kind_broker_deployment" -c broker --tail=-1 2>/dev/null | grep -c -- "$kind_broker_registered" || true
}
