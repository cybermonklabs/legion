# lib/kind-broker.sh

The secrets broker of a kind proof, run in the proof's kind cluster over https under a CA the run makes: `packages/dispatch/e2e/fake-broker.ts` (`kind_broker_start`), or the real broker, `packages/envoy`'s `cmd/cipherd` (`kind_broker_start_cipherd`).
`role-profile-kind.sh`, `claude-plugin-layout-kind.sh`, `automatic-upgrade-kind.sh`, `first-message-pod-kind.sh` and `gateway-class-kind.sh` source it for the fake, and `issue-create-production-kind.sh` and `kind-case.sh` for the real broker, each after [`lib/kind-sandbox.sh`](./kind-sandbox.md#libkind-sandboxsh).

```sh
. "$root/scripts/e2e/lib/kind-broker.sh"     # sourced, never run
```

Each proof's daemon is on `dispatch_token_broker`, which boot requires beside `dispatch_url`.
With the fake broker, the daemon trades its own Dispatch token at its driver's broker.
With the real broker, the daemon trades its own Dispatch token at that broker, with the exchange identity `kind_broker_start_cipherd` writes (below).
This broker is its `runtime.kubernetes.agent_secrets`, whose `exchange_audience` makes the daemon register each role's session for its pod (`POST /v1/oauth/exchange/pod-sessions`, and `.../release` when it frees the names) and makes each role trade its pod's exchange identity for its own token (`POST /v1/oauth/token`).
The daemon also logs in with its own ServiceAccount token (`POST /v1/launcher-credentials/token`) and enrols each pod's key under that login (`POST /v1/enrollments`, `DELETE /v1/enrollments/{id}`, `POST /v1/enrollments/carried`); a pod renews and reads its enrolment (`POST /v1/enrollments/{id}/renew`, `GET /v1/enrollments/self`).
`packages/dispatch/e2e/fake-broker-exchange.ts` and `packages/dispatch/e2e/fake-broker-launcher.ts` say what the fake reads and refuses on each of those routes, as the real broker does.

`kind_broker_start ROOT WORK IMAGE` runs after `kind_sandbox_load_image IMAGE`:

1. It bundles the fake with `bun build` from the checkout, after `bun install`.

2. It makes the run's CA and a server certificate for the node's address on the kind network with `openssl`.

3. It runs the bundle on the worker image's `bun` as the Deployment `fake-broker` of the namespace `legion-broker`, behind the NodePort Service `fake-broker` on port 30443.
   The daemon, in its container on the kind network, and the pods reach it at the same address.

4. It makes the ServiceAccount `legion-daemon` in the `legion` namespace, and a `legion-worker` ServiceAccount in each namespace of `kind_broker_pod_namespaces`, making each of those namespaces other than `legion`, which `lib/kind-sandbox.sh` makes, that the cluster lacks (just `legion` unless the entry script set more before it calls `kind_broker_start`; `gateway-class-kind.sh` sets `legion` and its three control namespaces).
   It writes a token the cluster issues `legion-daemon` for the broker's audience (`cipher`):
   the daemon's own token, with which it logs in and registers the pods of every one of those namespaces' `legion-worker` account.
   The token lasts an hour, since the broker refuses one that lives longer, and the script writes a fresh one every 20 minutes while it runs, as a kubelet renews a projected token.
   The broker is given one service, exchange account and registrar entry per namespace.

5. It writes the CA to `WORK/broker/ca/ca.pem` and to each pod namespace's ConfigMap `legion-broker-ca`.
   Every pod mounts it at `/etc/legion-broker-ca`, with `SSL_CERT_DIR` (Go) and `NODE_EXTRA_CA_CERTS` (Bun and Node) naming it (`kindBroker` in `packages/daemon/internal/daemon/role_profile_config_test.go`).

6. It checks that the broker answers `/healthz` under the CA, and that a client without the CA is refused.

It sets `kind_broker_url`, `kind_broker_token_file` and `kind_broker_ca_dir`, which the script hands the driver as `LEGION_E2E_BROKER_URL`, `LEGION_E2E_BROKER_TOKEN_FILE` and `SSL_CERT_DIR`.

The broker lets `system:serviceaccount:legion:legion-daemon` log in as `legion-daemon`, register the pods of each pod namespace's `legion-worker` account (`system:serviceaccount:<namespace>:legion-worker`), and enrol them, since `legion-daemon` launches those services (`legion-worker` for `legion`, `legion-worker-<namespace>` for each other namespace).
Every pod of the proofs runs as `legion-worker` (`kindBrokerPodAccount`).
A namespace's `default` account would not do: the broker refuses it in every setting, since every pod of the namespace that names no account runs as it.
Each of those accounts has one exchange entry, naming the project `KIND`, and no Dispatch of these proofs reads a token a pod trades for its project:
the scratch Dispatch of `first-message-pod-kind.sh` reads broker tokens back only at the driver's own broker, and the Dispatch front of the other proofs answers no pane's call.

## The real broker

`kind_broker_start_cipherd ROOT WORK IMAGE BINARY SETTINGS` runs after `kind_sandbox_load_image IMAGE`, as `kind_broker_start` does, with the real broker in the fake's place:

1. It makes the run's CA and the server certificate as `kind_broker_start` does.

2. It reads the cluster's issuer from its discovery document (`kubectl get --raw /.well-known/openid-configuration`) and binds the ClusterRole `system:service-account-issuer-discovery` to `system:unauthenticated`.
   The broker then reads that document and its key set from inside the cluster with no credential, as it reads a managed cluster's public issuer, and checks every token against them (`BROKER_K8S_OIDC_ISSUER`).

3. It copies `BINARY`, `cmd/cipherd` built static, into the node and runs it on the worker image as the Deployment `broker` of `legion-broker`, behind the NodePort Service `broker` on port 30443.
   The broker serves plain http on the pod's loopback.
   [`lib/kind-broker-front.ts`](../../lib/kind-broker-front.ts), on the image's `bun` in a second container of the pod, serves it over https under the run's certificate, as a deployment's load balancer does.
   It sends each request on with its method, path, query, body and headers, the authorization and its DPoP proof among them; it drops `Host` and sets `Accept-Encoding: identity`, so each answer comes back as the broker wrote it.
   The broker trusts the cluster's CA (`kube-root-ca.crt`) for its reads of the issuer.

4. Its settings reach it through the Secret `broker-settings`, made from a file only the run's user reads: the lib's own, then `SETTINGS`, the caller's own lines.
   The lib's own are the address and `BROKER_PUBLIC_URL`, the memory secrets store with no secret, `BROKER_SIGNIN=off`, the issuer, the two audiences, Dispatch's API account (`system:serviceaccount:legion-broker:dispatch`), and the login, registrar, service and enroller entries `kind_broker_start` gives the fake.
   The caller's are the database (`BROKER_DATABASE_URL`) and the exchange entries (`BROKER_EXCHANGE_ACCOUNTS` and what goes beside it).

5. It makes the ServiceAccounts and the CA ConfigMaps as `kind_broker_start` does, and the pod `legion-daemon-identity` of the `legion` namespace, which runs as `legion-daemon`.
   It writes three tokens, each an hour long and written again every 20 minutes: the daemon's login token (`kind_broker_token_file`); Dispatch's token for the broker's introspection (`kind_broker_dispatch_token_file`); and the daemon's own exchange identity (`kind_broker_exchange_token_file`), a token of `legion-daemon` for the exchange audience bound to `legion-daemon-identity`.
   The broker refuses an exchange token bound to no pod, so a daemon off the cluster trades with it as a daemon pod does.

6. It checks that the broker answers `/healthz` under the CA, and that a client without the CA is refused.


`kind_broker_logs FILE` writes the broker's log to `FILE`, the real broker's with each line naming its container;
each script calls it from its `EXIT` trap before the teardown, so the evidence holds the broker's log.
`kind_broker_registrations` sets `kind_broker_registration_count` to how many registrations the broker wrote, read from its log, and prints nothing.
Each script calls it in its own shell and then reads that variable, so the read waits under `wait` and never in a command substitution.
A read that fails or passes its deadline leaves the variable empty and returns 1, so the lines that read got before it ended are never counted.
Each script fails the run when it returns 1 or counts zero, since then the proof did not go through the broker or its record of that is unread.
`first-message-pod-kind.sh` and `issue-create-production-kind.sh` make that check their last step; the other scripts name it `broker-registrations`.

## Deadlines

Each Docker, kubectl and Bun command of this library runs under [`lib/kind-sandbox.sh`](./kind-sandbox.md#libkind-sandboxsh)'s `kind_sandbox_deadline`, directly or through `kind_k_within`, `kind_sandbox_capture` or `kind_k_capture`, with these limits in seconds:

- 900 for `bun install` and 300 for `bun build`.

- 60 for the `docker inspect` of the node's address and for the `docker exec` that makes the real broker's directory on the node, and 300 for the `docker cp` of its binary.

- 360 for each rollout and pod readiness wait, whose own `--timeout` is 300.

- 120 for each other `kubectl` call: the namespaces, Secrets, ConfigMaps, ServiceAccounts, applies, tokens, the cluster's discovery document, and each read of the broker's log.

The tokens that the background loop writes again every 20 minutes have the same 120 seconds each.
The `/healthz` checks are `curl --max-time 5`, 30 tries a second apart.
A read of the broker's log past its deadline leaves the deadline's message in `kind_broker_logs`'s `FILE`;
`kind_broker_registrations` prints it on standard error and returns 1.
The tokens are written under `umask 077` in the calling shell, and `bun install` runs in the checkout through `env -C`, so neither waits in a `( … )` subshell.
