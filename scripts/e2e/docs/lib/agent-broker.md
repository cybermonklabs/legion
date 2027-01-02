# lib/agent-broker.ts

The secrets broker of `agent-system.ts`: the real program (`packages/envoy`'s `cmd/cipherd`), started as a process on a loopback port, with an empty secrets store in memory.
It knows each party of the copy of the system by the ServiceAccount tokens of the copy's own Kubernetes API server, so an agent signs in there as it does in a cluster.

```ts
const broker = await startBroker({
  binary: `${out}/bin/broker`,
  databaseUrl,                // a database of its own, which exists and can be empty
  issuer, issuerCaFile,       // the `issuer` of the API server's discovery document, and the CA of its certificate
  directory,                  // for the log, the secrets file and the tokens
  project, person,            // the agents act in this project for this person (an e-mail address)
  daemon: { namespace, account }, workers: { namespace, account },
  dispatch: { namespace, account }, listener: { namespace, account },
});
```

The call returns when the broker answers `/healthz`, and fails with the path of its log when it does not do so within 60 seconds.
The broker gets only the settings of this file and `PATH`, nothing else of the caller's environment.
It reads the issuer's keys without a login, so the caller lets `system:unauthenticated` read them: the cluster role `system:service-account-issuer-discovery`.

What the caller does with the result:

- `tokens`: write each token to its `file`, mode 0600, before the daemon, Dispatch and the listener start, and again every 20 minutes.
  Ask the API server for the `audience` of each, and for one hour: the broker refuses a token that lives longer.
  One with `pod` is bound to a pod of its account that exists in the API server; it needs no program that runs.

- `dispatchEnv`, `listenerEnv` and `daemonEnv`: add them to the environment of each program.
  The daemon gets no other `AGENT_SECRETS_*` variable.

- NATS runs with the keys in `nats.keys` before the broker starts, and asks the broker about each connection.
  The listener, Dispatch and the daemon log in with a ServiceAccount token for the audience `envoy-nats`, and an agent with the identity of its pod.

- `daemonConfig`: merge it into the daemon's `legion.yaml`, which then names a `dispatch_url` and no `dispatch_token_file`.

- `stop()` and `start()`: end the broker and start it again, at the same address and with the same database.

A session proves each request to Dispatch for the address that it called.
So `DISPATCH_PROOF_ORIGINS` holds each address at which pods and the daemon reach Dispatch, also those of a proxy before it.

`controllerPod` is the name of the pod whose agent can open issues (`BROKER_EXCHANGE_ISSUE_CREATE_PODS`), `legion-<project>-controller` when it is not given.

`callers: { NAME: { namespace, account } }` adds services that ask the broker under a name of their own in `BROKER_API_ACCOUNTS`, as Dispatch and the listener do.
The result's `callers.NAME` is the token of each, which is in `tokens` too.
What a name can do is written in the broker.
