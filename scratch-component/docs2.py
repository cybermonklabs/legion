root='/legion/scratch/tmp/impl/component/'
def once(s,a,c):
    assert s.count(a)==1,(a[:80],s.count(a)); return s.replace(a,c)
P='packages/envoy/deploy/README.md'
s=open(root+'main/'+P).read()
new='''## A hub with an auth service

The NATS server in `compose/single-node.compose.yml` has no auth service, and it listens on this machine alone.
A hub for clients on other machines lets each of them in through an auth service, which reads the client's token.
On GKE the components [`gcp:ClusteredNatsHub`](../infra/README.md#gcpclusterednatshub) and [`gcp:EnvoyLogin`](../infra/README.md#deploy-the-login) write all settings of this section.
Without them, write the hub's file and the programs' environments yourself.

The auth service runs in one of two ways, inside Cipher or as the program `envoy-login`.
[Two ways to run the auth service](../infra/docs/nats-hub.md#two-ways-to-run-the-auth-service) says what each one is for, and how a hub changes from one to the other.
[The broker's guide](../../../docs/site/src/content/docs/broker/operate.md) describes each setting.
In the blocks below each `<…>` is a value of your own.

### The keys and the hub's file

Both ways take the same three keys and the same file.
[`nk`](https://github.com/nats-io/nkeys) makes a key and prints its seed, then its public key:

```sh
nk -gen user -pubout
nk -gen account -pubout
nk -gen curve -pubout
```

Put each seed into a file that the program which answers can read, and nobody else.
The hub's file holds the public keys alone:

```text
server_name: "<name of this server>"
listen: "0.0.0.0:4222"
jetstream {
  store_dir: "<directory>"
}
authorization {
  users: [
    {"nkey": "<U…, the user's public key>", "permissions": {"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}}
  ]
  auth_callout {
    issuer: "<A…, the account's public key>"
    auth_users: ["<U…, the user's public key>"]
    xkey: "<X…, the curve key's public key>"
  }
  timeout: 2
}
ping_interval: "20s"
ping_max: 2
```

Port 4222 has no TLS here, and clients send their tokens over it.
So let clients reach it over a private network alone, or add a `tls` block.

### Cipher answers the sign-ins

Add these settings to Cipher's own:

```text
BROKER_NATS_URLS=nats://<the hub's address>:4222
BROKER_NATS_SEED_FILE=<file with the user's seed>
BROKER_NATS_ISSUER_SEED_FILE=<file with the account's seed>
BROKER_NATS_XKEY_SEED_FILE=<file with the curve key's seed>
BROKER_NATS_LOGIN_DATABASE_URL=postgres://<user>:<password>@<host>:5432/<the login's database>
BROKER_K8S_OIDC_ISSUER=<issuer of the cluster whose accounts sign in>
BROKER_K8S_OIDC_AUDIENCE=<audience of a token for Cipher>
BROKER_NATS_K8S_AUDIENCE=<audience of a token for the hub>
BROKER_NATS_SERVICES=listener/<machine id>/*=system:serviceaccount:<namespace>:<the listener's account> connection-cut/-/*=system:serviceaccount:<namespace>:<Cipher's account>
BROKER_NATS_LEGION_PROJECTS=<KEY>
BROKER_NATS_LISTENER_MACHINE_IDS=<machine id>
BROKER_NATS_SERVER_NAMES=<name of this server>
NATS_SERVICE_TOKEN_FILE=<file with a token of Cipher's account for the hub>
```

The last two settings and the entry `connection-cut` go together.
With them Cipher cuts a connection once its right has ended.
Leave out all three, and a connection stays until its login ends, 15 minutes at most.

### `envoy-login` answers the sign-ins

Cipher then has no seed of the login and no address of the hub.
Add these settings to Cipher's own:

```text
BROKER_NATS_LOGIN_ACCOUNT=system:serviceaccount:<namespace>:<the program's account>
BROKER_NATS_LOGIN_URL=http://<the program's address>:13390
BROKER_NATS_LOGIN_TOKEN_FILE=<file with a token of Cipher's account for the program>
BROKER_NATS_LOGIN_PUBLIC_URL=https://<the program's address for an operator>
BROKER_NATS_LOGIN_DATABASE_URL=postgres://<user>:<password>@<host>:5432/<the login's database>
BROKER_K8S_OIDC_ISSUER=<issuer of the cluster whose accounts sign in>
BROKER_K8S_OIDC_AUDIENCE=<audience of a token for Cipher>
BROKER_EXCHANGE_K8S_AUDIENCE=<audience of a token that is traded at Cipher>
BROKER_EXCHANGE_JOB_ACCOUNTS=system:serviceaccount:<namespace>:<the program's account>=public=envoy-login-look
BROKER_NATS_K8S_AUDIENCE=<audience of a token for the hub>
BROKER_NATS_SERVICES=listener/<machine id>/*=system:serviceaccount:<namespace>:<the listener's account> connection-cut/-/*=system:serviceaccount:<namespace>:<the program's account>
BROKER_NATS_SERVER_NAMES=<name of this server>
```

Start Cipher first.
It makes the login's tables, and writes the id of that database into its log.
Then start `envoy-login`, a command of Envoy's image, with this environment:

```text
ENVOY_LOGIN_MODE=answer
ENVOY_LOGIN_LISTEN_ADDR=0.0.0.0:13390
ENVOY_LOGIN_METRICS_LISTEN_ADDR=0.0.0.0:13392
ENVOY_LOGIN_HUB_KEYS=user=<U…>,issuer=<A…>,xkey=<X…>
ENVOY_LOGIN_DATABASE_ID=<id from Cipher's log>
ENVOY_LOGIN_CIPHER_URL=http://<Cipher's address>:<port>
ENVOY_LOGIN_CIPHER_PUBLIC_URL=<Cipher's BROKER_PUBLIC_URL, letter for letter>
ENVOY_LOGIN_CIPHER_ACCOUNTS=system:serviceaccount:<namespace>:<Cipher's account>
ENVOY_LOGIN_CIPHER_TOKEN_FILE=<file with a token of the program's account for Cipher>
ENVOY_LOGIN_EXCHANGE_TOKEN_FILE=<file with a token of the program's account that is traded at Cipher>
BROKER_NATS_URLS=nats://<the hub's address>:4222
BROKER_NATS_SEED_FILE=<file with the user's seed>
BROKER_NATS_ISSUER_SEED_FILE=<file with the account's seed>
BROKER_NATS_XKEY_SEED_FILE=<file with the curve key's seed>
BROKER_NATS_LOGIN_DATABASE_URL=postgres://<user>:<password>@<host>:5432/<the login's database>
BROKER_K8S_OIDC_ISSUER=<as at Cipher>
BROKER_K8S_OIDC_AUDIENCE=<audience of a token for the program>
BROKER_NATS_K8S_AUDIENCE=<as at Cipher>
BROKER_NATS_SERVICES=<as at Cipher>
BROKER_NATS_LEGION_PROJECTS=<KEY>
BROKER_NATS_LISTENER_MACHINE_IDS=<machine id>
BROKER_NATS_SERVER_NAMES=<as at Cipher>
NATS_SERVICE_TOKEN_FILE=<file with a token of the program's account for the hub>
```

The program reads each token's file anew, so whatever writes the files replaces a token before it expires.
Port 13390 is for Cipher and for an operator, and port 13392 for the health checks `/livez` and `/readyz` and for `/metrics`.
Neither has TLS, so let nobody else reach them.
If `BROKER_NATS_SERVICES` also has a `dispatch` entry, give the program Cipher's file of program records in `BROKER_NATS_PROGRAM_RECORDS_FILE`.
Without a cut, leave `BROKER_NATS_SERVER_NAMES` and the entry `connection-cut` out at both, and give the program `ENVOY_LOGIN_WITHOUT_CUT=true`.

**Without Cipher,** a sign-in service of your own answers about the sessions' tokens:

1. Run `envoy-login migrate` with `BROKER_NATS_LOGIN_DATABASE_URL`.
   It makes the tables and prints the database's id.
2. Start the program with the environment above and these changes:
   - `ENVOY_LOGIN_WITHOUT_CIPHER=true` is added.
   - `ENVOY_LOGIN_CIPHER_URL` and `ENVOY_LOGIN_CIPHER_TOKEN_FILE` name the sign-in service and the token for it.
   - `ENVOY_LOGIN_CIPHER_PUBLIC_URL`, `ENVOY_LOGIN_CIPHER_ACCOUNTS` and `ENVOY_LOGIN_EXCHANGE_TOKEN_FILE` are left out.
   - `ENVOY_LOGIN_DATABASE_ID` is the id of step 1.

'''
s=once(s,'## Sync to a remote host\n',new+'## Sync to a remote host\n')
open(root+'tree/'+P,'w').write(s)
