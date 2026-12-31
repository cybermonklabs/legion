diff --git a/docs/site/src/content/docs/broker/guides/troubleshooting.md b/docs/site/src/content/docs/broker/guides/troubleshooting.md
index e89fcdfea71..e2ba543ffad 100644
--- a/docs/site/src/content/docs/broker/guides/troubleshooting.md
+++ b/docs/site/src/content/docs/broker/guides/troubleshooting.md
@@ -169,7 +169,7 @@ knows whether the broker made, or revoked, the enrollment. These messages say so
 | `enrol … PROJECT_NOT_VISIBLE` (HTTP 403) | The session named a project its person cannot see, or one Dispatch does not hold. The answer is the same for both. No session was enrolled. | Name only projects you see in Dispatch, by their keys. |
 | `enrol … PROJECTS_REQUIRED` (HTTP 403) | Dispatch calls the person a restricted member, who sees only the projects that name them, and a session under that person's sign-in named none. A restricted member's machine login and pod login enroll nothing at all (`RESTRICTED_MEMBER_ENROLLS_NOTHING`). | Set `AGENT_SECRETS_PROJECTS` (or pass `--projects`) to the projects this session works on. |
 | `enrol … PROJECTS_INVALID` or `PROJECTS_NEED_A_PERSON` (HTTP 400), or, before anything is sent, `--projects is not a list of project keys: …` or `AGENT_SECRETS_PROJECTS is not a list of project keys: …` | The list is not one: more than 16 keys, a key that is not a Dispatch project key, or one named twice; or a service's pod or a machine's own session named projects, which only a person's session or a person's pod does (a service's pod's project is its exchange entry's). The message names the setting and the rule, never the value, since a value that is no list is where a credential pasted in the wrong place shows up. For `PROJECTS_NEED_A_PERSON`, `enroll --pod` names the setting it read the list from (`AGENT_SECRETS_PROJECTS` or `--projects`); `register` and `enroll --helper` print the broker's words alone. | Fix `AGENT_SECRETS_PROJECTS` or `--projects`; for a service's pod, leave them unset. |
-| `enrol … PROJECTS_UNCHECKED` (HTTP 503) | The session named projects and the broker could not check them with Dispatch: it holds no `BROKER_PROJECT_ACCESS_URL`, or Dispatch did not answer. A session under a person's sign-in naming none enrols as before, logged as enrolled unchecked; a session under a person's machine login or pod login enrols nothing while Dispatch cannot say what kind of member the person is, and is refused `503 MEMBER_KIND_UNCHECKABLE` before its list is read. When the message says the broker's own account token was refused or could not be read, no person's session enrols, naming projects or not: Dispatch does not list the broker as an account that may ask, or the broker cannot read its token file. When it names a member kind the broker does not know, a person's session naming no project is refused, since that kind is what the broker asks of a session naming none; one naming projects asks only whether its person may see each. A service's pod and a machine's own session ask Dispatch nothing at enrollment and enrol as before. | Retry once Dispatch answers; tell whoever runs the broker if it holds no project access, if its account token is refused or unreadable, or if Dispatch answers an unknown member kind. |
+| `enrol … PROJECTS_UNCHECKED` (HTTP 503) | The session named projects and the broker could not check them with Dispatch: it holds no `BROKER_PROJECT_ACCESS_URL`, or Dispatch did not answer. A session under a person's sign-in naming none enrols as before, logged as enrolled unchecked, unless Dispatch last answered that the person is a restricted member: it is then refused so too; a session under a person's machine login or pod login enrols nothing while Dispatch cannot say what kind of member the person is, and is refused `503 MEMBER_KIND_UNCHECKABLE` before its list is read. When the message says the broker's own account token was refused or could not be read, no person's session enrols, naming projects or not: Dispatch does not list the broker as an account that may ask, or the broker cannot read its token file. When it names a member kind the broker does not know, a person's session naming no project is refused, since that kind is what the broker asks of a session naming none; one naming projects asks only whether its person may see each. A service's pod and a machine's own session ask Dispatch nothing at enrollment and enrol as before. | Retry once Dispatch answers; tell whoever runs the broker if it holds no project access, if its account token is refused or unreadable, or if Dispatch answers an unknown member kind. |
 | `HTTP 400 invalid_grant: … The session name '…' belongs to another identity…`, in a session's notice that it holds no relay subject, or in a `dispatch` or Envoy call's error | The broker holds a session name for the principal that first wrote under it, until 90 days after the last token minted under it expires, and the trade was made as another principal. The rest of the sentence names the holder by its kind: `the one the broker's configuration fixes it for`; `another identity of <you>`, your own sign-in on a machine, machine login or Dispatch sign-in; `another person`, named by no address; `a machine's own Google identity`; `a Kubernetes service account's pods`; or `a GitHub Actions workflow`. A broker of an earlier release says `one the broker's configuration fixes it for, or one that has written under it within the last 90 days` and names no holder. A session that traded as its machine before you ran `agent-secrets login` there is admitted under its name once it trades as you on a machine of that account, at each trade where that machine's own trade under the name would be granted, and each such token lives at most five minutes; the machine keeps holding the name. `… and may not trade under it now` says that machine's own trade would be refused too. | Do what the sentence says: trade as the identity it names (your other sign-in or machine login, or that machine, or a person signed in on it), or start the session under a new id. Whoever runs the broker can read the holder on the refusal's log line (`holder`) and free a name sooner by deleting its row from `oauth_session_bindings`. |
 | `HTTP 503 temporarily_unavailable: … Whether the machine this sign-in acts through may write under the session name could not be decided; try again.` | The machine your sign-in acts through holds the session name, and the broker could not decide the hold or the project of the person that machine's entry names: Dispatch could not be asked and the broker could not read the standing it kept, it could not keep Dispatch's answer, or the deadline it served that person until had passed. So it could not decide whether that machine's own trade would be granted. Only a failed read of who holds the name answers `500 server_error` instead. | Nothing: the client trades again. Tell whoever runs the broker if it keeps happening. |
 
diff --git a/docs/site/src/content/docs/broker/operate.md b/docs/site/src/content/docs/broker/operate.md
index 77d54e5b5d6..8c484b7b6a5 100644
--- a/docs/site/src/content/docs/broker/operate.md
+++ b/docs/site/src/content/docs/broker/operate.md
@@ -424,8 +424,9 @@ for ended pods and lets it in.
 
 With both, each broker looks every 2 seconds for rights that have ended and has the hub's servers end
 their connections, within 10 seconds of the end. Such an end is a change of a session's mail path, a
-new link of it, or the operator's end of a pod or an account (below). A token, a credential or a sign-in
-that ends leaves its connections until their logins end. The cut is in force once every broker process of the
+new link of it, the operator's end of a pod or an account (below), or the loss of a project, of which
+Dispatch tells the broker. A token that ends for another reason, a credential and a sign-in leave their
+connections until their logins end. The cut is in force once every broker process of the
 stack runs with both settings. An end that was stored before that is not lost: the first look finds it.
 A new link that an older broker gave is not among them, so the answer to a move within 12 minutes of it
 can say too early that the old path has ended.
@@ -435,8 +436,8 @@ can say too early that the old path has ended.
   that stood still can pass on what it already had. For a server that does not come back, take its name
   out of `BROKER_NATS_SERVER_NAMES` and start every broker again: it then holds no end open.
 - **One log line for each cut**, `broker: cut a NATS connection`, names the `server`, the number of the
-  `connection` there, its `user`, the `cause` (`path_changed`, `pod_ended` or `account_ended`), the
-  `pending_bytes` that the server had not sent it yet, and the `outcome`. Two brokers can find the same
+  `connection` there, its `user`, the `cause` (`path_changed`, `pod_ended`,
+  `account_ended` or `access_lost`), the `pending_bytes` that the server had not sent it yet, and the `outcome`. Two brokers can find the same
   connection, and then one of them logs `outcome=not_cut`, since the server no longer had it. The line
   `broker: the login that cuts NATS connections signed in` comes each time a broker has a new connection of
   its own to a server: once for each server at a start, and again every few minutes, since that login ends too.
@@ -447,6 +448,11 @@ can say too early that the old path has ended.
   one line says so,
   `broker: the looks for sessions that ask for another list of projects failed, …`, and one that they
   work again; meanwhile each such session waits for that end.
+- **The tokens that a lost project ends stand in the broker's own database.** While that database does not
+  answer, their connections stay, the other ends are cut as before, and the look does not count as done, so
+  the alert on a cut that does not look fires ([What to alert on](#what-to-alert-on)). One line says so,
+  `broker: the tokens that ended with a loss of access could not be read or written down for the cut of their NATS connections, …`,
+  and one that they are cut again.
 
 **To end one pod of a service, or a Google service account's tokens**, the operator's entry of
 `BROKER_NATS_SERVICES` sends `POST /v1/nats/ends` with its platform token and a `reason`:
@@ -2645,7 +2651,8 @@ The broker takes the subcommands `end-sessions`, `versions` ([A migration record
 another file](#a-migration-recorded-under-another-file)), `revoke-dispatch-signins` (step 3 of
 rolling `BROKER_DISPATCH_SIGNIN` back, above), `old-sessions`, which counts the sessions the broker
 knew before it kept what each session's tokens were issued for, by kind of principal and by service
-account, and names none, `issuer-keys` ([Rotating the token-signing
+account, and names none, `after-restore` ([After a restore of the broker's
+database](#after-a-restore-of-the-brokers-database)), `issuer-keys` ([Rotating the token-signing
 key](#rotating-the-token-signing-key)), `profiles check`, which reads the
 file `BROKER_PROFILES_FILE` names and needs no setting, `approvals count`, which reads a file of
 log entries, `policy-config`, which reads a settings file and no setting
@@ -2654,11 +2661,11 @@ committed policy head's identity ([The committed policy head](#the-committed-pol
 `policy-addresses`, which lists or retires the addresses the revision fence waits at ([The
 revision fence](#the-revision-fence)); the removed `airlock-check` is refused naming `profiles
 check`, anything else is refused with a usage line, and `envoy-broker` with no argument serves.
-The first five, `policy-head` and `policy-addresses` read the broker's database, sign in to it as
+The first six, `policy-head` and `policy-addresses` read the broker's database, sign in to it as
 the server does, and bind no listener. `end-sessions` and `versions` read the broker's settings,
 so either runs in any one-off process of the image that has what the serving broker has, all
-three items below. `revoke-dispatch-signins`, `old-sessions`, `issuer-keys`, `policy-head` and
-`policy-addresses` read no broker setting but `BROKER_DATABASE_URL` (`config.LoadDatabase`), so each
+three items below. `revoke-dispatch-signins`, `old-sessions`, `after-restore`, `issuer-keys`,
+`policy-head` and `policy-addresses` read no broker setting but `BROKER_DATABASE_URL` (`config.LoadDatabase`), so each
 needs the first item alone, signing in by RDS IAM token or by password as that item says:
 
 - a route to the broker's database, such as any proxy the broker's pods reach it through, and the
@@ -2681,10 +2688,11 @@ Take those from wherever your deployment keeps them, and run the subcommand wher
 run a one-off process of the image: an exec into a broker pod,
 `kubectl -n <namespace> exec <broker pod> -- envoy-broker end-sessions ada@example.com`, or a
 one-off pod, job or container of the image with those settings in its environment. `end-sessions`
-writes through that login, and `revoke-dispatch-signins` and `issuer-keys` through the broker
-itself; `versions` and `policy-head` write nothing. Run `end-sessions`, `revoke-dispatch-signins`
+writes through that login, and `revoke-dispatch-signins`, `after-restore` and `issuer-keys` through the
+broker itself; `versions` and `policy-head` write nothing. Run `end-sessions`, `revoke-dispatch-signins`
 and `issuer-keys` with the image that serves now, `versions` with the image you mean to roll out,
-and `policy-head` with a released image, never a build of a branch.
+`after-restore` with the image that serves after the restore, and `policy-head` with a released image,
+never a build of a branch.
 
 ### A broker that signs nobody in
 
@@ -2835,7 +2843,7 @@ to start while the removed `BROKER_DATABASE_PASSWORD` is set or the URL names it
 | The Envoy hub's NATS auth service (optional) | With `BROKER_NATS_URLS`, the broker answers the authorization of each connection the Envoy hub sends it: a session presenting its broker access token and a proof of its key gets its own delivery channel, and a service presenting a platform token for `BROKER_NATS_K8S_AUDIENCE` or `BROKER_NATS_GOOGLE_AUDIENCE`, from an account `BROKER_NATS_SERVICES` lists, gets its kind's grant; an `edge-listener` entry's connection gets the edge listener's grant for the projects its entry lists. A session's user expires with its token, or ten minutes after the hub asked where that comes first: the hub then closes the connection, and the session's client connects again and is decided again, so a token the broker no longer holds live keeps an open connection for ten minutes at most. The event store's NATS reader, Redpanda Connect, presents ClickHouse's credential, the CONNECT user `clickhouse` and, as its password, a NATS user JWT that the account key `BROKER_NATS_CLICKHOUSE_ISSUER` names signed, with an issue time and an expiry at most 30 days after it and after the broker's clock, and gets ClickHouse's grant (the info, pull and acknowledgements of its two durables, and `_INBOX.>`) until the JWT's expiry or 900 seconds after the hub asked, whichever comes first; the deployment holds that key's seed and the broker only its public key, and a value that is not an account public key, or is the public key of `BROKER_NATS_ISSUER_SEED_FILE`'s seed, refuses the start, naming the setting and never the value. Changing `BROKER_NATS_CLICKHOUSE_ISSUER` ends no connection already admitted, and from then every JWT the old key signed is refused, the reader's included: once the reader connects again or restarts, it is refused until a JWT the new key signed is in its Secret. To revoke a leaked JWT or the old key, take both steps. First, set the new key: give the deployment's job that mints the reader's JWTs the new account key's seed, set `BROKER_NATS_CLICKHOUSE_ISSUER` to its public key and roll out the broker, then have that job write a JWT the new key signed to the reader's Secret at once and restart the reader; where the job is a Kubernetes CronJob, `kubectl -n <namespace> create job --from=cronjob/<minter> <minter>-now` runs it at once. Second, end the old JWT's live connections: each stays open until its user expires, at most 900 seconds after the hub asked and no later than the JWT's expiry, unless the hub's servers restart in turn or the connection is kicked. Restart the hub's servers one at a time (`kubectl -n <namespace> rollout restart statefulset/<n>`), or kick each connection of the user `clickhouse` that started before the broker's rollout (the hub's `/connz?auth=1` lists each with its id, its start and its user `clickhouse/<user key>`) with nats-server's kick request, `$SYS.REQ.SERVER.<server id>.KICK` with `{"cid":<id>}`, sent from a system-account user. A connection ended either way connects again, and is refused unless it presents a JWT the new key signed. `BROKER_NATS_SERVICES` lists whitespace-separated `<kind>/<machine id or ->/<* or ->=<account>[=<issuer name>[,<issuer name>…]]` entries, an `edge-listener` entry's projects in place of `*` or `-`. A Kubernetes account's token is verified against the issuer of `BROKER_K8S_OIDC_ISSUER` that it names, with the keys the broker reads for that issuer in the background, so an issuer it cannot read stops no start and its tokens are refused until it can. The token is taken only from the issuers the account's entry names, an `edge-listener` entry's and the `operator` entry's as any other's, by their names in `BROKER_K8S_OIDC_ISSUER`, and an entry that names none takes the first issuer of that list alone, so an entry written for one cluster keeps its meaning while that cluster stays first in the list. A listed account's token from an issuer its entry does not name is refused as an account no entry lists, and the broker refuses to start on an entry that names an issuer the list does not hold, names one twice, names one on a `google:` account, or names any while `BROKER_K8S_OIDC_ISSUER` is one bare URL or unset. Every user it admits expires at most 900 seconds after the hub's own time of its request, whatever the credential: a service whose platform token lives an hour gets a user that lives 900 seconds. A user expires sooner where its credential does, at a session's `not_held_until`, or at a session's or the operator's ten-minute limit. No setting changes the 900 seconds, a longer `BROKER_ACCESS_TOKEN_SECONDS` included. The hub closes a connection when its user expires, and a client that connects again is decided again. It connects to the hub as the user `BROKER_NATS_SEED_FILE` holds, signs with the account seed in `BROKER_NATS_ISSUER_SEED_FILE` and opens each request with the curve seed in `BROKER_NATS_XKEY_SEED_FILE`; each file is refused at startup unless it holds a seed of its kind. It places every client it admits, the operator and the hold's probe included, in the hub account `BROKER_NATS_ACCOUNT` names, `$G`, the global account, when unset; a hub that keeps JetStream in an account of its own names the account its clients sit in, never the account JetStream sits in (`JETSTREAM`, which refuses the start), and must declare that account before the broker names it, since the hub refuses every client placed in an account it does not have. A value that is neither `$G` nor one subject token of at most 64 letters, digits, `_` and `-`, or one that holds an nkey seed in any spelling (in either case, behind a prefix, or split by `-` or `_`), refuses the start, naming the setting and never the value. A hub server whose render names a layout step writes the server tag `envoy-layout-<step>`, which reaches the broker in each authorization request: the broker then places each client of that server where the step's declaration places it, whatever `BROKER_NATS_ACCOUNT` names, so during a roll each server's connections follow its own step, and it refuses `layout_unknown` a request whose tags name a step this broker does not carry, or two steps. A hub writes the tag only while its `accountLayout` input names a step, and a server with no tag has every client placed as above. No grant the broker answers but the held operator's admits either stream barrier, `notifications.envoy.hold.barrier` or `notifications.envoy.mailbox.hold.barrier`, and each grant whose publish allow overlaps a flow-control form of the context records or one of the three role-lease keys, `$KV.envoy_role_leases.dropped.rebuilt.>`, `$KV.envoy_role_leases.hold.barrier` and `$KV.envoy_role_leases.accounts.moved`, denies it, but the held operator's own held rows on a key. Every replica answers in one queue group, so a stopped replica delays no connection. With none of these set the broker runs no auth service. `BROKER_NATS_SERVICES` may list one `operator` entry, the deployment's one operator identity, whose grant follows the NATS writer hold's phase, and one `probe` entry, the hold's probe. The operator entry's account also connects as two more kinds of CONNECT user, each admitted only while the hold row reads `held` and refused `operator_user_not_held` otherwise: `hold-census`, the hold's census reader, placed in the system account `$SYS` with only the `CONNZ`, `ACCOUNTZ` and `JSZ` requests to every server and a connection's `KICK`, whatever the server's step; and `operator-<account word>`, one for each store account of a layout step, placed in that account with the held rows of its streams, and admitted only from a server whose step declares that account. Under a layout step the operator's user `service` sits in `CLIENTS`, which holds no stream, and gets the `prepare` phase's grant while the row reads `held`. The broker answers no grant in `$SYS` but the hold census's and the `connection-cut` login's. Rolling the broker back reaches a callout connection already open only when it reconnects, since the hub's servers keep the grant each was given: end a rollback with a rollout restart of the hub's pods, which is no proof that a restart occurred. Never roll the broker back below the release that reads the step tag and carries the stream barriers' deny, while any hub's render carries a step tag: an earlier broker reads no tag and places every client in the account `BROKER_NATS_ACCOUNT` names, which has lost JetStream under a layout step. Once a stack's `ENVOY_NOTIFICATIONS` captures a barrier subject, roll neither the broker nor the hub's pin back below that release until the capture is removed, since the deny is what keeps every identity but the held operator off the barriers (`packages/envoy/infra/docs/nats-hub.md`, "The stream barriers' release", has the hub's side). The hold's row, the sessions' mail paths, their lists of projects and the key of the connections' labels live in the Postgres database that `BROKER_NATS_LOGIN_DATABASE_URL` names, or in this broker's own while that is unset (`packages/envoy/infra/docs/nats-hub.md`, "The login's own database"). The broker signs in to it as it does to `BROKER_DATABASE_URL`, and starts also while it is away: until it has read it once, it admits the operator alone, and refuses a service `login_database_unread` and a session `path_try_again`, or `hold_unknown` with `BROKER_NATS_HOLD_READ=true`. It reads the paths, and stores the lists of projects, on a pool of its own (`BROKER_NATS_PATH_POOL_SIZE`, default 8, at most 64). Raise this pool and the hold's (below) where the login's database stands far from the broker, since a connection then carries fewer reads a second. A broker that serves a hub opens this pool whole at its start and keeps its connections, and with `BROKER_NATS_HOLD_READ=true` the hold's too. A statement that such a connection has prepared fails once a migration has changed the type of a column that it reads: start each copy again after a release that says so. A sign-in on a connection that gives no answer is refused, and so is one that has to wait for a connection of a full pool for longer than the read may take (500 ms for the hold, 200 ms for a path and 200 ms more for a list). So while connections are dead, a pool with fewer connections than sign-ins at once refuses more than one for each. One copy decides at most 64 sign-ins at once. Each copy of the broker also opens an ordinary pool to that database, of as many connections as `pool_max_conns` in `BROKER_NATS_LOGIN_DATABASE_URL` says (unset: 4, or the number of processors if that is more). A copy without `BROKER_NATS_URLS` opens this pool alone and reads the paths of its token requests on it, so `pool_max_conns` has to be large enough for them. The database has to allow the sum of the three pools for every copy, and twice that during a rollout. The hold's row is signed by the operator's Ed25519 key, whose public halves are `BROKER_NATS_HOLD_SIGNING_KEYS`, and only the operator writes it, through `/v1/nats-hold`, whose routes take the operator's token, as the auth service does, only from an issuer the `operator` entry names. With `BROKER_NATS_HOLD_READ=true` (default `false`) the auth service reads the row at each decision on a pool of its own (`BROKER_NATS_HOLD_POOL_SIZE`, default 2, at most 64) and, while no row that verifies can be read, refuses every client but the operator and the `connection-cut` login; the broker then needs the `operator` entry and the signing keys to start, and starts with no row, so the operator writes the first row (`POST /v1/nats-hold/restore`) before the setting is turned on. With `BROKER_NATS_STREAMS_OPERATOR_MADE=true` (default `false`) the auth service answers every client but the operator and the `topology` entry's without a stream create, update, delete or restore, so of the clients that it answers only the operator and the topology Job make or change a JetStream stream, the Job only the streams of its table, and only the operator removes one; the two audit drills, `audit-drill` and `audit-drill-control`, keep the delete of `audit/drill`, a stream that cannot exist; turn it on only once every other Envoy program beside the auth service starts with `ENVOY_STREAMS_OPERATOR_MADE=1` and reads its streams, since a program that makes its own streams is then refused the creates its start sends, and only once the hub holds every store that a running program needs, since the operator's grant holds those calls only while the hold row reads `held` (`packages/envoy/infra/docs/nats-hub.md`, "The stores that the Job does not make"). Each of the two settings is `true`, `false` or unset, and any other value refuses the start, naming the setting. |
 | The model judge (optional) | Set `BROKER_JUDGE_MODEL_URL`, `BROKER_JUDGE_MODEL` and `BROKER_JUDGE_MODEL_AUDIENCE` together. The broker reaches the model over HTTPS with a Google identity token for that audience. With `BROKER_JUDGE_MODEL_ACCOUNT`, it mints the named service account's identity token through `iamcredentials.googleapis.com` on port 443, using the metadata server's access token and `roles/iam.serviceAccountOpenIdTokenCreator` on that account. If that mint fails, the request goes to a person; the broker does not fall back to its own identity token. The judge also requires the Dispatch reader below. |
 | The judge and assignee lookup's Dispatch reader (optional) | Set `BROKER_JUDGE_DISPATCH_URL` to Dispatch's origin and `BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE` to the pod token projected for `BROKER_EXCHANGE_K8S_AUDIENCE`. List this account in `BROKER_EXCHANGE_READ_ACCOUNTS` with both service and session `dispatch-judge`. The broker trades the projection at its own token endpoint and sends Dispatch only the issued token and a proof of the key it holds. Dispatch accepts it only for `GET /api/v1/issues/{key}`, `GET /api/v1/issues/{key}/artifacts/spec/text`, `GET /api/v1/asks/{id}` and the [caller-introspection routes](/legion/dispatch/reference/api/#the-scopes-a-route-or-field-value-needs). On all of them, the token must be read-only, under project scope `none`, with no named project. Private rows answer as missing. Dispatch logs the caller as `service:dispatch-judge` and the user agent as `envoy-broker-judge/<commit>`. The assignee lookup uses the same client even when no model is configured. |
-| Dispatch's project access (optional) | `BROKER_PROJECT_ACCESS_URL` names the Dispatch the broker asks about projects and people, through Dispatch's `GET /api/v1/projects/{key}/membership` and `GET /api/v1/access/person` routes, and `BROKER_PROJECT_ACCESS_TOKEN_FILE` names the broker's own projected ServiceAccount token for Dispatch's audience, read at call time and never at boot. Dispatch serves those routes from the release that reads `DISPATCH_ACCESS_ACCOUNTS`: leave both unset until the broker can reach such a Dispatch, since against an older one, every trade naming a project, and every trade of a machine login's token, is refused `temporarily_unavailable`, every enrollment under a person's machine login or pod login, and every secret request, release and new airlock call of a person's session, is refused `503 MEMBER_KIND_UNCHECKABLE`, and every approval of one decides nothing (the approval page says it could not decide the request). Dispatch must list that account in `DISPATCH_ACCESS_ACCOUNTS`, as its subject, or as `<subject>=<issuer name>` where Dispatch trusts several clusters' issuers: until it does, Dispatch refuses the account on both routes, `401 UNAUTHORIZED` while Dispatch's `DISPATCH_PROJECT_REPOSITORY_READERS` or `DISPATCH_ACCESS_ACCOUNTS` lists any entry and `403 ACCESS_ACCOUNT_REQUIRED` while neither does, and the broker reads the two alike: every trade that asks it is refused `server_error`, saying Dispatch refused the broker's account, an enrollment under a person's machine login or pod login is refused `503 MEMBER_KIND_UNCHECKABLE` saying the same, a person's session enrollment under a sign-in is refused `503 PROJECTS_UNCHECKED` whether it names projects or not (where an outage enrolls one naming none), and every other question below is answered as Dispatch being unreachable; the trade and the enrollments are refused the same way while the broker cannot read the token file. While Dispatch answers a member kind the broker does not know, a trade naming no project is refused, so is a person's session enrollment under a sign-in naming none, and every enrollment under that person's machine login or pod login and every secret request and release of their sessions is refused `503 MEMBER_KIND_UNCHECKABLE`; a sign-in's enrollment naming projects asks only whether its person may see each. The two are set together or not at all. The same two settings build the hold of refused people: the broker asks Dispatch's person route whether Dispatch holds the person a credential names, and refuses a held person `403 MEMBERSHIP_HELD` on its session and machine-credential routes, its airlock and its approval page, and `membership_held` at its token endpoint, while it still serves a held person's refresh grant, lease renewal and the calls that only end access. It keeps each answer, so while Dispatch cannot be asked a person it last answered held stays held and everyone else is served, with one WARN line a minute per person and `broker_hold_unchecked_total{last_answer}`; a broker that cannot tell is `503 HOLD_UNCHECKABLE`, or `server_error` at its token endpoint. A Dispatch that answers no `held` field is handled as an older Dispatch: the broker serves each person on their last answer, logs one WARN line a minute for the deployment and counts none; a kept held answer stays held, a kept not-held answer is served, and a person of whom no answer is kept is served unless the deadline rule below requires one. `BROKER_HOLD_REQUIRES_DEADLINE` is `true` on the broker of a deployment whose Dispatch runs behind Identity-Aware Proxy (`DISPATCH_IDENTITY=iap`), and unset or `false` everywhere else. With it `true`, the hold serves Dispatch's answer that a person is not held only until the deadline Dispatch put on it (`not_held_until`), refuses an answer naming no deadline as one it cannot tell, refuses a person of whom it keeps no answer while Dispatch cannot be asked, and says in each refusal of a held person that the Workspace Directory, not a sign-in, ends the hold. The broker refuses to start with it `true` and `BROKER_PROJECT_ACCESS_URL` unset, since that broker holds nobody, and with a value strconv.ParseBool does not accept (`BROKER_HOLD_REQUIRES_DEADLINE must be true or false`); it accepts `1` and `t` as true and `0` and `f` as false. The broker asks: at the token exchange, whether a person may see a project a token names and what kind of member a person is; at every enrollment under a person's machine login or pod login, every secret request, every approval and every release of a person's session, and every airlock connection of its grants, what kind of member that person is; at a person's session enrollment, whether its person may see each project its `--projects` list names, and, for a session under a sign-in naming none, what kind of member its person is (a service's pod and a machine's own session ask nothing; a person's pod whose account `BROKER_POD_OPERATORS` no longer maps to that person, or maps to another, is still asked about as the person it was made for); at each release of a secret carrying a `dispatch-project` tag, and at each airlock connection of a grant holding one, whether that project is private and whether the credential's person may still see it; for a `project-channels` secret asked for by a credential that names a private project, which Slack channels that project's owner named; for the approval page, the pending lists and each decision, whether the signed-in person may see the projects a request touches (its secrets' tags, the projects of the credential that asked and of the one the request hangs off now, and the project of each issue key its reason names: at most 16 projects for a new request, which `400 REQUEST_INVALID` enforces when it is made, and every project, at most 80 in a reason of 400 characters, for a request made before that rule or by a broker with neither setting; the broker keeps at most 4,096 answers, and keeps no new one past that); and, for the model judge, what kind of member the session's person is and whether a request is a private project's, which the judge then leaves to a person: before the model, inside the 5 seconds its policy, project and issue reads share, and again, afresh, when its approval is written. A pending list or a grant list gives its questions at most 3 seconds from the moment it reads its rows, inside the 5 seconds Dispatch waits for it, and leaves out, with a log line naming it, a request or grant whose answers have not come by then; it reads up to 64 of the rows waiting on its reader at once and asks Dispatch at most 16 questions at once, a row waiting on another row's question taking none of them, so one project Dispatch does not answer costs the list only the rows that name it, unless they are the first 64 rows waiting on its reader that it reads: a row waiting on such a project keeps its place until the 3 seconds have run out, so the rows after those 64 start only then, and each is listed only where it asks Dispatch nothing or the broker already holds every answer it needs. While the pending list reads the requests that name someone else as responsible, for at most 2 seconds, those reads take one of the 64 places between them, so for that long 63 rows waiting on its reader are read at once, and a row behind 63 such rows starts when those reads end, inside the 3 seconds. Answers are kept 30 seconds, apart from that last question, which is always asked of Dispatch, and every question is asked before a database transaction begins. No decision rests on an answer older than 30 seconds: the questions are asked in turn, a request's projects 16 at a time and each once for a whole list, so when the later ones take long enough for an earlier answer to pass 30 seconds before the decision, the broker asks every question again, and refuses as though Dispatch could not be asked if the answers pass 30 seconds a second time. While Dispatch does not answer, the reads of one person's member kind in flight together share one call, and a read that failed is the answer to that person's next reads for 2 seconds after it came back. What that leaves is one call at a time for each person: a caller in the first 2 seconds of a call waits for it up to its own bound; a later one is answered at once from what the broker kept, as when Dispatch does not answer, so a Dispatch that answers in 2 to 10 seconds is read as down for that person's other reads; and the first caller after the failure's 2 seconds starts the next call. While Dispatch cannot be asked, a token naming no project is minted as before, but for a machine login's: a machine login's trade asks what kind of member the login's approver is, since a restricted member's machine login is held to one project, and it is refused `temporarily_unavailable`, a list naming no project included, unless the broker keeps Dispatch's last answer that the approver is a full member. An operator entry's token naming no project whose entry names a person asks that person's member kind afresh, never answered by a failure the broker kept, and each such mint logs a warning naming the account, the session and the person, so such mints stop as soon as Dispatch answers again; where the broker keeps Dispatch's last answer that the person is a full member, it logs instead, at most once a minute per person, that it serves them as one. Every trade naming a project, an operator entry's included, is refused `temporarily_unavailable`, and each trade naming a person is held to the hold above as well. The same setting holds a restricted member's agents to no secret at all: an enrollment under a machine login or a pod login whose person Dispatch calls a restricted member is refused `403 RESTRICTED_MEMBER_ENROLLS_NOTHING`, and each secret request, each approval, each release and each call the airlock proxy carries asks again of the session's person, so a session such a person already had, enrolled while the setting was unset, is denied every secret `restricted-member`, an approval of a request it left pending is recorded as the policy's denial `restricted-member`, and its grants end at their next use, the airlock proxy refusing its next call `407 GRANT_NOT_LIVE` though it already holds the grant's values. While Dispatch cannot be asked, a person whose kept full member kind is no older than an hour (`projectaccess.KeptAnswerTTL`) is served at these checks, with one WARN line a minute and `broker_member_kind_unchecked_total{kept="full"}`; a restricted, missing, unreadable or stale kept kind refuses. A check with no serving full kind refuses: while the broker cannot learn from Dispatch whether a person is a restricted member, every enrollment under that person's machine login or pod login, every secret request of their sessions, every release of their grants and every new call the airlock proxy would carry for them is refused `503 MEMBER_KIND_UNCHECKABLE` naming the person and why, and every approval of one is refused (the approval page says it could not decide the request), with nothing written and nothing released; the caller asks again. What is logged depends on the path. The API port (enrollments, secret requests, releases) logs an error naming the person and the failure, and writes no line when the caller hung up first, which it counts as an answer the caller cancelled. The airlock proxy logs an error, or an INFO line when the caller hung up. The approval page writes no error, only its usual decision line, whose outcome says the request was unavailable. The model judge logs a warning that the request waits for its person, and hands it to that person. A person's sign-in on a machine is not held to the member-kind check at enrollment, since the broker checked its domain itself; its session is held to the list rule alone. With neither set the broker asks Dispatch nothing: it refuses every secret carrying a `dispatch-project` tag as `project-unchecked` and serves every other secret as before; a token naming no project and an operator entry's token are minted as before; a person's trade naming a project is refused, and so is a session enrollment naming projects (`503 PROJECTS_UNCHECKED`); every other enrollment and request is decided as before, a restricted member's included; and a new request or machine login whose reason names the issue keys of more than 16 projects is taken as before, since only a broker that asks Dispatch about a reason's projects refuses one (`400 REQUEST_INVALID`). The boot log's `project access check state=on` or `state=off` line says which. Each question above is its own call to that Dispatch, and every one of those calls goes through the same code (`internal/cipher/dispatchread`) with the same account token, so a token Dispatch refuses, or a token file the broker cannot read, is the broker's own credential failing for each of them alike: each question above is then answered as its sentence above says, with an error log line saying the broker's own account token was refused or could not be read. Every one of those calls names the broker in its `User-Agent` as `envoy-broker-project-access/<commit>`, the commit its image was built from, and goes to Dispatch's `/api/v1` as the judge's reads do, so a Dispatch whose deployment has ended `/api/v1` answers each of them `410 API_V1_ENDED`. |
+| Dispatch's project access (optional) | `BROKER_PROJECT_ACCESS_URL` names the Dispatch the broker asks about projects and people, through Dispatch's `GET /api/v1/projects/{key}/membership` and `GET /api/v1/access/person` routes, and `BROKER_PROJECT_ACCESS_TOKEN_FILE` names the broker's own projected ServiceAccount token for Dispatch's audience, read at call time and never at boot. Dispatch serves those routes from the release that reads `DISPATCH_ACCESS_ACCOUNTS`: leave both unset until the broker can reach such a Dispatch, since against an older one, every trade naming a project, and every trade of a machine login's token, is refused `temporarily_unavailable`, every enrollment under a person's machine login or pod login, and every secret request, release and new airlock call of a person's session, is refused `503 MEMBER_KIND_UNCHECKABLE`, and every approval of one decides nothing (the approval page says it could not decide the request). Dispatch must list that account in `DISPATCH_ACCESS_ACCOUNTS`, as its subject, or as `<subject>=<issuer name>` where Dispatch trusts several clusters' issuers: until it does, Dispatch refuses the account on both routes, `401 UNAUTHORIZED` while Dispatch's `DISPATCH_PROJECT_REPOSITORY_READERS` or `DISPATCH_ACCESS_ACCOUNTS` lists any entry and `403 ACCESS_ACCOUNT_REQUIRED` while neither does, and the broker reads the two alike: every trade that asks it is refused `server_error`, saying Dispatch refused the broker's account, an enrollment under a person's machine login or pod login is refused `503 MEMBER_KIND_UNCHECKABLE` saying the same, a person's session enrollment under a sign-in is refused `503 PROJECTS_UNCHECKED` whether it names projects or not (where an outage enrolls one naming none, unless Dispatch last answered that the person is a restricted member), and every other question below is answered as Dispatch being unreachable; the trade and the enrollments are refused the same way while the broker cannot read the token file. While Dispatch answers a member kind the broker does not know, a trade naming no project is refused, so is a person's session enrollment under a sign-in naming none, and every enrollment under that person's machine login or pod login and every secret request and release of their sessions is refused `503 MEMBER_KIND_UNCHECKABLE`; a sign-in's enrollment naming projects asks only whether its person may see each. The two are set together or not at all. The same two settings build the hold of refused people: the broker asks Dispatch's person route whether Dispatch holds the person a credential names, and refuses a held person `403 MEMBERSHIP_HELD` on its session and machine-credential routes, its airlock and its approval page, and `membership_held` at its token endpoint, while it still serves a held person's refresh grant, lease renewal and the calls that only end access. It keeps each answer, so while Dispatch cannot be asked a person it last answered held stays held and everyone else is served, with one WARN line a minute per person and `broker_hold_unchecked_total{last_answer}`; a broker that cannot tell is `503 HOLD_UNCHECKABLE`, or `server_error` at its token endpoint. A Dispatch that answers no `held` field is handled as an older Dispatch: the broker serves each person on their last answer, logs one WARN line a minute for the deployment and counts none; a kept held answer stays held, a kept not-held answer is served, and a person of whom no answer is kept is served unless the deadline rule below requires one. `BROKER_HOLD_REQUIRES_DEADLINE` is `true` on the broker of a deployment whose Dispatch runs behind Identity-Aware Proxy (`DISPATCH_IDENTITY=iap`), and unset or `false` everywhere else. With it `true`, the hold serves Dispatch's answer that a person is not held only until the deadline Dispatch put on it (`not_held_until`), refuses an answer naming no deadline as one it cannot tell, refuses a person of whom it keeps no answer while Dispatch cannot be asked, and says in each refusal of a held person that the Workspace Directory, not a sign-in, ends the hold. The broker refuses to start with it `true` and `BROKER_PROJECT_ACCESS_URL` unset, since that broker holds nobody, and with a value strconv.ParseBool does not accept (`BROKER_HOLD_REQUIRES_DEADLINE must be true or false`); it accepts `1` and `t` as true and `0` and `f` as false. The broker asks: at the token exchange, whether a person may see a project a token names and what kind of member a person is; at every enrollment under a person's machine login or pod login, every secret request, every approval and every release of a person's session, and every airlock connection of its grants, what kind of member that person is; at a person's session enrollment, whether its person may see each project its `--projects` list names, and, for a session under a sign-in naming none, what kind of member its person is (a service's pod and a machine's own session ask nothing; a person's pod whose account `BROKER_POD_OPERATORS` no longer maps to that person, or maps to another, is still asked about as the person it was made for); at each release of a secret carrying a `dispatch-project` tag, and at each airlock connection of a grant holding one, whether that project is private and whether the credential's person may still see it; for a `project-channels` secret asked for by a credential that names a private project, which Slack channels that project's owner named; for the approval page, the pending lists and each decision, whether the signed-in person may see the projects a request touches (its secrets' tags, the projects of the credential that asked and of the one the request hangs off now, and the project of each issue key its reason names: at most 16 projects for a new request, which `400 REQUEST_INVALID` enforces when it is made, and every project, at most 80 in a reason of 400 characters, for a request made before that rule or by a broker with neither setting; the broker keeps at most 4,096 answers, and keeps no new one past that); and, for the model judge, what kind of member the session's person is and whether a request is a private project's, which the judge then leaves to a person: before the model, inside the 5 seconds its policy, project and issue reads share, and again, afresh, when its approval is written. A pending list or a grant list gives its questions at most 3 seconds from the moment it reads its rows, inside the 5 seconds Dispatch waits for it, and leaves out, with a log line naming it, a request or grant whose answers have not come by then; it reads up to 64 of the rows waiting on its reader at once and asks Dispatch at most 16 questions at once, a row waiting on another row's question taking none of them, so one project Dispatch does not answer costs the list only the rows that name it, unless they are the first 64 rows waiting on its reader that it reads: a row waiting on such a project keeps its place until the 3 seconds have run out, so the rows after those 64 start only then, and each is listed only where it asks Dispatch nothing or the broker already holds every answer it needs. While the pending list reads the requests that name someone else as responsible, for at most 2 seconds, those reads take one of the 64 places between them, so for that long 63 rows waiting on its reader are read at once, and a row behind 63 such rows starts when those reads end, inside the 3 seconds. Answers are kept 30 seconds, apart from that last question, which is always asked of Dispatch, and every question is asked before a database transaction begins. No decision rests on an answer older than 30 seconds: the questions are asked in turn, a request's projects 16 at a time and each once for a whole list, so when the later ones take long enough for an earlier answer to pass 30 seconds before the decision, the broker asks every question again, and refuses as though Dispatch could not be asked if the answers pass 30 seconds a second time. While Dispatch does not answer, the reads of one person's member kind in flight together share one call, and a read that failed is the answer to that person's next reads for 2 seconds after it came back. What that leaves is one call at a time for each person: a caller in the first 2 seconds of a call waits for it up to its own bound; a later one is answered at once from what the broker kept, as when Dispatch does not answer, so a Dispatch that answers in 2 to 10 seconds is read as down for that person's other reads; and the first caller after the failure's 2 seconds starts the next call. While Dispatch cannot be asked, a token naming no project is minted as before, but for a machine login's: a machine login's trade asks what kind of member the login's approver is, since a restricted member's machine login is held to one project, and it is refused `temporarily_unavailable`, a list naming no project included, unless the broker keeps Dispatch's last answer that the approver is a full member. A person's own sign-in trade that names no project asks what kind of member the person is: for a restricted member, also one that Dispatch last answered so, it answers a good launcher credential with a token that has already ended, or `invalid_request` where the trade asks for a read token or a placeholder; with any other answer, or none, it mints as before. An operator entry's token naming no project whose entry names a person asks that person's member kind afresh, never answered by a failure the broker kept, and each such mint logs a warning naming the account, the session and the person, so such mints stop as soon as Dispatch answers again; where the broker keeps Dispatch's last answer that the person is a full member, it logs instead, at most once a minute per person, that it serves them as one, and where it keeps the answer that the person is a restricted member, the trade is refused `temporarily_unavailable`. Every trade naming a project, an operator entry's included, is refused `temporarily_unavailable`, and each trade naming a person is held to the hold above as well. The same setting holds a restricted member's agents to no secret at all: an enrollment under a machine login or a pod login whose person Dispatch calls a restricted member is refused `403 RESTRICTED_MEMBER_ENROLLS_NOTHING`, and each secret request, each approval, each release and each call the airlock proxy carries asks again of the session's person, so a session such a person already had, enrolled while the setting was unset, is denied every secret `restricted-member`, an approval of a request it left pending is recorded as the policy's denial `restricted-member`, and its grants end at their next use, the airlock proxy refusing its next call `407 GRANT_NOT_LIVE` though it already holds the grant's values. While Dispatch cannot be asked, a person whose kept full member kind is no older than an hour (`projectaccess.KeptAnswerTTL`) is served at these checks, with one WARN line a minute and `broker_member_kind_unchecked_total{kept="full"}`; a restricted, missing, unreadable or stale kept kind refuses. A check with no serving full kind refuses: while the broker cannot learn from Dispatch whether a person is a restricted member, every enrollment under that person's machine login or pod login, every secret request of their sessions, every release of their grants and every new call the airlock proxy would carry for them is refused `503 MEMBER_KIND_UNCHECKABLE` naming the person and why, and every approval of one is refused (the approval page says it could not decide the request), with nothing written and nothing released; the caller asks again. What is logged depends on the path. The API port (enrollments, secret requests, releases) logs an error naming the person and the failure, and writes no line when the caller hung up first, which it counts as an answer the caller cancelled. The airlock proxy logs an error, or an INFO line when the caller hung up. The approval page writes no error, only its usual decision line, whose outcome says the request was unavailable. The model judge logs a warning that the request waits for its person, and hands it to that person. A person's sign-in on a machine is not held to the member-kind check at enrollment, since the broker checked its domain itself; its session is held to the list rule alone. With neither set the broker asks Dispatch nothing: it refuses every secret carrying a `dispatch-project` tag as `project-unchecked` and serves every other secret as before; a token naming no project and an operator entry's token are minted as before; a person's trade naming a project is refused, and so is a session enrollment naming projects (`503 PROJECTS_UNCHECKED`); every other enrollment and request is decided as before, a restricted member's included; and a new request or machine login whose reason names the issue keys of more than 16 projects is taken as before, since only a broker that asks Dispatch about a reason's projects refuses one (`400 REQUEST_INVALID`). The boot log's `project access check state=on` or `state=off` line says which. Each question above is its own call to that Dispatch, and every one of those calls goes through the same code (`internal/cipher/dispatchread`) with the same account token, so a token Dispatch refuses, or a token file the broker cannot read, is the broker's own credential failing for each of them alike: each question above is then answered as its sentence above says, with an error log line saying the broker's own account token was refused or could not be read. Every one of those calls names the broker in its `User-Agent` as `envoy-broker-project-access/<commit>`, the commit its image was built from, and goes to Dispatch's `/api/v1` as the judge's reads do, so a Dispatch whose deployment has ended `/api/v1` answers each of them `410 API_V1_ENDED`. |
 | Dispatch's project repositories (optional) | `BROKER_PROJECT_REPOSITORIES_URL` names the Dispatch the broker asks which repositories a project's issues resolve to through `GET /api/v2/access/projects/{key}/repositories`. `BROKER_PROJECT_REPOSITORIES_TOKEN_FILE` names the broker's projected ServiceAccount token for Dispatch's audience, read at call time. Set both or neither. Dispatch admits the subjects listed in `DISPATCH_PROJECT_REPOSITORY_READERS`. The edge-listener API uses this read to decide which repository events to relay. With both unset, or when Dispatch cannot answer within two seconds, the edge-listener route answers `503 REPOSITORIES_UNKNOWN`. |
 
 To verify the Dispatch reader, run `envoy-broker judge-dispatch-check --issue KEY --ask UUID` inside a running broker pod.
@@ -4999,7 +5007,7 @@ the broker.
 - **A cut that does not look:** alert on an increase of `broker_nats_cut_looks_late_total`, and when
   `time() - max(broker_nats_cut_last_look_timestamp_seconds)` is above a minute. The counter rises when a
   look comes late, and the gauge stands still when none gets through, as while the database of the
-  login's own tables is away. One increase after a time without any broker is no fault.
+  login's own tables or the broker's own is away. One increase after a time without any broker is no fault.
 - **Connections without a label:** an increase of `broker_nats_cut_unlabelled_total` by more than 10 in
   a minute. The auth service labels each connection that it admits, so one release or one server lets
   them in without it, and each cut then also ends good ones.
@@ -5621,6 +5629,47 @@ prints as `NOTHING CHECKED`: a check of the wrong database must not read as a cl
 table of the login that records nothing is no fault: the next start makes those tables. The last line
 is the verdict over both.
 
+## After a restore of the broker's database
+
+Dispatch tells the broker once when a person loses a project or becomes a restricted member, or when a project turns private.
+The broker then ends the tokens that this concerns.
+A backup from before that still holds these tokens as good ones, and nothing in it says that they have to end.
+So do this each time that you restore the broker's database:
+
+1. Stop every broker process.
+2. Restore the database.
+3. Run `envoy-broker after-restore` in a one-off pod, job or container of the image that serves after the restore, with the `BROKER_DATABASE_URL` of the restored database.
+   Start no broker process on that database before the command has exited 0.
+4. Start the broker.
+
+The command does this in one transaction:
+
+- It ends every access token and every read token.
+  A session gets its next token by a new trade, as when a token expires.
+- It deletes the grants behind the placeholders of CI runs' results and of approve sessions, since each of them gives new tokens.
+- It deletes the kept answers of Dispatch that let somebody in: that a person is a full member, that a person is not held, and every answer about a project.
+
+It keeps the answers that refuse a person, since nothing else keeps that person out while Dispatch does not answer.
+It keeps the machine logins and the sign-ins too: they get a token with a project only once Dispatch has said that the person sees the project.
+While Dispatch does not answer after the command, no token with a project is made for a person, and every trade of a person's machine login is refused.
+
+A restore by itself ends each machine login by code that has refreshed since the backup: the restored database does not know its new refresh token, so the helper drops the login at its next refresh, and its person approves a new one (`agent-secrets machine login`).
+
+What was revoked after the backup counts again, so after a restore end it again ([Revoke a session or a grant](/legion/broker/guides/revoke-a-session/)):
+
+- a machine login, and with it the launcher credential, on Dispatch's machine-login page: a person's own only by that person, and a service's by any full member;
+- a person's sign-in on a machine, only by that person, under **Sign-ins** on Dispatch's **Settings** page;
+- a person's sign-in to the approval page, by an operator with `envoy-broker end-sessions <login>`.
+
+The command prints one line with a number for each kind of row, once all of it is stored.
+It reads only `BROKER_DATABASE_URL`, binds no listener and applies no migration.
+It exits 0 after it has printed the numbers, 2 for a usage error or a database setting that `config.LoadDatabase` refuses, and 3 when it cannot open or change the database, and then it has changed nothing.
+You can run it again at any time.
+[Running a subcommand](#running-a-subcommand) says where to run it.
+
+A restored Dispatch answers by the lists of its own backup.
+So after a restore of Dispatch's database, remove again everybody who lost a project or became a restricted member after that backup.
+
 ## The audit record
 
 Requests, records, decisions and the audit trail live in the broker's Postgres database
diff --git a/packages/cipher-client/src/refusal-text.ts b/packages/cipher-client/src/refusal-text.ts
index 4564cef4279..0eadaa12a47 100644
--- a/packages/cipher-client/src/refusal-text.ts
+++ b/packages/cipher-client/src/refusal-text.ts
@@ -319,6 +319,8 @@ const KNOWN_BROKER_REFUSAL_PATTERNS: readonly RegExp[] = [
   `The subject token was refused: its entry names the project ${PROJECT_SLOT}, which its person ${PERSON_SLOT} cannot see\\.`,
   `The subject token was refused: its entry names no project, and its person ${PERSON_SLOT} is a restricted member, who sees only the projects that name them\\.`,
   "Dispatch could not be asked whether the token's person sees the projects it names; try again\\.",
+  "Access to a project was lost while this request was decided; try again\\.",
+  `The sign-in names no project, and its person ${PERSON_SLOT} is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as 'projects'\\.`,
   "Dispatch has not confirmed this session's new use; try again\\.",
   "The broker's record of session uses did not answer in time; try again\\.",
   "Claim 'iss' from token names no issuer this broker's exchange takes\\.",
diff --git a/packages/envoy/cmd/cipher-refgen/testdata/refusals.json b/packages/envoy/cmd/cipher-refgen/testdata/refusals.json
index 9943294d3a3..c3436e07f19 100644
--- a/packages/envoy/cmd/cipher-refgen/testdata/refusals.json
+++ b/packages/envoy/cmd/cipher-refgen/testdata/refusals.json
@@ -202,6 +202,20 @@
     "GET /v1/settings": [],
     "POST /approve": [],
     "POST /signin/logout": [],
+    "POST /v1/access-losses": [
+      "400 INVALID_LOSSES",
+      "401 ACCOUNT_TOKENS_OFF",
+      "401 ACCOUNT_TOKEN_EXPIRED",
+      "401 ACCOUNT_TOKEN_INVALID",
+      "401 ACCOUNT_TOKEN_TOO_LONG_LIVED",
+      "403 ACCOUNT_LACKS_POWER",
+      "403 ACCOUNT_NOT_LISTED",
+      "413 REQUEST_TOO_LARGE",
+      "429 RATE_LIMITED",
+      "500 INTERNAL",
+      "503 DATABASE_UNAVAILABLE",
+      "503 ISSUER_UNAVAILABLE"
+    ],
     "POST /v1/credential-requests/{record}/approve": [
       "400 APPROVER_ACCOUNT_INPUT",
       "400 APPROVER_IS_GROUP",
diff --git a/packages/envoy/cmd/cipherd/BUILD.bazel b/packages/envoy/cmd/cipherd/BUILD.bazel
index cb69a497b7a..2ade0c7e97e 100644
--- a/packages/envoy/cmd/cipherd/BUILD.bazel
+++ b/packages/envoy/cmd/cipherd/BUILD.bazel
@@ -9,6 +9,7 @@ go_library(
     name = "cipherd_lib",
     srcs = [
         "activation.go",
+        "after_restore.go",
         "approvals.go",
         "approve.go",
         "boot.go",
@@ -408,6 +409,7 @@ go_test(
     srcs = [
         "account_powers_test.go",
         "activation_test.go",
+        "after_restore_test.go",
         "airlock_cache_live_test.go",
         "airlock_cluster_ranges_test.go",
         "airlock_mint_live_test.go",
@@ -649,6 +651,7 @@ go_test(
         "//packages/envoy/internal/ratelimit",
         "//packages/envoy/internal/redact",
         "//packages/envoy/internal/testnats",
+        "//packages/envoy/internal/testpg/testdb",
         "//packages/envoy/internal/testport",
         "//packages/envoy/internal/testwait",
         "//packages/envoy/listenerwire",
diff --git a/packages/envoy/cmd/cipherd/account_powers_test.go b/packages/envoy/cmd/cipherd/account_powers_test.go
index a2d0dd0aa93..b9ad8e8e09a 100644
--- a/packages/envoy/cmd/cipherd/account_powers_test.go
+++ b/packages/envoy/cmd/cipherd/account_powers_test.go
@@ -83,6 +83,8 @@ func TestAListedAccountReachesOnlyItsOwnRoutes(t *testing.T) {
 			contentType: "application/json", body: `{"person":"` + powersApprover + `"}`, caller: dispatchCaller},
 		{method: http.MethodPost, pattern: "/v1/person-subjects/revoke", path: "/v1/person-subjects/revoke",
 			contentType: "application/json", body: `{"person":"` + powersApprover + `","issuer":"https://accounts.google.com","subject":"1","holder_subject":"1"}`, caller: dispatchCaller},
+		{method: http.MethodPost, pattern: "/v1/access-losses", path: "/v1/access-losses",
+			contentType: "application/json", body: `{}`, caller: dispatchCaller},
 		{method: http.MethodGet, pattern: grantLogRoute, path: grantLogQuery, caller: reviewCaller},
 	} {
 		for _, who := range callers {
diff --git a/packages/envoy/cmd/cipherd/after_restore.go b/packages/envoy/cmd/cipherd/after_restore.go
new file mode 100644
index 00000000000..21da3c77d86
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/after_restore.go
@@ -0,0 +1,56 @@
+package main
+
+import (
+	"context"
+	"fmt"
+	"io"
+
+	"github.com/jackc/pgx/v5"
+)
+
+const afterRestoreCommand = "after-restore"
+
+// restoredAccess is what a restored database holds that would let somebody in who has lost the access
+// since the backup, with the statement that takes it away. The answers that refuse somebody stay: they
+// are the only thing that keeps a person out while Dispatch cannot be asked. The launcher credentials
+// stay too, since each token from them is made only after Dispatch was asked, and with them their
+// refresh tokens: a refresh with one that has ended counts as a reuse and ends the credential.
+var restoredAccess = []struct{ taken, statement string }{
+	{"access tokens ended", `update oauth_access_tokens set active = false where active`},
+	{"read tokens ended", `update oauth_narrowed_access_tokens set active = false where active`},
+	{"result grants deleted", `delete from result_grants`},
+	{"approve grants deleted", `delete from approve_grants`},
+	{`kept answers "full member" deleted`, `delete from person_member_kind where member_kind = 'full'`},
+	{`kept answers "not held" deleted`, `delete from person_standing where not held`},
+	{"kept answers about projects deleted", `delete from project_standing`},
+}
+
+// afterRestore takes the restored access away, all of it or nothing, before the first broker starts on
+// a restored database. Dispatch tells the broker of a loss once, so a loss from after the backup is
+// known to no one here.
+func afterRestore(ctx context.Context, stdout, stderr io.Writer) int {
+	st, database, code := commandStore(ctx, afterRestoreCommand, stderr)
+	if st == nil {
+		return code
+	}
+	defer st.Close()
+	taken := make([]int64, len(restoredAccess))
+	err := pgx.BeginFunc(ctx, st.Pool, func(tx pgx.Tx) error {
+		for i, access := range restoredAccess {
+			tag, err := tx.Exec(ctx, access.statement)
+			if err != nil {
+				return err
+			}
+			taken[i] = tag.RowsAffected()
+		}
+		return nil
+	})
+	if err != nil {
+		fmt.Fprintf(stderr, "%s: %s: nothing was changed: %v\n", afterRestoreCommand, database, err)
+		return exitUnknown
+	}
+	for i, access := range restoredAccess {
+		fmt.Fprintf(stdout, "%s: %d\n", access.taken, taken[i])
+	}
+	return 0
+}
diff --git a/packages/envoy/cmd/cipherd/after_restore_test.go b/packages/envoy/cmd/cipherd/after_restore_test.go
new file mode 100644
index 00000000000..e209ffe4b3b
--- /dev/null
+++ b/packages/envoy/cmd/cipherd/after_restore_test.go
@@ -0,0 +1,234 @@
+package main
+
+import (
+	"context"
+	"net/http"
+	"net/url"
+	"strings"
+	"testing"
+	"time"
+
+	"github.com/google/uuid"
+
+	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
+	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
+	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
+	"github.com/sjawhar/envoy/internal/cipher/store"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/oidc/oidctest"
+	"github.com/sjawhar/envoy/internal/testpg/testdb"
+	"github.com/sjawhar/envoy/internal/testwait"
+)
+
+// restoredPod is the entry of one pod, whose session its entry fixes, so that it needs no registration.
+type restoredPod struct {
+	account, person, project, session string
+}
+
+func (p restoredPod) entry() string {
+	return p.account + "=" + p.project + "=" + p.person + "=" + p.session
+}
+
+const (
+	keptProject = "KEPT"
+
+	afterRestorePrinted = `access tokens ended: 4
+read tokens ended: 0
+result grants deleted: 0
+approve grants deleted: 0
+kept answers "full member" deleted: 3
+kept answers "not held" deleted: 2
+kept answers about projects deleted: 1
+`
+)
+
+func TestARestoredBrokerDatabaseGivesNothingBack(t *testing.T) {
+	t.Parallel()
+	loser := restoredPod{"system:serviceaccount:example-ns:example-loser", "loses@example.com", privateProject, "example-loser-session"}
+	limited := restoredPod{"system:serviceaccount:example-ns:example-limited", "limited@example.com", "", "example-limited-session"}
+	held := restoredPod{"system:serviceaccount:example-ns:example-held", "held@example.com", "", "example-held-session"}
+
+	cluster, github := oidctest.New(t), oidctest.New(t)
+	clusterKey := cluster.PublishKey(t, "cluster-key")
+	github.PublishKey(t, "github-key")
+	seen := projectaccesstest.Row{Visibility: "private", Owner: privateOwner, Listed: []string{loser.person}}
+	dispatch := projectaccesstest.NewServer(t, map[string]projectaccesstest.Row{privateProject: seen, keptProject: seen},
+		map[string]string{loser.person: projectaccess.MemberFull, limited.person: projectaccess.MemberFull, held.person: projectaccess.MemberFull})
+	dispatch.SetHeld(held.person, true)
+	binary, giveUp := brokerGivingUp(t)
+	start := func(databaseURL string) *brokerProcess {
+		t.Helper()
+		env := append(projectAccessEnv(t, databaseURL, cluster, github, dispatch),
+			"BROKER_EXCHANGE_ACCOUNTS="+strings.Join([]string{loser.entry(), limited.entry(), held.entry()}, " "), giveUp)
+		return startBroker(t, brokerOptions{Binary: binary, Env: env})
+	}
+	stop := func(broker *brokerProcess) {
+		t.Helper()
+		broker.Terminate(t)
+		if err := broker.AwaitExit(t); err != nil {
+			t.Fatalf("the broker at %s exited %v when stopped:\n%s", broker.Addr, err, broker.Log())
+		}
+	}
+	key := proofKey(t)
+	trade := func(broker *brokerProcess, pod restoredPod) (int, map[string]any) {
+		t.Helper()
+		return newLiveBroker(broker.Addr, key).exchange(t, exchangeForm(mintPodToken(t, cluster, clusterKey, pod.account, exchangeAudience, uuid.NewString()), pod.session))
+	}
+	apiToken := accountToken(t, cluster, clusterKey, apiAccount)
+	active := func(broker *brokerProcess, token string) bool {
+		t.Helper()
+		status, answer := newLiveBroker(broker.Addr, key).introspect(t, token, apiToken)
+		if status != http.StatusOK {
+			t.Fatalf("introspection = %d %v, want 200", status, answer)
+		}
+		return answer["active"] == true
+	}
+
+	liveURL := storetest.URL(t)
+	first := start(liveURL)
+	tokens := map[string]string{}
+	for _, pod := range []restoredPod{loser, limited} {
+		status, body := trade(first, pod)
+		token, _ := body["access_token"].(string)
+		if status != http.StatusOK || token == "" {
+			t.Fatalf("%s's trade before the backup = %d %v, want a token", pod.person, status, body)
+		}
+		tokens[pod.person] = token
+	}
+	quietKey, busyKey := proofKey(t), proofKey(t)
+	_, quiet := newLiveBroker(first.Addr, quietKey).machineLoginAs(t, quietKey, apiToken, loser.person, "example-quiet-box")
+	_, busy := newLiveBroker(first.Addr, busyKey).machineLoginAs(t, busyKey, apiToken, loser.person, "example-busy-box")
+	if status, body := trade(first, held); status != http.StatusBadRequest || body["error"] != oauthwire.MembershipHeld {
+		t.Fatalf("the trade of %s, whom Dispatch holds = %d %v, want 400 %s", held.person, status, body, oauthwire.MembershipHeld)
+	}
+	stop(first)
+	if standing := keptAnswers(t, liveURL); standing != (kept{full: 3, notHeld: 2, held: 1, projects: 1}) {
+		t.Fatalf("the backup keeps the answers %+v, want three full members, one of them held, and one about the project", standing)
+	}
+	backedUp, err := url.Parse(liveURL)
+	if err != nil {
+		t.Fatal(err)
+	}
+	restoredURL := testdb.DatabaseOn(t, liveURL, strings.TrimPrefix(backedUp.Path, "/"), "broker_restored")
+
+	second := start(liveURL)
+	status, answered := refreshed(t, newLiveBroker(second.Addr, busyKey), busy)
+	busy, _ = answered["refresh_token"].(string)
+	if status != http.StatusOK || busy == "" {
+		t.Fatalf("the refresh of a machine login after the backup = %d %v, want 200 with a new refresh token", status, answered)
+	}
+	seen.Listed = nil
+	dispatch.SetRow(privateProject, seen)
+	dispatch.SetMemberKind(limited.person, projectaccess.MemberRestricted)
+	loss := func(fields map[string]any) map[string]any {
+		fields["id"], fields["recorded_at"] = uuid.NewString(), time.Now().UTC().Format(time.RFC3339Nano)
+		return fields
+	}
+	status, told := newLiveBroker(second.Addr, key).send(t, brokerHTTP, jsonCall(t, "/v1/access-losses", map[string]any{"losses": []map[string]any{
+		loss(map[string]any{"person": loser.person, "project": privateProject}),
+		loss(map[string]any{"person": limited.person, "limited": true}),
+	}}, apiToken))
+	if status != http.StatusNoContent {
+		t.Fatalf("the note of both losses = %d %s, want 204", status, told)
+	}
+	for person, token := range tokens {
+		if active(second, token) {
+			t.Fatalf("%s's token is good after the loss, want it ended", person)
+		}
+	}
+	stop(second)
+
+	if printed := runWithDatabase(t, binary, restoredURL, 0, afterRestoreCommand); printed != afterRestorePrinted {
+		t.Errorf("broker %s printed\n%s\nwant\n%s", afterRestoreCommand, printed, afterRestorePrinted)
+	}
+	if standing := keptAnswers(t, restoredURL); standing != (kept{held: 1}) {
+		t.Errorf("the restored database keeps the answers %+v after broker %s, want only that %s is held", standing, afterRestoreCommand, held.person)
+	}
+
+	dispatch.SetDown(true)
+	restored := []*brokerProcess{start(restoredURL), start(restoredURL)}
+	for _, broker := range restored {
+		for person, token := range tokens {
+			if active(broker, token) {
+				t.Errorf("%s's token of the backup is good at %s, want it ended", person, broker.Addr)
+			}
+		}
+		if status, body := trade(broker, loser); status != http.StatusServiceUnavailable || body["access_token"] != nil {
+			t.Errorf("the trade for %s while Dispatch is away = %d %v, want 503 and no token", privateProject, status, body)
+		}
+		if status, body := trade(broker, held); status != http.StatusBadRequest || body["error"] != oauthwire.MembershipHeld {
+			t.Errorf("the trade of %s, whom the backup keeps as held = %d %v, want 400 %s", held.person, status, body, oauthwire.MembershipHeld)
+		}
+	}
+
+	if status, body := refreshed(t, newLiveBroker(restored[0].Addr, busyKey), busy); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
+		t.Errorf("the refresh of a machine login that was refreshed after the backup = %d %v, want 400 invalid_grant", status, body)
+	}
+	box := newLiveBroker(restored[0].Addr, quietKey)
+	login := func() string {
+		t.Helper()
+		status, answered := refreshed(t, box, quiet)
+		token, _ := answered["access_token"].(string)
+		quiet, _ = answered["refresh_token"].(string)
+		if status != http.StatusOK || token == "" || quiet == "" {
+			t.Fatalf("the refresh of %s's machine login after broker %s = %d %v, want 200 with a token of the login", loser.person, afterRestoreCommand, status, answered)
+		}
+		return token
+	}
+	const boxSession = "example-quiet-session"
+	withoutDispatch := login()
+	if _, answer := box.introspect(t, withoutDispatch, apiToken); answer["active"] != true || answer["person"] != nil || answer["session"] != nil || answer["projects"] != nil {
+		t.Errorf("the login's own token while Dispatch is away introspects %v, want it good for no person, no session and no project, as before the restore", answer)
+	}
+	if status, body := box.exchange(t, machineTrade(withoutDispatch, boxSession, keptProject)); status != http.StatusServiceUnavailable || body["access_token"] != nil {
+		t.Errorf("the machine login's trade for %s while Dispatch is away = %d %v, want 503 and no token", keptProject, status, body)
+	}
+	dispatch.SetDown(false)
+	token := login()
+	testwait.UntilPolling(t, pathAskEvery, "a token for "+keptProject+" once Dispatch answers again", func() (map[string]any, bool) {
+		status, body := box.exchange(t, machineTrade(token, boxSession, keptProject))
+		return body, status == http.StatusOK
+	})
+	if status, body := box.exchange(t, machineTrade(token, boxSession, privateProject)); status != http.StatusBadRequest || body["access_token"] != nil {
+		t.Errorf("the machine login's trade for %s, which its person lost = %d %v, want 400 and no token", privateProject, status, body)
+	}
+}
+
+func refreshed(t *testing.T, box *liveBroker, refresh string) (int, map[string]any) {
+	t.Helper()
+	return box.post(t, box.dpop, "/v1/oauth/token", url.Values{
+		"grant_type": {refreshGrantType}, "refresh_token": {refresh}, "client_id": {oauthwire.ClientID},
+	}, "")
+}
+
+// kept counts the answers of Dispatch that a database keeps.
+type kept struct{ full, notHeld, held, projects int }
+
+func keptAnswers(t *testing.T, databaseURL string) kept {
+	t.Helper()
+	ctx, cancel := context.WithCancel(testwait.Context(t))
+	defer cancel()
+	st, err := store.Open(ctx, databaseURL)
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer st.Close()
+	var k kept
+	if err := st.Pool.QueryRow(ctx, `select (select count(*) from person_member_kind where member_kind = 'full'),
+		(select count(*) from person_standing where not held), (select count(*) from person_standing where held),
+		(select count(*) from project_standing)`).Scan(&k.full, &k.notHeld, &k.held, &k.projects); err != nil {
+		t.Fatalf("count the kept answers: %v", err)
+	}
+	return k
+}
+
+func TestAfterRestoreTakesNoArgumentAndNeedsItsDatabase(t *testing.T) {
+	t.Parallel()
+	binary := buildBroker(t)
+	if out := runWithDatabase(t, binary, storetest.URL(t), 2, afterRestoreCommand, "now"); !strings.Contains(out, "usage: broker "+afterRestoreCommand) {
+		t.Errorf("broker %s with an argument printed %q, want its usage", afterRestoreCommand, out)
+	}
+	if out := runWithDatabase(t, binary, storetest.DatabaseURL(t), exitUnknown, afterRestoreCommand); !strings.Contains(out, "nothing was changed") || strings.Contains(out, "ended:") {
+		t.Errorf("broker %s on a database without the broker's tables printed %q, want that nothing was changed", afterRestoreCommand, out)
+	}
+}
diff --git a/packages/envoy/cmd/cipherd/connection_cut.go b/packages/envoy/cmd/cipherd/connection_cut.go
index 09c6ee1b86c..7616d696803 100644
--- a/packages/envoy/cmd/cipherd/connection_cut.go
+++ b/packages/envoy/cmd/cipherd/connection_cut.go
@@ -10,6 +10,7 @@ import (
 	"sync/atomic"
 	"time"
 
+	"github.com/jackc/pgx/v5"
 	"github.com/jackc/pgx/v5/pgxpool"
 	"github.com/nats-io/nats.go"
 
@@ -20,7 +21,9 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/ends"
 	"github.com/sjawhar/envoy/internal/cipher/identity"
 	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
+	"github.com/sjawhar/envoy/internal/cipher/logindb"
 	"github.com/sjawhar/envoy/internal/cipher/natscallout"
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
 	"github.com/sjawhar/envoy/internal/metrics"
 	"github.com/sjawhar/envoy/natscred"
@@ -32,6 +35,9 @@ const (
 	lookLate   = 4 * time.Second
 	rowOverdue = 8 * time.Second
 
+	// lostNamesLate leaves the most of a look for the hub while the broker's own database hangs.
+	lostNamesLate = time.Second
+
 	hubPart = "hub"
 
 	kindUnknown = "kind_unknown"
@@ -75,6 +81,7 @@ func newCutMetrics(registry *metrics.Registry) *cutMetrics {
 }
 
 type cutLooks struct {
+	losses       *oauthstore.Store
 	ends         ends.Store
 	lists        sessionlist.Store
 	servers      []string
@@ -86,6 +93,7 @@ type cutLooks struct {
 	unknown      map[int64]bool
 	unheld       string
 	listsFailing bool
+	lostFailing  bool
 }
 
 func (l *cutLooks) look(ctx context.Context) error {
@@ -99,6 +107,8 @@ func (l *cutLooks) look(ctx context.Context) error {
 	if since > lookLate {
 		l.metrics.late.Inc([2]string{"part", hubPart})
 	}
+	lostErr := l.writeLost(ctx)
+	l.logLost(lostErr)
 	open, err := l.ends.Open(ctx)
 	if err != nil {
 		return err
@@ -115,9 +125,50 @@ func (l *cutLooks) look(ctx context.Context) error {
 		}
 	}
 	l.logLists(listsErr)
+	if lostErr != nil {
+		return nil
+	}
 	return l.ends.Looked(ctx, hubPart)
 }
 
+// writeLost writes the end of each token that a loss of access ended. It forgets the tokens only after
+// that, so a process that stops in between leaves them to the next look, and a row that stands two times
+// does no harm.
+func (l *cutLooks) writeLost(ctx context.Context) error {
+	ctx, cancel := l.clock.WithTimeout(ctx, lostNamesLate)
+	defer cancel()
+	lost, err := l.losses.UnwrittenEnds(ctx)
+	if err != nil || len(lost) == 0 {
+		return err
+	}
+	losses := make([]string, len(lost))
+	var ended []ends.End
+	for i, loss := range lost {
+		losses[i] = loss.Loss
+		for _, token := range loss.Tokens {
+			ended = append(ended, ends.End{Kind: "token", Record: token, Cause: "access_lost"})
+		}
+	}
+	err = logindb.InTx(ctx, l.ends.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
+		_, err := l.ends.WriteAll(ctx, tx, ended)
+		return err == nil, err
+	})
+	if err != nil {
+		return err
+	}
+	return l.losses.EndsWritten(ctx, losses)
+}
+
+func (l *cutLooks) logLost(err error) {
+	switch {
+	case err != nil && !l.lostFailing:
+		slog.Error("broker: the tokens that ended with a loss of access could not be read or written down for the cut of their NATS connections, so those connections stay until that succeeds", "error", err)
+	case err == nil && l.lostFailing:
+		slog.Info("broker: the NATS connections of tokens that end with a loss of access are cut again")
+	}
+	l.lostFailing = err != nil
+}
+
 func (l *cutLooks) withoutUnknown(open []ends.Row) []ends.Row {
 	var known, late []ends.Row
 	counted := map[int64]bool{}
@@ -270,9 +321,9 @@ type connectionCut struct {
 	login  *loginDatabase
 }
 
-func newConnectionCut(cfg config.NATSCallout, login *loginDatabase, pool *pgxpool.Pool, registry *metrics.Registry) (*connectionCut, error) {
+func newConnectionCut(cfg config.NATSCallout, login *loginDatabase, pool *pgxpool.Pool, losses *oauthstore.Store, registry *metrics.Registry) (*connectionCut, error) {
 	looks := &cutLooks{
-		ends: ends.Store{Pool: pool, Schema: login.Schema}, lists: sessionlist.Store{Pool: pool, Schema: login.Schema},
+		losses: losses, ends: ends.Store{Pool: pool, Schema: login.Schema}, lists: sessionlist.Store{Pool: pool, Schema: login.Schema},
 		servers: cfg.ServerNames, clock: clock.Real(), metrics: newCutMetrics(registry),
 	}
 	signIn, _ := natscred.ConnectionCut(natscred.ServiceFile(cfg.ServiceTokenFile, natscred.ServiceTokenFileEnvVar))
diff --git a/packages/envoy/cmd/cipherd/connection_cut_test.go b/packages/envoy/cmd/cipherd/connection_cut_test.go
index 63e141308b0..22a5ca5f2b2 100644
--- a/packages/envoy/cmd/cipherd/connection_cut_test.go
+++ b/packages/envoy/cmd/cipherd/connection_cut_test.go
@@ -3,6 +3,7 @@ package main
 import (
 	"context"
 	"errors"
+	"log/slog"
 	"maps"
 	"reflect"
 	"slices"
@@ -17,8 +18,10 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/config"
 	"github.com/sjawhar/envoy/internal/cipher/ends"
 	"github.com/sjawhar/envoy/internal/cipher/logindb"
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
 	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/logtest"
 	"github.com/sjawhar/envoy/internal/metrics"
 	"github.com/sjawhar/envoy/internal/testwait"
 	"github.com/sjawhar/envoy/natsgrant"
@@ -43,7 +46,7 @@ func newLooksRig(t *testing.T) *looksRig {
 	}
 	r := &looksRig{registry: metrics.New(), states: map[string]closer.State{}}
 	r.cutLooks = &cutLooks{
-		ends: ends.Store{Pool: st.Pool, Schema: schema}, lists: sessionlist.Store{Pool: st.Pool, Schema: schema, Looks: true}, servers: []string{"n1", "n2"},
+		losses: oauthstore.New(st.Pool), ends: ends.Store{Pool: st.Pool, Schema: schema}, lists: sessionlist.Store{Pool: st.Pool, Schema: schema, Looks: true}, servers: []string{"n1", "n2"},
 		clock: clock.Real(), metrics: newCutMetrics(r.registry), overdue: map[int64]bool{},
 		label: func(kind, id string) string { return "label-of-" + kind + "-" + id },
 		ask: func(_ context.Context, rows []closer.Row, inquiries ...closer.Inquiry) (closer.Report, error) {
@@ -264,6 +267,109 @@ func TestACutGoesOnWhileTheLooksForAnotherListFail(t *testing.T) {
 	}
 }
 
+func (r *looksRig) lose(t *testing.T, tokens ...string) {
+	t.Helper()
+	r.exec(t, `insert into access_losses (id, tokens) values (gen_random_uuid(), $1)`, tokens)
+	for _, token := range tokens {
+		r.states["label-of-token-"+token] = closer.Finished
+	}
+}
+
+func (r *looksRig) unwritten(t *testing.T) (tokens []string) {
+	t.Helper()
+	losses, err := r.losses.UnwrittenEnds(t.Context())
+	if err != nil {
+		t.Fatal(err)
+	}
+	for _, loss := range losses {
+		tokens = append(tokens, loss.Tokens...)
+	}
+	slices.Sort(tokens)
+	return tokens
+}
+
+func TestALookWritesTheRowsOfAnEndedToken(t *testing.T) {
+	t.Parallel()
+	r := newLooksRig(t)
+	lost := []string{"one", "three", "two"}
+	r.lose(t, "one", "two")
+	r.lose(t, "three")
+	r.exec(t, `create function refuse() returns trigger language plpgsql as 'begin raise exception ''no write now''; end'`)
+	for _, step := range []struct {
+		when, change string
+		asked        []string
+		left         []string
+	}{
+		{"while no row can be written", `create trigger refuse before insert on nats_cuts for each row execute function refuse()`, nil, lost},
+		{"while the names cannot be forgotten", `drop trigger refuse on nats_cuts;
+			create trigger refuse before update on access_losses for each row execute function refuse()`, lost, lost},
+		{"once both can be done", `drop trigger refuse on access_losses`, lost, nil},
+		{"after that", `select`, nil, nil},
+	} {
+		r.exec(t, step.change)
+		r.asked = nil
+		r.looks(t, 1)
+		var asked, want []string
+		for _, row := range slices.Concat(r.asked...) {
+			asked = append(asked, row.Label+" "+row.Cause)
+		}
+		slices.Sort(asked)
+		for _, token := range step.asked {
+			want = append(want, "label-of-token-"+token+" access_lost")
+		}
+		if !slices.Equal(asked, want) {
+			t.Errorf("%s the hub was asked about %q, want %q", step.when, asked, want)
+		}
+		if left := r.unwritten(t); !slices.Equal(left, step.left) {
+			t.Errorf("%s the names %q are left for the next look, want %q", step.when, left, step.left)
+		}
+	}
+}
+
+//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
+func TestALookGoesOnWithoutTheNames(t *testing.T) {
+	r := newLooksRig(t)
+	var logged logtest.Buffer
+	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
+	r.lose(t, "one")
+	hanging, err := r.ends.Pool.Begin(testwait.Context(t))
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer func() { _ = hanging.Rollback(context.WithoutCancel(t.Context())) }()
+	if _, err := hanging.Exec(t.Context(), `lock table access_losses in access exclusive mode`); err != nil {
+		t.Fatal(err)
+	}
+	look := func() {
+		t.Helper()
+		ctx, cancel := r.clock.WithTimeout(t.Context(), lookLate)
+		defer cancel()
+		if err := r.look(ctx); err != nil {
+			t.Fatalf("a look without the names of the ended tokens: %v", err)
+		}
+	}
+	r.write(t, "gone", 0, closer.Finished)
+	look()
+	look()
+	if len(r.asked) != 1 || len(r.asked[0]) != 1 || r.asked[0][0].Label != "label-of-path-gone" {
+		t.Errorf("two looks asked the hub about %v, want one time about the row that stood", r.asked)
+	}
+	if last, _, err := r.ends.LastLook(t.Context(), hubPart); err != nil || !last.IsZero() {
+		t.Errorf("the last whole look is told as %s (%v), want none", last, err)
+	}
+	if err := hanging.Rollback(t.Context()); err != nil {
+		t.Fatal(err)
+	}
+	look()
+	look()
+	if last, _, err := r.ends.LastLook(t.Context(), hubPart); err != nil || last.IsZero() || len(r.asked) != 2 {
+		t.Errorf("once the names can be read the last look is told as %s (%v) and the hub was asked %d times, want its time and one more question", last, err, len(r.asked))
+	}
+	if failed, again := strings.Count(logged.String(), "could not be read or written down"), strings.Count(logged.String(), "are cut again"); failed != 1 || again != 1 {
+		t.Errorf("the log says %d times that the names cannot be read and %d times that they can again, want one time each:\n%s", failed, again, logged.String())
+	}
+}
+
 func TestARowThatIsStillOpenEightSecondsAfterItsFindCountsOnceByItsReason(t *testing.T) {
 	t.Parallel()
 	r := newLooksRig(t)
diff --git a/packages/envoy/cmd/cipherd/main.go b/packages/envoy/cmd/cipherd/main.go
index ef8213ef35d..00e94a933de 100644
--- a/packages/envoy/cmd/cipherd/main.go
+++ b/packages/envoy/cmd/cipherd/main.go
@@ -641,7 +641,7 @@ func main() {
 		var cut *connectionCut
 		if cfg.NATS.ServerNames != nil {
 			deps.Ended = ends.Store{Pool: endsPool, Schema: login.Schema}.IsEnded
-			cut, err = newConnectionCut(cfg.NATS, login, endsPool, registry)
+			cut, err = newConnectionCut(cfg.NATS, login, endsPool, oauthStore, registry)
 			fatal(err)
 			slog.Info("NATS connection cut", "state", "on", "servers", strings.Join(cfg.NATS.ServerNames, ","))
 		} else {
@@ -859,9 +859,9 @@ func fatal(err error) {
 // openStore opens the broker's database as cfg says, signing each new connection in with the
 // minter databaseSignIn answers, which for an IAM-form BROKER_DATABASE_URL loads the AWS
 // configuration before the database is opened. It migrates nothing: the server migrates after
-// this, and the end-sessions, versions, revoke-dispatch-signins, old-sessions, issuer-keys,
-// policy-head and policy-addresses subcommands must not. All eight open the store here, so each
-// subcommand reaches the same database and signs in to it the same way as the server.
+// this, and the end-sessions, versions, revoke-dispatch-signins, old-sessions, after-restore,
+// issuer-keys, policy-head and policy-addresses subcommands must not. All nine open the store here,
+// so each subcommand reaches the same database and signs in to it the same way as the server.
 func openStore(ctx context.Context, cfg config.Config) (*store.Store, error) {
 	opts, err := signInOptions(ctx, cfg.DatabaseIAM)
 	if err != nil {
@@ -2087,7 +2087,7 @@ func checkSignInClient(ctx context.Context, signIn approval.SignIn, arm oidc.Wai
 
 // endSessionsCommand and versionsCommand are subcommands the broker takes in place of serving;
 // the others are `revoke-dispatch-signins` (revokeDispatchSignInsCommand), `old-sessions`
-// (oldSessionsCommand, old_sessions.go), `issuer-keys`
+// (oldSessionsCommand, old_sessions.go), `after-restore` (afterRestoreCommand, after_restore.go), `issuer-keys`
 // (issuerKeysCommand, issuer_keys.go), `profiles check` (profilesCommand, profilescheck.go),
 // `approvals count` (approvalsCommand, approvals.go), `policy-config` (policyConfigCommand,
 // policyconfig.go), `policy-head` (policyHeadCommand, policyhead.go) and `policy-addresses`
@@ -2127,6 +2127,11 @@ func runSubcommand(ctx context.Context, args []string, stdout, stderr io.Writer)
 			return 2
 		}
 		return oldSessions(ctx, stdout, stderr)
+	case afterRestoreCommand:
+		if !noArgument(args, stderr) {
+			return 2
+		}
+		return afterRestore(ctx, stdout, stderr)
 	case profilesCommand:
 		if len(args) < 2 || args[1] != profilesCheckCommand {
 			fmt.Fprintln(stderr, profilesCheckUsage)
@@ -2152,8 +2157,8 @@ func runSubcommand(ctx context.Context, args []string, stdout, stderr io.Writer)
 			removedAirlockCheckCommand, profilesCheckForm)
 		return 2
 	}
-	fmt.Fprintf(stderr, "broker: unknown subcommand %q; the subcommands are %s <login>, %s, %s, %s, %s add|activate <id>|list, %s, %s, %s, %s, %s and %s, and broker with no argument serves\n",
-		args[0], endSessionsCommand, versionsCommand, revokeDispatchSignInsCommand, oldSessionsCommand, issuerKeysCommand, profilesCheckForm, approvalsCountForm, policyConfigForm, policyHeadForm, judgeDispatchCheckCommand, policyAddressesForm)
+	fmt.Fprintf(stderr, "broker: unknown subcommand %q; the subcommands are %s <login>, %s, %s, %s, %s, %s add|activate <id>|list, %s, %s, %s, %s, %s and %s, and broker with no argument serves\n",
+		args[0], endSessionsCommand, versionsCommand, revokeDispatchSignInsCommand, oldSessionsCommand, afterRestoreCommand, issuerKeysCommand, profilesCheckForm, approvalsCountForm, policyConfigForm, policyHeadForm, judgeDispatchCheckCommand, policyAddressesForm)
 	return 2
 }
 
diff --git a/packages/envoy/cmd/listener/old_mail_cipher_test.go b/packages/envoy/cmd/listener/old_mail_cipher_test.go
index 07082fa6ffa..b611c6551fe 100644
--- a/packages/envoy/cmd/listener/old_mail_cipher_test.go
+++ b/packages/envoy/cmd/listener/old_mail_cipher_test.go
@@ -33,6 +33,7 @@ import (
 type mailCipher struct {
 	dispatch  *projectaccesstest.Server
 	provider  *oauth.Provider
+	store     *oauthstore.Store
 	cipherURL string
 	tokens    *brokerTokens
 }
@@ -95,7 +96,7 @@ func startMailCipher(t *testing.T, now func() time.Time) *mailCipher {
 		_ = json.NewEncoder(w).Encode(answer)
 	}))
 	t.Cleanup(server.Close)
-	return &mailCipher{dispatch: dispatch, provider: provider, cipherURL: server.URL,
+	return &mailCipher{dispatch: dispatch, provider: provider, store: tokens, cipherURL: server.URL,
 		tokens: listenerBrokerTokensOver(t, server.URL, &spentProofsInMemory{}, func(o *ciphertoken.Options) {
 			o.AsksCurrentProjects, o.Now = true, now
 		})}
@@ -150,10 +151,10 @@ func (r *cipherMailRig) mintPerson(t *testing.T, person, sessionID string, proje
 
 func (c *mailCipher) mintFor(t *testing.T, jkt, principal string, claims oauthwire.Claims) string {
 	t.Helper()
-	token, err := c.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
+	token, err := c.provider.MintGrantToken(t.Context(), storetest.Grant(t, c.store, oauthstore.MintedGrant{
 		ID: claims.Session, Session: claims.Session, Principal: principal, Subject: principal,
 		ExpiresAt: time.Now().Add(time.Hour), Claims: claims,
-	}, jkt)
+	}), jkt)
 	if err != nil {
 		t.Fatal(err)
 	}
diff --git a/packages/envoy/internal/cipher/accesscount/BUILD.bazel b/packages/envoy/internal/cipher/accesscount/BUILD.bazel
new file mode 100644
index 00000000000..86030abc5e7
--- /dev/null
+++ b/packages/envoy/internal/cipher/accesscount/BUILD.bazel
@@ -0,0 +1,26 @@
+load("//bazel/go:defs.bzl", "go_library", "go_test")
+
+go_library(
+    name = "accesscount",
+    srcs = ["accesscount.go"],
+    importpath = "github.com/sjawhar/envoy/internal/cipher/accesscount",
+    visibility = ["//packages/envoy:__subpackages__"],
+    deps = [
+        "//packages/envoy/internal/fold",
+        "@com_github_jackc_pgx_v5//:pgx",
+    ],
+)
+
+go_test(
+    name = "accesscount_test",
+    size = "small",
+    srcs = ["accesscount_test.go"],
+    services = ["postgres"],
+    deps = [
+        ":accesscount",
+        "//packages/envoy/internal/cipher/store/storetest",
+        "//packages/envoy/internal/testwait",
+        "@com_github_jackc_pgx_v5//:pgx",
+        "@com_github_jackc_pgx_v5//pgxpool",
+    ],
+)
diff --git a/packages/envoy/internal/cipher/accesscount/accesscount.go b/packages/envoy/internal/cipher/accesscount/accesscount.go
new file mode 100644
index 00000000000..2654873c9c7
--- /dev/null
+++ b/packages/envoy/internal/cipher/accesscount/accesscount.go
@@ -0,0 +1,222 @@
+// Package accesscount keeps one count for each person and each project, which goes up with each loss
+// of access. A token or a grant is stored only by a transaction that shares the locks of its person
+// and projects (Share), and only where their counts still are the ones at which Dispatch was asked
+// about them (Seen.Moved). So a loss, which takes the locks alone (Raise), finds the token, or the
+// token is not stored.
+package accesscount
+
+import (
+	"context"
+	"errors"
+	"fmt"
+	"slices"
+	"sync"
+
+	"github.com/jackc/pgx/v5"
+
+	"github.com/sjawhar/envoy/internal/fold"
+)
+
+// ErrMoved means that access was lost while a decision was made. The decision has to be made again.
+var ErrMoved = errors.New("accesscount: access was lost while this was decided")
+
+type Name struct{ Kind, Name string }
+
+// Counts is the count of each of some names.
+type Counts map[Name]int64
+
+func Person(login string) Name { return Name{Kind: "person", Name: fold.Login(login)} }
+
+func Project(key string) Name { return Name{Kind: "project", Name: key} }
+
+// Seen is what one decision has read: the count that it first read for each name, and whether an
+// answer that it uses was asked at another count.
+type Seen struct {
+	mu       sync.Mutex
+	counts   Counts
+	expected []Name
+	moved    bool
+}
+
+type seenKey struct{}
+
+// Track starts a decision.
+func Track(ctx context.Context) context.Context {
+	return context.WithValue(ctx, seenKey{}, &Seen{counts: Counts{}})
+}
+
+// From is the decision of ctx, nil outside one.
+func From(ctx context.Context) *Seen {
+	seen, _ := ctx.Value(seenKey{}).(*Seen)
+	return seen
+}
+
+// Expect has the next read of a count also read those of names, which the decision will need. So a
+// decision reads all its counts in one go. Outside a decision, where s is nil, it does nothing.
+func (s *Seen) Expect(names ...Name) {
+	if s == nil {
+		return
+	}
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	s.expected = append(s.expected, names...)
+}
+
+// Counts are the counts of names as the decision first read them. Those that it has not read yet it
+// reads with read.
+func (s *Seen) Counts(names []Name, read func([]Name) (Counts, error)) (Counts, error) {
+	s.mu.Lock()
+	unread := func(name Name) bool { _, known := s.counts[name]; return !known }
+	var missing []Name
+	if slices.ContainsFunc(names, unread) {
+		for _, name := range slices.Concat(names, s.expected) {
+			if unread(name) && !slices.Contains(missing, name) {
+				missing = append(missing, name)
+			}
+		}
+	}
+	s.mu.Unlock()
+	var now Counts
+	if len(missing) > 0 {
+		var err error
+		if now, err = read(missing); err != nil {
+			return nil, err
+		}
+	}
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	for name, count := range now {
+		if unread(name) {
+			s.counts[name] = count
+		}
+	}
+	counts := Counts{}
+	for _, name := range names {
+		counts[name] = s.counts[name]
+	}
+	return counts, nil
+}
+
+// Move marks the decision as resting on an answer that was asked at another count.
+func (s *Seen) Move() {
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	s.moved = true
+}
+
+// Moved reports whether the decision is marked, or read another count of a name than now has. A name
+// that the decision did not read counts for nothing, since no answer of Dispatch was used for it.
+// Outside a decision, where s is nil, nothing has moved.
+func (s *Seen) Moved(now Counts) bool {
+	if s == nil {
+		return false
+	}
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	for name, count := range now {
+		if seen, known := s.counts[name]; known && seen != count {
+			return true
+		}
+	}
+	return s.moved
+}
+
+type Queryer interface {
+	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
+}
+
+const (
+	asked = `unnest($1::text[], $2::text[]) as asked (kind, name)`
+
+	readCounts = `select asked.kind, asked.name, coalesce(c.count, 0) from ` + asked + ` left join access_counts c using (kind, name)`
+)
+
+// Read answers the count of each of names, 0 for one that has no row.
+func Read(ctx context.Context, q Queryer, names ...Name) (Counts, error) {
+	kinds, keys := columns(names)
+	rows, err := q.Query(ctx, readCounts, kinds, keys)
+	if err != nil {
+		return nil, fmt.Errorf("accesscount: read the counts: %w", err)
+	}
+	counts, err := collect(rows)
+	if err != nil {
+		return nil, fmt.Errorf("accesscount: read the counts: %w", err)
+	}
+	return counts, nil
+}
+
+func columns(names []Name) (kinds, keys []string) {
+	kinds, keys = make([]string, len(names)), make([]string, len(names))
+	for i, name := range names {
+		kinds[i], keys[i] = name.Kind, name.Name
+	}
+	return kinds, keys
+}
+
+func collect(rows pgx.Rows) (Counts, error) {
+	counts := Counts{}
+	var name Name
+	var count int64
+	_, err := pgx.ForEachRow(rows, []any{&name.Kind, &name.Name, &count}, func() error {
+		counts[name] = count
+		return nil
+	})
+	return counts, err
+}
+
+// lockNames takes one lock for each name, in the order of the keys, so that two transactions that
+// name the same names never wait for each other. It is no lock of a row: PostgreSQL lets a new
+// share lock join one that stands on a row, past a writer that waits, so that overlapping trades of
+// one project could keep its loss out for ever. Behind a waiting advisory lock, new ones queue.
+func lockNames(lock string) string {
+	return `select ` + lock + `(key) from (
+		select hashtextextended('access ' || kind || ' ' || name, 0) as key from ` + asked + ` order by key) keys`
+}
+
+// Share keeps each Raise of names waiting until tx ends, and answers their counts.
+func Share(ctx context.Context, tx pgx.Tx, names []Name) (Counts, error) {
+	if len(names) == 0 {
+		return Counts{}, nil
+	}
+	var counts Counts
+	err := underLocks(ctx, tx, `pg_advisory_xact_lock_shared`, names, readCounts, func(rows pgx.Rows) (err error) {
+		counts, err = collect(rows)
+		return err
+	})
+	if err != nil {
+		return nil, fmt.Errorf("accesscount: share the counts: %w", err)
+	}
+	return counts, nil
+}
+
+// Raise waits for each transaction that shares one of names, and adds one to the count of each.
+func Raise(ctx context.Context, tx pgx.Tx, names []Name) error {
+	if len(names) == 0 {
+		return nil
+	}
+	err := underLocks(ctx, tx, `pg_advisory_xact_lock`, names, `insert into access_counts as c (kind, name, count)
+		select distinct kind, name, 1 from `+asked+` on conflict (kind, name) do update set count = c.count + 1`, func(rows pgx.Rows) error {
+		rows.Close()
+		return rows.Err()
+	})
+	if err != nil {
+		return fmt.Errorf("accesscount: raise the counts: %w", err)
+	}
+	return nil
+}
+
+// endIdle ends the transaction of a copy of the broker that stops while it holds the locks, which would
+// else keep every loss or every trade of their names waiting. A shorter limit of the session stays.
+const endIdle = `select set_config('idle_in_transaction_session_timeout', '5s', true)
+	where current_setting('idle_in_transaction_session_timeout')::interval not between '1 millisecond' and '5 seconds'`
+
+// underLocks runs statement after the locks are taken, in a statement of its own, whose snapshot then
+// holds each commit that the locks waited for.
+func underLocks(ctx context.Context, tx pgx.Tx, lock string, names []Name, statement string, read func(pgx.Rows) error) error {
+	kinds, keys := columns(names)
+	batch := &pgx.Batch{}
+	batch.Queue(endIdle)
+	batch.Queue(lockNames(lock), kinds, keys)
+	batch.Queue(statement, kinds, keys).Query(read)
+	return tx.SendBatch(ctx, batch).Close()
+}
diff --git a/packages/envoy/internal/cipher/accesscount/accesscount_test.go b/packages/envoy/internal/cipher/accesscount/accesscount_test.go
new file mode 100644
index 00000000000..c906565172c
--- /dev/null
+++ b/packages/envoy/internal/cipher/accesscount/accesscount_test.go
@@ -0,0 +1,271 @@
+package accesscount_test
+
+import (
+	"context"
+	"fmt"
+	"slices"
+	"testing"
+
+	"github.com/jackc/pgx/v5"
+	"github.com/jackc/pgx/v5/pgxpool"
+
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/testwait"
+)
+
+func raise(t *testing.T, pool *pgxpool.Pool, names ...accesscount.Name) {
+	t.Helper()
+	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error { return accesscount.Raise(t.Context(), tx, names) }); err != nil {
+		t.Fatalf("raise %v: %v", names, err)
+	}
+}
+
+func wantCount(t *testing.T, pool *pgxpool.Pool, name accesscount.Name, want int64) {
+	t.Helper()
+	if got, err := accesscount.Read(t.Context(), pool, name); err != nil || got[name] != want {
+		t.Errorf("the count of %v is %d (%v), want %d", name, got[name], err, want)
+	}
+}
+
+func TestANameWithoutARowHasTheCountZeroAndEachRaiseAddsOne(t *testing.T) {
+	pool := storetest.Open(t).Pool
+	ada, acme := accesscount.Person("ada@example.com"), accesscount.Project("ACME")
+	wantCount(t, pool, ada, 0)
+	raise(t, pool, ada, acme, accesscount.Person(" Ada@Example.com"))
+	wantCount(t, pool, ada, 1)
+	wantCount(t, pool, acme, 1)
+	raise(t, pool, ada)
+	wantCount(t, pool, ada, 2)
+	wantCount(t, pool, acme, 1)
+	wantCount(t, pool, accesscount.Project("ada@example.com"), 0)
+}
+
+func TestADecisionKnowsThatAccessWasLostSinceItReadTheCounts(t *testing.T) {
+	pool := storetest.Open(t).Pool
+	ada, acme, other := accesscount.Person("ada@example.com"), accesscount.Project("ACME"), accesscount.Project("OTHER")
+	moved := func(ctx context.Context) (moved bool) {
+		t.Helper()
+		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
+			now, err := accesscount.Share(t.Context(), tx, []accesscount.Name{ada, acme})
+			moved = accesscount.From(ctx).Moved(now)
+			return err
+		}); err != nil {
+			t.Fatal(err)
+		}
+		return moved
+	}
+	reads := func(ctx context.Context, names ...accesscount.Name) (read []accesscount.Name) {
+		t.Helper()
+		if _, err := accesscount.From(ctx).Counts(names, func(names []accesscount.Name) (accesscount.Counts, error) {
+			read = names
+			return accesscount.Read(t.Context(), pool, names...)
+		}); err != nil {
+			t.Fatal(err)
+		}
+		return read
+	}
+	want := func(when string, ctx context.Context, want bool) {
+		t.Helper()
+		if got := moved(ctx); got != want {
+			t.Errorf("%s: access was lost = %t, want %t", when, got, want)
+		}
+	}
+
+	decision := accesscount.Track(t.Context())
+	reads(decision, ada)
+	want("no count has a row", decision, false)
+	raise(t, pool, acme, other)
+	want("a project was lost that the decision has not read", decision, false)
+	raise(t, pool, ada)
+	want("the person that the decision has read lost access", decision, true)
+	reads(decision, ada)
+	want("the decision has read the person again", decision, true)
+
+	fresh := accesscount.Track(t.Context())
+	accesscount.From(fresh).Expect(acme, other)
+	if read := reads(fresh, ada); !slices.Equal(read, []accesscount.Name{ada, acme, other}) {
+		t.Errorf("the first read of a decision that expects two projects is of %v, want of the person and both", read)
+	}
+	if read := reads(fresh, acme, ada); read != nil {
+		t.Errorf("the decision reads %v again, want nothing", read)
+	}
+	want("the next decision", fresh, false)
+	accesscount.From(fresh).Move()
+	want("the decision uses an answer of another count", fresh, true)
+	if !accesscount.From(fresh).Moved(nil) {
+		t.Error("a marked decision has not moved where no count is given, want moved")
+	}
+	want("outside a decision", t.Context(), false)
+}
+
+type side struct {
+	name string
+	take func(context.Context, pgx.Tx, []accesscount.Name) error
+}
+
+var sides = []side{
+	{"a trade", func(ctx context.Context, tx pgx.Tx, names []accesscount.Name) error {
+		_, err := accesscount.Share(ctx, tx, names)
+		return err
+	}},
+	{"a loss", accesscount.Raise},
+}
+
+func twenty(prefix string) []accesscount.Name {
+	var names []accesscount.Name
+	for i := range 10 {
+		names = append(names, accesscount.Project(fmt.Sprintf("%s%d", prefix, i)), accesscount.Person(fmt.Sprintf("%s%d@example.com", prefix, i)))
+	}
+	return names
+}
+
+func backwards(names []accesscount.Name) []accesscount.Name {
+	turned := slices.Clone(names)
+	slices.Reverse(turned)
+	return turned
+}
+
+func TestEachSideTakesItsLocksInOneOrder(t *testing.T) {
+	names := twenty("P")
+	held := names[9]
+	for _, taker := range sides {
+		t.Run(taker.name, func(t *testing.T) {
+			ctx, pool := testwait.Context(t), storetest.Open(t).Pool
+			before := func(asked []accesscount.Name) (granted int) {
+				blocker, err := pool.Begin(ctx)
+				if err != nil {
+					t.Fatal(err)
+				}
+				defer func() { _ = blocker.Rollback(context.WithoutCancel(ctx)) }()
+				if err := accesscount.Raise(ctx, blocker, []accesscount.Name{held}); err != nil {
+					t.Fatal(err)
+				}
+				done := make(chan error, 1)
+				go func() {
+					done <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return taker.take(ctx, tx, asked) })
+				}()
+				testwait.UntilBeforeAnswer(t, taker.name+" to wait for the held lock", taker.name, done, func() (bool, bool) {
+					var waits bool
+					if err := pool.QueryRow(ctx, `select count(*) filter (where not granted) > 0, count(*) filter (where granted) from pg_locks
+						where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database()) and pid <> $1`,
+						blocker.Conn().PgConn().PID()).Scan(&waits, &granted); err != nil {
+						t.Fatal(err)
+					}
+					return waits, waits
+				})
+				if err := blocker.Rollback(ctx); err != nil {
+					t.Fatal(err)
+				}
+				if err := testwait.Receive(t, taker.name, done); err != nil {
+					t.Error(err)
+				}
+				return granted
+			}
+			if one, other := before(names), before(backwards(names)); one != other {
+				t.Errorf("%s holds %d locks when it waits for one of its names, and %d where it names the same backwards; want the same order both times", taker.name, one, other)
+			}
+		})
+	}
+}
+
+func TestASideThatStopsGivesItsLocksUp(t *testing.T) {
+	pool := storetest.Open(t).Pool
+	for _, taker := range sides {
+		for own, want := range map[string]string{"0": "5s", "1min": "5s", "2s": "2s"} {
+			t.Run(taker.name+" with a limit of "+own, func(t *testing.T) {
+				tx, err := pool.Begin(t.Context())
+				if err != nil {
+					t.Fatal(err)
+				}
+				defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
+				var got string
+				if _, err := tx.Exec(t.Context(), `set local idle_in_transaction_session_timeout = '`+own+`'`); err != nil {
+					t.Fatal(err)
+				}
+				if err := taker.take(t.Context(), tx, []accesscount.Name{accesscount.Project("ACME")}); err != nil {
+					t.Fatal(err)
+				}
+				if err := tx.QueryRow(t.Context(), `show idle_in_transaction_session_timeout`).Scan(&got); err != nil || got != want {
+					t.Errorf("%s holds its locks with an idle limit of %s (%v), want %s", taker.name, got, err, want)
+				}
+			})
+		}
+	}
+}
+
+func TestSidesThatNameTheSameCountsNeverBlockEachOther(t *testing.T) {
+	ctx, pool := testwait.Context(t), storetest.Open(t).Pool
+	for round := range 25 {
+		names := twenty(fmt.Sprintf("R%d-", round))
+		raise(t, pool, names[:10]...)
+		start := make(chan struct{})
+		done := make(chan error, 6)
+		for i := range cap(done) {
+			taker, asked := sides[i%2], names
+			if i >= 3 {
+				asked = backwards(names)
+			}
+			go func() {
+				<-start
+				done <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return taker.take(ctx, tx, asked) })
+			}()
+		}
+		close(start)
+		for range cap(done) {
+			if err := testwait.Receive(t, "a side's answer", done); err != nil {
+				t.Errorf("round %d: %v", round, err)
+			}
+		}
+		wantCount(t, pool, names[0], 4)
+		wantCount(t, pool, names[19], 3)
+	}
+}
+
+func TestANoteIsNotStarvedByTrades(t *testing.T) {
+	ctx, pool := testwait.Context(t), storetest.Open(t).Pool
+	names := []accesscount.Name{accesscount.Project("ACME")}
+	raise(t, pool, names...)
+	before, err := pool.Begin(ctx)
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer func() { _ = before.Rollback(context.WithoutCancel(ctx)) }()
+	if _, err := accesscount.Share(ctx, before, names); err != nil {
+		t.Fatal(err)
+	}
+	waits := func(side, what string, sides int, answered <-chan error) {
+		t.Helper()
+		testwait.UntilBeforeAnswer(t, what, side, answered, func() (int, bool) {
+			var waiting int
+			if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
+				t.Fatal(err)
+			}
+			return waiting, waiting == sides
+		})
+	}
+	raised, next := make(chan error, 1), make(chan error, 1)
+	go func() {
+		raised <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return accesscount.Raise(ctx, tx, names) })
+	}()
+	waits("the loss", "it waited for the trade before it", 1, raised)
+	var counts accesscount.Counts
+	go func() {
+		next <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
+			counts, err = accesscount.Share(ctx, tx, names)
+			return err
+		})
+	}()
+	waits("the next trade", "it waited behind the loss", 2, next)
+	if err := before.Commit(ctx); err != nil {
+		t.Fatal(err)
+	}
+	for side, answered := range map[string]chan error{"the loss": raised, "the next trade": next} {
+		if err := testwait.Receive(t, side, answered); err != nil {
+			t.Errorf("%s: %v", side, err)
+		}
+	}
+	if counts[names[0]] != 2 {
+		t.Errorf("the next trade reads the count %d, want 2: the loss went before it", counts[names[0]])
+	}
+}
diff --git a/packages/envoy/internal/cipher/api/BUILD.bazel b/packages/envoy/internal/cipher/api/BUILD.bazel
index b592ca4dd3b..2b5ce57291c 100644
--- a/packages/envoy/internal/cipher/api/BUILD.bazel
+++ b/packages/envoy/internal/cipher/api/BUILD.bazel
@@ -7,6 +7,7 @@ go_library(
     srcs = [
         "detached.go",
         "edge.go",
+        "handlers_access_losses.go",
         "handlers_actor_bindings.go",
         "handlers_app_operations.go",
         "handlers_containers.go",
@@ -89,6 +90,7 @@ go_test(
     name = "api_test",
     size = "medium",  # keep
     srcs = [
+        "access_losses_test.go",
         "account_google_test.go",
         "account_limit_test.go",
         "actor_bindings_test.go",
@@ -225,6 +227,7 @@ go_test(
         "//packages/envoy/clock/clocktest",
         "//packages/envoy/githubrate",
         "//packages/envoy/internal/bus/signedrecord",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/answer",
         "//packages/envoy/internal/cipher/api/unreadablekeysettest",
         "//packages/envoy/internal/cipher/appops",
diff --git a/packages/envoy/internal/cipher/api/access_losses_test.go b/packages/envoy/internal/cipher/api/access_losses_test.go
new file mode 100644
index 00000000000..cc21491d18d
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/access_losses_test.go
@@ -0,0 +1,395 @@
+package api_test
+
+import (
+	"cmp"
+	"context"
+	"fmt"
+	"maps"
+	"net/http"
+	"slices"
+	"strings"
+	"sync/atomic"
+	"testing"
+	"time"
+
+	"authelia.com/provider/oauth2"
+	"github.com/google/uuid"
+	"github.com/jackc/pgx/v5"
+	"github.com/jackc/pgx/v5/pgxpool"
+
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
+	"github.com/sjawhar/envoy/internal/cipher/api"
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
+	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
+	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
+	"github.com/sjawhar/envoy/internal/cipher/store"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/cipher/wire"
+	"github.com/sjawhar/envoy/internal/testwait"
+)
+
+const lossBob = "bob@example.com"
+
+// lossTokens are the tokens and the grants that a test of the losses holds, by a name that says what each is.
+type lossTokens struct {
+	*testServer
+	pinned context.Context
+	names  map[string]string
+}
+
+func newLossTokens(t *testing.T, adjust func(*api.Deps)) *lossTokens {
+	t.Helper()
+	ts := newTestServerWith(t, adjust)
+	pinned, err := ts.sessions.PinIssuer(testwait.Context(t))
+	if err != nil {
+		t.Fatal(err)
+	}
+	return &lossTokens{testServer: ts, pinned: pinned, names: map[string]string{}}
+}
+
+func personIn(person string, projects ...string) oauthwire.Claims {
+	return oauthwire.Claims{Session: "session-of-" + person, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects}
+}
+
+func serviceIn(projects ...string) oauthwire.Claims {
+	return oauthwire.Claims{Session: "session-of-a-service", Service: "example-service", ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects}
+}
+
+func (l *lossTokens) token(t *testing.T, name, scope string, claims oauthwire.Claims) string {
+	t.Helper()
+	client, err := l.sessions.GetClient(l.pinned, oauthwire.ExchangeClientID)
+	if err != nil {
+		t.Fatal(err)
+	}
+	session := oauthstore.NewExchangeSession()
+	session.SetClaims(claims)
+	session.SetDPoPJWKThumbprint("thumbprint-of-" + name)
+	session.SetExpiresAt(oauth2.AccessToken, time.Now().Add(time.Hour))
+	request := oauth2.NewRequest()
+	request.Client, request.Session = client, session
+	request.SetRequestedScopes([]string{scope})
+	request.GrantScope(scope)
+	if err := l.sessions.CreateAccessTokenSession(l.pinned, uuid.NewString(), request); err != nil {
+		t.Fatalf("store the token %q: %v", name, err)
+	}
+	l.names[request.GetID()] = name
+	return request.GetID()
+}
+
+func (l *lossTokens) grant(t *testing.T, name string, claims oauthwire.Claims) {
+	t.Helper()
+	l.names[storetest.Grant(t, l.sessions, oauthstore.MintedGrant{Session: claims.Session, Claims: claims, ExpiresAt: time.Now().Add(time.Hour)}).ID] = name
+}
+
+func (l *lossTokens) told(t *testing.T, losses ...wire.AccessLoss) {
+	t.Helper()
+	if status, body := l.ui(t, http.MethodPost, "/v1/access-losses", wire.AccessLosses{Losses: losses}); status != http.StatusNoContent {
+		t.Fatalf("POST /v1/access-losses = %d %s, want 204", status, body)
+	}
+}
+
+func (l *lossTokens) named(t *testing.T, query string, args ...any) []string {
+	t.Helper()
+	var names []string
+	for _, id := range l.column(t, query, args...) {
+		names = append(names, cmp.Or(l.names[id], id))
+	}
+	slices.Sort(names)
+	return names
+}
+
+func (l *lossTokens) live(t *testing.T) []string {
+	t.Helper()
+	return l.named(t, `select request_id from oauth_access_tokens where active union all select request_id from oauth_narrowed_access_tokens where active
+		union all select id::text from result_grants union all select id::text from approve_grants`)
+}
+
+func (l *lossTokens) toCut(t *testing.T, loss string) []string {
+	t.Helper()
+	return l.named(t, `select unnest(tokens) from access_losses where id = $1`, loss)
+}
+
+func newLoss(person, project string) wire.AccessLoss {
+	return wire.AccessLoss{ID: uuid.NewString(), Person: person, Project: project, RecordedAt: time.Now()}
+}
+
+func without(names []string, gone ...string) []string {
+	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return slices.Contains(gone, name) })
+}
+
+func wantNames(t *testing.T, what string, got, want []string) {
+	t.Helper()
+	if want = slices.Sorted(slices.Values(want)); !slices.Equal(got, want) {
+		t.Errorf("%s: %q, want %q", what, got, want)
+	}
+}
+
+func TestANoteEndsWhatItNamesOnce(t *testing.T) {
+	t.Parallel()
+	limited := newLoss(signInAda, "")
+	limited.Limited = true
+	const endedBefore = "ada in ACME, ended before"
+	for _, form := range []struct {
+		name   string
+		loss   wire.AccessLoss
+		ended  []string
+		grants []string
+		count  accesscount.Name
+	}{
+		{"a person in a project", newLoss(signInAda, "ACME"), []string{"ada in ACME", "ada in ACME and OTHER", "ada reads ACME"},
+			[]string{"ada's result in ACME"}, accesscount.Person(signInAda)},
+		{"a person who is limited", limited, []string{"ada in ACME", "ada in ACME and OTHER", "ada in OTHER", "ada without a project", "ada reads ACME"},
+			[]string{"ada's result in ACME", "ada's approval"}, accesscount.Person(signInAda)},
+		{"a project", newLoss("", "ACME"), []string{"ada in ACME", "ada in ACME and OTHER", "ada reads ACME", "bob in ACME", "a service in ACME"},
+			[]string{"ada's result in ACME"}, accesscount.Project("ACME")},
+	} {
+		t.Run(form.name, func(t *testing.T) {
+			t.Parallel()
+			l := newLossTokens(t, func(*api.Deps) {})
+			l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
+			l.token(t, "ada in ACME and OTHER", oauthwire.Scope, personIn(signInAda, "ACME", "OTHER"))
+			l.token(t, "ada in OTHER", oauthwire.Scope, personIn(signInAda, "OTHER"))
+			l.token(t, "ada without a project", oauthwire.Scope, oauthwire.Claims{Session: "s", Person: signInAda, ProjectScope: oauthwire.ProjectScopePerson})
+			l.token(t, "ada reads ACME", oauthwire.ScopeRead, personIn(signInAda, "ACME"))
+			l.token(t, "bob in ACME", oauthwire.Scope, personIn(lossBob, "ACME"))
+			l.token(t, "bob in OTHER", oauthwire.Scope, personIn(lossBob, "OTHER"))
+			l.token(t, "bob reads OTHER", oauthwire.ScopeRead, personIn(lossBob, "OTHER"))
+			l.token(t, "a service in ACME", oauthwire.Scope, serviceIn("ACME"))
+			l.token(t, "a service in OTHER", oauthwire.Scope, serviceIn("OTHER"))
+			before := l.token(t, endedBefore, oauthwire.Scope, personIn(signInAda, "ACME"))
+			expired := l.token(t, "ada in ACME, expired", oauthwire.Scope, personIn(signInAda, "ACME"))
+			l.grant(t, "ada's result in ACME", personIn(signInAda, "ACME"))
+			l.grant(t, "bob's result in OTHER", personIn(lossBob, "OTHER"))
+			credential, _ := l.mintLauncherCredential(t, signInAda, "example-host")
+			approval, err := l.sessions.CreateApproveGrant(t.Context(), oauthstore.MintedGrant{ID: uuid.NewString(), Scopes: []string{},
+				Claims:      oauthwire.Claims{Session: "s", Person: signInAda, ProjectScope: oauthwire.ProjectScopePerson},
+				EntryDigest: strings.Repeat("a", 64), ExpiresAt: time.Now().Add(time.Hour)}, credential, "example placeholder")
+			if err != nil {
+				t.Fatal(err)
+			}
+			l.names[approval.ID] = "ada's approval"
+			for _, change := range []string{
+				`update oauth_access_tokens set active = false where request_id = '` + before + `'`,
+				`update oauth_access_tokens set active = false, expires_at = now() - interval '2 minutes' where request_id = '` + expired + `'`,
+				`delete from oauth_access_tokens where credential_id is not null`,
+			} {
+				if _, err := l.Store.Pool.Exec(t.Context(), change); err != nil {
+					t.Fatal(err)
+				}
+			}
+			all := l.live(t)
+
+			l.told(t, form.loss)
+			left := without(all, append(form.ended, form.grants...)...)
+			wantNames(t, "live after the note", l.live(t), left)
+			wantNames(t, "tokens whose connections are to be cut", l.toCut(t, form.loss.ID), append([]string{endedBefore}, form.ended...))
+			if kept, found, err := l.Store.KeptMemberKind(t.Context(), signInAda); err != nil || found != form.loss.Limited || found && kept.Kind != projectaccess.MemberRestricted {
+				t.Errorf("the kept member kind after the note = %+v, %t, %v; want one, %s, only after a note that limits the person", kept, found, err, projectaccess.MemberRestricted)
+			}
+
+			l.token(t, "a new one of ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
+			l.told(t, form.loss)
+			wantNames(t, "live after the note came again", l.live(t), append(left, "a new one of ada in ACME"))
+			wantNames(t, "tokens to be cut after the note came again", l.toCut(t, form.loss.ID), append([]string{endedBefore}, form.ended...))
+			if count, err := accesscount.Read(t.Context(), l.Store.Pool, form.count); err != nil || count[form.count] != 1 {
+				t.Errorf("the count of %v after the note came twice is %d (%v), want 1", form.count, count[form.count], err)
+			}
+		})
+	}
+}
+
+func TestALossFindsTheAddressInAnySpelling(t *testing.T) {
+	t.Parallel()
+	for name, spelled := range map[string]string{"small letters": signInAda, "capitals": " ADA@Example.com"} {
+		t.Run(name, func(t *testing.T) {
+			t.Parallel()
+			l := newLossTokens(t, func(*api.Deps) {})
+			l.token(t, "small letters", oauthwire.Scope, personIn(signInAda, "ACME"))
+			l.token(t, "capitals", oauthwire.Scope, personIn("Ada@Example.com", "ACME"))
+			l.token(t, "capitals that read", oauthwire.ScopeRead, personIn("Ada@Example.com", "ACME"))
+			l.token(t, "a soft hyphen", oauthwire.Scope, personIn("ada@exam\u00adple.com", "ACME"))
+			l.grant(t, "a grant in capitals", personIn("Ada@Example.com", "ACME"))
+			l.told(t, newLoss(spelled, "ACME"))
+			wantNames(t, "live after the note", l.live(t), []string{"a soft hyphen"})
+		})
+	}
+}
+
+func TestAnOddNoteHoldsUpNoOther(t *testing.T) {
+	t.Parallel()
+	l := newLossTokens(t, func(*api.Deps) {})
+	l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
+	l.token(t, "ada in OTHER", oauthwire.Scope, personIn(signInAda, "OTHER"))
+	l.token(t, "bob in ACME", oauthwire.Scope, personIn(lossBob, "ACME"))
+	l.token(t, "a service in ACME", oauthwire.Scope, serviceIn("ACME"))
+	l.token(t, "a service without a project", oauthwire.Scope, serviceIn())
+	limited, noID, both := newLoss("", "ACME"), newLoss("", "ACME"), newLoss(lossBob, "ACME")
+	limited.Limited, noID.ID, both.Limited = true, "the third", true
+	l.told(t, newLoss("", "UNKNOWN"), newLoss("carol example.com, twice", ""), newLoss("  ", "ACME"), newLoss("\t", ""), newLoss("", ""),
+		newLoss(lossBob+"\x00", ""), newLoss("", "ACME\x00"), limited, noID, both, newLoss(signInAda, "ACME"))
+	wantNames(t, "live after odd losses and one of ada in ACME", l.live(t),
+		[]string{"ada in OTHER", "bob in ACME", "a service in ACME", "a service without a project"})
+
+	many := make([]wire.AccessLoss, wire.MaxAccessLosses+1)
+	for i := range many {
+		many[i] = newLoss(lossBob, "")
+	}
+	for name, body := range map[string]any{
+		"no loss": wire.AccessLosses{}, "too many losses": wire.AccessLosses{Losses: many}, "a list": []string{}, "a field that no loss has": map[string]any{"losses": []map[string]string{{"team": "a"}}},
+	} {
+		if status, answer := l.ui(t, http.MethodPost, "/v1/access-losses", body); status != http.StatusBadRequest || !strings.Contains(string(answer), "INVALID_LOSSES") {
+			t.Errorf("a body with %s = %d %s, want 400 INVALID_LOSSES", name, status, answer)
+		}
+	}
+	if bob := l.live(t); !slices.Contains(bob, "bob in ACME") {
+		t.Errorf("live after the refused bodies: %q, want bob's token among them", bob)
+	}
+}
+
+// farDatabase makes each trip to the database take 50 ms longer once it is far.
+type farDatabase struct{ far atomic.Bool }
+
+func (d *farDatabase) trip(ctx context.Context) context.Context {
+	if d.far.Load() {
+		testwait.Pause(50 * time.Millisecond)
+	}
+	return ctx
+}
+
+func (d *farDatabase) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
+	return d.trip(ctx)
+}
+func (*farDatabase) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
+func (*farDatabase) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
+	return ctx
+}
+func (d *farDatabase) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchQueryData) {
+	d.trip(ctx)
+}
+func (*farDatabase) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
+func (d *farDatabase) TracePrepareStart(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
+	return d.trip(ctx)
+}
+func (*farDatabase) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}
+
+func newFarLossTokens(t *testing.T) (*lossTokens, *farDatabase) {
+	t.Helper()
+	far := &farDatabase{}
+	return newLossTokens(t, func(d *api.Deps) {
+		traced, err := store.Open(testwait.Context(t), d.MachineLogin.Store.Pool.Config().ConnString(), func(c *pgxpool.Config) { c.ConnConfig.Tracer = far })
+		if err != nil {
+			t.Fatal(err)
+		}
+		t.Cleanup(traced.Close)
+		d.MachineLogin.Store = traced
+		withProvider(t, nil)(d)
+	}), far
+}
+
+func (l *lossTokens) toldInTime(t *testing.T, far *farDatabase, losses ...wire.AccessLoss) {
+	t.Helper()
+	far.far.Store(true)
+	began := time.Now()
+	l.told(t, losses...)
+	far.far.Store(false)
+	if took := time.Since(began); took >= wire.RelayedDeadline {
+		t.Errorf("the answer took %s, want less than %s", took, wire.RelayedDeadline)
+	}
+}
+
+func TestTwoHundredLossesEndInTime(t *testing.T) {
+	t.Parallel()
+	l, far := newFarLossTokens(t)
+	var losses []wire.AccessLoss
+	for i := range 200 {
+		project := fmt.Sprintf("LOST%d", i)
+		l.token(t, project, oauthwire.Scope, personIn(signInAda, project))
+		losses = append(losses, newLoss(signInAda, project))
+	}
+	l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
+	l.toldInTime(t, far, losses...)
+	wantNames(t, "live after 200 losses", l.live(t), []string{"ada in ACME"})
+}
+
+func TestAThousandTokensOfOneLossEndInTime(t *testing.T) {
+	t.Parallel()
+	l, far := newFarLossTokens(t)
+	one := l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
+	l.token(t, "bob in ACME", oauthwire.Scope, personIn(lossBob, "ACME"))
+	for _, table := range []string{"oauth_access_tokens (signature, request_id, request, expires_at) select 'plain-'||i, 'plain-'||i, request, expires_at",
+		"oauth_narrowed_access_tokens (signature, request_id, request, expires_at, jwk_thumbprint) select 'narrowed-'||i, 'narrowed-'||i, request, expires_at, 'k'"} {
+		if _, err := l.Store.Pool.Exec(t.Context(), `insert into `+table+` from oauth_access_tokens, generate_series(1, 500) i where request_id = $1`, one); err != nil {
+			t.Fatal(err)
+		}
+	}
+	loss := newLoss(signInAda, "ACME")
+	l.toldInTime(t, far, loss)
+	wantNames(t, "live after one loss", l.live(t), []string{"bob in ACME"})
+	if cut := l.toCut(t, loss.ID); len(cut) != 1001 {
+		t.Errorf("%d tokens are to be cut, want 1001", len(cut))
+	}
+}
+
+func TestLossesAndSignInsNeverBlockEachOther(t *testing.T) {
+	t.Parallel()
+	ctx := testwait.Context(t)
+	l := newLossTokens(t, func(*api.Deps) {})
+	credential, _ := l.mintLauncherCredential(t, signInAda, "example-host")
+	l.signIn(t, signInAda, adaBoxOne, signInFleetOne)
+	signIn := l.personSignIns(t, signInAda)[0].SignInID
+	model := l.token(t, "ada in ACME", oauthwire.Scope, personIn(signInAda, "ACME"))
+	pool := l.Store.Pool
+	exec := func(sql string, args ...any) {
+		t.Helper()
+		if _, err := pool.Exec(ctx, sql, args...); err != nil {
+			t.Fatalf("%s: %v", sql, err)
+		}
+	}
+	exec(`insert into oauth_access_tokens (signature, request_id, request, credential_id, expires_at)
+		select md5(i::text), 'copy-'||i, jsonb_set(request, '{session,jwk_thumbprint}', to_jsonb($2::text)), $3, expires_at
+		from oauth_access_tokens, generate_series(1, 400) i where request_id = $1`, model, adaBoxOne, credential)
+	enders := map[string]func(pgx.Tx) error{
+		"a revoked sign-in": func(tx pgx.Tx) error {
+			_, _, err := store.RevokePersonSignInTx(ctx, tx, signIn, signInAda)
+			return err
+		},
+		"a revoked machine login": func(tx pgx.Tx) error {
+			_, err := oauthstore.EndCredential(ctx, tx, credential)
+			return err
+		},
+	}
+	for round := range 15 {
+		exec(`update oauth_access_tokens set active = true`)
+		exec(`update person_signins set revoked_at = null`)
+		start, done := make(chan struct{}), make(chan error, 2+len(enders))
+		for _, loss := range []wire.AccessLoss{newLoss("", "ACME"), newLoss(signInAda, "")} {
+			go func() {
+				<-start
+				err := l.sessions.EndLost(ctx, []wire.AccessLoss{loss})
+				if err != nil {
+					err = fmt.Errorf("a loss of %s%s: %w", loss.Person, loss.Project, err)
+				}
+				done <- err
+			}()
+		}
+		for name, end := range maps.All(enders) {
+			go func() {
+				<-start
+				err := pgx.BeginFunc(ctx, pool, end)
+				if err != nil {
+					err = fmt.Errorf("%s: %w", name, err)
+				}
+				done <- err
+			}()
+		}
+		close(start)
+		for range cap(done) {
+			if err := testwait.Receive(t, "an end of tokens", done); err != nil {
+				t.Errorf("round %d: %v", round, err)
+			}
+		}
+		if live := l.live(t); len(live) != 0 {
+			t.Fatalf("round %d left %d tokens live, want none", round, len(live))
+		}
+	}
+}
diff --git a/packages/envoy/internal/cipher/api/handlers_access_losses.go b/packages/envoy/internal/cipher/api/handlers_access_losses.go
new file mode 100644
index 00000000000..6351ef0f86b
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/handlers_access_losses.go
@@ -0,0 +1,28 @@
+package api
+
+import (
+	"fmt"
+	"net/http"
+
+	"github.com/sjawhar/envoy/internal/cipher/wire"
+)
+
+const accessLossesPath = "/v1/access-losses"
+
+// tellLosses says yes to every loss or to none, and refuses none for what it names: Dispatch keeps
+// all of a request until the yes, so one refused loss would hold up the others.
+func (s *server) tellLosses(w http.ResponseWriter, r *http.Request, _ string) {
+	var body wire.AccessLosses
+	if !readJSON(w, r, &body, "INVALID_LOSSES") {
+		return
+	}
+	if len(body.Losses) == 0 || len(body.Losses) > wire.MaxAccessLosses {
+		writeError(w, http.StatusBadRequest, "INVALID_LOSSES", fmt.Sprintf("losses holds %d losses, and a request tells 1 to %d", len(body.Losses), wire.MaxAccessLosses))
+		return
+	}
+	if err := s.deps.OAuth.EndLost(r.Context(), body.Losses); err != nil {
+		writeUnavailable(w, "DATABASE_UNAVAILABLE", "end what a loss of access names", err)
+		return
+	}
+	w.WriteHeader(http.StatusNoContent)
+}
diff --git a/packages/envoy/internal/cipher/api/introspect_batch_test.go b/packages/envoy/internal/cipher/api/introspect_batch_test.go
index 7a46b355c4a..568be1ddfbb 100644
--- a/packages/envoy/internal/cipher/api/introspect_batch_test.go
+++ b/packages/envoy/internal/cipher/api/introspect_batch_test.go
@@ -32,6 +32,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
 	"github.com/sjawhar/envoy/internal/cipher/store"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 	"github.com/sjawhar/envoy/internal/cipherclient"
 	"github.com/sjawhar/envoy/internal/logtest"
 	"github.com/sjawhar/envoy/internal/oidc/oidctest"
@@ -141,7 +142,7 @@ func (b *batchBroker) mint(t *testing.T, session, person string, change func(*oa
 	if change != nil {
 		change(&grant)
 	}
-	token, err := b.deps.OAuth.MintGrantToken(testwait.Context(t), grant, "batch-test-key")
+	token, err := b.deps.OAuth.MintGrantToken(testwait.Context(t), storetest.Grant(t, b.sessions, grant), "batch-test-key")
 	if err != nil {
 		t.Fatalf("mint fixture token: %v", err)
 	}
diff --git a/packages/envoy/internal/cipher/api/introspect_limit_test.go b/packages/envoy/internal/cipher/api/introspect_limit_test.go
index b6e978f3546..1ed3b09f0c3 100644
--- a/packages/envoy/internal/cipher/api/introspect_limit_test.go
+++ b/packages/envoy/internal/cipher/api/introspect_limit_test.go
@@ -41,6 +41,7 @@ func bucketIsolationRows() []bucketIsolationRow {
 		{method: "GET", pattern: "/v1/person-signins", query: "?person=" + testApprover},
 		{method: "POST", pattern: "/v1/person-signins/{id}/revoke", body: `{"person":"` + testApprover + `"}`},
 		{method: "POST", pattern: "/v1/person-subjects/revoke", body: `{"person":"` + testApprover + `","issuer":"https://accounts.google.com","subject":"1","holder_subject":"1"}`},
+		{method: "POST", pattern: "/v1/access-losses", body: `{}`},
 		{method: "GET", pattern: "/v1/grant-log", query: "?since=2026-01-01T00:00:00Z&until=2026-01-02T00:00:00Z"},
 		{method: "POST", pattern: "/v1/oauth/exchange/actor-bindings", body: `{}`},
 		{method: "POST", pattern: "/v1/oauth/exchange/actor-bindings/end", body: `{}`},
diff --git a/packages/envoy/internal/cipher/api/introspect_path_test.go b/packages/envoy/internal/cipher/api/introspect_path_test.go
index 9c2d515f663..5207a2c3e93 100644
--- a/packages/envoy/internal/cipher/api/introspect_path_test.go
+++ b/packages/envoy/internal/cipher/api/introspect_path_test.go
@@ -18,6 +18,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
 	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 	"github.com/sjawhar/envoy/internal/testwait"
 )
 
@@ -37,11 +38,11 @@ func TestTheIntrospectionRouteAnswersTheStoredPathOnlyWhereItIsAsked(t *testing.
 	expires := time.Now().Add(time.Hour).Truncate(time.Second)
 	mint := func(session string) string {
 		t.Helper()
-		token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), oauthstore.MintedGrant{
+		token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), storetest.Grant(t, ts.sessions, oauthstore.MintedGrant{
 			ID: session, Session: session, Principal: "ada@example.com", Subject: "ada@example.com", ExpiresAt: expires,
 			Claims: oauthwire.Claims{Session: session, Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME"},
 				Path: "native", PathProblem: "program_too_old", Programs: []string{"legacy"}},
-		}, "path-test-key")
+		}), "path-test-key")
 		if err != nil {
 			t.Fatalf("mint a token of %s: %v", session, err)
 		}
@@ -130,10 +131,10 @@ func TestOnlyAListenerSaysThatItServesASession(t *testing.T) {
 		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
 		d.APIAccounts[inCluster(readerAccount)] = ciphertest.Caller(t, "token-reader")
 	})
-	token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), oauthstore.MintedGrant{
+	token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), storetest.Grant(t, ts.sessions, oauthstore.MintedGrant{
 		ID: "session-served", Session: "session-served", Principal: "ada@example.com", Subject: "ada@example.com", ExpiresAt: time.Now().Add(time.Hour),
 		Claims: oauthwire.Claims{Session: "session-served", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME"}},
-	}, "serves-test-key")
+	}), "serves-test-key")
 	if err != nil {
 		t.Fatalf("mint a token: %v", err)
 	}
diff --git a/packages/envoy/internal/cipher/api/mail_projects_test.go b/packages/envoy/internal/cipher/api/mail_projects_test.go
index 20d24ec45fa..e13b6634df8 100644
--- a/packages/envoy/internal/cipher/api/mail_projects_test.go
+++ b/packages/envoy/internal/cipher/api/mail_projects_test.go
@@ -17,6 +17,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 )
 
 func TestMailIntrospectionRequiresBothTheListenerAndItsRequestOptIn(t *testing.T) {
@@ -32,11 +33,11 @@ func TestMailIntrospectionRequiresBothTheListenerAndItsRequestOptIn(t *testing.T
 		withProvider(t, func(c *oauth.Config) { c.Exchange.Projects = access })(d)
 		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, "listener")
 	})
-	token, err := ts.deps.OAuth.MintGrantToken(t.Context(), oauthstore.MintedGrant{
+	token, err := ts.deps.OAuth.MintGrantToken(t.Context(), storetest.Grant(t, ts.sessions, oauthstore.MintedGrant{
 		ID: "mail-opt-in", Session: "mail-opt-in", Principal: person, Subject: person,
 		ExpiresAt: time.Now().Add(time.Hour),
 		Claims:    oauthwire.Claims{Session: "mail-opt-in", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}},
-	}, "mail-key")
+	}), "mail-key")
 	if err != nil {
 		t.Fatal(err)
 	}
diff --git a/packages/envoy/internal/cipher/api/other_issuer_test.go b/packages/envoy/internal/cipher/api/other_issuer_test.go
index 113b1ba7a60..7ad68ac787b 100644
--- a/packages/envoy/internal/cipher/api/other_issuer_test.go
+++ b/packages/envoy/internal/cipher/api/other_issuer_test.go
@@ -126,6 +126,7 @@ func TestEachRouteAnswersAOneIssuerTokenOfAnotherIssuer(t *testing.T) {
 		"POST /v1/oauth/revoke":                                 "401 ACCOUNT_TOKEN_INVALID",
 		"POST /v1/oauth/token":                                  "400 invalid_request",
 		"POST /v1/person-signins/{id}/revoke":                   "401 ACCOUNT_TOKEN_INVALID",
+		"POST /v1/access-losses":                                "401 ACCOUNT_TOKEN_INVALID",
 		"POST /v1/person-subjects/revoke":                       "401 ACCOUNT_TOKEN_INVALID",
 		"PUT /v1/nats-hold":                                     "403 not_operator",
 		"PUT /v1/nats-hold/cutover":                             "403 not_operator",
diff --git a/packages/envoy/internal/cipher/api/routes_table.go b/packages/envoy/internal/cipher/api/routes_table.go
index f5c8275887c..92bb1eb6d9d 100644
--- a/packages/envoy/internal/cipher/api/routes_table.go
+++ b/packages/envoy/internal/cipher/api/routes_table.go
@@ -785,6 +785,17 @@ func routes() []apiRoute {
 		// the caller's word, which does more than take power away: naming the holder lifts the
 		// refusal an earlier revoke recorded for that account, and nothing else.
 		{http.MethodPost, "/v1/person-subjects/revoke", accountAuth(relaysDecisions, (*server).revokePersonSubject)},
+		// Take the losses of access that Dispatch tells the broker of, 1 to 500 in one request: a
+		// person lost a project, a full member became a limited one, or a project turned private,
+		// which is everybody's loss of it. Each access token and each stored grant that a loss
+		// names ends at once, whoever may still hold it. A token that was asked for before the
+		// loss, and would have been stored after it, is refused temporarily_unavailable, and the
+		// copies of the broker that cut the hub's connections cut those of the ended tokens. A loss
+		// is known by its id, so one that is told again ends nothing. One that names a person or a
+		// project that the broker holds nothing of ends nothing either and is no refusal. 204 says
+		// yes to every loss of the request, and any other answer to none, so the caller tells all of
+		// them again. It works for at most 4 seconds (wire.RelayedDeadline).
+		{http.MethodPost, accessLossesPath, bounded(wire.RelayedDeadline, accountAuth(relaysDecisions, (*server).tellLosses))},
 		// Read the broker's grant log for one closed period, for a quarterly access review:
 		// every audit row between ?since and ?until (RFC 3339, half-open), oldest first, each
 		// naming the session that wrote it, that session's person, the service the broker
diff --git a/packages/envoy/internal/cipher/api/server.go b/packages/envoy/internal/cipher/api/server.go
index 2705a25765b..667ce9048f3 100644
--- a/packages/envoy/internal/cipher/api/server.go
+++ b/packages/envoy/internal/cipher/api/server.go
@@ -397,7 +397,7 @@ func Register(mux *http.ServeMux, deps Deps) {
 		s.verificationURI = deps.OAuth.VerificationURL()
 	}
 	for _, route := range routes() {
-		if deps.OAuth == nil && (strings.HasPrefix(route.Pattern, oauthRoutes) || route.Pattern == metadataPath) {
+		if deps.OAuth == nil && (strings.HasPrefix(route.Pattern, oauthRoutes) || route.Pattern == metadataPath || route.Pattern == accessLossesPath) {
 			continue
 		}
 		if deps.OAuth != nil && !deps.OAuth.DeviceGrant() && route.Pattern == deviceAuthorizationPath {
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-empty-person-is-everybody.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-empty-person-is-everybody.patch
new file mode 100644
index 00000000000..3a9d1e6ea1a
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-empty-person-is-everybody.patch
@@ -0,0 +1,14 @@
+# nats-loss-empty-person-is-everybody: a loss whose person has nothing left once it is spelled as a login ends the tokens of everybody in its project.
+# package: ./internal/cipher/api/
+# must fail: TestAnOddNoteHoldsUpNoOther
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -144,7 +144,7 @@
+ 		person := fold.Login(loss.Person)
+ 		switch {
+ 		case err != nil, strings.ContainsRune(person+loss.Project, 0):
+-		case person == "" && (loss.Person != "" || loss.Project == "" || loss.Limited):
++		case person == "" && (loss.Project == "" || loss.Limited):
+ 		case loss.Limited && loss.Project != "":
+ 		default:
+ 			loss.ID, loss.Person = id.String(), person
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-every-token-ends.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-every-token-ends.patch
new file mode 100644
index 00000000000..2c1463f8df7
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-every-token-ends.patch
@@ -0,0 +1,14 @@
+# nats-loss-every-token-ends: a loss ends every token and every grant, whomever and whatever it names.
+# package: ./internal/cipher/api/
+# must fail: TestANoteEndsWhatItNamesOnce
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -189,7 +189,7 @@
+ 	cross join unnest(array[coalesce(live.person, ''), '']) as who (person)
+ 	cross join unnest(array_append(coalesce(string_to_array(live.projects, ' '), '{}'), '')) as what (project)
+ 	join unnest($1::uuid[], $2::text[], $3::text[]) as loss (id, person, project)
+-		on loss.person = who.person collate "C" and loss.project = what.project`
++		on true`
+ 
+ var endLost = []string{
+ 	deleteLostGrants("result_grants"), deleteLostGrants("approve_grants"),
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-grants-left.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-grants-left.patch
new file mode 100644
index 00000000000..739175a80ce
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-grants-left.patch
@@ -0,0 +1,13 @@
+# nats-loss-grants-left: a loss leaves the stored grants, from which new tokens are minted.
+# package: ./internal/cipher/api/
+# must fail: TestANoteEndsWhatItNamesOnce
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -192,7 +192,6 @@
+ 		on loss.person = who.person collate "C" and loss.project = what.project`
+ 
+ var endLost = []string{
+-	deleteLostGrants("result_grants"), deleteLostGrants("approve_grants"),
+ 	endLostTokens("oauth_access_tokens"), endLostTokens("oauth_narrowed_access_tokens"),
+ }
+ 
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-locks-the-other-way.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-locks-the-other-way.patch
new file mode 100644
index 00000000000..39e01d50073
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-locks-the-other-way.patch
@@ -0,0 +1,14 @@
+# nats-loss-locks-the-other-way: a loss locks the tokens in another order than a revoke does, so the two can wait for each other.
+# package: ./internal/cipher/api/
+# must fail: TestLossesAndSignInsNeverBlockEachOther
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -210,7 +210,7 @@
+ 			select signature, request_id, lower((request #>> '{session,extra,person}') collate "C") as person, request #>> '{session,extra,projects}' as projects
+ 			from ` + table + ` where expires_at > now() - interval '1 minute'),
+ 		named as materialized (select distinct on (live.signature) live.signature, live.request_id, loss.id from ` + lossOfEach + ` order by live.signature),
+-		held as materialized (select t.signature from ` + table + ` t join named using (signature) order by t.signature for no key update of t),
++		held as materialized (select t.signature from ` + table + ` t join named using (signature) order by t.signature desc for no key update of t),
+ 		ended as (update ` + table + ` t set active = false from held where t.signature = held.signature and t.active)
+ 		update access_losses l set tokens = l.tokens || names.tokens
+ 			from (select id, array_agg(request_id) as tokens from named group by id) names where l.id = names.id`
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-name-as-stored.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-name-as-stored.patch
new file mode 100644
index 00000000000..f100d1e185d
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-name-as-stored.patch
@@ -0,0 +1,23 @@
+# nats-loss-name-as-stored: a loss is compared with the person as the token or the grant spells them, so one in capitals stays.
+# package: ./internal/cipher/api/
+# must fail: TestALossFindsTheAddressInAnySpelling
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -197,7 +197,7 @@
+ }
+ 
+ func deleteLostGrants(table string) string {
+-	return `with live as (select id as held, lower((extra ->> 'person') collate "C") as person, extra ->> 'projects' as projects from ` + table + `),
++	return `with live as (select id as held, extra ->> 'person' as person, extra ->> 'projects' as projects from ` + table + `),
+ 		named as materialized (select id from ` + table + ` where id in (select live.held from ` + lossOfEach + `) order by id for update)
+ 		delete from ` + table + ` g using named where g.id = named.id`
+ }
+@@ -207,7 +207,7 @@
+ // (natscallout.loginEnd). The minute is for the hub's clock.
+ func endLostTokens(table string) string {
+ 	return `with live as materialized (
+-			select signature, request_id, lower((request #>> '{session,extra,person}') collate "C") as person, request #>> '{session,extra,projects}' as projects
++			select signature, request_id, request #>> '{session,extra,person}' as person, request #>> '{session,extra,projects}' as projects
+ 			from ` + table + ` where expires_at > now() - interval '1 minute'),
+ 		named as materialized (select distinct on (live.signature) live.signature, live.request_id, loss.id from ` + lossOfEach + ` order by live.signature),
+ 		held as materialized (select t.signature from ` + table + ` t join named using (signature) order by t.signature for no key update of t),
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-one-statement-for-each-loss.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-one-statement-for-each-loss.patch
new file mode 100644
index 00000000000..3979d985176
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-one-statement-for-each-loss.patch
@@ -0,0 +1,18 @@
+# nats-loss-one-statement-for-each-loss: each loss of a request has statements of its own, so many losses take longer than the caller waits.
+# package: ./internal/cipher/api/
+# must fail: TestTwoHundredLossesEndInTime
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -126,8 +126,10 @@
+ 	if len(limited) > 0 {
+ 		batch.Queue(limitMembers, limited, limitedAt)
+ 	}
+-	for _, statement := range endLost {
+-		batch.Queue(statement, ids, persons, projects)
++	for i := range losses {
++		for _, statement := range endLost {
++			batch.Queue(statement, ids[i:i+1], persons[i:i+1], projects[i:i+1])
++		}
+ 	}
+ 	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
+ 		return fmt.Errorf("end what a loss names: %w", err)
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-one-statement-for-each-token.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-one-statement-for-each-token.patch
new file mode 100644
index 00000000000..5f5792b81b1
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-one-statement-for-each-token.patch
@@ -0,0 +1,35 @@
+# nats-loss-one-statement-for-each-token: each token that a loss names has a statement of its own, so many tokens take longer than the caller waits.
+# package: ./internal/cipher/api/
+# must fail: TestAThousandTokensOfOneLossEndInTime
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -131,6 +131,20 @@
+ 	}
+ 	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
+ 		return fmt.Errorf("end what a loss names: %w", err)
++	}
++	rows, err := tx.Query(ctx, `select unnest(tokens) from access_losses where id = any($1)`, ids)
++	if err != nil {
++		return err
++	}
++	tokens, err := pgx.CollectRows(rows, pgx.RowTo[string])
++	if err != nil {
++		return err
++	}
++	for _, token := range tokens {
++		if _, err := tx.Exec(ctx, `with ended as (update oauth_access_tokens set active = false where request_id = $1)
++			update oauth_narrowed_access_tokens set active = false where request_id = $1`, token); err != nil {
++			return err
++		}
+ 	}
+ 	return tx.Commit(ctx)
+ }
+@@ -211,7 +225,7 @@
+ 			from ` + table + ` where expires_at > now() - interval '1 minute'),
+ 		named as materialized (select distinct on (live.signature) live.signature, live.request_id, loss.id from ` + lossOfEach + ` order by live.signature),
+ 		held as materialized (select t.signature from ` + table + ` t join named using (signature) order by t.signature for no key update of t),
+-		ended as (update ` + table + ` t set active = false from held where t.signature = held.signature and t.active)
++		ended as (select from held)
+ 		update access_losses l set tokens = l.tokens || names.tokens
+ 			from (select id, array_agg(request_id) as tokens from named group by id) names where l.id = names.id`
+ }
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-only-tokens-with-a-project.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-only-tokens-with-a-project.patch
new file mode 100644
index 00000000000..40ae42f824e
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-only-tokens-with-a-project.patch
@@ -0,0 +1,14 @@
+# nats-loss-only-tokens-with-a-project: a person who is limited keeps the tokens and the grants that name no project.
+# package: ./internal/cipher/api/
+# must fail: TestANoteEndsWhatItNamesOnce
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -189,7 +189,7 @@
+ 	cross join unnest(array[coalesce(live.person, ''), '']) as who (person)
+ 	cross join unnest(array_append(coalesce(string_to_array(live.projects, ' '), '{}'), '')) as what (project)
+ 	join unnest($1::uuid[], $2::text[], $3::text[]) as loss (id, person, project)
+-		on loss.person = who.person collate "C" and loss.project = what.project`
++		on loss.person = who.person collate "C" and loss.project = what.project and live.projects <> ''`
+ 
+ var endLost = []string{
+ 	deleteLostGrants("result_grants"), deleteLostGrants("approve_grants"),
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-repeat-ends-again.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-repeat-ends-again.patch
new file mode 100644
index 00000000000..3d030bf5fd8
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-repeat-ends-again.patch
@@ -0,0 +1,19 @@
+# nats-loss-repeat-ends-again: a loss that is told again ends the tokens that were made since it was told first.
+# package: ./internal/cipher/api/
+# must fail: TestANoteEndsWhatItNamesOnce
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -166,11 +166,10 @@
+ 	if err != nil {
+ 		return nil, fmt.Errorf("store the losses: %w", err)
+ 	}
+-	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
+-	if err != nil {
++	if _, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
+ 		return nil, fmt.Errorf("store the losses: %w", err)
+ 	}
+-	return slices.DeleteFunc(losses, func(loss wire.AccessLoss) bool { return !slices.Contains(stored, loss.ID) }), nil
++	return losses, nil
+ }
+ 
+ // lossPlans makes PostgreSQL find the tokens of a loss by their expiry. Its own choice rests on the
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-revoke-locks-in-any-order.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-revoke-locks-in-any-order.patch
new file mode 100644
index 00000000000..0b85d52f67a
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-revoke-locks-in-any-order.patch
@@ -0,0 +1,14 @@
+# nats-loss-revoke-locks-in-any-order: a revoke locks the tokens in the order in which it finds them, so it and a loss can wait for each other.
+# package: ./internal/cipher/api/
+# must fail: TestLossesAndSignInsNeverBlockEachOther
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -80,7 +80,7 @@
+ // end the same tokens never wait for each other.
+ func EndTokensSQL(where string) string {
+ 	return `with named as materialized (select signature from oauth_access_tokens
+-			where active and ` + where + ` order by signature for no key update)
++			where active and ` + where + ` for no key update)
+ 		update oauth_access_tokens t set active = false from named where t.signature = named.signature`
+ }
+ 
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-row-names-the-session.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-row-names-the-session.patch
new file mode 100644
index 00000000000..89804b9dbd9
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-row-names-the-session.patch
@@ -0,0 +1,14 @@
+# nats-loss-row-names-the-session: the names that are kept for the cut are those of the sessions and not of the tokens, so no connection is found by them.
+# package: ./internal/cipher/api/
+# must fail: TestANoteEndsWhatItNamesOnce
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -207,7 +207,7 @@
+ // (natscallout.loginEnd). The minute is for the hub's clock.
+ func endLostTokens(table string) string {
+ 	return `with live as materialized (
+-			select signature, request_id, lower((request #>> '{session,extra,person}') collate "C") as person, request #>> '{session,extra,projects}' as projects
++			select signature, request #>> '{session,extra,session}' as request_id, lower((request #>> '{session,extra,person}') collate "C") as person, request #>> '{session,extra,projects}' as projects
+ 			from ` + table + ` where expires_at > now() - interval '1 minute'),
+ 		named as materialized (select distinct on (live.signature) live.signature, live.request_id, loss.id from ` + lossOfEach + ` order by live.signature),
+ 		held as materialized (select t.signature from ` + table + ` t join named using (signature) order by t.signature for no key update of t),
diff --git a/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-unknown-name-refused.patch b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-unknown-name-refused.patch
new file mode 100644
index 00000000000..9627a4fd6af
--- /dev/null
+++ b/packages/envoy/internal/cipher/api/testdata/mutants/nats-loss-unknown-name-refused.patch
@@ -0,0 +1,21 @@
+# nats-loss-unknown-name-refused: a loss that names nobody is refused, and with it every other loss of its request.
+# package: ./internal/cipher/api/
+# must fail: TestAnOddNoteHoldsUpNoOther
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -89,10 +89,11 @@
+ // before ends nothing again. One that names nobody and nothing is left out: with an empty person it
+ // would read as everybody.
+ func (s *Store) EndLost(ctx context.Context, losses []wire.AccessLoss) error {
+-	losses = namedLosses(losses)
+-	if len(losses) == 0 {
+-		return nil
+-	}
++	named := namedLosses(losses)
++	if len(named) != len(losses) {
++		return fmt.Errorf("%d losses name nobody and nothing", len(losses)-len(named))
++	}
++	losses = named
+ 	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
+ 	if err != nil {
+ 		return fmt.Errorf("end what a loss names: %w", err)
diff --git a/packages/envoy/internal/cipher/closer/closer_test.go b/packages/envoy/internal/cipher/closer/closer_test.go
index 4b3abe4f216..079077c5584 100644
--- a/packages/envoy/internal/cipher/closer/closer_test.go
+++ b/packages/envoy/internal/cipher/closer/closer_test.go
@@ -221,6 +221,14 @@ func TestASessionBehindABrokenLinkIsCutWithinTenSeconds(t *testing.T) {
 
 func TestAThousandConnectionsOfOneRecordAreCutWithinTenSeconds(t *testing.T) {
 	t.Parallel()
+	t.Run("one record", func(t *testing.T) { cutAThousand(t, func(int) string { return endedPath }) })
+	t.Run("a record for each connection", func(t *testing.T) {
+		cutAThousand(t, func(connection int) string { return fmt.Sprintf("envoy-path:%032x", connection) })
+	})
+}
+
+func cutAThousand(t *testing.T, recordOf func(connection int) string) {
+	t.Helper()
 	h := startHub(t)
 	d := startDoor(t, h, eachTwice(h))
 	c, seen := startCloser(t, h, d, patient(t), h.names)
@@ -233,7 +241,7 @@ func TestAThousandConnectionsOfOneRecordAreCutWithinTenSeconds(t *testing.T) {
 		signIns.Go(func() {
 			for i := range next {
 				server := h.names[i%len(h.names)]
-				conn, err := nats.Connect(h.urls[server], nats.Token(h.token(login{name: fmt.Sprintf("session/%d", i), labels: []string{endedPath}})),
+				conn, err := nats.Connect(h.urls[server], nats.Token(h.token(login{name: fmt.Sprintf("session/%d", i), labels: []string{recordOf(i)}})),
 					nats.NoReconnect(), nats.Timeout(testwait.Margin()))
 				if err != nil {
 					t.Errorf("sign session %d in: %v", i, err)
@@ -259,10 +267,16 @@ func TestAThousandConnectionsOfOneRecordAreCutWithinTenSeconds(t *testing.T) {
 		t.FailNow()
 	}
 
+	var rows []Row
+	var states []State
+	for i := range total {
+		if label := recordOf(i); i == 0 || label != rows[0].Label {
+			rows, states = append(rows, Row{Number: int64(i), Label: label}), append(states, ConnectionStays)
+		}
+	}
 	began := time.Now()
-	report := lookOver(t, c, Row{Label: endedPath, Age: 0})
-	require.Equal(t, []State{ConnectionStays}, report.States)
-	testwait.Until(t, "every connection of the record to be cut", func() (int, bool) {
+	require.Equal(t, states, lookOver(t, c, rows...).States)
+	testwait.Until(t, "every connection of the records to be cut", func() (int, bool) {
 		left := 0
 		for _, each := range clients {
 			if !each.IsClosed() {
diff --git a/packages/envoy/internal/cipher/ends/ends.go b/packages/envoy/internal/cipher/ends/ends.go
index da4743fcb8f..1dfcc6cb742 100644
--- a/packages/envoy/internal/cipher/ends/ends.go
+++ b/packages/envoy/internal/cipher/ends/ends.go
@@ -1,10 +1,11 @@
 // Package ends holds the records that have ended and whose connections at the NATS hub have to go, in the
 // login's own database (internal/cipher/logindb), and the pods and accounts that the operator ended.
 //
-// The transaction that ends a record writes a row with Write. The row is open until each server of the hub
-// has answered that it holds none of the record's connections, however long that takes. Each end is a
-// row of its own, also of a record whose last row is still open, since a connection can begin between two
-// ends. A kind is spelled as natscallout spells it on a connection's label, and nothing here asks the hub.
+// The transaction that ends a record writes a row with Write or WriteAll. The row is open until each
+// server of the hub has answered that it holds none of the record's connections, however long that takes.
+// Each end is a row of its own, also of a record whose last row is still open, since a connection can
+// begin between two ends. A kind is spelled as natscallout spells it on a connection's label, and nothing
+// here asks the hub.
 package ends
 
 import (
@@ -42,6 +43,9 @@ type Row struct {
 	Age                 time.Duration
 }
 
+// End is one record that ends, as WriteAll takes it: what Write takes for each.
+type End struct{ Kind, Record, Cause string }
+
 // Ended is one end that the operator asked for: the time that it counts from, by the database's clock, and
 // the number of the row that has its connections cut.
 type Ended struct {
@@ -57,6 +61,25 @@ func (s Store) Write(ctx context.Context, tx pgx.Tx, kind, record, cause string)
 	return s.write(ctx, tx, kind, record, cause, nil)
 }
 
+// WriteAll writes the row of each of ends in tx with one statement, however many there are. It answers the
+// numbers of the rows, and no order says which one is whose.
+func (s Store) WriteAll(ctx context.Context, tx pgx.Tx, ends []End) ([]int64, error) {
+	kinds, records, causes := make([]string, len(ends)), make([]string, len(ends)), make([]string, len(ends))
+	for i, end := range ends {
+		kinds[i], records[i], causes[i] = end.Kind, end.Record, end.Cause
+	}
+	rows, err := tx.Query(ctx, `insert into `+s.table("nats_cuts")+` (kind, record, cause)
+		select kind, record, cause from unnest($1::text[], $2::text[], $3::text[]) as ended (kind, record, cause) returning number`, kinds, records, causes)
+	if err != nil {
+		return nil, fmt.Errorf("ends: write the rows of %d ends: %w", len(ends), err)
+	}
+	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int64])
+	if err != nil {
+		return nil, fmt.Errorf("ends: write the rows of %d ends: %w", len(ends), err)
+	}
+	return numbers, nil
+}
+
 // WritePath is Write for a link of session's path that is replaced. The row names the session for
 // PathIsCut alone: a look finds the connections by the link.
 func (s Store) WritePath(ctx context.Context, tx pgx.Tx, session, link string) (number int64, err error) {
diff --git a/packages/envoy/internal/cipher/ends/ends_test.go b/packages/envoy/internal/cipher/ends/ends_test.go
index 90e44c9d3b7..b562bfdaeb5 100644
--- a/packages/envoy/internal/cipher/ends/ends_test.go
+++ b/packages/envoy/internal/cipher/ends/ends_test.go
@@ -100,6 +100,32 @@ func TestARowStandsOnlyWithTheTransactionThatEndsItsRecord(t *testing.T) {
 	require.Equal(t, ends.Row{Number: number, Kind: "path", Record: link, Cause: "a test", Age: rows[0].Age}, rows[0])
 }
 
+func TestManyEndsGetARowEach(t *testing.T) {
+	t.Parallel()
+	s := fixture(t)
+	want := []ends.End{{Kind: "token", Record: "one", Cause: "first"}, {Kind: "token", Record: "one", Cause: "first"}, {Kind: "path", Record: link, Cause: "second"}}
+	for _, commit := range []bool{false, true} {
+		var written []int64
+		require.NoError(t, logindb.InTx(t.Context(), s.Pool, pgx.TxOptions{}, func(tx pgx.Tx) (bool, error) {
+			var err error
+			written, err = s.WriteAll(t.Context(), tx, want)
+			return commit, err
+		}))
+		require.Len(t, written, len(want))
+		rows := open(t, s)
+		if !commit {
+			require.Empty(t, rows, "rows of ends that were rolled back")
+			continue
+		}
+		require.ElementsMatch(t, written, numbers(rows))
+		var got []ends.End
+		for _, row := range rows {
+			got = append(got, ends.End{Kind: row.Kind, Record: row.Record, Cause: row.Cause})
+		}
+		require.ElementsMatch(t, want, got)
+	}
+}
+
 func TestTheAgeOfARowCountsFromTheFirstLookThatFoundIt(t *testing.T) {
 	t.Parallel()
 	s := fixture(t)
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-look-without-names-is-done.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-look-without-names-is-done.patch
new file mode 100644
index 00000000000..63e1221d764
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-look-without-names-is-done.patch
@@ -0,0 +1,15 @@
+# nats-loss-look-without-names-is-done: a look that did not get the names counts as done, so no alarm tells that connections stay.
+# package: ./cmd/cipherd/
+# must fail: TestALookGoesOnWithoutTheNames
+--- a/packages/envoy/cmd/cipherd/connection_cut.go
++++ b/packages/envoy/cmd/cipherd/connection_cut.go
+@@ -125,9 +125,6 @@
+ 		}
+ 	}
+ 	l.logLists(listsErr)
+-	if lostErr != nil {
+-		return nil
+-	}
+ 	return l.ends.Looked(ctx, hubPart)
+ }
+ 
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-gone-before-the-rows.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-gone-before-the-rows.patch
new file mode 100644
index 00000000000..e3175a92acf
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-gone-before-the-rows.patch
@@ -0,0 +1,24 @@
+# nats-loss-names-gone-before-the-rows: a look forgets the names of the ended tokens before it has written their rows, so a look that stops in between loses them.
+# package: ./cmd/cipherd/
+# must fail: TestALookWritesTheRowsOfAnEndedToken
+--- a/packages/envoy/cmd/cipherd/connection_cut.go
++++ b/packages/envoy/cmd/cipherd/connection_cut.go
+@@ -149,14 +149,13 @@
+ 			ended = append(ended, ends.End{Kind: "token", Record: token, Cause: "access_lost"})
+ 		}
+ 	}
+-	err = logindb.InTx(ctx, l.ends.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
++	if err := l.losses.EndsWritten(ctx, losses); err != nil {
++		return err
++	}
++	return logindb.InTx(ctx, l.ends.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
+ 		_, err := l.ends.WriteAll(ctx, tx, ended)
+ 		return err == nil, err
+ 	})
+-	if err != nil {
+-		return err
+-	}
+-	return l.losses.EndsWritten(ctx, losses)
+ }
+ 
+ func (l *cutLooks) logLost(err error) {
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-stop-the-look.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-stop-the-look.patch
new file mode 100644
index 00000000000..c3245789f99
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-stop-the-look.patch
@@ -0,0 +1,15 @@
+# nats-loss-names-stop-the-look: a look ends where the broker's own database does not give the names, so the rows that stand are asked about no more.
+# package: ./cmd/cipherd/
+# must fail: TestALookGoesOnWithoutTheNames
+--- a/packages/envoy/cmd/cipherd/connection_cut.go
++++ b/packages/envoy/cmd/cipherd/connection_cut.go
+@@ -109,6 +109,9 @@
+ 	}
+ 	lostErr := l.writeLost(ctx)
+ 	l.logLost(lostErr)
++	if lostErr != nil {
++		return lostErr
++	}
+ 	open, err := l.ends.Open(ctx)
+ 	if err != nil {
+ 		return err
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-take-the-whole-look.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-take-the-whole-look.patch
new file mode 100644
index 00000000000..1da431d737d
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-names-take-the-whole-look.patch
@@ -0,0 +1,14 @@
+# nats-loss-names-take-the-whole-look: the read of the names has no time of its own, so while the broker's own database hangs nothing is left for the rows that stand.
+# package: ./cmd/cipherd/
+# must fail: TestALookGoesOnWithoutTheNames
+--- a/packages/envoy/cmd/cipherd/connection_cut.go
++++ b/packages/envoy/cmd/cipherd/connection_cut.go
+@@ -36,7 +36,7 @@
+ 	rowOverdue = 8 * time.Second
+ 
+ 	// lostNamesLate leaves the most of a look for the hub while the broker's own database hangs.
+-	lostNamesLate = time.Second
++	lostNamesLate = lookLate
+ 
+ 	hubPart = "hub"
+ 
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-ends-the-machine-logins.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-ends-the-machine-logins.patch
new file mode 100644
index 00000000000..e2d910c0b46
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-ends-the-machine-logins.patch
@@ -0,0 +1,13 @@
+# nats-loss-restore-ends-the-machine-logins: the work on a restored database ends the refresh tokens, so the next refresh of each machine login counts as a reuse and ends the login.
+# package: ./cmd/cipherd/
+# must fail: TestARestoredBrokerDatabaseGivesNothingBack
+--- a/packages/envoy/cmd/cipherd/after_restore.go
++++ b/packages/envoy/cmd/cipherd/after_restore.go
+@@ -18,6 +18,7 @@
+ var restoredAccess = []struct{ taken, statement string }{
+ 	{"access tokens ended", `update oauth_access_tokens set active = false where active`},
+ 	{"read tokens ended", `update oauth_narrowed_access_tokens set active = false where active`},
++	{"refresh tokens ended", `update oauth_refresh_tokens set active = false where active`},
+ 	{"result grants deleted", `delete from result_grants`},
+ 	{"approve grants deleted", `delete from approve_grants`},
+ 	{`kept answers "full member" deleted`, `delete from person_member_kind where member_kind = 'full'`},
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-forgets-a-hold.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-forgets-a-hold.patch
new file mode 100644
index 00000000000..69028c95cbb
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-forgets-a-hold.patch
@@ -0,0 +1,14 @@
+# nats-loss-restore-forgets-a-hold: the work on a restored database also deletes that somebody is held.
+# package: ./cmd/cipherd/
+# must fail: TestARestoredBrokerDatabaseGivesNothingBack
+--- a/packages/envoy/cmd/cipherd/after_restore.go
++++ b/packages/envoy/cmd/cipherd/after_restore.go
+@@ -21,7 +21,7 @@
+ 	{"result grants deleted", `delete from result_grants`},
+ 	{"approve grants deleted", `delete from approve_grants`},
+ 	{`kept answers "full member" deleted`, `delete from person_member_kind where member_kind = 'full'`},
+-	{`kept answers "not held" deleted`, `delete from person_standing where not held`},
++	{`kept answers "not held" deleted`, `delete from person_standing`},
+ 	{"kept answers about projects deleted", `delete from project_standing`},
+ }
+ 
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-keeps-a-kept-full.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-keeps-a-kept-full.patch
new file mode 100644
index 00000000000..3450f7f690c
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-keeps-a-kept-full.patch
@@ -0,0 +1,13 @@
+# nats-loss-restore-keeps-a-kept-full: a restored database still says that somebody is a full member who was limited after the backup.
+# package: ./cmd/cipherd/
+# must fail: TestARestoredBrokerDatabaseGivesNothingBack
+--- a/packages/envoy/cmd/cipherd/after_restore.go
++++ b/packages/envoy/cmd/cipherd/after_restore.go
+@@ -20,7 +20,6 @@
+ 	{"read tokens ended", `update oauth_narrowed_access_tokens set active = false where active`},
+ 	{"result grants deleted", `delete from result_grants`},
+ 	{"approve grants deleted", `delete from approve_grants`},
+-	{`kept answers "full member" deleted`, `delete from person_member_kind where member_kind = 'full'`},
+ 	{`kept answers "not held" deleted`, `delete from person_standing where not held`},
+ 	{"kept answers about projects deleted", `delete from project_standing`},
+ }
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-keeps-the-tokens.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-keeps-the-tokens.patch
new file mode 100644
index 00000000000..8f998dfe931
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-restore-keeps-the-tokens.patch
@@ -0,0 +1,13 @@
+# nats-loss-restore-keeps-the-tokens: the tokens of a restored database stay good, also those that a loss from after the backup had ended.
+# package: ./cmd/cipherd/
+# must fail: TestARestoredBrokerDatabaseGivesNothingBack
+--- a/packages/envoy/cmd/cipherd/after_restore.go
++++ b/packages/envoy/cmd/cipherd/after_restore.go
+@@ -16,7 +16,6 @@
+ // stay too, since each token from them is made only after Dispatch was asked, and with them their
+ // refresh tokens: a refresh with one that has ended counts as a reuse and ends the credential.
+ var restoredAccess = []struct{ taken, statement string }{
+-	{"access tokens ended", `update oauth_access_tokens set active = false where active`},
+ 	{"read tokens ended", `update oauth_narrowed_access_tokens set active = false where active`},
+ 	{"result grants deleted", `delete from result_grants`},
+ 	{"approve grants deleted", `delete from approve_grants`},
diff --git a/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-row-names-the-loss.patch b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-row-names-the-loss.patch
new file mode 100644
index 00000000000..ecd01ad3780
--- /dev/null
+++ b/packages/envoy/internal/cipher/ends/testdata/mutants/nats-loss-row-names-the-loss.patch
@@ -0,0 +1,14 @@
+# nats-loss-row-names-the-loss: the row of a token that ended with a loss names the loss, so no connection is found by it.
+# package: ./cmd/cipherd/
+# must fail: TestALookWritesTheRowsOfAnEndedToken
+--- a/packages/envoy/cmd/cipherd/connection_cut.go
++++ b/packages/envoy/cmd/cipherd/connection_cut.go
+@@ -146,7 +146,7 @@
+ 	for i, loss := range lost {
+ 		losses[i] = loss.Loss
+ 		for _, token := range loss.Tokens {
+-			ended = append(ended, ends.End{Kind: "token", Record: token, Cause: "access_lost"})
++			ended = append(ended, ends.End{Kind: "token", Record: loss.Loss + token[:0], Cause: "access_lost"})
+ 		}
+ 	}
+ 	err = logindb.InTx(ctx, l.ends.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
diff --git a/packages/envoy/internal/cipher/hold/deadline_test.go b/packages/envoy/internal/cipher/hold/deadline_test.go
index a2dcfa6b132..3102284abf0 100644
--- a/packages/envoy/internal/cipher/hold/deadline_test.go
+++ b/packages/envoy/internal/cipher/hold/deadline_test.go
@@ -144,7 +144,7 @@ func TestHoldGateKeepsAHeldAnswerPastItsDeadline(t *testing.T) {
 	wire := newRig(answering(t, http.StatusOK, `{"person":"`+carol+`","member_kind":"full","held":true,"as_of":"2026-11-15T00:00:00Z","not_held_until":"2026-11-15T00:00:01Z"}`),
 		projectaccesstest.StaticAccount("token"), st)
 	held(wire.gate, carol, "from a held answer carrying a not_held_until already past")
-	if err := st.KeepPersonAnswer(ctx, dave, projectaccess.MemberFull, new(true), time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), new(time.Date(2026, 11, 15, 0, 0, 1, 0, time.UTC))); err != nil {
+	if err := st.KeepPersonAnswer(ctx, dave, projectaccess.MemberFull, new(true), time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC), new(time.Date(2026, 11, 15, 0, 0, 1, 0, time.UTC)), 0); err != nil {
 		t.Fatal(err)
 	}
 	stopped := newRig(answering(t, http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","error":"down"}`), projectaccesstest.StaticAccount("token"), st)
diff --git a/packages/envoy/internal/cipher/hold/hold_test.go b/packages/envoy/internal/cipher/hold/hold_test.go
index 0f7bd6df04a..628bc2a6b7d 100644
--- a/packages/envoy/internal/cipher/hold/hold_test.go
+++ b/packages/envoy/internal/cipher/hold/hold_test.go
@@ -272,7 +272,7 @@ func standingUntil(t *testing.T, st *store.Store, person string) (held bool, ans
 
 func keepHeld(t *testing.T, st *store.Store, person string, asOf time.Time) {
 	t.Helper()
-	if err := st.KeepPersonAnswer(context.Background(), person, projectaccess.MemberFull, new(true), asOf, nil); err != nil {
+	if err := st.KeepPersonAnswer(context.Background(), person, projectaccess.MemberFull, new(true), asOf, nil, 0); err != nil {
 		t.Fatalf("keep a held answer of %s: %v", person, err)
 	}
 }
diff --git a/packages/envoy/internal/cipher/natscallout/BUILD.bazel b/packages/envoy/internal/cipher/natscallout/BUILD.bazel
index 96f0dca27ba..183763e0ed5 100644
--- a/packages/envoy/internal/cipher/natscallout/BUILD.bazel
+++ b/packages/envoy/internal/cipher/natscallout/BUILD.bazel
@@ -292,6 +292,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -336,6 +337,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -380,6 +382,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -424,6 +427,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -468,6 +472,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -512,6 +517,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -556,6 +562,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -600,6 +607,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -644,6 +652,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -688,6 +697,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
@@ -732,6 +742,7 @@ go_test(
             "//packages/envoy/consumernames",
             "//packages/envoy/internal/bus/kvrecords",
             "//packages/envoy/internal/bus/signedrecord",
+            "//packages/envoy/internal/cipher/accesscount",
             "//packages/envoy/internal/cipher/dispatchread",
             "//packages/envoy/internal/cipher/exchange",
             "//packages/envoy/internal/cipher/hold",
diff --git a/packages/envoy/internal/cipher/natscallout/hand_out_test.go b/packages/envoy/internal/cipher/natscallout/hand_out_test.go
index 78ecce401d4..c9b04e5f79b 100644
--- a/packages/envoy/internal/cipher/natscallout/hand_out_test.go
+++ b/packages/envoy/internal/cipher/natscallout/hand_out_test.go
@@ -29,10 +29,10 @@ type gatedKeeper struct {
 	release chan struct{}
 }
 
-func (k *gatedKeeper) KeepPersonAnswer(ctx context.Context, person, kind string, held *bool, asOf time.Time, until *time.Time) error {
+func (k *gatedKeeper) KeepPersonAnswer(ctx context.Context, person, kind string, held *bool, asOf time.Time, until *time.Time, count int64) error {
 	close(k.began[person])
 	<-k.release
-	return k.Store.KeepPersonAnswer(context.WithoutCancel(ctx), person, kind, held, asOf, until)
+	return k.Store.KeepPersonAnswer(context.WithoutCancel(ctx), person, kind, held, asOf, until, count)
 }
 
 func TestASignInWaitsForTheStoreOnlyWhereDispatchTakesSomethingAway(t *testing.T) {
diff --git a/packages/envoy/internal/cipher/natscallout/hold_budget_test.go b/packages/envoy/internal/cipher/natscallout/hold_budget_test.go
index 8f33ce8e5fe..bfe81884461 100644
--- a/packages/envoy/internal/cipher/natscallout/hold_budget_test.go
+++ b/packages/envoy/internal/cipher/natscallout/hold_budget_test.go
@@ -56,6 +56,12 @@ func personAnswerStore(t *testing.T) *store.Store {
 			person text primary key check (person <> '' and person = btrim(person) and person !~ '[A-Z]'),
 			member_kind text,
 			as_of timestamptz not null
+		)
+		create table access_counts (
+			kind text not null,
+			name text not null,
+			count bigint not null,
+			primary key (kind, name)
 		)`)
 	require.NoError(t, err, "create the Dispatch person answer fixture tables")
 	return st
diff --git a/packages/envoy/internal/cipher/natscallout/session_path_test.go b/packages/envoy/internal/cipher/natscallout/session_path_test.go
index 26fd21a61c6..64285d3084e 100644
--- a/packages/envoy/internal/cipher/natscallout/session_path_test.go
+++ b/packages/envoy/internal/cipher/natscallout/session_path_test.go
@@ -17,6 +17,7 @@ import (
 	"github.com/stretchr/testify/require"
 
 	"github.com/sjawhar/envoy/clock/clocktest"
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/hold"
 	"github.com/sjawhar/envoy/internal/cipher/natshold"
 	"github.com/sjawhar/envoy/internal/cipher/oauth"
@@ -305,6 +306,10 @@ type notHeldKeeper struct {
 	asOf time.Time
 }
 
+func (notHeldKeeper) AccessCounts(context.Context, []accesscount.Name) (accesscount.Counts, error) {
+	return accesscount.Counts{}, nil
+}
+
 func (k notHeldKeeper) PersonStanding(context.Context, string) (store.Standing, bool, error) {
 	return store.Standing{AsOf: k.asOf}, true, nil
 }
diff --git a/packages/envoy/internal/cipher/oauth/BUILD.bazel b/packages/envoy/internal/cipher/oauth/BUILD.bazel
index 5adefea6df4..744237377ac 100644
--- a/packages/envoy/internal/cipher/oauth/BUILD.bazel
+++ b/packages/envoy/internal/cipher/oauth/BUILD.bazel
@@ -24,6 +24,7 @@ go_library(
     visibility = ["//packages/envoy:__subpackages__"],
     deps = [
         "//packages/envoy/clock",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/answer",
         "//packages/envoy/internal/cipher/dispatchread",
         "//packages/envoy/internal/cipher/exchange",
@@ -39,6 +40,7 @@ go_library(
         "//packages/envoy/internal/cipher/record",
         "//packages/envoy/internal/cipher/sessionlist",
         "//packages/envoy/internal/cipher/sessionpath",
+        "//packages/envoy/internal/cipher/wire",
         "//packages/envoy/internal/ciphertoken",
         "//packages/envoy/internal/fold",
         "//packages/envoy/internal/metrics",
@@ -96,6 +98,7 @@ go_test(
         "launcher_key_test.go",
         "legion_status_test.go",
         "locked_buffer_helpers_test.go",
+        "lost_access_test.go",
         "mail_projects_test.go",
         "minted_test.go",
         "narrowing_test.go",
@@ -142,7 +145,9 @@ go_test(
     services = ["postgres"],
     shards = 3,  # keep
     deps = [
+        "//packages/envoy/cipheraddr",
         "//packages/envoy/clock/clocktest",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/answer",
         "//packages/envoy/internal/cipher/api",
         "//packages/envoy/internal/cipher/ciphertest",
diff --git a/packages/envoy/internal/cipher/oauth/actor_binding.go b/packages/envoy/internal/cipher/oauth/actor_binding.go
index 8ce2d70bd1b..d98319dde24 100644
--- a/packages/envoy/internal/cipher/oauth/actor_binding.go
+++ b/packages/envoy/internal/cipher/oauth/actor_binding.go
@@ -11,6 +11,7 @@ import (
 
 	"authelia.com/provider/oauth2"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
 )
@@ -164,7 +165,7 @@ func (p *Provider) RenewActorBinding(w http.ResponseWriter, r *http.Request, tar
 		http.NotFound(w, r)
 		return
 	}
-	ctx := r.Context()
+	ctx := accesscount.Track(r.Context())
 	proofs := r.Header.Values("DPoP")
 	if len(proofs) != 1 {
 		p.writeError(ctx, w, nil, oauth2.ErrInvalidDPoPProof)
@@ -191,6 +192,7 @@ func (p *Provider) RenewActorBinding(w http.ResponseWriter, r *http.Request, tar
 	}
 	claims := oauthwire.Claims{Introspectors: p.exchange.introspectorsOf(pilot.Principal())}
 	stampActorClaims(&claims, b)
+	expectProjects(ctx, claims.Projects)
 	if err := p.heldRefusal(ctx, claims.Person); err != nil {
 		p.writeError(ctx, w, nil, err)
 		return
@@ -226,6 +228,9 @@ func (p *Provider) renewActorBinding(ctx context.Context, id, jkt string, claims
 		return fail(err)
 	}
 	defer p.store.Rollback(tx)
+	if err := p.holdAccess(tx, claims); err != nil {
+		return nil, nil, err
+	}
 	b, err := p.lockActorBinding(tx, id)
 	if err != nil {
 		return nil, nil, err
diff --git a/packages/envoy/internal/cipher/oauth/bounded_reads_test.go b/packages/envoy/internal/cipher/oauth/bounded_reads_test.go
index fab8f70b30e..6a11a263fb9 100644
--- a/packages/envoy/internal/cipher/oauth/bounded_reads_test.go
+++ b/packages/envoy/internal/cipher/oauth/bounded_reads_test.go
@@ -51,7 +51,7 @@ func newSilentDispatch(t *testing.T) *silentDispatch {
 		t.Fatalf("open the kept answers' store: %v", err)
 	}
 	t.Cleanup(st.Close)
-	if err := st.KeepPersonAnswer(context.Background(), person, projectaccess.MemberFull, new(false), time.Now().Add(-time.Minute), nil); err != nil {
+	if err := st.KeepPersonAnswer(context.Background(), person, projectaccess.MemberFull, new(false), time.Now().Add(-time.Minute), nil, 0); err != nil {
 		t.Fatalf("keep %s as a full member who is not held: %v", person, err)
 	}
 	access.Keep(st, nil, nil)
diff --git a/packages/envoy/internal/cipher/oauth/delegation.go b/packages/envoy/internal/cipher/oauth/delegation.go
index a2164861025..445cbd6969b 100644
--- a/packages/envoy/internal/cipher/oauth/delegation.go
+++ b/packages/envoy/internal/cipher/oauth/delegation.go
@@ -15,6 +15,7 @@ import (
 	"authelia.com/provider/oauth2/compose"
 	"authelia.com/provider/oauth2/handler/rfc8693"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/exchange"
 	"github.com/sjawhar/envoy/internal/cipher/identity"
 	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
@@ -259,7 +260,7 @@ func (p *Provider) delegationActor(ctx context.Context, token string) (oauth2.Ac
 }
 
 func (p *Provider) delegationGrant(w http.ResponseWriter, r *http.Request) {
-	ctx := r.Context()
+	ctx := accesscount.Track(r.Context())
 	actor, err := p.delegationActor(ctx, r.PostForm.Get("actor_token"))
 	if err != nil {
 		p.writeDelegationError(w, r, nil, nil, false, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
@@ -300,6 +301,7 @@ func (p *Provider) delegationGrant(w http.ResponseWriter, r *http.Request) {
 		p.writeDelegationError(w, r, request, actor, true, oauth2.ErrServerError.WithDebug("The registered-session handler made no delegation decision."))
 		return
 	}
+	expectProjects(ctx, session.Decided.Projects)
 	if err := p.heldRefusal(ctx, session.Decided.Person); err != nil {
 		if refused := oauth2.ErrorToRFC6749Error(err); refused.ErrorField == oauthwire.MembershipHeld {
 			err = delegationRefusal(oauthwire.DelegationSubjectHeld, refused.GetDescription())
@@ -334,6 +336,10 @@ func (p *Provider) delegationGrant(w http.ResponseWriter, r *http.Request) {
 		return
 	}
 	defer func() { _ = p.store.Rollback(txCtx) }()
+	if err := p.holdAccess(txCtx, session.Decided); err != nil {
+		p.writeDelegationError(w, r, request, actor, true, err)
+		return
+	}
 	if err := p.store.LockDelegationActor(txCtx, p.strategy.AccessTokenSignature(ctx, r.PostForm.Get("actor_token"))); err != nil {
 		if errors.Is(err, oauth2.ErrNotFound) {
 			err = delegationRefusal(oauthwire.DelegationActorNotADaemon, "The actor's own Legion daemon token is no longer live.")
diff --git a/packages/envoy/internal/cipher/oauth/exchange.go b/packages/envoy/internal/cipher/oauth/exchange.go
index c855ba14d4e..625dd1aca3d 100644
--- a/packages/envoy/internal/cipher/oauth/exchange.go
+++ b/packages/envoy/internal/cipher/oauth/exchange.go
@@ -21,6 +21,7 @@ import (
 	"authelia.com/provider/oauth2/token/jwt"
 
 	"github.com/sjawhar/envoy/clock"
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/answer"
 	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
 	"github.com/sjawhar/envoy/internal/cipher/exchange"
@@ -290,7 +291,7 @@ func (c ExchangeConfig) customJWTTypeFactory(config oauth2.Configurator, storage
 }
 
 func (p *Provider) exchangeGrant(w http.ResponseWriter, r *http.Request, trade func(context.Context, map[string]any) error) {
-	ctx := r.Context()
+	ctx := accesscount.Track(r.Context())
 	if slices.Contains(r.PostForm[FormSubjectTokenType], oauthwire.SubjectTokenTypeRegisteredSession) {
 		p.delegationGrant(w, r)
 		return
@@ -377,11 +378,17 @@ func (p *Provider) exchangeGrant(w http.ResponseWriter, r *http.Request, trade f
 		p.writeError(ctx, w, request, err)
 		return
 	}
+	expectProjects(ctx, decided.Projects)
 	held := p.heldRefusal(ctx, decided.Person)
 	if err := p.projectAccess(ctx, subjectTokenType, session.Principal, decided); err != nil {
 		p.writeError(ctx, w, request, err)
 		return
 	}
+	limited := p.limitedSignIn(ctx, subjectTokenType, decided)
+	if limited && (read || placeholderTrade) {
+		p.writeError(ctx, w, request, oauth2.ErrInvalidRequest.WithHintf("The sign-in names no project, and its person %s is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as '%s'.", decided.Person, oauthwire.FormProjects))
+		return
+	}
 	if err := p.actingMachine(ctx, session, decided); err != nil {
 		p.writeError(ctx, w, request, err)
 		return
@@ -447,6 +454,10 @@ func (p *Provider) exchangeGrant(w http.ResponseWriter, r *http.Request, trade f
 		return
 	}
 	defer func() { _ = p.store.Rollback(txCtx) }()
+	if err := p.holdAccess(txCtx, decided); err != nil {
+		p.writeError(ctx, w, request, err)
+		return
+	}
 	if binding.ID != "" {
 		if binding, err = p.lockActorBinding(txCtx, binding.ID); err != nil {
 			p.writeError(ctx, w, request, err)
@@ -525,6 +536,12 @@ func (p *Provider) exchangeGrant(w http.ResponseWriter, r *http.Request, trade f
 		p.writeError(ctx, w, request, err)
 		return
 	}
+	if limited {
+		if err := p.store.RevokeAccessToken(txCtx, request.GetID()); err != nil {
+			p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
+			return
+		}
+	}
 	if binding.ID != "" {
 		if err := p.trackActorResponse(txCtx, binding, resp); err != nil {
 			p.writeError(ctx, w, request, err)
@@ -566,6 +583,39 @@ func (p *Provider) exchangeGrant(w http.ResponseWriter, r *http.Request, trade f
 	p.oauth.WriteAccessResponse(ctx, w, request, resp)
 }
 
+// expectProjects has the decision of ctx read the counts of projects with the first one that it reads.
+func expectProjects(ctx context.Context, projects []string) {
+	for _, project := range projects {
+		accesscount.From(ctx).Expect(accesscount.Project(project))
+	}
+}
+
+// limitedSignIn says whether a person signs in for no project and Dispatch answers, or last answered,
+// that they are a limited member. Such a trade gets a token that has ended, since one without a project
+// is nothing for a limited member. It is not refused: a client that names no project here uses only the
+// launcher credential of the trade, and names the projects as it enrolls a session.
+func (p *Provider) limitedSignIn(ctx context.Context, subjectTokenType string, decided oauthwire.Claims) bool {
+	if !p.signIn(subjectTokenType) || len(decided.Projects) > 0 || p.exchange.Projects == nil {
+		return false
+	}
+	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
+	defer cancel()
+	err := projectaccess.ListAllowed(read, p.exchange.Projects, decided.Person, nil)
+	return errors.Is(err, projectaccess.ErrListRequired) || errors.Is(err, projectaccess.ErrKeptLimited)
+}
+
+// holdAccess is the first statement of a trade's transaction (oauthstore.Store.HoldAccess).
+func (p *Provider) holdAccess(tx context.Context, claims oauthwire.Claims) error {
+	err := p.store.HoldAccess(tx, claims.Person, claims.Projects)
+	if errors.Is(err, accesscount.ErrMoved) {
+		return oauth2.ErrTemporarilyUnavailable.WithHint("Access to a project was lost while this request was decided; try again.").WithWrap(err).WithDebugError(err)
+	}
+	if err != nil {
+		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
+	}
+	return nil
+}
+
 func (p *Provider) approveFlag(form url.Values) (bool, error) {
 	values, present := form[oauthwire.FormApprove]
 	if !present {
@@ -692,6 +742,7 @@ func (p *Provider) decide(ctx context.Context, request oauth2.Requester, subject
 		return "", oauth2.ErrInvalidRequest.WithHintf("The '%s' parameter was refused: %s.", oauthwire.FormProjects, err).WithWrap(err).WithDebugError(err)
 	}
 	session.RequestedProjects = projects
+	expectProjects(ctx, projects)
 	read := oauthstore.NarrowedRequest(request)
 	cut, err := readCut(form, read, request.GetRequestedAt())
 	if err != nil {
@@ -756,6 +807,7 @@ func (p *Provider) decide(ctx context.Context, request oauth2.Requester, subject
 			return "", oauth2.ErrInvalidRequest.WithHint("The dispatch-judge session and service are reserved for the broker's Kubernetes read account.")
 		}
 	}
+	expectProjects(ctx, claims.Projects)
 	if claims.PersonPod {
 		if refused := p.personPodKind(ctx, claims.Person); refused != nil {
 			return "", refused
diff --git a/packages/envoy/internal/cipher/oauth/exchange_test.go b/packages/envoy/internal/cipher/oauth/exchange_test.go
index fc4e64ff06f..b6c862821bc 100644
--- a/packages/envoy/internal/cipher/oauth/exchange_test.go
+++ b/packages/envoy/internal/cipher/oauth/exchange_test.go
@@ -1647,7 +1647,7 @@ func TestAK3OutageRefusesAMachineTradeWhoeverApprovedIt(t *testing.T) {
 }
 
 // If this test fails because it is brittle, delete it.
-func TestASignInTradeAsksNoMemberKind(t *testing.T) {
+func TestASignInTradeThatNamesAProjectAsksNoMemberKind(t *testing.T) {
 	t.Parallel()
 	access := newFakeAccess()
 	access.kinds[person] = projectaccess.MemberRestricted
@@ -1657,15 +1657,13 @@ func TestASignInTradeAsksNoMemberKind(t *testing.T) {
 		form := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), "ada-box-1")
 		return f.exchange(t, withProjects(form, raw), key)
 	}
-	status, body := trade("")
-	f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopePerson, nil)
-	status, body = trade("PRIV")
+	status, body := trade("PRIV")
 	f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopePerson, []string{"PRIV"})
 	status, body = trade("SECRET")
 	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: SECRET.")
 	for _, question := range access.questions() {
 		if strings.HasPrefix(question, "kind ") {
-			t.Fatalf("a sign-in trade asked Dispatch %q, want no member kind asked of a person the broker verified itself", question)
+			t.Fatalf("a sign-in trade that names a project asked Dispatch %q, want no member kind asked of a person the broker verified itself", question)
 		}
 	}
 }
diff --git a/packages/envoy/internal/cipher/oauth/held_test.go b/packages/envoy/internal/cipher/oauth/held_test.go
index 20b7810c81e..380afc78190 100644
--- a/packages/envoy/internal/cipher/oauth/held_test.go
+++ b/packages/envoy/internal/cipher/oauth/held_test.go
@@ -9,6 +9,7 @@ import (
 	"testing"
 	"time"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/hold"
 	"github.com/sjawhar/envoy/internal/cipher/oauth"
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
@@ -52,6 +53,17 @@ type holdDispatch struct {
 	ahead   atomic.Int64
 }
 
+// countingKeeper still reads the counts once its store is closed, as a broker does that can keep no
+// answer: without the counts, which are in the database of the tokens, it makes no trade at all.
+type countingKeeper struct {
+	*store.Store
+	counts *store.Store
+}
+
+func (k countingKeeper) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
+	return k.counts.AccessCounts(ctx, names)
+}
+
 func newHoldDispatch(t *testing.T, rows map[string]projectaccesstest.Row, people ...string) *holdDispatch {
 	t.Helper()
 	kinds := map[string]string{}
@@ -62,13 +74,17 @@ func newHoldDispatch(t *testing.T, rows map[string]projectaccesstest.Row, people
 	d.account = &brokerAccount{bearer: d.standIn.Token}
 	d.access = projectaccess.New(d.standIn.URL, d.account, nil)
 	d.access.UseClock(d.now)
-	st, err := store.Open(context.Background(), storetest.URL(t))
-	if err != nil {
-		t.Fatalf("open the gate's store: %v", err)
+	databaseURL := storetest.URL(t)
+	open := func() *store.Store {
+		st, err := store.Open(context.Background(), databaseURL)
+		if err != nil {
+			t.Fatalf("open the gate's store: %v", err)
+		}
+		t.Cleanup(st.Close)
+		return st
 	}
-	t.Cleanup(st.Close)
-	d.store = st
-	d.access.Keep(st, nil, nil)
+	d.store = open()
+	d.access.Keep(countingKeeper{Store: d.store, counts: open()}, nil, nil)
 	d.gate = hold.New(hold.Config{Access: d.access, Now: d.now})
 	return d
 }
diff --git a/packages/envoy/internal/cipher/oauth/introspect_session_use_test.go b/packages/envoy/internal/cipher/oauth/introspect_session_use_test.go
index 6e771ef6223..75d189aec64 100644
--- a/packages/envoy/internal/cipher/oauth/introspect_session_use_test.go
+++ b/packages/envoy/internal/cipher/oauth/introspect_session_use_test.go
@@ -15,6 +15,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
 	"github.com/sjawhar/envoy/internal/cipher/oauth"
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 )
 
 func recordedUse(t *testing.T, pool *pgxpool.Pool, want oauthwire.Introspection) *oauthwire.SessionUse {
@@ -82,7 +83,7 @@ func TestATokensUseNamesItsPrincipalAndNotItsSubject(t *testing.T) {
 		f := newExchangeFixture(t, func(*oauth.Config) {})
 		grant := mintedGrant("test-scope", time.Now().Add(15*time.Minute))
 		grant.Principal = exchange.PersonPrincipal(person)
-		minted, err := f.provider.MintGrantToken(t.Context(), grant, thumbprint(t, newKey(t)))
+		minted, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, grant), thumbprint(t, newKey(t)))
 		if err != nil {
 			t.Fatalf("MintGrantToken: %v", err)
 		}
diff --git a/packages/envoy/internal/cipher/oauth/lost_access_test.go b/packages/envoy/internal/cipher/oauth/lost_access_test.go
new file mode 100644
index 00000000000..a0e00fdf628
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/lost_access_test.go
@@ -0,0 +1,540 @@
+package oauth_test
+
+import (
+	"bytes"
+	"context"
+	"crypto/ecdsa"
+	"crypto/x509"
+	"encoding/json"
+	"encoding/pem"
+	"io"
+	"net/http"
+	"net/url"
+	"path/filepath"
+	"strings"
+	"sync"
+	"testing"
+	"time"
+
+	"github.com/google/uuid"
+
+	"github.com/sjawhar/envoy/cipheraddr"
+	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
+	"github.com/sjawhar/envoy/internal/cipher/enroll"
+	"github.com/sjawhar/envoy/internal/cipher/exchange"
+	"github.com/sjawhar/envoy/internal/cipher/hold"
+	"github.com/sjawhar/envoy/internal/cipher/identity/google"
+	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
+	"github.com/sjawhar/envoy/internal/cipher/oauth"
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
+	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
+	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
+	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
+	"github.com/sjawhar/envoy/internal/cipher/requests"
+	cipherstore "github.com/sjawhar/envoy/internal/cipher/store"
+	"github.com/sjawhar/envoy/internal/cipher/wire"
+	"github.com/sjawhar/envoy/internal/cipherclient"
+	"github.com/sjawhar/envoy/internal/testwait"
+)
+
+const (
+	lostWhileDecided = "Access to a project was lost while this request was decided"
+
+	lostSession = "example-lost-session"
+)
+
+// keepsIn has d keep its answers in f's own database, where a loss that f is told of finds them.
+func (d *holdDispatch) keepsIn(f *fixture) *holdDispatch {
+	d.access.Keep(&cipherstore.Store{Pool: f.pool}, nil, nil)
+	return d
+}
+
+// restarted is d as a broker sees it that has just started: it remembers no answer of its own.
+func (d *holdDispatch) restarted() *holdDispatch {
+	again := &holdDispatch{standIn: d.standIn, account: d.account, access: projectaccess.New(d.standIn.URL, d.account, nil), store: d.store}
+	again.access.UseClock(again.now)
+	again.gate = hold.New(hold.Config{Access: again.access, Now: again.now})
+	return again
+}
+
+func awaitKept(t *testing.T, d *holdDispatch) {
+	t.Helper()
+	if err := d.access.AwaitKept(testwait.Context(t)); err != nil {
+		t.Fatalf("wait until Dispatch's answers are kept: %v", err)
+	}
+}
+
+func lossOf(loss wire.AccessLoss) []wire.AccessLoss {
+	loss.ID, loss.RecordedAt = uuid.NewString(), time.Now()
+	return []wire.AccessLoss{loss}
+}
+
+func (f *fixture) loses(t *testing.T, loss wire.AccessLoss) {
+	t.Helper()
+	if err := f.provider.EndLost(t.Context(), lossOf(loss)); err != nil {
+		t.Fatalf("EndLost(%+v): %v", loss, err)
+	}
+}
+
+func (f *fixture) expectNoGoodToken(t *testing.T, session string) {
+	t.Helper()
+	var good int
+	if err := f.pool.QueryRow(t.Context(), `select count(*) from oauth_access_tokens where active and request #>> '{session,extra,session}' = $1`, session).Scan(&good); err != nil {
+		t.Fatalf("count the good tokens of %s: %v", session, err)
+	}
+	if good != 0 {
+		t.Errorf("%s has %d good tokens, want none", session, good)
+	}
+}
+
+func privateFor(people ...string) projectaccesstest.Row {
+	return projectaccesstest.Row{Visibility: "private", Listed: people}
+}
+
+func (f *signInFixture) projectSignInForm(t *testing.T, session string) url.Values {
+	t.Helper()
+	form := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), session)
+	return withProjects(form, project)
+}
+
+// lateTrade is a trade whose person loses the project while Dispatch's answer about it is on its way.
+type lateTrade struct {
+	store   *oauthstore.Store
+	person  string
+	trade   func() (int, map[string]any)
+	refused string
+}
+
+// If this test fails because it is brittle, delete it.
+func TestAnAnswerFromBeforeTheLossGivesNothingBack(t *testing.T) {
+	t.Parallel()
+	for name, prepare := range map[string]func(*testing.T, *holdDispatch) lateTrade{
+		"a machine login": func(t *testing.T, d *holdDispatch) lateTrade {
+			f, key := newExchangeFixture(t, d.configure), newKey(t)
+			d.keepsIn(f.fixture)
+			token := f.devBoxToken(t, key, person)
+			return lateTrade{f.store, person, func() (int, map[string]any) { return f.machineTrade(t, token, project, key) }, "invalid_request"}
+		},
+		"a pod's entry": func(t *testing.T, d *holdDispatch) lateTrade {
+			f := newExchangeFixture(t, d.configure)
+			d.keepsIn(f.fixture)
+			f.registers(t, account, "pod-uid-1", lostSession)
+			form := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
+			return lateTrade{f.store, person, func() (int, map[string]any) { return f.exchange(t, form, newKey(t)) }, "invalid_request"}
+		},
+		"a person's sign-in": func(t *testing.T, d *holdDispatch) lateTrade {
+			f := newSignInFixtureWith(t, d.configure)
+			d.keepsIn(f.fixture)
+			return lateTrade{f.store, person, func() (int, map[string]any) {
+				return f.exchange(t, f.projectSignInForm(t, lostSession), newKey(t))
+			}, "invalid_request"}
+		},
+		"a delegation": func(t *testing.T, d *holdDispatch) lateTrade {
+			rig := ciphertest.NewDelegationRig(t, ciphertest.WithDispatchAccess(d.standIn.URL, d.account, d.now))
+			if rig.Response.Status != http.StatusOK {
+				t.Fatalf("the delegation before the loss = %d %s, want 200", rig.Response.Status, rig.Response.Body)
+			}
+			return lateTrade{oauthstore.New(rig.Broker.Store.Pool), ciphertest.DelegationPerson, func() (int, map[string]any) {
+				answer := rig.Trade(t, rig.Subject.Session)
+				var body map[string]any
+				if err := json.Unmarshal(answer.Body, &body); err != nil {
+					t.Fatalf("decode the delegation's answer %s: %v", answer.Body, err)
+				}
+				if code, coded := body["code"]; coded {
+					body["error"] = code
+				}
+				return answer.Status, body
+			}, oauthwire.DelegationSubjectProjectUnseen}
+		},
+		"an actor's renewal": func(t *testing.T, d *holdDispatch) lateTrade {
+			f, key := pilotFixtureWith(t, d.configure, nil), newKey(t)
+			d.keepsIn(f.fixture)
+			binding := registerPilot(t, f, key, 1)
+			f.exchanged(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
+			return lateTrade{f.store, person, func() (int, map[string]any) {
+				status, _, body := f.post(t, "/actor-bindings/"+binding.ID+"/renew", nil, key)
+				return status, body
+			}, "invalid_request"}
+		},
+	} {
+		t.Run(name, func(t *testing.T) {
+			t.Parallel()
+			people := []string{person, ciphertest.DelegationPerson, ciphertest.DelegationDaemonPerson}
+			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(people...)}, people...)
+			late := prepare(t, d)
+			d.pastCache()
+
+			asked := false
+			d.standIn.WhileOnItsWay(project, func() {
+				asked = true
+				d.standIn.SetRow(project, privateFor())
+				if err := late.store.EndLost(context.WithoutCancel(t.Context()), lossOf(wire.AccessLoss{Person: late.person, Project: project})); err != nil {
+					t.Errorf("EndLost while Dispatch's answer is on its way: %v", err)
+				}
+			})
+			status, body := late.trade()
+			if !asked {
+				t.Fatalf("the trade answered %d %v and asked Dispatch nothing about %s", status, body, project)
+			}
+			expectTrade(t, "the trade that the loss overtook", status, body, http.StatusServiceUnavailable, "temporarily_unavailable", lostWhileDecided)
+			status, body = late.trade()
+			expectTrade(t, "the next trade", status, body, http.StatusBadRequest, late.refused, "")
+		})
+	}
+}
+
+// If this test fails because it is brittle, delete it.
+func TestAMemberLimitedBetweenTwoQuestionsIsDecidedAgain(t *testing.T) {
+	t.Parallel()
+	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
+	f, key := newExchangeFixture(t, d.configure), newKey(t)
+	d.keepsIn(f.fixture)
+	machine := f.devBoxToken(t, key, person)
+	d.standIn.WhileOnItsWay(project, func() {
+		d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
+		if err := f.provider.EndLost(context.WithoutCancel(t.Context()), lossOf(wire.AccessLoss{Person: person, Limited: true})); err != nil {
+			t.Errorf("EndLost between the question about the person and the one about the project: %v", err)
+		}
+	})
+	status, body := f.machineTrade(t, machine, project, key)
+	expectTrade(t, "the trade of a member who became limited after Dispatch called them full", status, body, http.StatusServiceUnavailable, "temporarily_unavailable", lostWhileDecided)
+	status, body = f.machineTrade(t, machine, project, key)
+	expectTrade(t, "the limited member's next trade", status, body, http.StatusOK, "", "")
+	if t.Failed() {
+		return
+	}
+	if lives := expiresIn(t, body); lives > exchange.RestrictedLifetime {
+		t.Errorf("the limited member's token lives %s, want at most %s", lives, exchange.RestrictedLifetime)
+	}
+}
+
+// If this test fails because it is brittle, delete it.
+func TestTheLastLostProjectLeavesNoTokenWithoutOne(t *testing.T) {
+	t.Parallel()
+	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
+	f, key := newExchangeFixture(t, d.configure), newKey(t)
+	d.keepsIn(f.fixture)
+	machine := f.devBoxToken(t, key, person)
+	f.registers(t, account, "pod-uid-1", lostSession)
+	pod := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
+	trades := []struct {
+		name, session string
+		trade         func() (int, map[string]any)
+	}{
+		{"a machine login", "ada-devbox", func() (int, map[string]any) { return f.machineTrade(t, machine, project, key) }},
+		{"a pod's entry", lostSession, func() (int, map[string]any) { return f.exchange(t, pod, newKey(t)) }},
+	}
+	for _, c := range trades {
+		status, body := c.trade()
+		expectTrade(t, c.name+" before the loss", status, body, http.StatusOK, "", "")
+	}
+	d.standIn.SetRow(project, privateFor())
+	f.loses(t, wire.AccessLoss{Person: person, Project: project})
+	for _, c := range trades {
+		status, body := c.trade()
+		expectTrade(t, c.name+" for the person's last project, once it is lost", status, body, http.StatusBadRequest, "invalid_request", "")
+		f.expectNoGoodToken(t, c.session)
+	}
+}
+
+// If this test fails because it is brittle, delete it.
+func TestALimitedMemberStaysOutAfterARestart(t *testing.T) {
+	t.Parallel()
+	d := newHoldDispatch(t, nil, person)
+	f := newSignInFixtureWith(t, d.configure, listing([]kubernetes.AccountEntry{{Account: account, Person: person}}, nil,
+		google.GoogleEntry{Account: signInMachine, Service: signInFleet}))
+	d.keepsIn(f.fixture)
+	key := newKey(t)
+	machine := f.devBoxToken(t, key, person)
+	f.registers(t, account, "pod-uid-1", lostSession)
+	pod := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
+	own := signInForm(f.personToken(t, person, deviceAudience, true, signInDomain), f.machineToken(t, signInMachine, machineAudience, true), "ada-box-1")
+	trades := []struct {
+		name, session string
+		form          url.Values
+		key           *ecdsa.PrivateKey
+		status        int
+		code          string
+	}{
+		{"a machine login", "ada-devbox", exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), key, http.StatusServiceUnavailable, "temporarily_unavailable"},
+		{"a pod's entry", lostSession, pod, newKey(t), http.StatusServiceUnavailable, "temporarily_unavailable"},
+		{"the person's own sign-in", "ada-box-1", own, newKey(t), http.StatusOK, ""},
+	}
+	for _, c := range trades {
+		status, body := f.exchange(t, c.form, c.key)
+		expectTrade(t, c.name+" of a full member", status, body, http.StatusOK, "", "")
+	}
+	awaitKept(t, d)
+
+	f.loses(t, wire.AccessLoss{Person: person, Limited: true})
+	d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
+	d.standIn.SetDown(true)
+	again := d.restarted().keepsIn(f.fixture)
+	broker := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
+		c.Exchange = f.config
+		c.Exchange.MachineCredentials, c.Exchange.PersonSignIns = recordCredential, f.record
+		again.configure(c)
+	})
+	for _, c := range trades {
+		status, _, body := broker.post(t, "/token", c.form, c.key)
+		expectTrade(t, c.name+" that names no project, of a limited member, while Dispatch is away", status, body, c.status, c.code, "")
+		f.expectNoGoodToken(t, c.session)
+	}
+}
+
+// If this test fails because it is brittle, delete it.
+func TestASignInWithAGoodTokenNeedsNoDispatch(t *testing.T) {
+	t.Parallel()
+	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
+	f := newSignInFixtureWith(t, d.configure)
+	d.keepsIn(f.fixture)
+	token := f.exchanged(t, f.projectSignInForm(t, lostSession), newKey(t))
+	d.standIn.SetDown(true)
+	d.pastCache()
+	asked := d.standIn.ProjectCalls()
+	if answer := f.introspected(t, token); !answer.Active || answer.Person != person {
+		t.Errorf("the token of %s while Dispatch is away introspects %+v, want it good", person, answer)
+	}
+	if asked := d.standIn.ProjectCalls() - asked; asked != 0 {
+		t.Errorf("the check of a token asked Dispatch about its projects %d times, want none", asked)
+	}
+}
+
+// If this test fails because it is brittle, delete it.
+func TestWithoutContactNoTokenNamesThePrivateProject(t *testing.T) {
+	t.Parallel()
+	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
+	f := newSignInFixtureWith(t, d.configure, listing([]kubernetes.AccountEntry{{Account: account, Project: project, Person: person}}, nil,
+		google.GoogleEntry{Account: signInMachine, Service: signInFleet}))
+	d.keepsIn(f.fixture)
+	key := newKey(t)
+	machine := f.devBoxToken(t, key, person)
+	f.registers(t, account, "pod-uid-1", lostSession)
+	pod := exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, lostSession)
+	trades := []struct {
+		name  string
+		trade func() (int, map[string]any)
+	}{
+		{"a machine login", func() (int, map[string]any) { return f.machineTrade(t, machine, project, key) }},
+		{"a pod's entry", func() (int, map[string]any) { return f.exchange(t, pod, newKey(t)) }},
+		{"a person's sign-in", func() (int, map[string]any) {
+			return f.exchange(t, f.projectSignInForm(t, "ada-box-1"), newKey(t))
+		}},
+	}
+	for _, c := range trades {
+		status, body := c.trade()
+		expectTrade(t, c.name+" while Dispatch answers", status, body, http.StatusOK, "", "")
+	}
+	awaitKept(t, d)
+	d.standIn.SetDown(true)
+	d.pastCache()
+	before := f.count(t, "oauth_access_tokens")
+	for _, c := range trades {
+		status, body := c.trade()
+		expectTrade(t, c.name+" for "+project+" while Dispatch is away", status, body, http.StatusServiceUnavailable, "temporarily_unavailable", "")
+		expectNothingMinted(t, f.exchangeFixture, c.name, before)
+	}
+}
+
+type googleMachine struct{ token string }
+
+func (m googleMachine) Token(context.Context) (string, string, error) {
+	return m.token, oauthwire.SubjectTokenTypeGoogle, nil
+}
+
+func (googleMachine) Describe() string { return signInMachine }
+
+// tokenTap keeps the access token of the last answer that passes, which the client does not show.
+type tokenTap struct {
+	mu    sync.Mutex
+	token string
+}
+
+func (tap *tokenTap) RoundTrip(r *http.Request) (*http.Response, error) {
+	resp, err := http.DefaultTransport.RoundTrip(r)
+	if err != nil {
+		return nil, err
+	}
+	defer resp.Body.Close()
+	raw, err := io.ReadAll(resp.Body)
+	if err != nil {
+		return nil, err
+	}
+	resp.Body = io.NopCloser(bytes.NewReader(raw))
+	var answer struct {
+		AccessToken string `json:"access_token"`
+	}
+	if json.Unmarshal(raw, &answer) == nil && answer.AccessToken != "" && strings.HasSuffix(r.URL.Path, cipherclient.TokenPath) {
+		tap.mu.Lock()
+		defer tap.mu.Unlock()
+		tap.token = answer.AccessToken
+	}
+	return resp, nil
+}
+
+func (tap *tokenTap) last() string {
+	tap.mu.Lock()
+	defer tap.mu.Unlock()
+	return tap.token
+}
+
+// signedInBox is what the helper of a machine holds on which person is signed in at broker.
+func (f *signInFixture) signedInBox(t *testing.T, broker *fixture) (*cipherclient.SignInAuthority, *tokenTap) {
+	t.Helper()
+	clientWord := "example-device-client-" + "word"
+	f.googleIssuer.EnableDeviceFlow(f.googleKey, deviceAudience, clientWord)
+	f.googleIssuer.SignInByDefault(map[string]any{"sub": "109" + person, "email": person, "email_verified": true, "hd": signInDomain})
+	flow := &cipherclient.DeviceFlow{Issuer: f.googleIssuer.URL(), ClientID: deviceAudience, ClientSecret: clientWord}
+	ctx := testwait.Context(t)
+	authorization, err := flow.Start(ctx)
+	if err != nil {
+		t.Fatalf("start %s's sign-in: %v", person, err)
+	}
+	if err := f.googleIssuer.ApproveDeviceCode(authorization.UserCode); err != nil {
+		t.Fatalf("%s types the code in: %v", person, err)
+	}
+	signedIn, err := flow.Wait(ctx, authorization)
+	if err != nil {
+		t.Fatalf("wait for %s's sign-in: %v", person, err)
+	}
+	key := newKey(t)
+	der, err := x509.MarshalPKCS8PrivateKey(key)
+	if err != nil {
+		t.Fatal(err)
+	}
+	signIns := cipherclient.SignInStore{Dir: filepath.Join(t.TempDir(), "signins")}
+	if err := signIns.Write(cipherclient.SignInRecord{
+		Person: person, Issuer: flow.Issuer, ClientID: flow.ClientID, RefreshToken: signedIn.RefreshToken,
+		BoxKey: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), Thumbprint: thumbprint(t, key), SignedInAt: time.Now().UTC(),
+	}); err != nil {
+		t.Fatalf("keep the sign-in: %v", err)
+	}
+	tap := &tokenTap{}
+	return &cipherclient.SignInAuthority{
+		Store: signIns, Machine: googleMachine{f.machineToken(t, signInMachine, machineAudience, true)}, Flow: flow,
+		BrokerURL: cipheraddr.New(broker.url), HTTP: &http.Client{Transport: tap},
+	}, tap
+}
+
+// If this test fails because it is brittle, delete it.
+func TestALimitedMembersOwnSignInGivesNoToken(t *testing.T) {
+	t.Parallel()
+	for _, c := range []struct {
+		name          string
+		limited, away bool
+		kept          bool
+	}{
+		{"a limited member, while Dispatch answers", true, false, false},
+		{"a member who became limited, while Dispatch is away", true, true, true},
+		{"a full member, while Dispatch is away", false, true, true},
+		{"a member of whom nothing is kept, while Dispatch is away", false, true, false},
+	} {
+		t.Run(c.name, func(t *testing.T) {
+			t.Parallel()
+			d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: privateFor(person)}, person)
+			f := newSignInFixture(t)
+			d.keepsIn(f.fixture)
+			enrollments, err := enroll.New(&enroll.Service{
+				Store: &cipherstore.Store{Pool: f.pool}, Lease: time.Hour,
+				Subjects: f.config.Registry, Policy: f.config.Registry.Policy(), Projects: d.access,
+			}, requests.PendingEnder{})
+			if err != nil {
+				t.Fatalf("enroll.New: %v", err)
+			}
+			broker := newFixtureOn(t, f.dsn, func(cfg *oauth.Config) {
+				cfg.Exchange = f.config
+				cfg.Exchange.MachineCredentials, cfg.Exchange.PersonSignIns = enrollments.MachineCredentials(), enrollments.PersonSignIns(true)
+				d.configure(cfg)
+			})
+			if c.kept {
+				if _, err := d.access.MemberKind(t.Context(), person); err != nil {
+					t.Fatalf("ask Dispatch about %s: %v", person, err)
+				}
+				awaitKept(t, d)
+			}
+			if c.limited {
+				d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
+			}
+			if c.limited && c.away {
+				f.loses(t, wire.AccessLoss{Person: person, Limited: true})
+			}
+			d.standIn.SetDown(c.away)
+			d.pastCache()
+
+			box, tap := f.signedInBox(t, broker)
+			authority, err := box.Current(testwait.Context(t))
+			if err != nil || authority == nil {
+				t.Fatalf("the sign-in's authority on this machine = %+v, %v; want the launcher credential of the trade", authority, err)
+			}
+			token := tap.last()
+			if token == "" {
+				t.Fatal("the trade of the sign-in answered no token")
+			}
+			if answer := broker.introspectedAs(t, token); answer.Active == c.limited {
+				t.Errorf("the token of the sign-in introspects active %t, want %t", answer.Active, !c.limited)
+			}
+
+			d.standIn.SetDown(false)
+			d.pastCache()
+			credential, err := enrollments.CredentialForKey(t.Context(), authority.CredentialID, thumbprint(t, authority.Key))
+			if err != nil {
+				t.Fatalf("the launcher credential of the sign-in: %v", err)
+			}
+			login := person
+			enrolled, err := enrollments.Create(t.Context(), credential, enroll.Enrollment{
+				Kind: "session", RuntimeID: "session-" + uuid.NewString(), Operator: &login, Thumbprint: thumbprint(t, newKey(t)), Projects: []string{project},
+			})
+			if err != nil {
+				t.Fatalf("enroll a session that names %s under the sign-in: %v", project, err)
+			}
+			if _, err := enrollments.Renew(t.Context(), enrolled.ID.String(), ""); err != nil {
+				t.Errorf("renew that session's enrollment: %v", err)
+			}
+		})
+	}
+}
+
+// If this test fails because it is brittle, delete it.
+func TestALimitedMembersSignInForNoProjectGetsNoReadTokenAndNoPlaceholder(t *testing.T) {
+	t.Parallel()
+	d := newHoldDispatch(t, nil, person)
+	f := newSignInFixtureWith(t, func(c *oauth.Config) {
+		d.configure(c)
+		c.Approve = approveSettings()
+	})
+	d.keepsIn(f.fixture)
+	box, holder := newKey(t), newKey(t)
+	f.exchanged(t, f.personTrade(t, lostSession), box)
+	trades := map[string]func() (int, map[string]any){
+		"a read token": func() (int, map[string]any) {
+			form := f.personTrade(t, lostSession)
+			form.Set("scope", oauthwire.ScopeRead)
+			return f.postWithHeaders(t, form, http.Header{
+				"DPoP": {dpopProof(t, box, f.url+"/token")}, oauthwire.HeaderDPoPHolder: {dpopProof(t, holder, f.url+"/token")},
+			})
+		},
+		"an approve placeholder": func() (int, map[string]any) { return f.exchange(t, f.placeholderForm(t, lostSession), box) },
+	}
+	for name, trade := range trades {
+		status, body := trade()
+		expectTrade(t, "a full member's trade for "+name, status, body, http.StatusOK, "", "")
+	}
+	d.standIn.SetMemberKind(person, projectaccess.MemberRestricted)
+	d.pastCache()
+	for name, trade := range trades {
+		status, body := trade()
+		refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The sign-in names no project, and its person "+person+" is a restricted member")
+		if body["proxy"] != nil {
+			t.Errorf("the refused trade for %s answered %v, want no proxy", name, body)
+		}
+	}
+}
+
+func (f *fixture) introspectedAs(t *testing.T, token string) oauthwire.Introspection {
+	t.Helper()
+	answer, err := f.provider.IntrospectAs(t.Context(), token, testReader)
+	if err != nil {
+		t.Fatalf("Introspect: %v", err)
+	}
+	return answer
+}
diff --git a/packages/envoy/internal/cipher/oauth/mail_projects_test.go b/packages/envoy/internal/cipher/oauth/mail_projects_test.go
index bbd46575f84..ca436a13824 100644
--- a/packages/envoy/internal/cipher/oauth/mail_projects_test.go
+++ b/packages/envoy/internal/cipher/oauth/mail_projects_test.go
@@ -23,6 +23,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
 	"github.com/sjawhar/envoy/internal/cipher/store"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 	"github.com/sjawhar/envoy/internal/ciphertoken"
 )
 
@@ -144,10 +145,10 @@ func TestAPartialProjectOutageNeverRefreshesTheOldestMailCheck(t *testing.T) {
 	f := newExchangeFixture(t, d.configure)
 	mint := func(session string, projects []string) string {
 		t.Helper()
-		token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
+		token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
 			ID: session, Session: session, Principal: person, Subject: person, ExpiresAt: time.Now().Add(time.Hour),
 			Claims: oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: projects},
-		}, "mail-key")
+		}), "mail-key")
 		if err != nil {
 			t.Fatal(err)
 		}
@@ -227,11 +228,11 @@ func TestHungDispatchReadsKeepEveryProjectsOriginalMailVerdict(t *testing.T) {
 		}
 	}
 	f := newExchangeFixture(t, d.configure)
-	token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
+	token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
 		ID: "hung-mail", Session: "hung-mail", Principal: person, Subject: person,
 		ExpiresAt: time.Now().Add(time.Hour),
 		Claims:    oauthwire.Claims{Session: "hung-mail", Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: projects},
-	}, "mail-key")
+	}), "mail-key")
 	if err != nil {
 		t.Fatal(err)
 	}
@@ -316,11 +317,11 @@ func TestSlowKeptReadsLeaveTimeForEveryHealthyLiveMailProject(t *testing.T) {
 			f := newExchangeFixture(t, d.configure)
 			mint := func(session string, scope []string) string {
 				t.Helper()
-				token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
+				token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
 					ID: session, Session: session, Principal: person, Subject: person,
 					ExpiresAt: time.Now().Add(time.Hour),
 					Claims:    oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: scope},
-				}, "mail-key")
+				}), "mail-key")
 				if err != nil {
 					t.Fatal(err)
 				}
@@ -404,11 +405,11 @@ func TestMailKeepsARememberedRefusalAfterSlowKeptReadsSpendTheirTime(t *testing.
 				tokens := make([]string, len(scopes))
 				for i, scope := range scopes {
 					session := fmt.Sprintf("spent-kept-%d", i)
-					token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
+					token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
 						ID: session, Session: session, Principal: person, Subject: person,
 						ExpiresAt: time.Now().Add(time.Hour),
 						Claims:    oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: scope},
-					}, "mail-key")
+					}), "mail-key")
 					if err != nil {
 						t.Fatal(err)
 					}
@@ -484,11 +485,11 @@ func TestMailBatchKeepsEachProjectsIndependentOriginalTime(t *testing.T) {
 	f := newExchangeFixture(t, d.configure)
 	var tokens []string
 	for _, project := range []string{"AAA", "BBB"} {
-		token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{
+		token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{
 			ID: "independent-" + project, Session: "independent-" + project, Principal: person, Subject: person,
 			ExpiresAt: time.Now().Add(time.Hour),
 			Claims:    oauthwire.Claims{Session: "independent-" + project, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{project}},
-		}, "mail-key")
+		}), "mail-key")
 		if err != nil {
 			t.Fatal(err)
 		}
diff --git a/packages/envoy/internal/cipher/oauth/minted.go b/packages/envoy/internal/cipher/oauth/minted.go
index 7ceae196b12..4d04d67bad5 100644
--- a/packages/envoy/internal/cipher/oauth/minted.go
+++ b/packages/envoy/internal/cipher/oauth/minted.go
@@ -12,8 +12,14 @@ import (
 
 	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
+	"github.com/sjawhar/envoy/internal/cipher/wire"
 )
 
+// EndLost ends the tokens and the stored grants that losses name (oauthstore.Store.EndLost).
+func (p *Provider) EndLost(ctx context.Context, losses []wire.AccessLoss) error {
+	return p.store.EndLost(ctx, losses)
+}
+
 func (p *Provider) MintGrantToken(ctx context.Context, grant oauthstore.MintedGrant, jkt string) (string, error) {
 	if jkt == "" {
 		return "", errors.New("oauth: a minted grant's token is minted only bound to the pod's DPoP key")
@@ -43,7 +49,18 @@ func (p *Provider) MintGrantToken(ctx context.Context, grant oauthstore.MintedGr
 	if err != nil {
 		return "", err
 	}
-	if err := p.store.CreateAccessTokenSession(ctx, signature, request); err != nil {
+	tx, err := p.store.BeginTX(ctx)
+	if err != nil {
+		return "", err
+	}
+	defer func() { _ = p.store.Rollback(tx) }()
+	if err := p.store.HoldGrant(tx, grant); err != nil {
+		return "", err
+	}
+	if err := p.store.CreateAccessTokenSession(tx, signature, request); err != nil {
+		return "", err
+	}
+	if err := p.store.Commit(tx); err != nil {
 		return "", err
 	}
 	sum := sha256.Sum256([]byte(token))
diff --git a/packages/envoy/internal/cipher/oauth/minted_test.go b/packages/envoy/internal/cipher/oauth/minted_test.go
index cb506986b62..8c21c94199c 100644
--- a/packages/envoy/internal/cipher/oauth/minted_test.go
+++ b/packages/envoy/internal/cipher/oauth/minted_test.go
@@ -4,6 +4,7 @@ import (
 	"context"
 	"crypto/sha256"
 	"encoding/hex"
+	"errors"
 	"net/http"
 	"strings"
 	"testing"
@@ -11,9 +12,13 @@ import (
 
 	"github.com/google/uuid"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/oauth"
 	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/testwait"
+	"github.com/sjawhar/envoy/lockwaittest"
 )
 
 func mintedGrant(scope string, expires time.Time) oauthstore.MintedGrant {
@@ -30,7 +35,7 @@ func mintedGrant(scope string, expires time.Time) oauthstore.MintedGrant {
 func TestAMintedGrantsTokenIsBoundToThePodAndEndsWithItsGrant(t *testing.T) {
 	t.Parallel()
 	f := newExchangeFixture(t, func(c *oauth.Config) { c.AccessLifetime = time.Hour })
-	grant := mintedGrant("test-scope", time.Now().Add(15*time.Minute))
+	grant := storetest.Grant(t, f.store, mintedGrant("test-scope", time.Now().Add(15*time.Minute)))
 	pod := newKey(t)
 	minted, err := f.provider.MintGrantToken(context.Background(), grant, thumbprint(t, pod))
 	if err != nil {
@@ -59,13 +64,56 @@ func TestAMintedGrantsTokenIsBoundToThePodAndEndsWithItsGrant(t *testing.T) {
 	}
 }
 
+func TestAMintHoldsTheGrantItReads(t *testing.T) {
+	t.Parallel()
+	ctx := testwait.Context(t)
+	f := newExchangeFixture(t, func(*oauth.Config) {})
+	stored := storetest.Grant(t, f.store, mintedGrant("test-scope", time.Now().Add(15*time.Minute)))
+	grant, err := f.store.ResultGrants().MintedByID(ctx, stored.ID)
+	if err != nil {
+		t.Fatal(err)
+	}
+	loss, err := f.pool.Begin(ctx)
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer func() { _ = loss.Rollback(context.WithoutCancel(ctx)) }()
+	if err := accesscount.Raise(ctx, loss, []accesscount.Name{accesscount.Person(person)}); err != nil {
+		t.Fatal(err)
+	}
+	if _, err := loss.Exec(ctx, `delete from result_grants where id = $1`, grant.ID); err != nil {
+		t.Fatal(err)
+	}
+	minted := make(chan error, 1)
+	go func() {
+		_, err := f.provider.MintGrantToken(ctx, grant, "example-key")
+		minted <- err
+	}()
+	testwait.UntilBeforeAnswer(t, "the mint to wait for the loss", "the mint", minted, func() (int, bool) {
+		var waiting int
+		if err := f.pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting); err != nil {
+			t.Fatal(err)
+		}
+		return waiting, waiting > 0
+	})
+	if err := loss.Commit(ctx); err != nil {
+		t.Fatal(err)
+	}
+	if err := testwait.Receive(t, "the mint's answer", minted); !errors.Is(err, oauthstore.ErrMintedGrantNotLive) {
+		t.Errorf("the mint of a grant that a loss deleted after the mint had read it = %v, want ErrMintedGrantNotLive", err)
+	}
+	if tokens := f.count(t, "oauth_access_tokens"); tokens != 0 {
+		t.Errorf("%d tokens are stored, want none", tokens)
+	}
+}
+
 // If this test fails because it is brittle, delete it.
 //
 //nolint:paralleltest // logtest.SetDefault
 func TestEachMintedTokensHashAndBindingAreLoggedAndNeverTheToken(t *testing.T) {
 	f := newExchangeFixture(t, func(c *oauth.Config) { c.AccessLifetime = time.Hour })
 	logged := capturedLog(t)
-	grant := mintedGrant(oauthwire.ScopeApprove, time.Now().Add(15*time.Minute))
+	grant := storetest.Grant(t, f.store, mintedGrant(oauthwire.ScopeApprove, time.Now().Add(15*time.Minute)))
 	pod := newKey(t)
 	for i := range 2 {
 		minted, err := f.provider.MintGrantToken(context.Background(), grant, thumbprint(t, pod))
diff --git a/packages/envoy/internal/cipher/oauth/provider_test.go b/packages/envoy/internal/cipher/oauth/provider_test.go
index ec5313753b2..6d5ed7c12c0 100644
--- a/packages/envoy/internal/cipher/oauth/provider_test.go
+++ b/packages/envoy/internal/cipher/oauth/provider_test.go
@@ -30,6 +30,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/requests"
 	cipherstore "github.com/sjawhar/envoy/internal/cipher/store"
 	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/cipherclient"
 	"github.com/sjawhar/envoy/internal/oidc"
 	"github.com/sjawhar/envoy/testpool"
 )
@@ -121,9 +122,11 @@ func newFixtureOn(t *testing.T, dsn string, adjust func(*oauth.Config)) *fixture
 			return f.refuse
 		})
 	})
-	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
-		provider.Token(w, r, hooks)
-	})
+	for _, path := range []string{"/token", cipherclient.TokenPath} {
+		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
+			provider.Token(w, r, hooks)
+		})
+	}
 	mux.HandleFunc("POST /actor-bindings/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
 		provider.RenewActorBinding(w, r, f.url+r.URL.Path, r.PathValue("id"))
 	})
diff --git a/packages/envoy/internal/cipher/oauth/refusal_corpus_test.go b/packages/envoy/internal/cipher/oauth/refusal_corpus_test.go
index a371b1b9716..c1584331ae7 100644
--- a/packages/envoy/internal/cipher/oauth/refusal_corpus_test.go
+++ b/packages/envoy/internal/cipher/oauth/refusal_corpus_test.go
@@ -44,6 +44,8 @@ var corpusRefusals = []corpusRefusal{
 	{oauth2.ErrInvalidRequest, "The subject token was refused: its entry names the project %s, which its person %s cannot see.", []any{corpusProject, corpusPerson}, "exchange.go"},
 	{oauth2.ErrInvalidRequest, "The subject token was refused: its entry names no project, and its person %s is a restricted member, who sees only the projects that name them.", []any{corpusPerson}, "exchange.go"},
 	{oauth2.ErrTemporarilyUnavailable, "Dispatch could not be asked whether the token's person sees the projects it names; try again.", nil, "exchange.go"},
+	{oauth2.ErrTemporarilyUnavailable, "Access to a project was lost while this request was decided; try again.", nil, "exchange.go"},
+	{oauth2.ErrInvalidRequest, "The sign-in names no project, and its person %s is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as '%s'.", []any{corpusPerson, oauthwire.FormProjects}, "exchange.go"},
 	{oauth2.ErrTemporarilyUnavailable, "Dispatch has not confirmed this session's new use; try again.", nil, "numbered_uses.go"},
 	{oauth2.ErrTemporarilyUnavailable, "The broker's record of session uses did not answer in time; try again.", nil, "numbered_uses.go"},
 	{oauth2.ErrInvalidRequest, "Claim 'iss' from token names no issuer this broker's exchange takes.", nil, "exchange.go"},
diff --git a/packages/envoy/internal/cipher/oauth/rotation_test.go b/packages/envoy/internal/cipher/oauth/rotation_test.go
index 14debd0376f..e8592694b6c 100644
--- a/packages/envoy/internal/cipher/oauth/rotation_test.go
+++ b/packages/envoy/internal/cipher/oauth/rotation_test.go
@@ -170,7 +170,7 @@ func TestEveryIssuerCredentialStoreHonorsTheGenerationFence(t *testing.T) {
 	status, body = stale["exchange"].exchange(t, exchangeForm(stale["exchange"].podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), podKey)
 	refused(t, "token exchange", status, body)
 	var staleMint *oauthstore.IssuerGenerationError
-	if _, err := stale["mint"].provider.MintGrantToken(ctx, mintedGrant("test-scope", time.Now().Add(15*time.Minute)), thumbprint(t, podKey)); !errors.As(err, &staleMint) || !staleMint.Stale {
+	if _, err := stale["mint"].provider.MintGrantToken(ctx, storetest.Grant(t, f.store, mintedGrant("test-scope", time.Now().Add(15*time.Minute))), thumbprint(t, podKey)); !errors.As(err, &staleMint) || !staleMint.Stale {
 		t.Errorf("the mint of a minted grant's token on a broker whose ring an activation replaced = %v, want a stale *oauthstore.IssuerGenerationError", err)
 	}
 
@@ -211,7 +211,7 @@ func TestEveryIssuerCredentialStoreHonorsTheGenerationFence(t *testing.T) {
 		t.Fatalf("a device authorization on a broker that read the new ring = %d %v, want 200", status, body)
 	}
 	exchanged := fresh.exchanged(t, exchangeForm(fresh.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "implementer-g1"), podKey)
-	minted, err := fresh.provider.MintGrantToken(ctx, mintedGrant("test-scope", time.Now().Add(15*time.Minute)), thumbprint(t, podKey))
+	minted, err := fresh.provider.MintGrantToken(ctx, storetest.Grant(t, f.store, mintedGrant("test-scope", time.Now().Add(15*time.Minute))), thumbprint(t, podKey))
 	if err != nil {
 		t.Fatalf("MintGrantToken on a broker that read the new ring: %v", err)
 	}
diff --git a/packages/envoy/internal/cipher/oauth/session_list_test.go b/packages/envoy/internal/cipher/oauth/session_list_test.go
index 246e1130373..6e37538c2bb 100644
--- a/packages/envoy/internal/cipher/oauth/session_list_test.go
+++ b/packages/envoy/internal/cipher/oauth/session_list_test.go
@@ -17,6 +17,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
 	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
 	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 )
 
 var errListUnread = errors.New("the table of the lists cannot be read")
@@ -151,7 +152,7 @@ func TestAnIntrospectionThatAsksIsAnsweredByTheListAsItIsNow(t *testing.T) {
 			Claims: oauthwire.Claims{Session: "Ada-Box-1", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project},
 				Path: "native", PathProblem: "another_list", Programs: []string{"legacy", "native"}}}
 		change(&grant)
-		token, err := f.provider.MintGrantToken(t.Context(), grant, "example-key-"+grant.ID)
+		token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, grant), "example-key-"+grant.ID)
 		if err != nil {
 			t.Fatalf("mint the token: %v", err)
 		}
diff --git a/packages/envoy/internal/cipher/oauth/session_path_test.go b/packages/envoy/internal/cipher/oauth/session_path_test.go
index 9fd74880041..c55604ec0fc 100644
--- a/packages/envoy/internal/cipher/oauth/session_path_test.go
+++ b/packages/envoy/internal/cipher/oauth/session_path_test.go
@@ -27,6 +27,7 @@ import (
 	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
 	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
 	"github.com/sjawhar/envoy/internal/testwait"
 )
 
@@ -703,7 +704,7 @@ func TestAnIntrospectionThatAsksIsAnsweredTheStoredPathAndTheHubsJudgement(t *te
 		grant := oauthstore.MintedGrant{ID: uuid.NewString(), Session: "Ada-Box-1", Subject: person, Principal: person, ExpiresAt: time.Now().Add(time.Hour),
 			Claims: oauthwire.Claims{Session: "Ada-Box-1", Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}}
 		change(&grant)
-		token, err := f.provider.MintGrantToken(t.Context(), grant, "example-key-"+grant.ID)
+		token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, grant), "example-key-"+grant.ID)
 		if err != nil {
 			t.Fatalf("mint the token: %v", err)
 		}
@@ -918,7 +919,7 @@ func TestAListenersWordJudgesATokenAsTheHubDoesButForItsBinding(t *testing.T) {
 						if row.token != nil {
 							row.token(&grant)
 						}
-						token, err := f.provider.MintGrantToken(t.Context(), grant, "example-key-"+grant.ID)
+						token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, grant), "example-key-"+grant.ID)
 						if err != nil {
 							t.Fatalf("mint the token: %v", err)
 						}
@@ -967,8 +968,8 @@ func TestAListenersWordCountsTheWaitForTheSigningKeys(t *testing.T) {
 			f := newExchangeFixture(t, paths.configure)
 			paths.store = sessionpath.Store{Pool: f.pool, Schema: f.idOf(t, `select current_schema()`)}
 			expires := time.Now().Add(time.Hour)
-			token, err := f.provider.MintGrantToken(t.Context(), oauthstore.MintedGrant{ID: uuid.NewString(), Session: session, Subject: person, Principal: person, ExpiresAt: expires,
-				Claims: oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}}, "example-key")
+			token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, oauthstore.MintedGrant{ID: uuid.NewString(), Session: session, Subject: person, Principal: person, ExpiresAt: expires,
+				Claims: oauthwire.Claims{Session: session, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}}}), "example-key")
 			if err != nil {
 				t.Fatalf("mint the token: %v", err)
 			}
@@ -1086,7 +1087,7 @@ func TestAListenersWordReachesTheStoreForASessionsTokenAlone(t *testing.T) {
 				grant.Scopes = []string{oauthwire.ScopeRead}
 				grant.Claims.Person, grant.Claims.Service, grant.Claims.ProjectScope, grant.Claims.Projects = "", readService, oauthwire.ProjectScopeNone, []string{}
 			}
-			token, err := f.provider.MintGrantToken(t.Context(), grant, "example-key-"+grant.ID)
+			token, err := f.provider.MintGrantToken(t.Context(), storetest.Grant(t, f.store, grant), "example-key-"+grant.ID)
 			if err != nil {
 				t.Fatalf("mint the token: %v", err)
 			}
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-answer-without-counts.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-answer-without-counts.patch
new file mode 100644
index 00000000000..45ff4230eb8
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-answer-without-counts.patch
@@ -0,0 +1,12 @@
+# nats-loss-answer-without-counts: a trade rests on an answer of Dispatch from before a loss, since it does not compare the answer's counts.
+# package: ./internal/cipher/oauth/
+# must fail: TestAnAnswerFromBeforeTheLossGivesNothingBack
+--- a/packages/envoy/internal/cipher/projectaccess/counts.go
++++ b/packages/envoy/internal/cipher/projectaccess/counts.go
+@@ -59,5 +59,5 @@
+ // takes says whether the decision can rest on an answer that is stamped with counts. One that refuses
+ // gives nothing back that a loss took, so it stands whatever its counts are.
+ func (b basis) takes(counts accesscount.Counts, refuses bool) bool {
+-	return b.decision == nil || refuses || maps.Equal(counts, b.counts)
++	return b.decision == nil || refuses || maps.Equal(counts, counts)
+ }
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-grant-read-once.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-grant-read-once.patch
new file mode 100644
index 00000000000..7cf5298a158
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-grant-read-once.patch
@@ -0,0 +1,14 @@
+# nats-loss-grant-read-once: the mint does not read its grant again once it holds the counts, so a grant that a loss has deleted still gives a token.
+# package: ./internal/cipher/oauth/
+# must fail: TestAMintHoldsTheGrantItReads
+--- a/packages/envoy/internal/cipher/oauth/minted.go
++++ b/packages/envoy/internal/cipher/oauth/minted.go
+@@ -54,7 +54,7 @@
+ 		return "", err
+ 	}
+ 	defer func() { _ = p.store.Rollback(tx) }()
+-	if err := p.store.HoldGrant(tx, grant); err != nil {
++	if err := p.store.HoldAccess(tx, grant.Claims.Person, grant.Claims.Projects); err != nil {
+ 		return "", err
+ 	}
+ 	if err := p.store.CreateAccessTokenSession(tx, signature, request); err != nil {
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-kept-kind-left.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-kept-kind-left.patch
new file mode 100644
index 00000000000..94908d30f27
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-kept-kind-left.patch
@@ -0,0 +1,17 @@
+# nats-loss-kept-kind-left: a loss that limits a member leaves the kept kind, so a broker that starts while Dispatch is away takes the member for a full one.
+# package: ./internal/cipher/oauth/
+# must fail: TestALimitedMemberStaysOutAfterARestart
+# package: ./internal/cipher/api/
+# must fail: TestANoteEndsWhatItNamesOnce
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -123,9 +123,6 @@
+ 	// every trade that the locks waited for.
+ 	var batch pgx.Batch
+ 	batch.Queue(lossPlans)
+-	if len(limited) > 0 {
+-		batch.Queue(limitMembers, limited, limitedAt)
+-	}
+ 	for _, statement := range endLost {
+ 		batch.Queue(statement, ids, persons, projects)
+ 	}
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-lost-list-becomes-empty.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-lost-list-becomes-empty.patch
new file mode 100644
index 00000000000..ccf3e66ffae
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-lost-list-becomes-empty.patch
@@ -0,0 +1,18 @@
+# nats-loss-lost-list-becomes-empty: a trade whose person lost its projects goes on without a project in place of a refusal.
+# package: ./internal/cipher/oauth/
+# must fail: TestTheLastLostProjectLeavesNoTokenWithoutOne
+--- a/packages/envoy/internal/cipher/oauth/exchange.go
++++ b/packages/envoy/internal/cipher/oauth/exchange.go
+@@ -380,7 +380,11 @@
+ 	}
+ 	expectProjects(ctx, decided.Projects)
+ 	held := p.heldRefusal(ctx, decided.Person)
+-	if err := p.projectAccess(ctx, subjectTokenType, session.Principal, decided); err != nil {
++	err = p.projectAccess(ctx, subjectTokenType, session.Principal, decided)
++	if errors.Is(err, projectaccess.ErrNotVisible) {
++		decided.Projects, err = []string{}, nil
++	}
++	if err != nil {
+ 		p.writeError(ctx, w, request, err)
+ 		return
+ 	}
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-only-the-project-compared.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-only-the-project-compared.patch
new file mode 100644
index 00000000000..893d7dca338
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-only-the-project-compared.patch
@@ -0,0 +1,13 @@
+# nats-loss-only-the-project-compared: a trade compares its projects' counts and not its person's.
+# package: ./internal/cipher/oauth/
+# must fail: TestAMemberLimitedBetweenTwoQuestionsIsDecidedAgain
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -38,6 +38,7 @@
+ 	if err != nil {
+ 		return err
+ 	}
++	delete(counts, accesscount.Person(person))
+ 	if accesscount.From(ctx).Moved(counts) {
+ 		return accesscount.ErrMoved
+ 	}
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-read-trade-given.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-read-trade-given.patch
new file mode 100644
index 00000000000..fe924d1bd07
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-read-trade-given.patch
@@ -0,0 +1,14 @@
+# nats-loss-own-read-trade-given: a limited member's own sign-in for no project gets a read token that has ended, or a placeholder that still gives tokens, in place of a refusal.
+# package: ./internal/cipher/oauth/
+# must fail: TestALimitedMembersSignInForNoProjectGetsNoReadTokenAndNoPlaceholder
+--- a/packages/envoy/internal/cipher/oauth/exchange.go
++++ b/packages/envoy/internal/cipher/oauth/exchange.go
+@@ -385,7 +385,7 @@
+ 		return
+ 	}
+ 	limited := p.limitedSignIn(ctx, subjectTokenType, decided)
+-	if limited && (read || placeholderTrade) {
++	if limited && read && placeholderTrade {
+ 		p.writeError(ctx, w, request, oauth2.ErrInvalidRequest.WithHintf("The sign-in names no project, and its person %s is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as '%s'.", decided.Person, oauthwire.FormProjects))
+ 		return
+ 	}
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-sign-in-refused.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-sign-in-refused.patch
new file mode 100644
index 00000000000..543cc064c04
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-sign-in-refused.patch
@@ -0,0 +1,14 @@
+# nats-loss-own-sign-in-refused: a limited member's own sign-in for no project is refused, so a client that names its projects later gets no launcher credential.
+# package: ./internal/cipher/oauth/
+# must fail: TestALimitedMembersOwnSignInGivesNoToken
+--- a/packages/envoy/internal/cipher/oauth/exchange.go
++++ b/packages/envoy/internal/cipher/oauth/exchange.go
+@@ -385,7 +385,7 @@
+ 		return
+ 	}
+ 	limited := p.limitedSignIn(ctx, subjectTokenType, decided)
+-	if limited && (read || placeholderTrade) {
++	if limited {
+ 		p.writeError(ctx, w, request, oauth2.ErrInvalidRequest.WithHintf("The sign-in names no project, and its person %s is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as '%s'.", decided.Person, oauthwire.FormProjects))
+ 		return
+ 	}
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-sign-in-unasked.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-sign-in-unasked.patch
new file mode 100644
index 00000000000..d3c8c3e700a
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-own-sign-in-unasked.patch
@@ -0,0 +1,14 @@
+# nats-loss-own-sign-in-unasked: a person's own sign-in for no project gives a good token to a limited member.
+# package: ./internal/cipher/oauth/
+# must fail: TestALimitedMembersOwnSignInGivesNoToken
+--- a/packages/envoy/internal/cipher/oauth/exchange.go
++++ b/packages/envoy/internal/cipher/oauth/exchange.go
+@@ -384,7 +384,7 @@
+ 		p.writeError(ctx, w, request, err)
+ 		return
+ 	}
+-	limited := p.limitedSignIn(ctx, subjectTokenType, decided)
++	limited := false
+ 	if limited && (read || placeholderTrade) {
+ 		p.writeError(ctx, w, request, oauth2.ErrInvalidRequest.WithHintf("The sign-in names no project, and its person %s is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as '%s'.", decided.Person, oauthwire.FormProjects))
+ 		return
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-sign-in-needs-dispatch.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-sign-in-needs-dispatch.patch
new file mode 100644
index 00000000000..70262b07d4b
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-sign-in-needs-dispatch.patch
@@ -0,0 +1,25 @@
+# nats-loss-sign-in-needs-dispatch: the check of a token asks Dispatch about the token's projects, so no good token opens anything while Dispatch is away.
+# package: ./internal/cipher/oauth/
+# must fail: TestASignInWithAGoodTokenNeedsNoDispatch
+--- a/packages/envoy/internal/cipher/oauth/introspect.go
++++ b/packages/envoy/internal/cipher/oauth/introspect.go
+@@ -16,6 +16,7 @@
+ 	"github.com/sjawhar/envoy/internal/cipher/identity"
+ 	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
+ 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
++	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
+ )
+ 
+ func (p *Provider) IntrospectAs(ctx context.Context, token string, reader identity.Account) (oauthwire.Introspection, error) {
+@@ -120,6 +121,11 @@
+ 	read(unread)
+ 	if err != nil || !answer.Active {
+ 		return answer, time.Time{}, err
++	}
++	if p.exchange.Projects != nil && len(answer.Projects) > 0 {
++		if err := projectaccess.Visible(ctx, p.exchange.Projects, answer.Person, answer.Projects); err != nil {
++			return oauthwire.Introspection{}, time.Time{}, err
++		}
+ 	}
+ 	answer, err = p.withHold(ctx, answer, person)
+ 	return answer, request.GetRequestedAt(), err
diff --git a/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-token-without-an-answer.patch b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-token-without-an-answer.patch
new file mode 100644
index 00000000000..5855b6d1bcc
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauth/testdata/mutants/nats-loss-token-without-an-answer.patch
@@ -0,0 +1,15 @@
+# nats-loss-token-without-an-answer: a trade for a project gives a token where Dispatch cannot be asked whether its person sees the project.
+# package: ./internal/cipher/oauth/
+# must fail: TestWithoutContactNoTokenNamesThePrivateProject
+--- a/packages/envoy/internal/cipher/oauth/exchange.go
++++ b/packages/envoy/internal/cipher/oauth/exchange.go
+@@ -975,6 +975,9 @@
+ }
+ 
+ func dispatchUnreachable(err error) error {
++	if projectaccess.Unanswered(err) {
++		return nil
++	}
+ 	return oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked whether the token's person sees the projects it names; try again.").WithWrap(err).WithDebugError(err)
+ }
+ 
diff --git a/packages/envoy/internal/cipher/oauth/testdata/refusal-descriptions.json b/packages/envoy/internal/cipher/oauth/testdata/refusal-descriptions.json
index 8f855c5bdf7..5c73cd31d3b 100644
--- a/packages/envoy/internal/cipher/oauth/testdata/refusal-descriptions.json
+++ b/packages/envoy/internal/cipher/oauth/testdata/refusal-descriptions.json
@@ -12,6 +12,8 @@
   "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: its entry names the project DSP, which its person ada@example.com cannot see.",
   "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: its entry names no project, and its person ada@example.com is a restricted member, who sees only the projects that name them.",
   "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server. Dispatch could not be asked whether the token's person sees the projects it names; try again.",
+  "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server. Access to a project was lost while this request was decided; try again.",
+  "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The sign-in names no project, and its person ada@example.com is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as 'projects'.",
   "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server. Dispatch has not confirmed this session's new use; try again.",
   "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server. The broker's record of session uses did not answer in time; try again.",
   "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. Claim 'iss' from token names no issuer this broker's exchange takes.",
diff --git a/packages/envoy/internal/cipher/oauthstore/BUILD.bazel b/packages/envoy/internal/cipher/oauthstore/BUILD.bazel
index ba9e6996cc1..f26222ae8ec 100644
--- a/packages/envoy/internal/cipher/oauthstore/BUILD.bazel
+++ b/packages/envoy/internal/cipher/oauthstore/BUILD.bazel
@@ -11,6 +11,7 @@ go_library(
         "exchange.go",
         "historical_accounts.go",
         "issuer_keys.go",
+        "losses.go",
         "minted.go",
         "numbered_uses.go",
         "old_sessions.go",
@@ -26,8 +27,10 @@ go_library(
     importpath = "github.com/sjawhar/envoy/internal/cipher/oauthstore",
     visibility = ["//packages/envoy:__subpackages__"],
     deps = [
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/exchange",
         "//packages/envoy/internal/cipher/oauthwire",
+        "//packages/envoy/internal/cipher/wire",
         "//packages/envoy/internal/fold",
         "@com_authelia_provider_oauth2//:oauth2",
         "@com_authelia_provider_oauth2//handler/oauth2",
@@ -56,6 +59,7 @@ go_test(
         "export_test.go",
         "historical_accounts_test.go",
         "issuer_keys_test.go",
+        "losses_test.go",
         "numbered_uses_bench_test.go",
         "numbered_uses_test.go",
         "old_sessions_test.go",
@@ -83,17 +87,19 @@ go_test(
         "use_recovery_test.go",
         "use_restore_test.go",
     ],
-    data = [
+    data = glob(["testdata/**"]) + [
         "//packages/envoy/internal/cipher/store:files_migrations_any",  # keep
     ],
     embed = [":oauthstore"],
     services = ["postgres"],
     deps = [
         "//packages/envoy/clock/clocktest",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/oauthwire",
         "//packages/envoy/internal/cipher/store",
         "//packages/envoy/internal/cipher/store/storetest",
         "//packages/envoy/internal/testwait",
+        "//packages/envoy/lockwaittest",
         "//packages/envoy/testpool",
         "@com_authelia_provider_oauth2//:oauth2",
         "@com_authelia_provider_oauth2//compose",
diff --git a/packages/envoy/internal/cipher/oauthstore/actor_bindings.go b/packages/envoy/internal/cipher/oauthstore/actor_bindings.go
index dbf8f6b5159..d8df6d9bf13 100644
--- a/packages/envoy/internal/cipher/oauthstore/actor_bindings.go
+++ b/packages/envoy/internal/cipher/oauthstore/actor_bindings.go
@@ -142,9 +142,9 @@ func (s *Store) EndActorBinding(ctx context.Context, b ActorBinding) error {
 		return err
 	}
 	// This statement starts after the lock, so it sees tokens a concurrent mint committed.
-	if _, err := db.Exec(ctx, `update oauth_access_tokens set active = false where signature in (
+	if _, err := db.Exec(ctx, EndTokensSQL(`signature in (
 		select signature from oauth_actor_access_tokens where binding_id = $1
-	)`, id); err != nil {
+	)`), id); err != nil {
 		return err
 	}
 	return tx.Commit(ctx)
diff --git a/packages/envoy/internal/cipher/oauthstore/approve_grants.go b/packages/envoy/internal/cipher/oauthstore/approve_grants.go
index fd1e51eb320..2df20713594 100644
--- a/packages/envoy/internal/cipher/oauthstore/approve_grants.go
+++ b/packages/envoy/internal/cipher/oauthstore/approve_grants.go
@@ -16,6 +16,9 @@ type ApproveGrants struct {
 	Store *Store
 }
 
+const approveGrantsLive = `approve_grants a join launcher_credentials c on c.id = a.credential_id
+	where a.expires_at > now() and c.revoked_at is null and c.expires_at > now()`
+
 func placeholderSHA256(placeholder string) string {
 	sum := sha256.Sum256([]byte(placeholder))
 	return hex.EncodeToString(sum[:])
@@ -27,11 +30,16 @@ func (s *Store) CreateApproveGrant(ctx context.Context, grant MintedGrant, crede
 	if err != nil {
 		return MintedGrant{}, fmt.Errorf("oauthstore: encode the approve grant's claims: %w", err)
 	}
-	if _, err := s.db(ctx).Exec(ctx, `insert into approve_grants
-		(id, placeholder_sha256, credential_id, subject, session, principal, scopes, extra, entry_digest, expires_at)
-		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
-		grant.ID, grant.PlaceholderSHA256, credentialID, grant.Subject, grant.Session, grant.Principal, grant.Scopes, extra, grant.EntryDigest, grant.ExpiresAt); err != nil {
-		return MintedGrant{}, fmt.Errorf("oauthstore: write the approve grant: %w", err)
+	if err := s.storeGrant(ctx, grant.Claims, func(ctx context.Context) error {
+		if _, err := s.db(ctx).Exec(ctx, `insert into approve_grants
+			(id, placeholder_sha256, credential_id, subject, session, principal, scopes, extra, entry_digest, expires_at)
+			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
+			grant.ID, grant.PlaceholderSHA256, credentialID, grant.Subject, grant.Session, grant.Principal, grant.Scopes, extra, grant.EntryDigest, grant.ExpiresAt); err != nil {
+			return fmt.Errorf("oauthstore: write the approve grant: %w", err)
+		}
+		return nil
+	}); err != nil {
+		return MintedGrant{}, err
 	}
 	return grant, nil
 }
@@ -51,8 +59,7 @@ func (g ApproveGrants) live(ctx context.Context, where, arg string) (MintedGrant
 	var grant MintedGrant
 	var extra []byte
 	err := g.Store.db(ctx).QueryRow(ctx, `select a.id::text, a.placeholder_sha256, a.subject, a.session, a.principal, a.scopes, a.extra, a.expires_at, a.entry_digest
-		from approve_grants a join launcher_credentials c on c.id = a.credential_id
-		where `+where+` and a.expires_at > now() and c.revoked_at is null and c.expires_at > now()`, arg).
+		from `+approveGrantsLive+` and `+where, arg).
 		Scan(&grant.ID, &grant.PlaceholderSHA256, &grant.Subject, &grant.Session, &grant.Principal, &grant.Scopes, &extra, &grant.ExpiresAt, &grant.EntryDigest)
 	if errors.Is(err, pgx.ErrNoRows) {
 		return MintedGrant{}, ErrMintedGrantNotLive
diff --git a/packages/envoy/internal/cipher/oauthstore/export_test.go b/packages/envoy/internal/cipher/oauthstore/export_test.go
index ed5285bdc1b..27cd782dcf1 100644
--- a/packages/envoy/internal/cipher/oauthstore/export_test.go
+++ b/packages/envoy/internal/cipher/oauthstore/export_test.go
@@ -19,10 +19,13 @@ func SetSweepMaxBatches(t *testing.T, n int) {
 }
 
 const (
+	LossPlans          = lossPlans
 	SweepPlans         = sweepPlans
 	SweepRefreshDelete = sweepRefreshDelete
 )
 
+func EndLostStatements() []string { return endLost }
+
 func SweepStatements() map[string]string {
 	statements := map[string]string{}
 	for _, q := range sweepStatements {
diff --git a/packages/envoy/internal/cipher/oauthstore/losses.go b/packages/envoy/internal/cipher/oauthstore/losses.go
new file mode 100644
index 00000000000..b148207d0bc
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/losses.go
@@ -0,0 +1,245 @@
+package oauthstore
+
+import (
+	"context"
+	"fmt"
+	"slices"
+	"strings"
+	"time"
+
+	"authelia.com/provider/oauth2"
+	"github.com/google/uuid"
+	"github.com/jackc/pgx/v5"
+
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
+	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
+	"github.com/sjawhar/envoy/internal/cipher/wire"
+	"github.com/sjawhar/envoy/internal/fold"
+)
+
+// HoldAccess keeps each loss of person and projects waiting until the transaction of ctx ends, and
+// answers accesscount.ErrMoved where the decision of ctx rests on access that has been lost. A trade
+// calls it before every other statement of its transaction, since a loss takes these locks before
+// those of the tokens. A name that the transaction holds already is not locked again.
+func (s *Store) HoldAccess(ctx context.Context, person string, projects []string) error {
+	state, err := txOf(ctx)
+	if err != nil {
+		return err
+	}
+	var names []accesscount.Name
+	if person != "" {
+		names = append(names, accesscount.Person(person))
+	}
+	for _, project := range projects {
+		names = append(names, accesscount.Project(project))
+	}
+	names = slices.DeleteFunc(names, func(name accesscount.Name) bool { return state.held[name] })
+	counts, err := accesscount.Share(ctx, state.tx, names)
+	if err != nil {
+		return err
+	}
+	if accesscount.From(ctx).Moved(counts) {
+		return accesscount.ErrMoved
+	}
+	for _, name := range names {
+		state.held[name] = true
+	}
+	return nil
+}
+
+func (s *Store) holdTokenAccess(ctx context.Context, request oauth2.Requester) error {
+	session, err := sessionOf(request)
+	if err != nil {
+		return err
+	}
+	claims, err := oauthwire.ReadClaims(session.Extra)
+	if err != nil {
+		return err
+	}
+	return s.HoldAccess(ctx, claims.Person, claims.Projects)
+}
+
+// storeGrant runs write in the transaction of ctx, or in one of its own, once it holds what claims name.
+func (s *Store) storeGrant(ctx context.Context, claims oauthwire.Claims, write func(context.Context) error) error {
+	ctx, err := s.BeginTX(ctx)
+	if err != nil {
+		return err
+	}
+	defer func() { _ = s.Rollback(ctx) }()
+	if err := s.HoldAccess(ctx, claims.Person, claims.Projects); err != nil {
+		return err
+	}
+	if err := write(ctx); err != nil {
+		return err
+	}
+	return s.Commit(ctx)
+}
+
+// EndTokensSQL ends the active rows of oauth_access_tokens for which where holds. It locks them in
+// the order of their signatures, as each statement does that ends several tokens, so that two that
+// end the same tokens never wait for each other.
+func EndTokensSQL(where string) string {
+	return `with named as materialized (select signature from oauth_access_tokens
+			where active and ` + where + ` order by signature for no key update)
+		update oauth_access_tokens t set active = false from named where t.signature = named.signature`
+}
+
+// EndLost ends the stored grants and the tokens that each of losses names, and stores the names of
+// the tokens with the loss for the copies that cut connections (UnwrittenEnds). A loss that was told
+// before ends nothing again. One that names nobody and nothing is left out: with an empty person it
+// would read as everybody.
+func (s *Store) EndLost(ctx context.Context, losses []wire.AccessLoss) error {
+	losses = namedLosses(losses)
+	if len(losses) == 0 {
+		return nil
+	}
+	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
+	if err != nil {
+		return fmt.Errorf("end what a loss names: %w", err)
+	}
+	defer func() { _ = tx.Rollback(ctx) }()
+	losses, err = storeLosses(ctx, tx, losses)
+	if err != nil || len(losses) == 0 {
+		return err
+	}
+	var counts []accesscount.Name
+	var ids, persons, projects, limited []string
+	var limitedAt []time.Time
+	for _, loss := range losses {
+		ids, persons, projects = append(ids, loss.ID), append(persons, loss.Person), append(projects, loss.Project)
+		if loss.Person == "" {
+			counts = append(counts, accesscount.Project(loss.Project))
+		} else {
+			counts = append(counts, accesscount.Person(loss.Person))
+		}
+		if loss.Limited {
+			limited, limitedAt = append(limited, loss.Person), append(limitedAt, loss.RecordedAt)
+		}
+	}
+	if err := accesscount.Raise(ctx, tx, counts); err != nil {
+		return err
+	}
+	// These statements begin after the counts are raised, so each sees the tokens and the grants of
+	// every trade that the locks waited for.
+	var batch pgx.Batch
+	batch.Queue(lossPlans)
+	if len(limited) > 0 {
+		batch.Queue(limitMembers, limited, limitedAt)
+	}
+	for _, statement := range endLost {
+		batch.Queue(statement, ids, persons, projects)
+	}
+	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
+		return fmt.Errorf("end what a loss names: %w", err)
+	}
+	return tx.Commit(ctx)
+}
+
+// namedLosses answers those of losses that Dispatch's own table takes, with each person as
+// record.CanonicalLogin spells it.
+func namedLosses(losses []wire.AccessLoss) []wire.AccessLoss {
+	var named []wire.AccessLoss
+	for _, loss := range losses {
+		id, err := uuid.Parse(loss.ID)
+		person := fold.Login(loss.Person)
+		switch {
+		case err != nil, strings.ContainsRune(person+loss.Project, 0):
+		case person == "" && (loss.Person != "" || loss.Project == "" || loss.Limited):
+		case loss.Limited && loss.Project != "":
+		default:
+			loss.ID, loss.Person = id.String(), person
+			named = append(named, loss)
+		}
+	}
+	return named
+}
+
+// storeLosses answers those of losses that no request has told before. A request that tells the same
+// losses at the same time waits here for this one's end, and then finds them.
+func storeLosses(ctx context.Context, tx pgx.Tx, losses []wire.AccessLoss) ([]wire.AccessLoss, error) {
+	ids := make([]string, len(losses))
+	for i, loss := range losses {
+		ids[i] = loss.ID
+	}
+	rows, err := tx.Query(ctx, `insert into access_losses (id) select id from unnest($1::uuid[]) as told (id) order by id
+		on conflict do nothing returning id::text`, ids)
+	if err != nil {
+		return nil, fmt.Errorf("store the losses: %w", err)
+	}
+	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
+	if err != nil {
+		return nil, fmt.Errorf("store the losses: %w", err)
+	}
+	return slices.DeleteFunc(losses, func(loss wire.AccessLoss) bool { return !slices.Contains(stored, loss.ID) }), nil
+}
+
+// lossPlans makes PostgreSQL find the tokens of a loss by their expiry. Its own choice rests on the
+// last statistics, and those of a time before many tokens expired make it read each of them.
+const lossPlans = `select set_config('plan_cache_mode', 'force_custom_plan', true), set_config('enable_seqscan', 'off', true)`
+
+// limitMembers does not compare as_of: Dispatch can have answered that the person is a full member
+// between the time that the loss was recorded at and its commit.
+const limitMembers = `insert into person_member_kind (person, member_kind, as_of)
+	select person, 'restricted', max(recorded_at) from unnest($1::text[], $2::timestamptz[]) as limited (person, recorded_at) group by person
+	on conflict (person) do update set member_kind = excluded.member_kind, as_of = excluded.as_of`
+
+// lossOfEach joins each row of live, by its person and its projects, with the losses that name it: a
+// loss names a row where each part that the loss has fits. No loss has neither part.
+const lossOfEach = `live
+	cross join unnest(array[coalesce(live.person, ''), '']) as who (person)
+	cross join unnest(array_append(coalesce(string_to_array(live.projects, ' '), '{}'), '')) as what (project)
+	join unnest($1::uuid[], $2::text[], $3::text[]) as loss (id, person, project)
+		on loss.person = who.person collate "C" and loss.project = what.project`
+
+var endLost = []string{
+	deleteLostGrants("result_grants"), deleteLostGrants("approve_grants"),
+	endLostTokens("oauth_access_tokens"), endLostTokens("oauth_narrowed_access_tokens"),
+}
+
+func deleteLostGrants(table string) string {
+	return `with live as (select id as held, lower((extra ->> 'person') collate "C") as person, extra ->> 'projects' as projects from ` + table + `),
+		named as materialized (select id from ` + table + ` where id in (select live.held from ` + lossOfEach + `) order by id for update)
+		delete from ` + table + ` g using named where g.id = named.id`
+}
+
+// endLostTokens also names a token that had ended before, since its connection can still stand. An
+// expired one opens nothing, and its login at the hub has ended with it at the latest
+// (natscallout.loginEnd). The minute is for the hub's clock.
+func endLostTokens(table string) string {
+	return `with live as materialized (
+			select signature, request_id, lower((request #>> '{session,extra,person}') collate "C") as person, request #>> '{session,extra,projects}' as projects
+			from ` + table + ` where expires_at > now() - interval '1 minute'),
+		named as materialized (select distinct on (live.signature) live.signature, live.request_id, loss.id from ` + lossOfEach + ` order by live.signature),
+		held as materialized (select t.signature from ` + table + ` t join named using (signature) order by t.signature for no key update of t),
+		ended as (update ` + table + ` t set active = false from held where t.signature = held.signature and t.active)
+		update access_losses l set tokens = l.tokens || names.tokens
+			from (select id, array_agg(request_id) as tokens from named group by id) names where l.id = names.id`
+}
+
+// LossEnds are the request ids of the tokens that the loss named.
+type LossEnds struct {
+	Loss   string
+	Tokens []string
+}
+
+// UnwrittenEnds answers each loss whose tokens' connections no copy of the broker has asked yet to be
+// cut (EndsWritten).
+func (s *Store) UnwrittenEnds(ctx context.Context) ([]LossEnds, error) {
+	rows, err := s.pool.Query(ctx, `select id::text, tokens from access_losses where tokens <> '{}' order by id`)
+	if err != nil {
+		return nil, fmt.Errorf("read the tokens that losses named: %w", err)
+	}
+	ends, err := pgx.CollectRows(rows, pgx.RowToStructByPos[LossEnds])
+	if err != nil {
+		return nil, fmt.Errorf("read the tokens that losses named: %w", err)
+	}
+	return ends, nil
+}
+
+// EndsWritten forgets the tokens of losses, once the ends of each stand in the login's database.
+func (s *Store) EndsWritten(ctx context.Context, losses []string) error {
+	if _, err := s.pool.Exec(ctx, `update access_losses set tokens = '{}' where id = any($1)`, losses); err != nil {
+		return fmt.Errorf("forget the tokens that losses named: %w", err)
+	}
+	return nil
+}
diff --git a/packages/envoy/internal/cipher/oauthstore/losses_test.go b/packages/envoy/internal/cipher/oauthstore/losses_test.go
new file mode 100644
index 00000000000..7e7fe71f073
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/losses_test.go
@@ -0,0 +1,154 @@
+package oauthstore_test
+
+import (
+	"context"
+	"slices"
+	"testing"
+	"time"
+
+	"authelia.com/provider/oauth2"
+	"github.com/google/uuid"
+	"github.com/jackc/pgx/v5"
+	"github.com/jackc/pgx/v5/pgxpool"
+
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
+	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/cipher/wire"
+	"github.com/sjawhar/envoy/internal/testwait"
+	"github.com/sjawhar/envoy/lockwaittest"
+)
+
+func namedRequest(t testing.TB, s *oauthstore.Store, id, scope, person string, projects ...string) *oauth2.Request {
+	t.Helper()
+	request := exchangeRequest(t, s, id)
+	request.SetRequestedScopes([]string{scope})
+	request.GrantedScope = oauth2.Arguments{scope}
+	session := request.Session.(*oauthstore.ExchangeSession)
+	session.JWKThumbprint = "thumbprint-" + id
+	session.SetClaims(oauthwire.Claims{Session: "session-" + id, Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects})
+	return request
+}
+
+func waitsForALock(t *testing.T, pool *pgxpool.Pool, what string, done <-chan error) {
+	t.Helper()
+	testwait.UntilBeforeAnswer(t, what+" to wait for a lock", what, done, func() (int, bool) {
+		var waiting int
+		if err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
+			t.Fatal(err)
+		}
+		return waiting, waiting > 0
+	})
+}
+
+func TestATokenInTheMakingEndsWithTheLoss(t *testing.T) {
+	s, pool := newStore(t)
+	ctx := pinIssuer(t, s, testwait.Context(t))
+	trade, err := s.BeginTX(ctx)
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer func() { _ = s.Rollback(trade) }()
+	if err := s.HoldAccess(trade, "ada@example.com", []string{"ACME"}); err != nil {
+		t.Fatal(err)
+	}
+	ended := make(chan error, 1)
+	go func() { ended <- s.EndLost(ctx, []wire.AccessLoss{{ID: uuid.NewString(), Project: "ACME"}}) }()
+	waitsForALock(t, pool, "the loss", ended)
+	if err := s.CreateAccessTokenSession(trade, "in-the-making", namedRequest(t, s, "in-the-making", oauthwire.Scope, "ada@example.com", "ACME")); err != nil {
+		t.Fatal(err)
+	}
+	if err := s.Commit(trade); err != nil {
+		t.Fatal(err)
+	}
+	if err := testwait.Receive(t, "the loss to end the tokens", ended); err != nil {
+		t.Fatal(err)
+	}
+	var active bool
+	if err := pool.QueryRow(ctx, `select active from oauth_access_tokens where signature = 'in-the-making'`).Scan(&active); err != nil {
+		t.Fatal(err)
+	}
+	if ends, err := s.UnwrittenEnds(ctx); active || err != nil || len(ends) != 1 || !slices.Equal(ends[0].Tokens, []string{"in-the-making"}) {
+		t.Errorf("the token whose trade the loss waited for is live: %t, and the tokens to cut are %v (%v); want it ended and named", active, ends, err)
+	}
+}
+
+func TestALossReadsNoExpiredToken(t *testing.T) {
+	pool := poolWith(t, storetest.URL(t), oneConnection)
+	tables := slices.DeleteFunc(sweptTables(), func(x sweptTable) bool { return x.what != "access tokens" && x.what != "narrowed access tokens" })
+	for _, x := range tables {
+		execute(t, pool, `alter table `+x.name+` set (autovacuum_enabled = false)`)
+		x.add(t, pool, "live-", stillLive, 20)
+		execute(t, pool, `analyze `+x.name)
+	}
+	if err := oauthstore.New(pool).EndLost(t.Context(), []wire.AccessLoss{{ID: uuid.NewString(), Project: "ACME"}}); err != nil {
+		t.Fatal(err)
+	}
+	for _, x := range tables {
+		x.add(t, pool, "spent-", "now() - interval '1 hour'", 20000)
+	}
+	tx, err := pool.Begin(t.Context())
+	if err != nil {
+		t.Fatal(err)
+	}
+	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
+	execute(t, tx, oauthstore.LossPlans)
+	for _, statement := range oauthstore.EndLostStatements() {
+		if handled := rowsHandled(t, tx, statement, []string{uuid.NewString()}, []string{""}, []string{"ACME"}); handled > 1000 {
+			t.Errorf("beside 20000 expired tokens and 20 live ones a loss handled %.0f rows, want at most 1000: %s", handled, statement)
+		}
+	}
+}
+
+func TestEveryDoorHoldsItsCounts(t *testing.T) {
+	s, pool := newStore(t)
+	ctx := pinIssuer(t, s, testwait.Context(t))
+	credential := newCredential(t, pool)
+	grant := func() oauthstore.MintedGrant {
+		g := resultGrant(uuid.NewString(), time.Now().Add(time.Hour))
+		g.Claims.Projects = []string{"ACME", "OTHER"}
+		return g
+	}
+	store := func(id, scope string) func(context.Context) error {
+		return func(ctx context.Context) error {
+			return s.CreateAccessTokenSession(ctx, id, namedRequest(t, s, id, scope, "ada@example.com", "ACME", "OTHER"))
+		}
+	}
+	for _, door := range []struct {
+		name  string
+		store func(context.Context) error
+	}{
+		{"a token", store("ordinary", oauthwire.Scope)},
+		{"a read token", store("narrowed", oauthwire.ScopeRead)},
+		{"a result grant", func(ctx context.Context) error { return s.CreateResultGrant(ctx, grant()) }},
+		{"an approve grant", func(ctx context.Context) error {
+			_, err := s.CreateApproveGrant(ctx, grant(), credential, uuid.NewString())
+			return err
+		}},
+	} {
+		for _, lost := range []accesscount.Name{accesscount.Person("ada@example.com"), accesscount.Project("ACME"), accesscount.Project("OTHER")} {
+			t.Run(door.name+" and a loss of "+lost.Name, func(t *testing.T) {
+				trade, err := s.BeginTX(ctx)
+				if err != nil {
+					t.Fatal(err)
+				}
+				defer func() { _ = s.Rollback(trade) }()
+				if err := door.store(trade); err != nil {
+					t.Fatal(err)
+				}
+				raised := make(chan error, 1)
+				go func() {
+					raised <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return accesscount.Raise(ctx, tx, []accesscount.Name{lost}) })
+				}()
+				waitsForALock(t, pool, "the loss", raised)
+				if err := s.Rollback(trade); err != nil {
+					t.Fatal(err)
+				}
+				if err := testwait.Receive(t, "the loss", raised); err != nil {
+					t.Error(err)
+				}
+			})
+		}
+	}
+}
diff --git a/packages/envoy/internal/cipher/oauthstore/minted.go b/packages/envoy/internal/cipher/oauthstore/minted.go
index 32d9730d1db..2d85d962ce6 100644
--- a/packages/envoy/internal/cipher/oauthstore/minted.go
+++ b/packages/envoy/internal/cipher/oauthstore/minted.go
@@ -1,7 +1,9 @@
 package oauthstore
 
 import (
+	"context"
 	"errors"
+	"fmt"
 	"time"
 
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
@@ -22,3 +24,20 @@ type MintedGrant struct {
 
 	EntryDigest string
 }
+
+// HoldGrant locks the counts that grant names (HoldAccess) and then reads whether a table still holds
+// the grant live, since a loss deletes the grant after it has raised the counts.
+func (s *Store) HoldGrant(ctx context.Context, grant MintedGrant) error {
+	if err := s.HoldAccess(ctx, grant.Claims.Person, grant.Claims.Projects); err != nil {
+		return err
+	}
+	var live bool
+	if err := s.db(ctx).QueryRow(ctx, `select exists (select from result_grants where id = $1 and expires_at > now())
+		or exists (select from `+approveGrantsLive+` and a.id = $1)`, grant.ID).Scan(&live); err != nil {
+		return fmt.Errorf("oauthstore: read the grant again: %w", err)
+	}
+	if !live {
+		return ErrMintedGrantNotLive
+	}
+	return nil
+}
diff --git a/packages/envoy/internal/cipher/oauthstore/result_grants.go b/packages/envoy/internal/cipher/oauthstore/result_grants.go
index 6af2b5b5c16..2e949d5d2e3 100644
--- a/packages/envoy/internal/cipher/oauthstore/result_grants.go
+++ b/packages/envoy/internal/cipher/oauthstore/result_grants.go
@@ -21,12 +21,14 @@ func (s *Store) CreateResultGrant(ctx context.Context, grant MintedGrant) error
 	if err != nil {
 		return fmt.Errorf("oauthstore: encode the result grant's claims: %w", err)
 	}
-	if _, err := s.db(ctx).Exec(ctx, `insert into result_grants (id, placeholder_sha256, subject, session, principal, scopes, extra, entry_digest, expires_at)
-		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
-		grant.ID, grant.PlaceholderSHA256, grant.Subject, grant.Session, grant.Principal, grant.Scopes, extra, grant.EntryDigest, grant.ExpiresAt); err != nil {
-		return fmt.Errorf("oauthstore: write the result grant: %w", err)
-	}
-	return nil
+	return s.storeGrant(ctx, grant.Claims, func(ctx context.Context) error {
+		if _, err := s.db(ctx).Exec(ctx, `insert into result_grants (id, placeholder_sha256, subject, session, principal, scopes, extra, entry_digest, expires_at)
+			values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
+			grant.ID, grant.PlaceholderSHA256, grant.Subject, grant.Session, grant.Principal, grant.Scopes, extra, grant.EntryDigest, grant.ExpiresAt); err != nil {
+			return fmt.Errorf("oauthstore: write the result grant: %w", err)
+		}
+		return nil
+	})
 }
 
 func (g ResultGrants) MintedByPlaceholder(ctx context.Context, sha256Hex string) (MintedGrant, error) {
diff --git a/packages/envoy/internal/cipher/oauthstore/store.go b/packages/envoy/internal/cipher/oauthstore/store.go
index dd7d03216cd..df4edf72fdc 100644
--- a/packages/envoy/internal/cipher/oauthstore/store.go
+++ b/packages/envoy/internal/cipher/oauthstore/store.go
@@ -26,6 +26,7 @@ import (
 	"github.com/jackc/pgx/v5/pgtype"
 	"github.com/jackc/pgx/v5/pgxpool"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
 )
 
@@ -59,6 +60,7 @@ var sweepStatements = []struct{ what, sql string }{
 	{"pane session registrations", sweepDelete("oauth_pane_sessions", "expires_at <= now()", "machine", "session")},
 	{"result grants", sweepDelete("result_grants", "expires_at <= now()", "id")},
 	{"approve grants", sweepDelete("approve_grants", "expires_at <= now()", "id")},
+	{"losses of access", sweepDelete("access_losses", "expires_at <= now()", "id")},
 }
 
 // sweepDelete is the delete of one batch of a table's spent rows, oldest first, by the table's primary key.
@@ -198,10 +200,12 @@ type txState struct {
 	// fence is the issuer fence the transaction took, shared by every context that joins it, so
 	// its writes read the generation row once (fenceIssuer). It holds nothing before the first.
 	fence *issuerFence
+	// held are the counts that the transaction has locked (HoldAccess), shared as fence is.
+	held map[accesscount.Name]bool
 }
 
 func WithTx(ctx context.Context, tx pgx.Tx) context.Context {
-	return context.WithValue(ctx, txKey{}, txState{tx: tx, fence: &issuerFence{}})
+	return context.WithValue(ctx, txKey{}, txState{tx: tx, fence: &issuerFence{}, held: map[accesscount.Name]bool{}})
 }
 
 func TxFrom(ctx context.Context) (pgx.Tx, bool) {
@@ -218,13 +222,13 @@ func (s *Store) db(ctx context.Context) Querier {
 
 func (s *Store) BeginTX(ctx context.Context) (context.Context, error) {
 	if state, ok := ctx.Value(txKey{}).(txState); ok {
-		return context.WithValue(ctx, txKey{}, txState{tx: state.tx, fence: state.fence}), nil
+		return context.WithValue(ctx, txKey{}, txState{tx: state.tx, fence: state.fence, held: state.held}), nil
 	}
 	tx, err := s.pool.Begin(ctx)
 	if err != nil {
 		return ctx, fmt.Errorf("begin OAuth storage transaction: %w", err)
 	}
-	return context.WithValue(ctx, txKey{}, txState{tx: tx, owned: true, fence: &issuerFence{}}), nil
+	return context.WithValue(ctx, txKey{}, txState{tx: tx, owned: true, fence: &issuerFence{}, held: map[accesscount.Name]bool{}}), nil
 }
 
 func (s *Store) Commit(ctx context.Context) error {
@@ -538,6 +542,9 @@ func sessionJSON(request oauth2.Requester) ([]byte, *oauth2.DefaultSession, any,
 
 func (s *Store) CreateAccessTokenSession(ctx context.Context, signature string, request oauth2.Requester) error {
 	return s.issuerWrite(ctx, func(ctx context.Context, signer string) error {
+		if err := s.holdTokenAccess(ctx, request); err != nil {
+			return err
+		}
 		if !request.GetGrantedScopes().Has(oauthwire.ScopeRead) {
 			return s.insertAccessToken(ctx, signature, request, signer)
 		}
@@ -1019,7 +1026,7 @@ func EndCredential(ctx context.Context, tx pgx.Tx, credentialID string) (int, er
 	if _, err := tx.Exec(ctx, `update oauth_refresh_tokens set active = false where credential_id = $1 and active`, credentialID); err != nil {
 		return 0, fmt.Errorf("end the credential's refresh tokens: %w", err)
 	}
-	tag, err := tx.Exec(ctx, `update oauth_access_tokens set active = false where credential_id = $1 and active`, credentialID)
+	tag, err := tx.Exec(ctx, EndTokensSQL(`credential_id = $1`), credentialID)
 	if err != nil {
 		return 0, fmt.Errorf("end the credential's access tokens: %w", err)
 	}
@@ -1030,7 +1037,8 @@ func DeleteCredentialTokens(ctx context.Context, tx pgx.Tx, credentialID string)
 	if _, err := tx.Exec(ctx, `delete from oauth_refresh_tokens where credential_id = $1`, credentialID); err != nil {
 		return fmt.Errorf("delete the credential's refresh tokens: %w", err)
 	}
-	if _, err := tx.Exec(ctx, `delete from oauth_access_tokens where credential_id = $1`, credentialID); err != nil {
+	if _, err := tx.Exec(ctx, `with named as materialized (select signature from oauth_access_tokens where credential_id = $1 order by signature for update)
+		delete from oauth_access_tokens t using named where t.signature = named.signature`, credentialID); err != nil {
 		return fmt.Errorf("delete the credential's access tokens: %w", err)
 	}
 	return nil
diff --git a/packages/envoy/internal/cipher/oauthstore/sweep_plan_test.go b/packages/envoy/internal/cipher/oauthstore/sweep_plan_test.go
index b4744693b57..4b2e5f3d01a 100644
--- a/packages/envoy/internal/cipher/oauthstore/sweep_plan_test.go
+++ b/packages/envoy/internal/cipher/oauthstore/sweep_plan_test.go
@@ -47,6 +47,8 @@ func sweptTables() []sweptTable {
 			select gen_random_uuid(), md5('%[1]s'||i), 's', 's', 'p', '{}', '{}', repeat('a', 64), %[2]s from generate_series(1, %[3]d) i`},
 		{"approve grants", "approve_grants", `insert into approve_grants (id, placeholder_sha256, credential_id, subject, session, principal, scopes, extra, entry_digest, expires_at)
 			select gen_random_uuid(), md5('%[1]s'||i), (select id from launcher_credentials), 's', 's', 'p', '{}', '{}', repeat('a', 64), %[2]s from generate_series(1, %[3]d) i`},
+		{"losses of access", "access_losses", `insert into access_losses (id, expires_at)
+			select gen_random_uuid(), %[2]s from generate_series(1, %[3]d) i`},
 		{refreshTokens, "oauth_refresh_tokens", `insert into oauth_refresh_tokens (signature, request_id, request, expires_at)
 			select '%[1]s'||i, '%[1]s'||i, '{}', %[2]s from generate_series(1, %[3]d) i`},
 	}
@@ -102,12 +104,12 @@ func (n planNode) handled() float64 {
 	return total
 }
 
-func rowsHandled(t *testing.T, tx pgx.Tx, statement, argument string) float64 {
+func rowsHandled(t *testing.T, tx pgx.Tx, statement string, args ...any) float64 {
 	t.Helper()
 	var raw []byte
-	if err := tx.QueryRow(t.Context(), `explain (analyze, timing off, costs off, format json) execute `+pgx.Identifier{statement}.Sanitize()+`(`+argument+`)`,
-		pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
-		t.Fatalf("explain the sweep's delete: %v", err)
+	if err := tx.QueryRow(t.Context(), `explain (analyze, timing off, costs off, format json) `+statement,
+		append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...).Scan(&raw); err != nil {
+		t.Fatalf("explain %s: %v", statement, err)
 	}
 	var explained []struct{ Plan planNode }
 	if err := json.Unmarshal(raw, &explained); err != nil || len(explained) != 1 {
@@ -160,7 +162,7 @@ func TestASweepIsPlannedForTheRowsThatAreThereNow(t *testing.T) {
 				}
 				defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
 				execute(t, tx, oauthstore.SweepPlans)
-				if handled, most := rowsHandled(t, tx, statement, argument), 10*float64(rows+backlog); handled > most {
+				if handled, most := rowsHandled(t, tx, `execute `+pgx.Identifier{statement}.Sanitize()+`(`+argument+`)`), 10*float64(rows+backlog); handled > most {
 					t.Errorf("deleting 1000 of %d rows handled %.0f; want at most %.0f, since no row is compared with each of the 1000", rows+backlog, handled, most)
 				}
 			})
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-counts-read-without-the-lock.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-counts-read-without-the-lock.patch
new file mode 100644
index 00000000000..ce7195c8e39
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-counts-read-without-the-lock.patch
@@ -0,0 +1,15 @@
+# nats-loss-counts-read-without-the-lock: a trade reads its counts without a lock, so a loss does not wait for the token that the trade is about to store.
+# package: ./internal/cipher/oauthstore/
+# must fail: TestATokenInTheMakingEndsWithTheLoss
+# must fail: TestEveryDoorHoldsItsCounts
+--- a/packages/envoy/internal/cipher/accesscount/accesscount.go
++++ b/packages/envoy/internal/cipher/accesscount/accesscount.go
+@@ -179,7 +179,7 @@
+ 		return Counts{}, nil
+ 	}
+ 	var counts Counts
+-	err := underLocks(ctx, tx, `pg_advisory_xact_lock_shared`, names, readCounts, func(rows pgx.Rows) (err error) {
++	err := underLocks(ctx, tx, `abs`, names, readCounts, func(rows pgx.Rows) (err error) {
+ 		counts, err = collect(rows)
+ 		return err
+ 	})
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-expired-tokens-read.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-expired-tokens-read.patch
new file mode 100644
index 00000000000..2904bbe62a3
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-expired-tokens-read.patch
@@ -0,0 +1,14 @@
+# nats-loss-expired-tokens-read: a loss reads every token that the tables still hold, also those that opened nothing any more.
+# package: ./internal/cipher/oauthstore/
+# must fail: TestALossReadsNoExpiredToken
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -208,7 +208,7 @@
+ func endLostTokens(table string) string {
+ 	return `with live as materialized (
+ 			select signature, request_id, lower((request #>> '{session,extra,person}') collate "C") as person, request #>> '{session,extra,projects}' as projects
+-			from ` + table + ` where expires_at > now() - interval '1 minute'),
++			from ` + table + ` where expires_at > '-infinity'),
+ 		named as materialized (select distinct on (live.signature) live.signature, live.request_id, loss.id from ` + lossOfEach + ` order by live.signature),
+ 		held as materialized (select t.signature from ` + table + ` t join named using (signature) order by t.signature for no key update of t),
+ 		ended as (update ` + table + ` t set active = false from held where t.signature = held.signature and t.active)
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-grant-door-without-a-hold.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-grant-door-without-a-hold.patch
new file mode 100644
index 00000000000..5afa3d43a3c
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-grant-door-without-a-hold.patch
@@ -0,0 +1,15 @@
+# nats-loss-grant-door-without-a-hold: a grant is stored without the locks of its counts.
+# package: ./internal/cipher/oauthstore/
+# must fail: TestEveryDoorHoldsItsCounts
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -66,9 +66,6 @@
+ 		return err
+ 	}
+ 	defer func() { _ = s.Rollback(ctx) }()
+-	if err := s.HoldAccess(ctx, claims.Person, claims.Projects); err != nil {
+-		return err
+-	}
+ 	if err := write(ctx); err != nil {
+ 		return err
+ 	}
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-lock-on-the-row.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-lock-on-the-row.patch
new file mode 100644
index 00000000000..cfcc39e5c9f
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-lock-on-the-row.patch
@@ -0,0 +1,14 @@
+# nats-loss-lock-on-the-row: a trade shares the row of a count, and PostgreSQL lets it do so past a loss that waits for the row.
+# package: ./internal/cipher/accesscount/
+# must fail: TestANoteIsNotStarvedByTrades
+--- a/packages/envoy/internal/cipher/accesscount/accesscount.go
++++ b/packages/envoy/internal/cipher/accesscount/accesscount.go
+@@ -169,6 +169,8 @@
+ // share lock join one that stands on a row, past a writer that waits, so that overlapping trades of
+ // one project could keep its loss out for ever. Behind a waiting advisory lock, new ones queue.
+ func lockNames(lock string) string {
++	return `select count from access_counts where (kind, name) in (select kind, name from ` + asked + `) order by kind, name for ` +
++		map[string]string{`pg_advisory_xact_lock`: `update`, `pg_advisory_xact_lock_shared`: `share`}[lock]
+ 	return `select ` + lock + `(key) from (
+ 		select hashtextextended('access ' || kind || ' ' || name, 0) as key from ` + asked + ` order by key) keys`
+ }
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-locks-held-by-a-stopped-side.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-locks-held-by-a-stopped-side.patch
new file mode 100644
index 00000000000..1339d54e2de
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-locks-held-by-a-stopped-side.patch
@@ -0,0 +1,13 @@
+# nats-loss-locks-held-by-a-stopped-side: a copy of the broker that stops while it holds the locks keeps them.
+# package: ./internal/cipher/accesscount/
+# must fail: TestASideThatStopsGivesItsLocksUp
+--- a/packages/envoy/internal/cipher/accesscount/accesscount.go
++++ b/packages/envoy/internal/cipher/accesscount/accesscount.go
+@@ -215,7 +215,6 @@
+ func underLocks(ctx context.Context, tx pgx.Tx, lock string, names []Name, statement string, read func(pgx.Rows) error) error {
+ 	kinds, keys := columns(names)
+ 	batch := &pgx.Batch{}
+-	batch.Queue(endIdle)
+ 	batch.Queue(lockNames(lock), kinds, keys)
+ 	batch.Queue(statement, kinds, keys).Query(read)
+ 	return tx.SendBatch(ctx, batch).Close()
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-locks-in-any-order.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-locks-in-any-order.patch
new file mode 100644
index 00000000000..24ac75ca60e
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-locks-in-any-order.patch
@@ -0,0 +1,14 @@
+# nats-loss-locks-in-any-order: the locks of the counts are taken in the order in which they are named, so two sides can wait for each other.
+# package: ./internal/cipher/accesscount/
+# must fail: TestEachSideTakesItsLocksInOneOrder
+--- a/packages/envoy/internal/cipher/accesscount/accesscount.go
++++ b/packages/envoy/internal/cipher/accesscount/accesscount.go
+@@ -170,7 +170,7 @@
+ // one project could keep its loss out for ever. Behind a waiting advisory lock, new ones queue.
+ func lockNames(lock string) string {
+ 	return `select ` + lock + `(key) from (
+-		select hashtextextended('access ' || kind || ' ' || name, 0) as key from ` + asked + ` order by key) keys`
++		select hashtextextended('access ' || kind || ' ' || name, 0) as key from ` + asked + `) keys`
+ }
+ 
+ // Share keeps each Raise of names waiting until tx ends, and answers their counts.
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-note-is-only-counted.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-note-is-only-counted.patch
new file mode 100644
index 00000000000..8bd8796da90
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-note-is-only-counted.patch
@@ -0,0 +1,15 @@
+# nats-loss-note-is-only-counted: a loss is stored and counted, and the tokens and grants that it names stay.
+# package: ./internal/cipher/api/
+# must fail: TestANoteEndsWhatItNamesOnce
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -125,9 +125,6 @@
+ 	batch.Queue(lossPlans)
+ 	if len(limited) > 0 {
+ 		batch.Queue(limitMembers, limited, limitedAt)
+-	}
+-	for _, statement := range endLost {
+-		batch.Queue(statement, ids, persons, projects)
+ 	}
+ 	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
+ 		return fmt.Errorf("end what a loss names: %w", err)
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-plan-of-the-last-statistics.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-plan-of-the-last-statistics.patch
new file mode 100644
index 00000000000..48455e0616e
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-plan-of-the-last-statistics.patch
@@ -0,0 +1,14 @@
+# nats-loss-plan-of-the-last-statistics: PostgreSQL chooses how it finds the tokens by statistics from before many of them expired, and reads them all.
+# package: ./internal/cipher/oauthstore/
+# must fail: TestALossReadsNoExpiredToken
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -175,7 +175,7 @@
+ 
+ // lossPlans makes PostgreSQL find the tokens of a loss by their expiry. Its own choice rests on the
+ // last statistics, and those of a time before many tokens expired make it read each of them.
+-const lossPlans = `select set_config('plan_cache_mode', 'force_custom_plan', true), set_config('enable_seqscan', 'off', true)`
++const lossPlans = `select set_config('plan_cache_mode', 'force_custom_plan', true)`
+ 
+ // limitMembers does not compare as_of: Dispatch can have answered that the person is a full member
+ // between the time that the loss was recorded at and its commit.
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-token-door-without-a-hold.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-token-door-without-a-hold.patch
new file mode 100644
index 00000000000..979dbd9983a
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-token-door-without-a-hold.patch
@@ -0,0 +1,15 @@
+# nats-loss-token-door-without-a-hold: a token is stored without the locks of its counts where its caller has not taken them.
+# package: ./internal/cipher/oauthstore/
+# must fail: TestEveryDoorHoldsItsCounts
+--- a/packages/envoy/internal/cipher/oauthstore/store.go
++++ b/packages/envoy/internal/cipher/oauthstore/store.go
+@@ -542,9 +542,6 @@
+ 
+ func (s *Store) CreateAccessTokenSession(ctx context.Context, signature string, request oauth2.Requester) error {
+ 	return s.issuerWrite(ctx, func(ctx context.Context, signer string) error {
+-		if err := s.holdTokenAccess(ctx, request); err != nil {
+-			return err
+-		}
+ 		if !request.GetGrantedScopes().Has(oauthwire.ScopeRead) {
+ 			return s.insertAccessToken(ctx, signature, request, signer)
+ 		}
diff --git a/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-tokens-before-the-count.patch b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-tokens-before-the-count.patch
new file mode 100644
index 00000000000..0d9629e3dae
--- /dev/null
+++ b/packages/envoy/internal/cipher/oauthstore/testdata/mutants/nats-loss-tokens-before-the-count.patch
@@ -0,0 +1,25 @@
+# nats-loss-tokens-before-the-count: a loss ends the tokens before it waits for the trades that hold its counts, so it misses the tokens that these store.
+# package: ./internal/cipher/oauthstore/
+# must fail: TestATokenInTheMakingEndsWithTheLoss
+--- a/packages/envoy/internal/cipher/oauthstore/losses.go
++++ b/packages/envoy/internal/cipher/oauthstore/losses.go
+@@ -116,9 +116,6 @@
+ 			limited, limitedAt = append(limited, loss.Person), append(limitedAt, loss.RecordedAt)
+ 		}
+ 	}
+-	if err := accesscount.Raise(ctx, tx, counts); err != nil {
+-		return err
+-	}
+ 	// These statements begin after the counts are raised, so each sees the tokens and the grants of
+ 	// every trade that the locks waited for.
+ 	var batch pgx.Batch
+@@ -131,6 +128,9 @@
+ 	}
+ 	if err := tx.SendBatch(ctx, &batch).Close(); err != nil {
+ 		return fmt.Errorf("end what a loss names: %w", err)
++	}
++	if err := accesscount.Raise(ctx, tx, counts); err != nil {
++		return err
+ 	}
+ 	return tx.Commit(ctx)
+ }
diff --git a/packages/envoy/internal/cipher/projectaccess/BUILD.bazel b/packages/envoy/internal/cipher/projectaccess/BUILD.bazel
index 9828eadbc44..aafca9ef91f 100644
--- a/packages/envoy/internal/cipher/projectaccess/BUILD.bazel
+++ b/packages/envoy/internal/cipher/projectaccess/BUILD.bazel
@@ -3,6 +3,7 @@ load("//bazel/go:defs.bzl", "go_library", "go_test")
 go_library(
     name = "projectaccess",
     srcs = [
+        "counts.go",
         "kept.go",
         "mail.go",
         "member.go",
@@ -13,6 +14,7 @@ go_library(
     visibility = ["//packages/envoy:__subpackages__"],
     deps = [
         "//packages/envoy/clock",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/dispatchread",
         "//packages/envoy/internal/cipher/record",
         "//packages/envoy/internal/cipher/store",
@@ -29,6 +31,7 @@ go_test(
     name = "projectaccess_test",
     size = "small",
     srcs = [
+        "counts_test.go",
         "export_test.go",
         "hand_out_test.go",
         "kept_project_test.go",
@@ -44,13 +47,17 @@ go_test(
     services = ["postgres"],
     deps = [
         "//packages/envoy/clock/clocktest",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/dispatchread",
+        "//packages/envoy/internal/cipher/oauthstore",
         "//packages/envoy/internal/cipher/projectaccess/projectaccesstest",
         "//packages/envoy/internal/cipher/store",
         "//packages/envoy/internal/cipher/store/storetest",
+        "//packages/envoy/internal/cipher/wire",
         "//packages/envoy/internal/login/people/rights",
         "//packages/envoy/internal/logtest",
         "//packages/envoy/internal/metrics",
         "//packages/envoy/internal/testwait",
+        "@com_github_google_uuid//:uuid",
     ],
 )
diff --git a/packages/envoy/internal/cipher/projectaccess/counts.go b/packages/envoy/internal/cipher/projectaccess/counts.go
new file mode 100644
index 00000000000..99fe0498b3b
--- /dev/null
+++ b/packages/envoy/internal/cipher/projectaccess/counts.go
@@ -0,0 +1,63 @@
+package projectaccess
+
+import (
+	"context"
+	"maps"
+
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
+)
+
+// uncounted stands for a count that could not be read. No loss ever makes a count this one.
+const uncounted = -1
+
+// counts answers what an answer of Dispatch to a question that is asked now is stamped with: the counts
+// of names from before the question. In a decision they are those that it first read.
+func (c *Client) counts(ctx context.Context, names ...accesscount.Name) accesscount.Counts {
+	if c.kept == nil {
+		return nil
+	}
+	read := func(names []accesscount.Name) (accesscount.Counts, error) {
+		ctx, cancel := context.WithTimeout(ctx, keptReadTimeout)
+		defer cancel()
+		return c.kept.keeper.AccessCounts(ctx, names)
+	}
+	decision := accesscount.From(ctx)
+	var counts accesscount.Counts
+	var err error
+	if decision == nil {
+		counts, err = read(names)
+	} else {
+		counts, err = decision.Counts(names, read)
+	}
+	if err == nil {
+		return counts
+	}
+	if decision != nil {
+		decision.Move()
+	}
+	counts = accesscount.Counts{}
+	for _, name := range names {
+		counts[name] = uncounted
+	}
+	return counts
+}
+
+// basis is what a decision rests on for one question. Outside a decision it is the zero basis.
+type basis struct {
+	decision *accesscount.Seen
+	counts   accesscount.Counts
+}
+
+func (c *Client) basisOf(ctx context.Context, names ...accesscount.Name) basis {
+	decision := accesscount.From(ctx)
+	if decision == nil {
+		return basis{}
+	}
+	return basis{decision: decision, counts: c.counts(ctx, names...)}
+}
+
+// takes says whether the decision can rest on an answer that is stamped with counts. One that refuses
+// gives nothing back that a loss took, so it stands whatever its counts are.
+func (b basis) takes(counts accesscount.Counts, refuses bool) bool {
+	return b.decision == nil || refuses || maps.Equal(counts, b.counts)
+}
diff --git a/packages/envoy/internal/cipher/projectaccess/counts_test.go b/packages/envoy/internal/cipher/projectaccess/counts_test.go
new file mode 100644
index 00000000000..00bb1cccefe
--- /dev/null
+++ b/packages/envoy/internal/cipher/projectaccess/counts_test.go
@@ -0,0 +1,117 @@
+package projectaccess_test
+
+import (
+	"context"
+	"errors"
+	"testing"
+	"time"
+
+	"github.com/google/uuid"
+
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
+	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
+	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
+	"github.com/sjawhar/envoy/internal/cipher/store"
+	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/cipher/wire"
+	"github.com/sjawhar/envoy/internal/testwait"
+)
+
+// loses has the broker of st take the note of loss, recorded a minute ago. It reports a failure without
+// ending the test, since the stand-in calls it too.
+func loses(ctx context.Context, t *testing.T, st *store.Store, loss wire.AccessLoss) {
+	t.Helper()
+	loss.ID, loss.RecordedAt = uuid.NewString(), time.Now().Add(-time.Minute)
+	if err := oauthstore.New(st.Pool).EndLost(ctx, []wire.AccessLoss{loss}); err != nil {
+		t.Errorf("EndLost(%+v): %v", loss, err)
+	}
+}
+
+func TestASharedQuestionCarriesItsOwnCounts(t *testing.T) {
+	t.Parallel()
+	st := storetest.Open(t)
+	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
+	r := keepingClientOf(dispatch, st)
+	ctx := testwait.Context(t)
+	joined := make(chan struct{})
+	projectaccess.SetJoined(r.client, func() { close(joined) })
+	first, second := accesscount.Track(ctx), accesscount.Track(ctx)
+	answered := make(chan error, 1)
+	dispatch.WhileOnItsWay(keptAda, func() {
+		loses(ctx, t, st, wire.AccessLoss{Person: keptAda, Project: "ACME"})
+		go func() {
+			_, err := r.client.MemberKind(second, keptAda)
+			answered <- err
+		}()
+		select {
+		case <-joined:
+		case <-ctx.Done():
+			t.Error("the decision that starts after the loss did not join the question on its way")
+		}
+	})
+	if kind, err := r.client.MemberKind(first, keptAda); err != nil || kind != projectaccess.MemberFull {
+		t.Fatalf("MemberKind in the decision before the loss = %q, %v; want full", kind, err)
+	}
+	if err := testwait.Receive(t, "the answer for the decision that joined", answered); err != nil {
+		t.Fatalf("MemberKind in the decision that joined = %v, want the shared answer", err)
+	}
+	if accesscount.From(first).Moved(nil) {
+		t.Error("the decision that asked the question itself is marked, want its answer to carry the count that it read")
+	}
+	if !accesscount.From(second).Moved(nil) {
+		t.Error("the decision that started after the loss and used the answer from before it is not marked")
+	}
+
+	third := accesscount.Track(ctx)
+	if _, err := r.client.MemberKind(third, keptAda); err != nil || accesscount.From(third).Moved(nil) {
+		t.Errorf("MemberKind in the next decision = %v, marked %t; want an answer and no mark", err, accesscount.From(third).Moved(nil))
+	}
+	if calls := dispatch.Calls(); calls != 2 {
+		t.Errorf("three decisions asked Dispatch %d times, want 2: one shared question, and one after the loss", calls)
+	}
+}
+
+func TestALateFullIsNotRemembered(t *testing.T) {
+	t.Parallel()
+	st := storetest.Open(t)
+	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
+	r := keepingClientOf(dispatch, st)
+	dispatch.WhileOnItsWay(keptAda, func() {
+		loses(context.WithoutCancel(t.Context()), t, st, wire.AccessLoss{Person: keptAda, Limited: true})
+	})
+	r.kindOf(t, keptAda, projectaccess.MemberFull, "whose answer the note overtook")
+	keptKind(t, st, keptAda, projectaccess.MemberRestricted, "an answer from before the note")
+	dispatch.SetDown(true)
+	r.clock.advance(projectaccess.CacheTTL)
+	r.refused(t, keptAda, "while Dispatch is down, after an answer from before the note")
+	if err := projectaccess.ListAllowed(t.Context(), r.client, keptAda, nil); !errors.Is(err, projectaccess.ErrKeptLimited) || errors.Is(err, projectaccess.ErrUnchecked) {
+		t.Fatalf("ListAllowed(%s, no projects) after an answer from before the note = %v; want ErrKeptLimited and not ErrUnchecked, which lets the list pass", keptAda, err)
+	}
+}
+
+// keeperWithoutNone fails to keep that a person is no member.
+type keeperWithoutNone struct{ projectaccess.Keeper }
+
+func (k keeperWithoutNone) KeepPersonAnswer(ctx context.Context, person, kind string, held *bool, asOf time.Time, until *time.Time, count int64) error {
+	if kind == projectaccess.MemberNone {
+		return errors.New("the store takes no answer now")
+	}
+	return k.Keeper.KeepPersonAnswer(ctx, person, kind, held, asOf, until, count)
+}
+
+func TestAKeptRestrictedStandsOverALaterNoneThatIsNotKept(t *testing.T) {
+	t.Parallel()
+	st := storetest.Open(t)
+	dispatch := projectaccesstest.NewServer(t, nil, keptKinds())
+	r := keepingClientOf(dispatch, keeperWithoutNone{st})
+	r.kindOf(t, keptBob, projectaccess.MemberRestricted, "while Dispatch answers")
+	dispatch.SetMemberKind(keptBob, projectaccess.MemberNone)
+	r.clock.advance(projectaccess.CacheTTL)
+	r.kindOf(t, keptBob, projectaccess.MemberNone, "once Dispatch answers none")
+	dispatch.SetDown(true)
+	r.clock.advance(projectaccess.CacheTTL)
+	if err := projectaccess.ListAllowed(t.Context(), r.client, keptBob, nil); !errors.Is(err, projectaccess.ErrKeptLimited) || errors.Is(err, projectaccess.ErrUnchecked) {
+		t.Fatalf("ListAllowed(%s, no projects) with restricted kept and a later none that is not = %v; want ErrKeptLimited and not ErrUnchecked, which lets the list pass", keptBob, err)
+	}
+}
diff --git a/packages/envoy/internal/cipher/projectaccess/hand_out_test.go b/packages/envoy/internal/cipher/projectaccess/hand_out_test.go
index 5e45f3cbe15..ba4d81bb37e 100644
--- a/packages/envoy/internal/cipher/projectaccess/hand_out_test.go
+++ b/packages/envoy/internal/cipher/projectaccess/hand_out_test.go
@@ -14,6 +14,7 @@ import (
 	"testing/synctest"
 	"time"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
 	"github.com/sjawhar/envoy/internal/cipher/store"
@@ -74,7 +75,7 @@ type hangingKeeper struct {
 	began, running, most int
 }
 
-func (k *hangingKeeper) KeepPersonAnswer(ctx context.Context, _, _ string, _ *bool, _ time.Time, _ *time.Time) error {
+func (k *hangingKeeper) KeepPersonAnswer(ctx context.Context, _, _ string, _ *bool, _ time.Time, _ *time.Time, _ int64) error {
 	k.mu.Lock()
 	k.began++
 	k.running++
@@ -87,6 +88,10 @@ func (k *hangingKeeper) KeepPersonAnswer(ctx context.Context, _, _ string, _ *bo
 	return ctx.Err()
 }
 
+func (*hangingKeeper) AccessCounts(context.Context, []accesscount.Name) (accesscount.Counts, error) {
+	return accesscount.Counts{}, nil
+}
+
 func (k *hangingKeeper) KeptMemberKind(context.Context, string) (store.MemberKind, bool, error) {
 	return k.kind, true, nil
 }
@@ -298,13 +303,13 @@ type lateKeeper struct {
 	began, release chan struct{}
 }
 
-func (k *lateKeeper) KeepPersonAnswer(ctx context.Context, person, kind string, held *bool, asOf time.Time, until *time.Time) error {
+func (k *lateKeeper) KeepPersonAnswer(ctx context.Context, person, kind string, held *bool, asOf time.Time, until *time.Time, count int64) error {
 	if asOf.Equal(k.late) {
 		close(k.began)
 		<-k.release
 		ctx = context.WithoutCancel(ctx)
 	}
-	return k.Keeper.KeepPersonAnswer(ctx, person, kind, held, asOf, until)
+	return k.Keeper.KeepPersonAnswer(ctx, person, kind, held, asOf, until, count)
 }
 
 func TestALateWriteDoesNotReplaceANewerAnswer(t *testing.T) {
diff --git a/packages/envoy/internal/cipher/projectaccess/kept.go b/packages/envoy/internal/cipher/projectaccess/kept.go
index 667b94cf124..33dabd3731e 100644
--- a/packages/envoy/internal/cipher/projectaccess/kept.go
+++ b/packages/envoy/internal/cipher/projectaccess/kept.go
@@ -9,6 +9,7 @@ import (
 
 	"golang.org/x/sync/semaphore"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/record"
 	"github.com/sjawhar/envoy/internal/cipher/store"
 	"github.com/sjawhar/envoy/internal/metrics"
@@ -34,7 +35,8 @@ var errKeepsNothing = errors.New("projectaccess: this client keeps no answer of
 var errNotKeptYet = errors.New("projectaccess: no write has kept Dispatch's answer that holds the person yet")
 
 type Keeper interface {
-	KeepPersonAnswer(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time) error
+	AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error)
+	KeepPersonAnswer(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time, count int64) error
 	KeptMemberKind(ctx context.Context, person string) (member store.MemberKind, found bool, err error)
 	PersonStanding(ctx context.Context, person string) (standing store.Standing, found bool, err error)
 	KeepProjectStanding(ctx context.Context, person, project string, standing store.ProjectStanding) error
@@ -134,7 +136,7 @@ func (c *Client) keptKind(ctx context.Context, person string, cause error) (stri
 	c.mu.Unlock()
 	var kept string
 	switch {
-	case remembered && (readErr != nil || !found || !unkept.asOf.Before(member.AsOf)):
+	case remembered && member.Kind != MemberRestricted && (readErr != nil || !found || !unkept.asOf.Before(member.AsOf)):
 		member, kept = store.MemberKind{Kind: unkept.kind, AsOf: unkept.asOf}, keptLabel(unkept.kind)
 	case readErr != nil:
 		kept = keptUnreadable
@@ -163,6 +165,8 @@ func (c *Client) keptKind(ctx context.Context, person string, cause error) (stri
 		return "", fmt.Errorf("%w; the member kind kept for %s is older than %s, the broker's serving bound while Dispatch cannot be asked", cause, person, KeptAnswerTTL)
 	case readErr != nil && kept == keptUnreadable:
 		return "", fmt.Errorf("%w; the member kind kept for %s could not be read either: %v", cause, person, readErr)
+	case kept == keptRestricted:
+		return "", fmt.Errorf("%w: %s: %w", ErrKeptLimited, person, cause)
 	}
 	return "", fmt.Errorf("%w; the member kind kept for %s is %s, and only a kept full is served while Dispatch cannot be asked", cause, person, kept)
 }
@@ -223,14 +227,14 @@ func (c *Client) NotHeldDeadline(until, asOf time.Time) DeadlineState {
 	return DeadlineStands
 }
 
-type personWrite func(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time) error
+type personWrite func(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time, count int64) error
 
-func (k *keeping) keepInTurn(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time) error {
+func (k *keeping) keepInTurn(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time, count int64) error {
 	if err := k.turns.Acquire(ctx, 1); err != nil {
 		return err
 	}
 	defer k.turns.Release(1)
-	return k.keeper.KeepPersonAnswer(ctx, person, memberKind, held, asOf, notHeldUntil)
+	return k.keeper.KeepPersonAnswer(ctx, person, memberKind, held, asOf, notHeldUntil, count)
 }
 
 // AwaitKept returns when each answer that was handed out before its write is stored or its write has failed.
@@ -247,14 +251,14 @@ func (c *Client) AwaitKept(ctx context.Context) error {
 }
 
 func (c *Client) storePerson(ctx context.Context, person string, answer cachedPerson, write personWrite) {
-	if err := c.writePerson(ctx, person, answer, write); err != nil {
+	if err := c.writePerson(ctx, person, answer, write); err != nil && !errors.Is(err, accesscount.ErrMoved) {
 		c.kept.log.Warn(keepFailedMessage, "person", person, "member_kind", answer.kind, "as_of", answer.asOf.UTC().Format(time.RFC3339Nano), "error", err)
 	}
 }
 
 func (c *Client) writePerson(ctx context.Context, person string, answer cachedPerson, write personWrite) error {
 	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keepTimeout)
-	err := write(writeCtx, person, answer.kind, answer.held, answer.asOf, deadline(answer))
+	err := write(writeCtx, person, answer.kind, answer.held, answer.asOf, deadline(answer), answer.counts[accesscount.Person(person)])
 	cancel()
 	c.mu.Lock()
 	c.kept.settleLocked(person, answer, err)
@@ -270,16 +274,22 @@ func deadline(answer cachedPerson) *time.Time {
 	return &until
 }
 
+// settleLocked remembers what an answer refuses where err says that it is not stored. An err of
+// accesscount.ErrMoved says that only what it allows was left out, which is remembered no more.
 func (k *keeping) settleLocked(person string, answer cachedPerson, err error) {
+	overtaken := errors.Is(err, accesscount.ErrMoved)
 	switch remembered, ok := k.unkept[person]; {
 	case err == nil && ok && !remembered.asOf.After(answer.asOf):
 		delete(k.unkept, person)
 	case err != nil && answer.kind != MemberFull && (!ok || answer.asOf.After(remembered.asOf)):
 		k.unkept[person] = unkeptKind{kind: answer.kind, asOf: answer.asOf}
 	}
-	if answer.held == nil {
+	if answer.held == nil || overtaken && !*answer.held {
 		return
 	}
+	if overtaken {
+		err = nil
+	}
 	switch remembered, ok := k.unkeptHeld[person]; {
 	case err != nil && *answer.held && (!ok || answer.asOf.After(remembered.asOf)):
 		k.unkeptHeld[person] = answer
@@ -298,7 +308,11 @@ func (c *Client) keepHeldAgain(ctx context.Context, person string) error {
 	if !remembered {
 		return nil
 	}
-	return c.writePerson(ctx, person, answer, c.kept.keeper.KeepPersonAnswer)
+	err := c.writePerson(ctx, person, answer, c.kept.keeper.KeepPersonAnswer)
+	if errors.Is(err, accesscount.ErrMoved) {
+		return nil
+	}
+	return err
 }
 
 type KeptStanding struct {
diff --git a/packages/envoy/internal/cipher/projectaccess/kept_test.go b/packages/envoy/internal/cipher/projectaccess/kept_test.go
index 4c9ff372622..8a7c1a8d2c7 100644
--- a/packages/envoy/internal/cipher/projectaccess/kept_test.go
+++ b/packages/envoy/internal/cipher/projectaccess/kept_test.go
@@ -163,12 +163,15 @@ func TestAMemberKindReadDispatchDoesNotAnswerIsAnsweredFromTheKeptKind(t *testin
 		t.Fatalf(`broker_member_kind_unchecked_total{kept="full"} after five reads of %s in a minute = %d; want 1`, keptAda, got)
 	}
 
-	for _, refused := range []struct{ person, kept string }{{keptBob, "restricted"}, {keptCarol, "none"}} {
+	for _, refused := range []struct {
+		person, kept string
+		want         error
+	}{{keptBob, "restricted", projectaccess.ErrKeptLimited}, {keptCarol, "none", projectaccess.ErrUnchecked}} {
 		for range 2 {
 			r.refused(t, refused.person, "while Dispatch is down, kept "+refused.kept)
 		}
-		if err := projectaccess.ListAllowed(t.Context(), r.client, refused.person, nil); !errors.Is(err, projectaccess.ErrUnchecked) {
-			t.Fatalf("ListAllowed(%s, no projects) while Dispatch is down, kept %s = %v; want ErrUnchecked, as with no keeper", refused.person, refused.kept, err)
+		if err := projectaccess.ListAllowed(t.Context(), r.client, refused.person, nil); !errors.Is(err, refused.want) || errors.Is(err, projectaccess.ErrUnchecked) != (refused.want == projectaccess.ErrUnchecked) {
+			t.Fatalf("ListAllowed(%s, no projects) while Dispatch is down, kept %s = %v; want %v, and ErrUnchecked, which lets the list pass, only for a kept none", refused.person, refused.kept, err, refused.want)
 		}
 		if got := r.unchecked(t, refused.kept); got != 1 {
 			t.Fatalf(`broker_member_kind_unchecked_total{kept=%q} after reading %s five times in a minute = %d; want 1`, refused.kept, refused.person, got)
diff --git a/packages/envoy/internal/cipher/projectaccess/person.go b/packages/envoy/internal/cipher/projectaccess/person.go
index ade6d99da52..c6cea9e3a50 100644
--- a/packages/envoy/internal/cipher/projectaccess/person.go
+++ b/packages/envoy/internal/cipher/projectaccess/person.go
@@ -8,6 +8,7 @@ import (
 	"net/url"
 	"time"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/record"
 )
 
@@ -21,11 +22,19 @@ func (c *Client) failureTTL() time.Duration {
 }
 
 type cachedPerson struct {
-	kind  string
-	held  *bool
-	asOf  time.Time
-	until time.Time
-	at    time.Time
+	kind   string
+	held   *bool
+	asOf   time.Time
+	until  time.Time
+	at     time.Time
+	counts accesscount.Counts
+}
+
+// personUse is what one reader takes from a person's answer: how long an answer is young, and whether it
+// refuses the person what the reader asks for.
+type personUse struct {
+	keep    func(cachedPerson) time.Duration
+	refuses func(cachedPerson) bool
 }
 
 type failedRead struct {
@@ -58,11 +67,14 @@ func (c *Client) MemberKind(ctx context.Context, person string) (string, error)
 	if person == "" {
 		return "", errors.New("projectaccess: a member kind is asked of a person, and none was named")
 	}
-	answer, err := c.personAnswer(ctx, person, func(cached cachedPerson) time.Duration {
-		if !knownKind(cached.kind) {
-			return c.failureTTL()
-		}
-		return CacheTTL
+	answer, err := c.personAnswer(ctx, person, personUse{
+		keep: func(cached cachedPerson) time.Duration {
+			if !knownKind(cached.kind) {
+				return c.failureTTL()
+			}
+			return CacheTTL
+		},
+		refuses: func(answer cachedPerson) bool { return answer.kind == MemberRestricted },
 	})
 	if err != nil {
 		if c.kept != nil && Unanswered(err) {
@@ -98,7 +110,10 @@ func (c *Client) Person(ctx context.Context, person string) (PersonAnswer, error
 	if person == "" {
 		return PersonAnswer{}, errors.New("projectaccess: a person's answer is asked of a person, and none was named")
 	}
-	answer, err := c.personAnswer(ctx, person, func(cachedPerson) time.Duration { return CacheTTL })
+	answer, err := c.personAnswer(ctx, person, personUse{
+		keep:    func(cachedPerson) time.Duration { return CacheTTL },
+		refuses: func(answer cachedPerson) bool { return answer.held != nil && *answer.held },
+	})
 	switch {
 	case err != nil:
 		return PersonAnswer{}, err
@@ -114,12 +129,13 @@ func (c *Client) Person(ctx context.Context, person string) (PersonAnswer, error
 	return read, nil
 }
 
-func (c *Client) personAnswer(ctx context.Context, person string, keep func(cachedPerson) time.Duration) (cachedPerson, error) {
+func (c *Client) personAnswer(ctx context.Context, person string, use personUse) (cachedPerson, error) {
+	basis := c.basisOf(ctx, accesscount.Person(person))
 	if isAskedNow(ctx) {
-		return c.personAnswerNow(ctx, person, keep)
+		return c.personAnswerNow(ctx, person, use, basis)
 	}
 	c.mu.Lock()
-	if cached, ok := c.people[person]; ok && c.now().Sub(cached.at) < keep(cached) {
+	if cached, ok := c.people[person]; ok && c.now().Sub(cached.at) < use.keep(cached) && basis.takes(cached.counts, use.refuses(cached)) {
 		c.mu.Unlock()
 		return cached, nil
 	}
@@ -149,20 +165,23 @@ func (c *Client) personAnswer(ctx context.Context, person string, keep func(cach
 	}
 	select {
 	case <-flight.done:
+		if flight.err == nil && !basis.takes(flight.answer.counts, use.refuses(flight.answer)) {
+			basis.decision.Move()
+		}
 		return flight.answer, flight.err
 	case <-ctx.Done():
 		return cachedPerson{}, fmt.Errorf("projectaccess: ask dispatch about %s: %w", person, ctx.Err())
 	}
 }
 
-func (c *Client) personAnswerNow(ctx context.Context, person string, keep func(cachedPerson) time.Duration) (cachedPerson, error) {
+func (c *Client) personAnswerNow(ctx context.Context, person string, use personUse, basis basis) (cachedPerson, error) {
 	c.mu.Lock()
-	if cached, ok := c.people[person]; ok && !fresh(ctx) && c.now().Sub(cached.at) < keep(cached) {
+	if cached, ok := c.people[person]; ok && !fresh(ctx) && c.now().Sub(cached.at) < use.keep(cached) && basis.takes(cached.counts, use.refuses(cached)) {
 		c.mu.Unlock()
 		return cached, nil
 	}
 	c.mu.Unlock()
-	answer, err := c.readPerson(ctx, person, c.now())
+	answer, err := c.readPerson(ctx, person)
 	if err != nil && ctx.Err() != nil {
 		return cachedPerson{}, err
 	}
@@ -176,7 +195,7 @@ func (c *Client) personAnswerNow(ctx context.Context, person string, keep func(c
 }
 
 func (c *Client) askPerson(ctx context.Context, person string, flight *personFlight) {
-	answer, err := c.readPerson(ctx, person, c.now())
+	answer, err := c.readPerson(ctx, person)
 	if err == nil {
 		c.keepPerson(ctx, person, answer)
 	}
@@ -204,7 +223,9 @@ func (c *Client) settleLocked(person string, answer cachedPerson, err error) {
 	}
 }
 
-func (c *Client) readPerson(ctx context.Context, person string, asked time.Time) (cachedPerson, error) {
+func (c *Client) readPerson(ctx context.Context, person string) (cachedPerson, error) {
+	counts := c.counts(ctx, accesscount.Person(person))
+	asked := c.now()
 	var answer struct {
 		MemberKind   string    `json:"member_kind"`
 		Held         *bool     `json:"held"`
@@ -218,5 +239,5 @@ func (c *Client) readPerson(ctx context.Context, person string, asked time.Time)
 	if status == http.StatusNotFound {
 		return cachedPerson{}, fmt.Errorf("projectaccess: dispatch answered %d with no answer for %s", status, person)
 	}
-	return cachedPerson{kind: answer.MemberKind, held: answer.Held, asOf: answer.AsOf, until: answer.NotHeldUntil, at: asked}, nil
+	return cachedPerson{kind: answer.MemberKind, held: answer.Held, asOf: answer.AsOf, until: answer.NotHeldUntil, at: asked, counts: counts}, nil
 }
diff --git a/packages/envoy/internal/cipher/projectaccess/projectaccess.go b/packages/envoy/internal/cipher/projectaccess/projectaccess.go
index 2ba9dade6f0..8a076948a9c 100644
--- a/packages/envoy/internal/cipher/projectaccess/projectaccess.go
+++ b/packages/envoy/internal/cipher/projectaccess/projectaccess.go
@@ -12,6 +12,7 @@ import (
 	"time"
 
 	"github.com/sjawhar/envoy/clock"
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
 	"github.com/sjawhar/envoy/internal/cipher/record"
 	"github.com/sjawhar/envoy/internal/ciphertoken"
@@ -72,6 +73,7 @@ var (
 	ErrUnknownMemberKind = errors.New("projectaccess: dispatch answered a member kind this broker does not know")
 	ErrUnknownVisibility = errors.New("projectaccess: dispatch answered a project visibility this broker does not know")
 	ErrUnchecked         = errors.New("projectaccess: dispatch could not be asked, so the empty list is allowed unchecked")
+	ErrKeptLimited       = errors.New("projectaccess: dispatch could not be asked, and last answered that the person is a restricted member")
 	ErrNoHeldField       = errors.New("projectaccess: dispatch's answer for a person names no held")
 	errUnavailable       = errors.New("projectaccess: dispatch is unavailable")
 	errStillAsking       = errors.New("projectaccess: dispatch has not answered a call already in flight")
@@ -229,6 +231,15 @@ type cachedAnswer struct {
 	answer          Answer
 	projectNotFound bool
 	at              time.Time
+	counts          accesscount.Counts
+}
+
+func (key accessKey) names() []accesscount.Name {
+	names := []accesscount.Name{accesscount.Project(key.project)}
+	if key.person != "" {
+		names = append(names, accesscount.Person(key.person))
+	}
+	return names
 }
 
 func New(baseURL string, account ciphertoken.Account, httpClient *http.Client) *Client {
@@ -270,7 +281,8 @@ func isAskedNow(ctx context.Context) bool {
 
 func (c *Client) Access(ctx context.Context, project, person string) (Answer, error) {
 	key := accessKey{project: project, person: record.CanonicalLogin(person)}
-	if cached, ok := c.cachedAnswer(key); ok && !fresh(ctx) {
+	basis := c.basisOf(ctx, key.names()...)
+	if cached, ok := c.cachedAnswer(key); ok && !fresh(ctx) && basis.takes(cached.counts, !cached.answer.Visible) {
 		if cached.projectNotFound {
 			return Answer{}, &ProjectNotFoundError{Project: project, AskedAt: cached.at}
 		}
@@ -280,6 +292,7 @@ func (c *Client) Access(ctx context.Context, project, person string) (Answer, er
 	if key.person != "" {
 		query.Set("person", key.person)
 	}
+	counts := c.counts(ctx, key.names()...)
 	asked := c.now()
 	var wire struct {
 		Answer
@@ -293,7 +306,7 @@ func (c *Client) Access(ctx context.Context, project, person string) (Answer, er
 		return Answer{}, err
 	case status == http.StatusNotFound:
 		c.keepProject(ctx, key, Answer{}, true, asked)
-		c.keepAnswer(key, cachedAnswer{projectNotFound: true, at: asked})
+		c.keepAnswer(key, cachedAnswer{projectNotFound: true, at: asked, counts: counts})
 		return Answer{}, &ProjectNotFoundError{Project: project, AskedAt: asked}
 	}
 	answer := wire.Answer
@@ -305,7 +318,7 @@ func (c *Client) Access(ctx context.Context, project, person string) (Answer, er
 	}
 	answer.AskedAt = asked
 	c.keepProject(ctx, key, answer, false, asked)
-	c.keepAnswer(key, cachedAnswer{answer: answer, at: asked})
+	c.keepAnswer(key, cachedAnswer{answer: answer, at: asked, counts: counts})
 	return answer, nil
 }
 
@@ -482,7 +495,7 @@ func ListAllowed(ctx context.Context, a Access, person string, projects []string
 	}
 	kind, err := a.MemberKind(AskedNow(ctx), person)
 	switch {
-	case errors.Is(err, dispatchread.ErrBrokerRefused), errors.Is(err, ErrUnknownMemberKind):
+	case errors.Is(err, dispatchread.ErrBrokerRefused), errors.Is(err, ErrUnknownMemberKind), errors.Is(err, ErrKeptLimited):
 		return err
 	case err != nil:
 		return fmt.Errorf("%w: %w", ErrUnchecked, err)
diff --git a/packages/envoy/internal/cipher/projectaccess/projectaccesstest/projectaccesstest.go b/packages/envoy/internal/cipher/projectaccess/projectaccesstest/projectaccesstest.go
index 63c61d0ce7a..3374b949cd4 100644
--- a/packages/envoy/internal/cipher/projectaccess/projectaccesstest/projectaccesstest.go
+++ b/packages/envoy/internal/cipher/projectaccess/projectaccesstest/projectaccesstest.go
@@ -4,6 +4,7 @@ import (
 	"crypto/rand"
 	"encoding/hex"
 	"encoding/json"
+	"maps"
 	"net/http"
 	"net/http/httptest"
 	"slices"
@@ -51,6 +52,7 @@ type Server struct {
 	held         map[string]bool
 	until        map[string]time.Time
 	asOf         time.Time
+	on           map[string]func()
 }
 
 type rawAnswer struct {
@@ -83,6 +85,7 @@ func newServer(t testing.TB, rows map[string]Row, people map[string]string, rele
 	s := &Server{
 		Token: "dispatch-access-" + hex.EncodeToString(bearer[:]), released: released,
 		rows: map[string]Row{}, people: map[string]string{}, held: map[string]bool{}, until: map[string]time.Time{},
+		on: map[string]func(){},
 	}
 	for key, row := range rows {
 		row.Listed, row.Repositories, row.Resolved = slices.Clone(row.Listed), slices.Clone(row.Repositories), slices.Clone(row.Resolved)
@@ -149,6 +152,26 @@ func (s *Server) SetStall(d time.Duration) {
 	s.stall = d
 }
 
+// WhileOnItsWay has run called once, when the stand-in has made its next answer about about, a project's
+// key or a person's address, and before it sends it.
+func (s *Server) WhileOnItsWay(about string, run func()) {
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	s.on[about] = run
+}
+
+func (s *Server) takeOnItsWay(r *http.Request) func() {
+	about := r.URL.Query().Get("person")
+	if key, project := strings.CutPrefix(r.URL.Path, membershipPrefix); project {
+		about = strings.TrimSuffix(key, membershipSuffix)
+	}
+	s.mu.Lock()
+	defer s.mu.Unlock()
+	run := s.on[about]
+	delete(s.on, about)
+	return run
+}
+
 func (s *Server) SetHeld(person string, held bool) {
 	s.mu.Lock()
 	defer s.mu.Unlock()
@@ -188,6 +211,20 @@ func (s *Server) SetRow(key string, row Row) {
 }
 
 func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
+	run := s.takeOnItsWay(r)
+	if run == nil {
+		s.answerTo(w, r)
+		return
+	}
+	made := httptest.NewRecorder()
+	s.answerTo(made, r)
+	run()
+	maps.Copy(w.Header(), made.Header())
+	w.WriteHeader(made.Code)
+	_, _ = made.Body.WriteTo(w)
+}
+
+func (s *Server) answerTo(w http.ResponseWriter, r *http.Request) {
 	path := r.URL.Path
 	if key, old := strings.CutPrefix(path, releasedProjectPrefix); old && s.released {
 		path = membershipPrefix + key + membershipSuffix
diff --git a/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-counts-of-the-request.patch b/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-counts-of-the-request.patch
new file mode 100644
index 00000000000..dde9ef7ec1e
--- /dev/null
+++ b/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-counts-of-the-request.patch
@@ -0,0 +1,14 @@
+# nats-loss-counts-of-the-request: a decision that waits for another one's question takes the answer with that one's counts.
+# package: ./internal/cipher/projectaccess/
+# must fail: TestASharedQuestionCarriesItsOwnCounts
+--- a/packages/envoy/internal/cipher/projectaccess/person.go
++++ b/packages/envoy/internal/cipher/projectaccess/person.go
+@@ -165,7 +165,7 @@
+ 	}
+ 	select {
+ 	case <-flight.done:
+-		if flight.err == nil && !basis.takes(flight.answer.counts, use.refuses(flight.answer)) {
++		if flight.err == nil && !joined && !basis.takes(flight.answer.counts, use.refuses(flight.answer)) {
+ 			basis.decision.Move()
+ 		}
+ 		return flight.answer, flight.err
diff --git a/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-kept-limited-is-unchecked.patch b/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-kept-limited-is-unchecked.patch
new file mode 100644
index 00000000000..bc4613dc520
--- /dev/null
+++ b/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-kept-limited-is-unchecked.patch
@@ -0,0 +1,14 @@
+# nats-loss-kept-limited-is-unchecked: while Dispatch is away, a member who is kept as restricted is taken for one of whom nothing is kept.
+# package: ./internal/cipher/projectaccess/
+# must fail: TestAMemberKindReadDispatchDoesNotAnswerIsAnsweredFromTheKeptKind
+--- a/packages/envoy/internal/cipher/projectaccess/projectaccess.go
++++ b/packages/envoy/internal/cipher/projectaccess/projectaccess.go
+@@ -495,7 +495,7 @@
+ 	}
+ 	kind, err := a.MemberKind(AskedNow(ctx), person)
+ 	switch {
+-	case errors.Is(err, dispatchread.ErrBrokerRefused), errors.Is(err, ErrUnknownMemberKind), errors.Is(err, ErrKeptLimited):
++	case errors.Is(err, dispatchread.ErrBrokerRefused), errors.Is(err, ErrUnknownMemberKind):
+ 		return err
+ 	case err != nil:
+ 		return fmt.Errorf("%w: %w", ErrUnchecked, err)
diff --git a/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-late-kind-stored.patch b/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-late-kind-stored.patch
new file mode 100644
index 00000000000..13bdb3c2f66
--- /dev/null
+++ b/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-late-kind-stored.patch
@@ -0,0 +1,14 @@
+# nats-loss-late-kind-stored: an answer that a loss overtook is kept, so a limited member is kept as a full one.
+# package: ./internal/cipher/store/
+# must fail: TestALateFullIsNotKept
+--- a/packages/envoy/internal/cipher/store/person_standing.go
++++ b/packages/envoy/internal/cipher/store/person_standing.go
+@@ -35,7 +35,7 @@
+ 		if err != nil {
+ 			return err
+ 		}
+-		moved := now[name] != count
++		moved := now[name] < count
+ 		if moved && memberKind != "restricted" {
+ 			overtaken = true
+ 		} else if _, err := tx.Exec(ctx, keepMemberKindSQL, person, memberKind, asOf); err != nil {
diff --git a/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-unkept-kind-over-a-kept-restricted.patch b/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-unkept-kind-over-a-kept-restricted.patch
new file mode 100644
index 00000000000..97fdc77e3eb
--- /dev/null
+++ b/packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-loss-unkept-kind-over-a-kept-restricted.patch
@@ -0,0 +1,14 @@
+# nats-loss-unkept-kind-over-a-kept-restricted: an answer that the broker could not keep stands over a kept restricted, so a limited member counts as something else.
+# package: ./internal/cipher/projectaccess/
+# must fail: TestAKeptRestrictedStandsOverALaterNoneThatIsNotKept
+--- a/packages/envoy/internal/cipher/projectaccess/kept.go
++++ b/packages/envoy/internal/cipher/projectaccess/kept.go
+@@ -136,7 +136,7 @@
+ 	c.mu.Unlock()
+ 	var kept string
+ 	switch {
+-	case remembered && member.Kind != MemberRestricted && (readErr != nil || !found || !unkept.asOf.Before(member.AsOf)):
++	case remembered && (readErr != nil || !found || !unkept.asOf.Before(member.AsOf)):
+ 		member, kept = store.MemberKind{Kind: unkept.kind, AsOf: unkept.asOf}, keptLabel(unkept.kind)
+ 	case readErr != nil:
+ 		kept = keptUnreadable
diff --git a/packages/envoy/internal/cipher/proxy/BUILD.bazel b/packages/envoy/internal/cipher/proxy/BUILD.bazel
index 82669a99fcf..11c838d6bba 100644
--- a/packages/envoy/internal/cipher/proxy/BUILD.bazel
+++ b/packages/envoy/internal/cipher/proxy/BUILD.bazel
@@ -137,6 +137,7 @@ go_test(
         "//packages/envoy/clock",
         "//packages/envoy/clock/clocktest",
         "//packages/envoy/internal/alonetest",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/answer",
         "//packages/envoy/internal/cipher/ciphertest",
         "//packages/envoy/internal/cipher/enroll",
diff --git a/packages/envoy/internal/cipher/proxy/grant_read_bound_test.go b/packages/envoy/internal/cipher/proxy/grant_read_bound_test.go
index 11cf47d046b..d887c183289 100644
--- a/packages/envoy/internal/cipher/proxy/grant_read_bound_test.go
+++ b/packages/envoy/internal/cipher/proxy/grant_read_bound_test.go
@@ -15,6 +15,7 @@ import (
 	"testing"
 	"time"
 
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 	"github.com/sjawhar/envoy/internal/cipher/answer"
 	"github.com/sjawhar/envoy/internal/cipher/hold"
 	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
@@ -80,10 +81,14 @@ func (k *stalledKeeper) PersonStanding(ctx context.Context, _ string) (store.Sta
 	return store.Standing{}, false, fmt.Errorf("store: read person_standing: %w", ctx.Err())
 }
 
-func (*stalledKeeper) KeepPersonAnswer(context.Context, string, string, *bool, time.Time, *time.Time) error {
+func (*stalledKeeper) KeepPersonAnswer(context.Context, string, string, *bool, time.Time, *time.Time, int64) error {
 	return nil
 }
 
+func (*stalledKeeper) AccessCounts(context.Context, []accesscount.Name) (accesscount.Counts, error) {
+	return accesscount.Counts{}, nil
+}
+
 func (*stalledKeeper) KeptMemberKind(context.Context, string) (store.MemberKind, bool, error) {
 	return store.MemberKind{}, false, nil
 }
diff --git a/packages/envoy/internal/cipher/proxy/held_test.go b/packages/envoy/internal/cipher/proxy/held_test.go
index 16fa55f4ca5..8e462dcbf62 100644
--- a/packages/envoy/internal/cipher/proxy/held_test.go
+++ b/packages/envoy/internal/cipher/proxy/held_test.go
@@ -603,7 +603,7 @@ func TestHeldAirlockCarriedCallWhileDispatchIsDown(t *testing.T) {
 		bob := h.openSide(t, "bob", bobPlaceholder, bobValue, bobGrantID)
 
 		h.dispatchDown(t)
-		if err := h.store.KeepPersonAnswer(context.Background(), heldPerson, projectaccess.MemberFull, new(true), time.Now(), nil); err != nil {
+		if err := h.store.KeepPersonAnswer(context.Background(), heldPerson, projectaccess.MemberFull, new(true), time.Now(), nil, 0); err != nil {
 			t.Fatalf("keep a held answer of %s: %v", heldPerson, err)
 		}
 		h.passThirtySeconds()
diff --git a/packages/envoy/internal/cipher/requests/bounded_reads_test.go b/packages/envoy/internal/cipher/requests/bounded_reads_test.go
index 60917a707bf..d5dcd0e7a71 100644
--- a/packages/envoy/internal/cipher/requests/bounded_reads_test.go
+++ b/packages/envoy/internal/cipher/requests/bounded_reads_test.go
@@ -65,7 +65,7 @@ func TestARevokeByALoginTheGrantDoesNotNameEndsItWhileDispatchHangs(t *testing.T
 	m, _, _ := newJudgeFixture(t)
 	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())
 	grantID := judgedGrant(t, m, pod, podKey, 600, "SHARED_KEY")
-	if err := m.Store.KeepPersonAnswer(t.Context(), insider, projectaccess.MemberFull, new(false), time.Now().Add(-time.Minute), nil); err != nil {
+	if err := m.Store.KeepPersonAnswer(t.Context(), insider, projectaccess.MemberFull, new(false), time.Now().Add(-time.Minute), nil, 0); err != nil {
 		t.Fatalf("keep %s as a full member who is not held: %v", insider, err)
 	}
 	keepProject(t, m.Store, insider, "INFRA", projectaccess.VisibilityPrivate)
diff --git a/packages/envoy/internal/cipher/requests/minted.go b/packages/envoy/internal/cipher/requests/minted.go
index f633ce4a437..ee20d085222 100644
--- a/packages/envoy/internal/cipher/requests/minted.go
+++ b/packages/envoy/internal/cipher/requests/minted.go
@@ -19,7 +19,9 @@ type MintedGrants interface {
 }
 
 // MintedTokens mints a minted grant's access token for this broker pod, bound to the pod key whose
-// RFC 7638 thumbprint jkt is, and ending with the grant. *oauth.Provider is one.
+// RFC 7638 thumbprint jkt is, and ending with the grant. It answers
+// oauthstore.ErrMintedGrantNotLive for a grant that has ended since it was read. *oauth.Provider is
+// one.
 type MintedTokens interface {
 	MintGrantToken(ctx context.Context, grant oauthstore.MintedGrant, jkt string) (string, error)
 }
@@ -172,6 +174,9 @@ func (m *Machine) mintedValues(ctx context.Context, kind *MintedKind, id string)
 		return nil, "", err
 	}
 	token, err := m.MintedTokens.MintGrantToken(ctx, grant, m.MintedKey)
+	if errors.Is(err, oauthstore.ErrMintedGrantNotLive) {
+		return nil, "", ErrGrantNotLive
+	}
 	if err != nil {
 		return nil, "", err
 	}
diff --git a/packages/envoy/internal/cipher/store/BUILD.bazel b/packages/envoy/internal/cipher/store/BUILD.bazel
index 0e5462b6387..358cff329d0 100644
--- a/packages/envoy/internal/cipher/store/BUILD.bazel
+++ b/packages/envoy/internal/cipher/store/BUILD.bazel
@@ -25,6 +25,7 @@ go_library(
     visibility = ["//packages/envoy:__subpackages__"],
     deps = [
         "//packages/envoy/clock",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/oauthstore",
         "//packages/envoy/internal/cipher/oauthwire",
         "//packages/envoy/internal/cipher/policyrev",
@@ -77,10 +78,13 @@ go_test(
     deps = [
         "//packages/envoy/clock",
         "//packages/envoy/clock/clocktest",
+        "//packages/envoy/internal/cipher/accesscount",
         "//packages/envoy/internal/cipher/identity/google",
+        "//packages/envoy/internal/cipher/oauthstore",
         "//packages/envoy/internal/cipher/oauthwire",
         "//packages/envoy/internal/cipher/policyrev",
         "//packages/envoy/internal/cipher/store/storetest",
+        "//packages/envoy/internal/cipher/wire",
         "//packages/envoy/internal/oidc",
         "//packages/envoy/internal/pgmigrate",
         "//packages/envoy/internal/pgmigrate/pgmigratetest",
diff --git a/packages/envoy/internal/cipher/store/migrations/0079_access_losses.up.sql b/packages/envoy/internal/cipher/store/migrations/0079_access_losses.up.sql
new file mode 100644
index 00000000000..dc894585e34
--- /dev/null
+++ b/packages/envoy/internal/cipher/store/migrations/0079_access_losses.up.sql
@@ -0,0 +1,18 @@
+-- access_counts holds how often each person and each project lost access, as Dispatch tells the broker
+-- (internal/cipher/accesscount). A person's name is a login as record.CanonicalLogin spells it. A name
+-- without a row has the count 0.
+create table access_counts (
+  kind text not null check (kind in ('person', 'project')),
+  name text not null,
+  count bigint not null default 0,
+  primary key (kind, name)
+);
+-- access_losses holds the id of each loss that Dispatch told, so that a loss that is told again ends
+-- nothing. tokens are the request ids of the tokens that it named and whose connections at the hub no
+-- copy of the broker has asked yet to be cut.
+create table access_losses (
+  id uuid primary key,
+  tokens text[] not null default '{}',
+  expires_at timestamptz not null default now() + interval '1 day'
+);
+create index access_losses_expires on access_losses (expires_at);
diff --git a/packages/envoy/internal/cipher/store/person_signin.go b/packages/envoy/internal/cipher/store/person_signin.go
index 5d91417e55a..a0e2a1e0c76 100644
--- a/packages/envoy/internal/cipher/store/person_signin.go
+++ b/packages/envoy/internal/cipher/store/person_signin.go
@@ -111,8 +111,7 @@ func RecordPersonSignIn(ctx context.Context, tx pgx.Tx, in SignInTrade) (SignInS
 	return SignInState{}, ErrSignInSubjectChanged
 }
 
-const endSignInTokensSQL = `update oauth_access_tokens set active = false
-	where active and (request #>> '{session,extra,person}', request #>> '{session,jwk_thumbprint}') = ($1, $2)`
+var endSignInTokensSQL = oauthstore.EndTokensSQL(`(request #>> '{session,extra,person}', request #>> '{session,jwk_thumbprint}') = ($1, $2)`)
 
 func (s *Store) PersonSignIns(ctx context.Context, person string) ([]PersonSignIn, error) {
 	rows, err := s.Pool.Query(ctx, `select id::text, person, thumbprint, machine_account, created_at, last_used_at, approve
diff --git a/packages/envoy/internal/cipher/store/person_standing.go b/packages/envoy/internal/cipher/store/person_standing.go
index 86ca7ece98d..5a618c06d56 100644
--- a/packages/envoy/internal/cipher/store/person_standing.go
+++ b/packages/envoy/internal/cipher/store/person_standing.go
@@ -6,6 +6,8 @@ import (
 	"time"
 
 	"github.com/jackc/pgx/v5"
+
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
 )
 
 const keepMemberKindSQL = `insert into person_member_kind (person, member_kind, as_of) values ($1, nullif($2, ''), $3)
@@ -16,18 +18,43 @@ const keepPersonStandingSQL = `insert into person_standing (person, held, answer
 	on conflict (person) do update set held = excluded.held, answered_at = excluded.answered_at, not_held_until = excluded.not_held_until
 	where person_standing.answered_at < excluded.answered_at`
 
-func (s *Store) KeepPersonAnswer(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time) error {
-	if held == nil {
-		_, err := s.Pool.Exec(ctx, keepMemberKindSQL, person, memberKind, asOf)
-		return err
-	}
-	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
-		if _, err := tx.Exec(ctx, keepMemberKindSQL, person, memberKind, asOf); err != nil {
+// AccessCounts are the counts of names at this moment (accesscount.Read).
+func (s *Store) AccessCounts(ctx context.Context, names []accesscount.Name) (accesscount.Counts, error) {
+	return accesscount.Read(ctx, s.Pool, names...)
+}
+
+// KeepPersonAnswer keeps Dispatch's answer for person, which was asked for when the person's count was
+// count. What the answer allows it keeps only while the count still is that one: a loss can have
+// written person_member_kind since. Where it leaves that part out it answers accesscount.ErrMoved, and
+// has kept the rest.
+func (s *Store) KeepPersonAnswer(ctx context.Context, person, memberKind string, held *bool, asOf time.Time, notHeldUntil *time.Time, count int64) error {
+	overtaken := false
+	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
+		name := accesscount.Person(person)
+		now, err := accesscount.Share(ctx, tx, []accesscount.Name{name})
+		if err != nil {
 			return err
 		}
-		_, err := tx.Exec(ctx, keepPersonStandingSQL, person, *held, asOf, notHeldUntil)
+		moved := now[name] != count
+		if moved && memberKind != "restricted" {
+			overtaken = true
+		} else if _, err := tx.Exec(ctx, keepMemberKindSQL, person, memberKind, asOf); err != nil {
+			return err
+		}
+		if held == nil {
+			return nil
+		}
+		if moved && !*held {
+			overtaken = true
+			return nil
+		}
+		_, err = tx.Exec(ctx, keepPersonStandingSQL, person, *held, asOf, notHeldUntil)
 		return err
 	})
+	if err == nil && overtaken {
+		return accesscount.ErrMoved
+	}
+	return err
 }
 
 type MemberKind struct {
diff --git a/packages/envoy/internal/cipher/store/person_standing_test.go b/packages/envoy/internal/cipher/store/person_standing_test.go
index d565676dd7d..b890b0d4076 100644
--- a/packages/envoy/internal/cipher/store/person_standing_test.go
+++ b/packages/envoy/internal/cipher/store/person_standing_test.go
@@ -2,11 +2,17 @@ package store_test
 
 import (
 	"context"
+	"errors"
 	"testing"
 	"time"
 
+	"github.com/google/uuid"
+
+	"github.com/sjawhar/envoy/internal/cipher/accesscount"
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
 	"github.com/sjawhar/envoy/internal/cipher/store"
 	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
+	"github.com/sjawhar/envoy/internal/cipher/wire"
 )
 
 var (
@@ -34,17 +40,17 @@ func TestPersonStandingKeepsTheLaterAnswerOfACanonicalLogin(t *testing.T) {
 		held *bool
 		asOf time.Time
 	}{{answerHeld, t2}, {answerNotHeld, t1}} {
-		if err := st.KeepPersonAnswer(ctx, ada, "full", write.held, write.asOf, nil); err != nil {
+		if err := st.KeepPersonAnswer(ctx, ada, "full", write.held, write.asOf, nil, 0); err != nil {
 			t.Fatalf("KeepPersonAnswer(ada, %t, %v): %v", *write.held, write.asOf, err)
 		}
 	}
 	read(true, t2, "a held answer as of t2, then a not-held one as of t1")
-	if err := st.KeepPersonAnswer(ctx, ada, "full", answerNotHeld, t3, nil); err != nil {
+	if err := st.KeepPersonAnswer(ctx, ada, "full", answerNotHeld, t3, nil, 0); err != nil {
 		t.Fatal(err)
 	}
 	read(false, t3, "a not-held answer as of t3")
 	for _, spelled := range []string{"Ada@example.com", " ada@example.com", "ada@example.com ", ""} {
-		if err := st.KeepPersonAnswer(ctx, spelled, "full", answerHeld, t3, nil); !isCheckViolation(err) {
+		if err := st.KeepPersonAnswer(ctx, spelled, "full", answerHeld, t3, nil, 0); !isCheckViolation(err) {
 			t.Errorf("KeepPersonAnswer(%q) = %v, want the tables' checks to refuse a login not spelled canonically", spelled, err)
 		}
 	}
@@ -72,7 +78,7 @@ func TestPersonStandingKeepsTheDeadlineWithItsAnswer(t *testing.T) {
 		{answerNotHeld, t3, deadline(t3), false, t3, deadline(t3), "a not-held answer as of t3 with its deadline"},
 		{answerNotHeld, t4, nil, false, t4, nil, "a not-held answer as of t4 naming no deadline"},
 	} {
-		if err := st.KeepPersonAnswer(ctx, ada, "full", step.held, step.asOf, step.until); err != nil {
+		if err := st.KeepPersonAnswer(ctx, ada, "full", step.held, step.asOf, step.until, 0); err != nil {
 			t.Fatalf("KeepPersonAnswer for %s: %v", step.write, err)
 		}
 		standing, found, err := st.PersonStanding(ctx, ada)
@@ -109,7 +115,7 @@ func TestMemberKindKeepsTheLaterAnswer(t *testing.T) {
 		{"full", answerHeld, t4, "full", t4, "a full answer as of t4"},
 		{"guest-of-honour", answerNotHeld, t5, "guest-of-honour", t5, "an answer as of t5 naming a kind this broker does not know"},
 	} {
-		if err := st.KeepPersonAnswer(ctx, ada, step.kind, step.held, step.asOf, nil); err != nil {
+		if err := st.KeepPersonAnswer(ctx, ada, step.kind, step.held, step.asOf, nil, 0); err != nil {
 			t.Fatalf("KeepPersonAnswer for %s: %v", step.write, err)
 		}
 		member, found, err := st.KeptMemberKind(ctx, ada)
@@ -118,7 +124,7 @@ func TestMemberKindKeepsTheLaterAnswer(t *testing.T) {
 		}
 	}
 	for _, spelled := range []string{"Ada@example.com", " ada@example.com", "ada@example.com ", ""} {
-		if err := st.KeepPersonAnswer(ctx, spelled, "full", nil, t5, nil); !isCheckViolation(err) {
+		if err := st.KeepPersonAnswer(ctx, spelled, "full", nil, t5, nil, 0); !isCheckViolation(err) {
 			t.Errorf("KeepPersonAnswer(%q) of its kind alone = %v, want the table's check to refuse a login not spelled canonically", spelled, err)
 		}
 	}
@@ -140,16 +146,16 @@ func TestKeepPersonAnswerWritesBothRowsOrNeither(t *testing.T) {
 				after, member, kindFound, kindErr, standing, heldFound, heldErr, wantKind, wantKindAsOf, wantHeld, wantHeldAsOf)
 		}
 	}
-	if err := st.KeepPersonAnswer(ctx, ada, "full", answerNotHeld, t1, nil); err != nil {
+	if err := st.KeepPersonAnswer(ctx, ada, "full", answerNotHeld, t1, nil, 0); err != nil {
 		t.Fatal(err)
 	}
 	rows("full", t1, false, t1, "a full, not-held answer as of t1")
-	if err := st.KeepPersonAnswer(ctx, ada, "full", nil, t2, nil); err != nil {
+	if err := st.KeepPersonAnswer(ctx, ada, "full", nil, t2, nil, 0); err != nil {
 		t.Fatal(err)
 	}
 	rows("full", t2, false, t1, "a full answer as of t2 whose held Dispatch left out")
 	refuseStandingWrites(t, st)
-	if err := st.KeepPersonAnswer(ctx, ada, "restricted", answerHeld, t3, nil); err == nil {
+	if err := st.KeepPersonAnswer(ctx, ada, "restricted", answerHeld, t3, nil, 0); err == nil {
 		t.Fatal("KeepPersonAnswer as of t3 with person_standing refusing writes = nil, want its failure")
 	}
 	rows("full", t2, false, t1, "a restricted, held answer as of t3 whose hold could not be written")
@@ -168,3 +174,49 @@ func refuseStandingWrites(t *testing.T, st *store.Store) {
 		}
 	}
 }
+
+func TestALateFullIsNotKept(t *testing.T) {
+	st := storetest.Open(t)
+	ctx := t.Context()
+	const ada = "ada@example.com"
+	names := []accesscount.Name{accesscount.Person(ada)}
+	count := func() int64 {
+		t.Helper()
+		counts, err := st.AccessCounts(ctx, names)
+		if err != nil {
+			t.Fatalf("AccessCounts(ada): %v", err)
+		}
+		return counts[names[0]]
+	}
+	asked := count()
+	limited := time.Date(2026, 11, 16, 0, 0, 1, 0, time.UTC)
+	if err := oauthstore.New(st.Pool).EndLost(ctx, []wire.AccessLoss{{ID: uuid.NewString(), Person: ada, Limited: true, RecordedAt: limited}}); err != nil {
+		t.Fatalf("EndLost of the note that ada is limited: %v", err)
+	}
+	kind := func(want, after string) {
+		t.Helper()
+		if member, found, err := st.KeptMemberKind(ctx, ada); err != nil || !found || member.Kind != want {
+			t.Fatalf("KeptMemberKind(ada) after %s = %+v, %t, %v; want %s", after, member, found, err, want)
+		}
+	}
+	kind("restricted", "the note")
+
+	if err := st.KeepPersonAnswer(ctx, ada, "full", answerNotHeld, limited.Add(time.Second), nil, asked); !errors.Is(err, accesscount.ErrMoved) {
+		t.Fatalf("KeepPersonAnswer of a full that was asked for before the note = %v, want ErrMoved", err)
+	}
+	kind("restricted", "a later full that was asked for before the note")
+	if standing, found, err := st.PersonStanding(ctx, ada); err != nil || found {
+		t.Fatalf("PersonStanding(ada) after a not-held answer asked for before the note = %+v, %t, %v; want nothing kept", standing, found, err)
+	}
+	if err := st.KeepPersonAnswer(ctx, ada, "full", answerHeld, limited.Add(2*time.Second), nil, asked); !errors.Is(err, accesscount.ErrMoved) {
+		t.Fatalf("KeepPersonAnswer of a held full that was asked for before the note = %v, want ErrMoved", err)
+	}
+	kind("restricted", "a held full that was asked for before the note")
+	if standing, found, err := st.PersonStanding(ctx, ada); err != nil || !found || !standing.Held {
+		t.Fatalf("PersonStanding(ada) after a held answer asked for before the note = %+v, %t, %v; want it kept, since it refuses", standing, found, err)
+	}
+	if err := st.KeepPersonAnswer(ctx, ada, "full", answerNotHeld, limited.Add(3*time.Second), nil, count()); err != nil {
+		t.Fatalf("KeepPersonAnswer of a full that was asked for after the note: %v", err)
+	}
+	kind("full", "a full that was asked for after the note")
+}
diff --git a/packages/envoy/internal/cipher/store/storetest/BUILD.bazel b/packages/envoy/internal/cipher/store/storetest/BUILD.bazel
index d0f20eb9967..9d425cc419d 100644
--- a/packages/envoy/internal/cipher/store/storetest/BUILD.bazel
+++ b/packages/envoy/internal/cipher/store/storetest/BUILD.bazel
@@ -4,6 +4,7 @@ go_library(
     name = "storetest",
     srcs = [
         "deletes.go",
+        "grants.go",
         "relay.go",
         "replaced_subjects.go",
         "storetest.go",
@@ -12,12 +13,15 @@ go_library(
     visibility = ["//packages/envoy:__subpackages__"],
     deps = [
         "//packages/envoy/internal/cipher/logindb",
+        "//packages/envoy/internal/cipher/oauthstore",
+        "//packages/envoy/internal/cipher/placeholder",
         "//packages/envoy/internal/cipher/record",
         "//packages/envoy/internal/cipher/store",
         "//packages/envoy/internal/pgmigrate",
         "//packages/envoy/internal/testpg/testdb",
         "//packages/envoy/internal/testwait",
         "//packages/envoy/testservicetiming",
+        "@com_github_google_uuid//:uuid",
         "@com_github_jackc_pgx_v5//:pgx",
         "@com_github_jackc_pgx_v5//pgconn",
         "@com_github_jackc_pgx_v5//pgxpool",
diff --git a/packages/envoy/internal/cipher/store/storetest/grants.go b/packages/envoy/internal/cipher/store/storetest/grants.go
new file mode 100644
index 00000000000..ec69395092a
--- /dev/null
+++ b/packages/envoy/internal/cipher/store/storetest/grants.go
@@ -0,0 +1,33 @@
+package storetest
+
+import (
+	"testing"
+	"time"
+
+	"github.com/google/uuid"
+
+	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
+	"github.com/sjawhar/envoy/internal/cipher/placeholder"
+	"github.com/sjawhar/envoy/internal/testwait"
+)
+
+// Grant stores grant as a trade does, with what a stored grant needs and grant does not name. One
+// whose end has passed stands in the table as a live one, since a token is minted only of a live grant.
+func Grant(t testing.TB, s *oauthstore.Store, grant oauthstore.MintedGrant) oauthstore.MintedGrant {
+	t.Helper()
+	if uuid.Validate(grant.ID) != nil {
+		grant.ID = uuid.NewString()
+	}
+	grant.PlaceholderSHA256, grant.EntryDigest = placeholder.Hash(grant.ID), placeholder.Hash("example entry")
+	if grant.Scopes == nil {
+		grant.Scopes = []string{}
+	}
+	stored := grant
+	if !stored.ExpiresAt.After(time.Now()) {
+		stored.ExpiresAt = time.Now().Add(time.Hour)
+	}
+	if err := s.CreateResultGrant(testwait.Context(t), stored); err != nil {
+		t.Fatalf("store the grant: %v", err)
+	}
+	return grant
+}
diff --git a/packages/envoy/scripts/README.md b/packages/envoy/scripts/README.md
index a5891c57ffe..435a8983053 100644
--- a/packages/envoy/scripts/README.md
+++ b/packages/envoy/scripts/README.md
@@ -1343,7 +1343,7 @@ proxy package's `TestMain`, the run of an HTTP/1.1 client and the run of an h2-o
 test that passes, skips or ends with no verdict in either run is not a catch, and the `FAIL:` line
 names the test and the run, and for a run with no verdict what ended it: its deadline or a kill,
 or the test binary itself, with its exit status. A `requests-*.patch`, and a
-`nats-session-path-*.patch`, `nats-session-list-*.patch`, `nats-cut-*.patch` or `nats-daemon-projects-*.patch`, need the
+`nats-session-path-*.patch`, `nats-session-list-*.patch`, `nats-cut-*.patch`, `nats-loss-*.patch` or `nats-daemon-projects-*.patch`, need the
 Postgres `BROKER_TEST_DATABASE_URL` names. Without one it is not run: it prints `UNKNOWN:`, the summary
 names it, and the run exits 3, so a check that reads the exit never takes a mutant nobody ran for a
 caught one.
diff --git a/packages/envoy/scripts/airlock-mutants.sh b/packages/envoy/scripts/airlock-mutants.sh
index 1a6a2ab1d2a..839333fa451 100755
--- a/packages/envoy/scripts/airlock-mutants.sh
+++ b/packages/envoy/scripts/airlock-mutants.sh
@@ -22,6 +22,7 @@ NATS_MUTANT_PACKAGES=(
 	internal/cipher/ends
 	internal/cipher/sessionlist
 	internal/cipher/sessionpath
+	internal/cipher/oauthstore
 	internal/cipher/api
 	internal/cipher/oauth
 	internal/cipher/projectaccess
@@ -60,7 +61,7 @@ each of them in both runs of the proxy package's TestMain, the HTTP/1.1 one and
 and must pass each in both on the unpatched copy. Each named test runs in a test binary run of its
 own in each run, under a deadline of its own: AIRLOCK_MUTANT_RUN_TIMEOUT, whole seconds or
 minutes above 30s (90s by default). A requests-*.patch and a nats-session-path-*.patch,
-nats-session-list-*.patch, nats-cut-*.patch or nats-daemon-projects-*.patch need the Postgres
+nats-session-list-*.patch, nats-cut-*.patch, nats-loss-*.patch or nats-daemon-projects-*.patch need the Postgres
 BROKER_TEST_DATABASE_URL names; without one it is not run, reported UNKNOWN, and the run exits 3.
 
 A proxy-*.patch header can instead name the one run its defect is in: `# fails in: http/1.1`
@@ -72,7 +73,7 @@ line in a policy-*.patch or requests-*.patch. The PASS line says which runs caug
 A nats-*.patch lives in the testdata/mutants of natsgrant, natslayout, natslayout/reviewed,
 natslayout/verify, natscensus, natsproof, internal/cipher/natscallout, internal/cipher/closer,
 internal/cipher/ends, internal/cipher/sessionlist,
-internal/cipher/sessionpath, internal/cipher/api, internal/cipher/oauth,
+internal/cipher/sessionpath, internal/cipher/oauthstore, internal/cipher/api, internal/cipher/oauth,
 internal/cipher/projectaccess, internal/ciphertoken, internal/cipherclient, natscred, internal/bus, scripts/testdata/revocation-probe, infra/core,
 infra/gcp, infra/barrierread, infra/census or infra/hubfile.
 Its header names each package whose tests must fail,
@@ -97,7 +98,7 @@ render the hub with Helm take the program that CLUSTERED_HUB_HELM names, else th
 the script downloads; without either, a mutant that names such a test is UNKNOWN and the others run.
 
   --skip-database-mutants   choose not to run the requests-*, nats-session-path-*,
-                            nats-session-list-*, nats-cut-* and nats-daemon-projects-* mutants
+                            nats-session-list-*, nats-cut-*, nats-loss-* and nats-daemon-projects-* mutants
                             when BROKER_TEST_DATABASE_URL names no database: each is reported
                             SKIPPED and listed at the end, and they alone do not make the run
                             exit 3
@@ -412,7 +413,7 @@ nats_plan() {
 
 leave_out_database_mutant() {
 	case "$1" in
-	requests-* | nats-session-path-* | nats-session-list-* | nats-cut-* | nats-daemon-projects-*) ;;
+	requests-* | nats-session-path-* | nats-session-list-* | nats-cut-* | nats-loss-* | nats-daemon-projects-*) ;;
 	*) return 1 ;;
 	esac
 	if [[ -n "${BROKER_TEST_DATABASE_URL:-}" ]]; then
@@ -1013,7 +1014,7 @@ if [[ ${#skipped[@]} -gt 0 ]]; then
 	echo "skipped by --skip-database-mutants, so neither caught nor missed: ${skipped[*]}"
 fi
 if [[ ${#unrun[@]} -gt 0 ]]; then
-	echo "UNKNOWN: ${#unrun[@]} mutant(s) not run, so neither caught nor missed: ${unrun[*]}; a requests-*, nats-session-path-*, nats-session-list-*, nats-cut-* or nats-daemon-projects-* mutant needs BROKER_TEST_DATABASE_URL to name a Postgres server that answers (or --skip-database-mutants to leave it out on purpose), a mutant whose named tests fail without it needs those tests fixed first, and a nats-* mutant whose patched copy did not build or gave no verdict needs that build fixed or a longer AIRLOCK_MUTANT_RUN_TIMEOUT"
+	echo "UNKNOWN: ${#unrun[@]} mutant(s) not run, so neither caught nor missed: ${unrun[*]}; a requests-*, nats-session-path-*, nats-session-list-*, nats-cut-*, nats-loss-* or nats-daemon-projects-* mutant needs BROKER_TEST_DATABASE_URL to name a Postgres server that answers (or --skip-database-mutants to leave it out on purpose), a mutant whose named tests fail without it needs those tests fixed first, and a nats-* mutant whose patched copy did not build or gave no verdict needs that build fixed or a longer AIRLOCK_MUTANT_RUN_TIMEOUT"
 fi
 if [[ $ran -eq 0 ]]; then
 	echo "UNKNOWN: no mutant ran, so the run caught nothing"
