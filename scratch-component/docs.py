import sys
root='/legion/scratch/tmp/impl/component/'
def once(s,a,c):
    assert s.count(a)==1,(a[:80],s.count(a)); return s.replace(a,c)
def rd(p): return open(root+'main/'+p).read()
def wr(p,s): open(root+'tree/'+p,'w').write(s)

R='packages/envoy/infra/README.md'
r=rd(R)
fan='| <a name="gcpfanout"></a>`gcp:Fanout` |'
r=once(r,fan,'| <a name="gcpenvoylogin"></a>`gcp:EnvoyLogin` | Envoy\'s login, `envoy-login`, on GKE, which answers the sign-ins at a NATS hub. See [how to deploy it](#deploy-the-login). |\n'+fan)
login='''## Deploy the login

`gcp:EnvoyLogin` runs `envoy-login` in a cluster that the consumer names with `kubeconfig` or `gkeCluster`, as on `gcp:ClusteredNatsHub`.
The program answers the sign-ins at a hub with an [auth service](docs/nats-hub.md#the-auth-service).
It asks another service about each session's token: Cipher, which is Envoy's secrets broker, or a sign-in service of your own.
A Cipher can also answer the sign-ins itself, without this component ([Two ways to run the auth service](docs/nats-hub.md#two-ways-to-run-the-auth-service)).

The component makes a Deployment `<name>-login` with its ServiceAccount, a Service `<name>-login` for the program's routes, and the objects that keep it available, closed to other pods and scraped.

### On a new hub with Cipher

1. Choose the component's namespace and its name.
   They fix the program's account, `system:serviceaccount:<namespace>:<name>-login`, which the next steps need before the component exists.
   The component's output `serviceAccount` is the same.
2. Deploy the hub with `authCallout`, with the login user in `users`, and with the program's namespace in `clientNamespaces`.
   If the hub's own listener signs in with `natsAudience`, add that listener after step 6, since nothing can let it in before.
3. Make an empty PostgreSQL database, with a user of its own that may create tables.
   The program reaches it at a direct address and with a password: the component runs no proxy to a database.
   [The login's own database](docs/nats-hub.md#the-logins-own-database) says what the address has to look like.
4. Start Cipher with these settings.
   It makes the tables in that database, and writes the database's id into its log.

   | Setting of Cipher | Value |
   | --- | --- |
   | `BROKER_NATS_LOGIN_DATABASE_URL` | The address of the database |
   | `BROKER_NATS_LOGIN_ACCOUNT` | The account of step 1, with `=<issuer name>` behind it where `BROKER_K8S_OIDC_ISSUER` gives its issuers names |
   | `BROKER_NATS_LOGIN_URL` | `http://<name>-login.<namespace>.svc.cluster.local:13390` |
   | `BROKER_NATS_LOGIN_TOKEN_FILE` | A file with a token of Cipher's own account, for an audience that `BROKER_K8S_OIDC_AUDIENCE` in the component's `settings` lists |
   | `BROKER_NATS_LOGIN_PUBLIC_URL` | The https address at which [an operator reaches the program](#reach-the-programs-routes) |
   | `BROKER_EXCHANGE_JOB_ACCOUNTS` | One more entry, `<account>=public=envoy-login-look`, with the same ending. Each copy signs in once as this test session before it answers anybody |

   If connections are to be cut once their right has ended, Cipher also needs `BROKER_NATS_SERVICES` with the entry `connection-cut/-/*=<account>`, the audiences of the services in that list, and `BROKER_NATS_SERVER_NAMES` ([The cut of a connection](docs/nats-hub.md#the-cut-of-a-connection)).
5. Make [the Secret](#the-secret-of-the-login) and, if Dispatch signs in at the hub with a token, the ConfigMap with [the program records](#the-program-records-of-the-login).
6. Deploy the component, with the id of step 4 as `databaseId`.
   In `settings`, `BROKER_K8S_OIDC_ISSUER` names the issuer of each cluster whose accounts sign in, and `BROKER_K8S_OIDC_AUDIENCE` the audience of Cipher's token from step 4.
   Where Cipher has `BROKER_NATS_SERVICES` and `BROKER_NATS_SERVER_NAMES`, give both the same values here.

### On a new hub without Cipher

A sign-in service of your own then gives out the sessions' tokens, and answers the program's question about each of them.

1. Take steps 1 to 3 above.
2. Make [the Secret](#the-secret-of-the-login), and start the sign-in service.
3. Deploy the component with `signInService` and without `databaseId`.
   In `settings`, `BROKER_K8S_OIDC_ISSUER` names the issuer of each cluster whose accounts sign in.
   `BROKER_K8S_OIDC_AUDIENCE` is an audience that you choose for the program's own routes, and that no other service takes.
   An init container, `envoy-login migrate`, makes the tables before a copy starts.
4. Read the database's id with `kubectl -n <namespace> logs deployment/<name>-login -c migrate`, give it as `databaseId`, and deploy once more.
   **Do not leave this step out.**
   Without the id, a copy with a wrong address makes new tables there and answers sign-ins.
   An ended pod would get in at that copy, and a session could get a second path for its mail.

Never give `signInService` the address of a Cipher.
The program then leaves out two checks, and does not notice that a session cannot get in or that Cipher uses another database.

### The Secret of the login

You make the Secret in the component's namespace, and the component never reads it.
It has these four entries, with these names:

| Entry | What it holds |
| --- | --- |
| `callout.nk` | The seed of the login user, whose public key is `loginUser.nkey` |
| `account.nk` | The seed of the account key whose public key is `authCallout.issuer` |
| `xkey.nk` | The seed of the curve key whose public key is `authCallout.xkey` |
| `database-url` | The address of the login's database, with its user and password |

A copy reads them only when it starts.
So after a change of the Secret, run `kubectl -n <namespace> rollout restart deployment/<name>-login`.

### The program records of the login

The program records are one JSON file that says what Dispatch and your other programs may do at the hub.
`envoy-broker program-records first` writes the first one.
Where `BROKER_NATS_SERVICES` has a `dispatch` entry, a copy does not start without them.

Put the file into a ConfigMap of the component's namespace, and name both in `programRecords`:

```yaml
programRecords:
  configMapName: example-program-records
  key: program-records.json
```

Cipher and the read service have the same file, so write all of them from one place.
Else Dispatch has other rights at one than at the other.
A running copy takes a change of the ConfigMap by itself, without a new pod.

### The inputs of the login

| Input | Default | What it sets |
| --- | --- | --- |
| `kubeconfig` or `gkeCluster` | One is required | The cluster |
| `namespace`, `name` | Required | Where the objects stand, and the start of their names |
| `image` | Required | An Envoy image by digest that holds `envoy-login` |
| `natsUrls` | Required | The NATS servers of the hub |
| `nativeNatsUrls` | None | The new servers of a hub with [two sets](docs/nats-hub.md#two-sets-of-servers) |
| `natsAudience` | Required | The audience of the token by which a service signs in at the hub. The program signs in with one too. No other audience of this component may be the same |
| `authCallout` | Required | The value that the hub's input `authCallout` has |
| `loginUser` | Required | The entry of the hub's `users` that `authCallout.serviceUser` names |
| `cipher` | This or `signInService` | The Cipher that the program asks: `url`, its address from inside the cluster; `publicUrl`, letter for letter its `BROKER_PUBLIC_URL`; `audience`, which its `BROKER_K8S_OIDC_AUDIENCE` lists; `exchangeAudience`, its `BROKER_EXCHANGE_K8S_AUDIENCE`; `accounts`, the accounts under which it runs |
| `signInService` | This or `cipher` | The sign-in service that the program asks: its `url`, and the `audience` of the program's token for it |
| `databaseId` | Required with `cipher` | The id of the login's database, as the log has it. A copy that finds another id answers nobody |
| `secretName` | Required | [The Secret](#the-secret-of-the-login) |
| `settings` | Required | The login's other settings, each by its name, such as `BROKER_NATS_SERVICES`. `BROKER_NATS_LEGION_PROJECTS`, `BROKER_NATS_LISTENER_MACHINE_IDS`, `BROKER_K8S_OIDC_ISSUER` and `BROKER_K8S_OIDC_AUDIENCE` have to be there. The component refuses a name that the program does not know, and one that it writes itself |
| `programRecords` | Required where `BROKER_NATS_SERVICES` lets in Dispatch | The [program records](#the-program-records-of-the-login): `configMapName` and `key` |
| `routesNamespaces` | Required with `cipher` | The namespaces whose pods may reach the program's routes: Cipher's, and that of an https front. Empty, no pod may |
| `replicas` | 3 | From 1 to 10, since each copy holds connections of its own at the database. The cluster needs a zone for each copy, up to three |
| `cpu`, `memory` | `2`, `2Gi` | What a copy asks for, which is also its limit. Autopilot wants at least 1 GiB for each processor |
| `metricsNamespaces` | `gmp-system`, `gke-gmp-system` | The namespaces whose pods may scrape a copy |

`BROKER_NATS_SERVER_NAMES` in `settings` and a `connection-cut` entry in `BROKER_NATS_SERVICES` go together, and the component refuses one without the other.
Without them the program cuts no connection, and lets in again whoever should have gone.
The preview warns of that.
Tasks on AWS can sign in to this hub too: give `BROKER_NATS_AWS_AUDIENCE` and `BROKER_AWS_OIDC_ISSUER` together in `settings`, and name their roles in `BROKER_NATS_SERVICES`.

The Deployment becomes available only once its copies are ready, and `pulumi up` waits for that.
A copy is ready once it has found its own answers, its database and its keys to be right.
Until then `/readyz` names what it waits for.

### Reach the program's routes

Cipher and the operator's commands call the program at port 13390.
The port has no TLS, and an operator's token goes over https or to the operator's own machine alone.
So an operator has two ways:

- An https front in one of `routesNamespaces`.
- `kubectl -n <namespace> port-forward service/<name>-login 13390`, and then the address `http://127.0.0.1:13390`.

Who may forward a port of this pod reaches each port that it listens on, so give that right to operators alone.

'''
r=once(r,'## Deploy fan-out\n',login+'## Deploy fan-out\n')
wr(R,r)

N='packages/envoy/infra/docs/nats-hub.md'
n=rd(N)
n=once(n,'''With `authCallout`, the server admits every client that is not one of its users through the auth
service, which reads the client's token and answers with that connection's
grant, as NATS authorization renders it:''','''The auth service runs inside Cipher or as a program of its own
([Two ways to run the auth service](#two-ways-to-run-the-auth-service)).
With `authCallout`, the server admits every client that is not one of its users through the auth
service, which reads the client's token and answers with that connection's
grant, as NATS authorization renders it:''')
two='''#### Two ways to run the auth service

- **Inside Cipher, Envoy's secrets broker.**
  A Cipher with `BROKER_NATS_URLS` and the login's three seed files answers the sign-ins itself.
- **As a program of its own, `envoy-login`.**
  [`gcp:EnvoyLogin`](../README.md#deploy-the-login) runs it on GKE.
  It works with a Cipher or with a sign-in service of your own, so a hub without Cipher takes this way.

Both decide by the same code and keep the same tables.
A release that its changelog names will take the auth service out of Cipher, and the program is then the only way.

While both run, they share the sign-ins of one hub.
So a hub changes from Cipher to the program without a pause:

1. Unset `BROKER_NATS_HOLD_READ` at Cipher if it is `true`.
   The program does not know the writer hold, and does not start beside that setting.
2. Give Cipher `BROKER_NATS_LOGIN_ACCOUNT` and the entry for the test session in `BROKER_EXCHANGE_JOB_ACCOUNTS`, as [step 4 for a new hub](../README.md#on-a-new-hub-with-cipher) has them.
   If Cipher cuts connections, add the program's own `connection-cut` entry to `BROKER_NATS_SERVICES`, beside Cipher's.
   Leave `BROKER_NATS_LOGIN_URL` unset, and roll Cipher out.
3. Deploy the program with Cipher's keys, Cipher's login database and the id that Cipher's log names for it.
   Give each setting of the login in `settings` the value that it has at Cipher.
   Else a session is let in by one of the two and refused by the other.
   If Cipher has `BROKER_NATS_PROGRAM_RECORDS_FILE`, give the program the same text in [`programRecords`](../README.md#the-program-records-of-the-login).
   From here on both answer.
4. Set `BROKER_NATS_LOGIN_URL`, `BROKER_NATS_LOGIN_TOKEN_FILE` and `BROKER_NATS_LOGIN_PUBLIC_URL` at Cipher, and roll it out.
   Each new copy of Cipher answers no sign-in, and asks the program for the path of a session's mail.

To go back, unset the three settings of step 4, roll Cipher out, and only then remove the program.
Until then the settings of the login have to stay equal at both.

'''
n=once(n,"#### The daemons' shared login\n",two+"#### The daemons' shared login\n")
wr(N,n)

S='packages/envoy/infra/docs/nats-seeds.md'
d=rd(S)
d=once(d,"""Every pod of this module that mounts an nkey user seed as a file runs `seed-stat` first: the
session listener of `gcp:ClusteredNatsHub` with a seed, and the app and the listener of
`gcp:Dispatch` without `natsAudience`. A pod in the token mode mounts no seed and runs none.
""","""These pods mount an nkey user seed as a file and run `seed-stat` first: the
session listener of `gcp:ClusteredNatsHub` with a seed, and the app and the listener of
`gcp:Dispatch` without `natsAudience`. A pod in the token mode mounts no seed and runs none.
A pod of `gcp:EnvoyLogin` mounts three seeds and runs none either: the program itself names a seed
file that it cannot read or that does not fit the hub's public keys.
""")
wr(S,d)
