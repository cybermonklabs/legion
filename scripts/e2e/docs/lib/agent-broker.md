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

The broker takes a token of a pod or a ServiceAccount for one audience, `agent-secrets` (`BROKER_K8S_OIDC_AUDIENCE`), as the daemons' broker on staging does, and refuses a login with a token of any other audience, such as `cipher`.
The result's `audience` names it, and `daemonConfig` gives it to the daemon as `runtime.kubernetes.agent_secrets.audience`, so the tokens of the issue pods have it too.
The daemon's own login token, which its Deployment projects, takes `audience` as well.
The daemon's token for the exchange has the audience `legion-broker-exchange`, and Dispatch's token for the listener has `envoy-listener`.

What the caller does with the result:

- `tokens`: write each token to its `file`, mode 0600, before the daemon, Dispatch and the listener start, and again every 20 minutes.
  Ask the API server for the `audience` of each, and for one hour: the broker refuses a token that lives longer.
  One with `pod` is bound to a pod of its account that exists in the API server; it needs no program that runs.

- `dispatchEnv`, `listenerEnv` and `daemonEnv`: add them to the environment of each program.
  The daemon gets no other `AGENT_SECRETS_*` variable.

- `daemonConfig`: merge it into the daemon's `legion.yaml`, which then names a `dispatch_url` and no `dispatch_token_file`.

- `stop()` and `start()`: end the broker and start it again, at the same address and with the same database; the token files of its clients stay, so they are served again at once.
- `dispose()`: end the broker and remove every token file of `tokens`, as the copy does at its end.
- `exchangeAudience` and `registrationAudience`: the audiences of the exchange token (`legion-broker-exchange`) and of the pod registration token that `legion-harness roles` relays (`legion-broker-pod-registration`).

A session proves each request to Dispatch for the address that it called.
So `DISPATCH_PROOF_ORIGINS` holds each address at which pods and the daemon reach Dispatch, also those of a proxy before it.

`controllerPod` is the name of the pod whose agent can open issues (`BROKER_EXCHANGE_ISSUE_CREATE_PODS`), `legion-<project>-controller` when it is not given.

`callers: { NAME: { namespace, account } }` adds services that ask the broker under a name of their own in `BROKER_API_ACCOUNTS`, as Dispatch and the listener do.
The broker knows a fixed set of names (`knownCallers`) and refuses any other at boot, so `startBroker` refuses an unknown name before it starts the broker.
The result's `callers.NAME` is the token of each, which is in `tokens` too.
What a name can do is written in the broker.

`logins: { NAME: { namespace, account } }` adds services that log in to the broker under a name of their own in `BROKER_SERVICE_LOGINS`, beside the daemon's `legion-daemon`: a pod enrolment as the service NAME, by `agent-secrets enroll --pod --service NAME` or in process, as `legion-harness roles` does, with a token of that account bound to a pod.
The result's `logins.NAME` is that account's login token for `audience`, which is in `tokens` too; a service that only logs in is no API caller.
With at least one additional login, `BROKER_HARNESS_ENROLLMENT_VERIFIERS` lists the daemon and the additional ServiceAccounts.
The broker leaves this setting unset when `logins` is absent or empty.
No login may take the name `legion-daemon`, the daemon's own: the type of `logins` refuses it, and `startBroker` refuses it at start.

`refreshTokens(tokens, ask, skip, aborted)` writes each token that is not a pod's own and that `skip` does not name, with a new file renamed over the old one, so a reader never sees half a token; the copy asks the cluster for each one, an hour long, every 20 minutes.
`dispose` removes every token file of `tokens` once the broker has ended; `stop` keeps them.
