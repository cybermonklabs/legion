# aws-rendered-role-send.sh

- `aws-rendered-role-send.sh`

  sends role messages, as sessions and Dispatch do, through the containers that `envoy-infra render` prints for the AWS components, under Docker beside PostgreSQL and with a fake STS in place of `GetWebIdentityToken`, and writes each case with its outcome to `cases.tsv`

```sh
AWS_RENDERED_ROLE_SEND_EVIDENCE_DIR=<dir> bash scripts/e2e/aws-rendered-role-send.sh     # → "aws rendered role send e2e: PASS in <n>s", exit 0
git push origin <commit>:refs/heads/setup-proofs/<commit>     # both setup proofs at <commit> on a GitHub-hosted runner; delete the branch once the run ends
gh workflow run setup-proofs.yaml --ref <branch> -f script=aws-rendered-role-send     # this proof alone at <branch>'s head, once setup-proofs.yaml is on main
gh run download <run id> -n setup-proof-aws-rendered-role-send-<run id>-<attempt>     # the run's evidence, cases.tsv among it
```

`.github/workflows/setup-proofs.yaml` runs it on `ubuntu-24.04` at the commit the run starts on: it checks the commit out, sets up the Go that `packages/envoy/infra/go.mod` names, runs the script with `AWS_RENDERED_ROLE_SEND_EVIDENCE_DIR` set to the directory it uploads, and uploads that directory as the artifact `setup-proof-aws-rendered-role-send-<run id>-<attempt>` whatever the outcome.
A reader downloads that artifact with `gh run download` and reads `cases.tsv` in it.
The script itself needs a Linux host with `docker`, `go`, `git`, `python3` and `od`, and a Docker daemon it may start containers on, and no file under `.github/`.
It builds the Envoy image of the checkout's commit once, from `packages/envoy/docker/Dockerfile`, and runs `TestAwsRenderedRoleSend` (`packages/envoy/infra/aws/rendered_role_send_test.go`, behind `//go:build aws_scenario`) with plain `go test -tags aws_scenario -json` in `packages/envoy/infra`, the image named in `AWS_SCENARIO_ENVOY_IMAGE`.
The hub runs `aws:NatsService`'s default image, and PostgreSQL runs the image that `bazel/images/images.MODULE.bazel` pins as `ci_pgvector_textsearch`, which the script names in `AWS_SCENARIO_POSTGRES_IMAGE`; each is pulled by digest.
The test builds the fake STS, `packages/envoy/infra/aws/internal/fakests`, with cgo off, and copies it into a container of the Envoy image.
It proves the head of the checkout it runs in, whose Envoy image it builds.

All the cases share one bring-up.
The test runs, each from its render: the hub from `nats-start-script` with the auth callout and the static `buckets` user, the auth service from `secrets-broker-containers`, the provisioning job from `role-service-provision-containers`, the role service and its writer from `role-service-containers`, Dispatch and its writer from `dispatch-containers`, and the listener and its writer as `aws:WebhookListener` registers them (`rendering.ListenerContainerDefinitions`), whose environment is the one `webhook-listener-env` prints, with the API token the component gives the listener as a secret.
Before the auth service it runs `aws:SecretsBroker`'s database bootstrap as the component registers it, as the cluster's master.
That master stands in for an RDS master: a login with `NOSUPERUSER INHERIT CREATEDB CREATEROLE NOREPLICATION`, the attributes AWS gives it, and a member of a role `rds_superuser`.
That role holds what AWS documents for it: `rds_password` with its `ADMIN` option, the `ADMIN` option on `rds_replication` and on `rds_iam`, which the master grants to each IAM database user, and membership in `pg_use_reserved_connections`.
It also holds the `ADMIN` option on `pg_read_all_data`, which AWS documents nowhere: the deployment's own bootstrap, whose SQL `packages/envoy/infra/aws/testdata/oracle/secrets-broker.values.json` records, grants that role as the master, which PostgreSQL 16 and later allow only to a holder of that option, and the component's bootstrap revokes it.
Each container gets its rendered image, entry point, command, user, environment and mounts; a task's containers start in their `dependsOn` order, each once the container it waits for passes its rendered health check, and the services start once the provisioning job has exited 0.

The run differs from ECS only where no AWS account is at hand.
The fake STS answers `GetWebIdentityToken` as STS does: it refuses a request with no `SigningAlgorithm`, signs with the algorithm the request names, names in `principal_id` the role it maps the caller's access key to, and serves its discovery document and keys at the issuer URL the auth service is rendered with.
Each task's containers get the region and an access key of their task role, which the fake maps to that role; each ECS secret is a variable holding a value the test makes; no awslogs driver runs.
The test's CA replaces the image's system roots and its RDS bundle, so the services verify the fake and the database server.
The auth service's IAM database user signs in with a password the test sets after the bootstrap, where Aurora takes an IAM token.
The auth service runs with `BROKER_SECRETS_STORE=none`, without its KMS key's variable, in place of Secrets Manager.
The sessions' tokens come from `envoy-identity issuer`, whose settings the test adds to the auth service: `aws:SecretsBroker` takes a cluster's issuer over https alone.
The same issuer gives Dispatch a token for the listener's own route, and the test adds the settings that name it (`ENVOY_OIDC_*`, `ENVOY_DISPATCH_PRINCIPAL`) to the listener, for `both-routes`: `aws:WebhookListener` renders none of them, so a listener on AWS refuses Dispatch's comments on that route.
No container publishes a port: the test runs on the Docker host and dials each container at its address on the run's network.
Dispatch's database holds `vector`, which `aws:Dispatch`'s bootstrap makes, and no `pg_textsearch`, as on Aurora.
PostgreSQL, the fake STS and the session issuer stand in for services outside the tasks, so `restart` leaves them running.
Each container has a network namespace of its own, where a Fargate task's containers share one.

On a case's failure the test prints each container's name, its state and exit code as Docker reads them, and the last 200 lines of its log, and it prints the same at the end of the bring-up when a long-running container is not running.
Each wait is bounded by what it proves: a service's first connection through the callout is due within 3 minutes and its failure names the container, and renewal's waits end 2 minutes past each first token's expiry.

The listener runs with its webhooks on, as a `webhook-listener`, in every case.

| case | what it holds | its control |
| :--- | :--- | :--- |
| `live-holder` | a session's send to a role with a live holder is answered `delivered` and names the holder's session, and the holder gets the message once | the holder of another role gets nothing |
| `no-holder` | a session's message, a comment of Dispatch's and an event of an issue from Dispatch, each to a role with no holder, are answered `stored`, and the next holder gets each once | before it claims the role, that session has no copy |
| `same-id` | the same send again is answered as the first, with the same event id, and the stream holds one message, without a holder and with one | another id adds a message |
| `both-routes` | the same id once by the role service and once by the other way leaves one message, and the second answer names its event id: a session's message by the listener's own route, first and second; Dispatch's comment by that route; an event that Dispatch first wrote into the stream itself | another id adds a message |
| `no-listener` | with no listener the answer is `unavailable` before `RolePassWait` ends, and nothing is stored | the same id is stored once a listener is back |
| `private-project` | once Dispatch has listed a project as private, a send to it from a session whose token does not name it is `refused` with `forbidden_caller`, the reason for the 403 of the listener's own route, and nothing is stored | a session whose token names the private project succeeds, Dispatch succeeds in the project that was refused, and a public project that the token does not name is stored |
| `forged-hand-over` | the hub refuses a hand-over in Dispatch's name, with a reply address in the role service's inbox, that a session, the listener, Dispatch or the buckets user publishes; it refuses a session's subscription to the hand-over, in the queue and outside it, and the listener's outside the queue; nothing is stored | the same hand-over from the role service's own identity reaches the holder, and the listener may subscribe in the queue |
| `running-hub` | the hub runs the configuration that `nats-config` prints for its authorization, and its `/varz` reports `sync_always` | a hub started with the default arguments alone does not |
| `aws-identity` | the hub refuses a connection with no credential, and one that asks to be the role service with an STS token of another issuer, for another audience, of a role that no setting names, of another service's role, with a signature that does not fit, or past its end | the listener, Dispatch and the role service are each admitted under their own entry; the right token is admitted, and the ended one before its end |
| `aws-webhook` | a GitHub webhook with a right signature is answered 200 and stored on its lane | with the listener's entry of the kind `listener`, the webhook is answered with a 5xx and stored nowhere |
| `container-restart` | with the container of the hub and of every task removed and made again, and the hub's volume alone kept, a second send is answered, and the message that waited reaches the next holder once | a hub that keeps its store outside its volume has lost the message |
| `renewal` | with each writer's `--lifetime 1m`, the listener, Dispatch and the role service connect through the callout after their first token ended, each writer replaced its first token, Dispatch reports its publisher connected, and the same session's second send is stored | `aws-identity` holds that an ended token is refused |

The script writes every named case to `cases.tsv` in the evidence directory, one line each: the case, its outcome (`pass`, `skip` or `fail`) and, for a skip or a fail the test did not report, the reason, separated by tabs.
A case of a test that skipped whole takes the test's skip and its reason; a case the test reported no outcome for, or one the run never reached, is `fail` with the reason.
The run passes only when `go test` exits 0 and the test and every named case passed: a skip of any case fails the run.

`AWS_RENDERED_ROLE_SEND_EVIDENCE_DIR`, a fresh directory under `TMPDIR` when unset, keeps `cases.tsv`, the transcript, `envoy-image.log`, `go-test.json` and `go-test.stderr`.
Every container and the network carry the label `legion.e2e.aws-scenario=<run>`, and each volume's name holds the run's id; the `EXIT` trap removes what a killed test left, by that label and that name, and the run's image.
The test sets each container's CPU and memory limits, PostgreSQL's 2 CPUs, 2 GiB and a 1 GiB `/dev/shm`, and runs with Testcontainers' reaper off.

Each negative control of the checks that read these cases is one edit of the head, pushed as a branch of its own under `setup-proofs/`.
The run then fails with the case named here.

| the build | the edit | the case that fails |
| :--- | :--- | :--- |
| a role service that asks no listener | `packages/envoy/internal/roleservice/server/pass.go`, `handOver`: before `p.conn.RequestWithContext`, return a `RoleSendAnswer` with the request's `PublicationID`, that id as `EventID`, and the outcome `stored` | `no-listener` |
| a hand-over that gives a message a new id | `packages/envoy/cmd/listener/role_pass_send.go`, `passedPublishRequest`: `DedupeKey: envelope.DedupeKey + id.New()` | `same-id` |
| a publish with no verified caller | `packages/envoy/cmd/listener/role_pass.go`, `publish`: pass `r` to `publishMessage` in place of `r.WithContext(ctx)` | `private-project` |
| a caller handed over without its projects | `packages/envoy/internal/roleservice/server/pass.go`, `handOver`: set `caller.Verified.Scope.Projects = nil` before `EncodeRolePassRequest` | `private-project` |
| Dispatch as a caller with no project | `packages/envoy/cmd/listener/role_pass_send.go`, `withPassedCaller`: for `RoleCallerDispatch` return `withBrokerCaller(ctx, ciphertoken.Caller{ProjectScope: ciphertoken.ProjectScopeNamed})` | `private-project` |
| a hub that lets a session publish the hand-over | `packages/envoy/natsgrant/role.go`, `RoleSession`: add `native.RolePassSubject` to `Publish` | `forged-hand-over` |
| a webhook listener with no right to take hand-overs | `packages/envoy/internal/cipher/natscallout/decide.go`, `serviceGrant`: for `NATSWebhookListener` return `withPublish(natsgrant.WebhookListener(entry.MachineID), natsgrant.PrivateProjectsRead())` | `live-holder` |
| an auth service that checks no STS token | `packages/envoy/internal/cipher/identity/aws/verify.go`: `TakesIssuer` returns `true`, and `VerifyCaller` reads the claims with go-jose's `jwt.ParseSigned` and `UnsafeClaimsWithoutVerification` in place of `VerifyClaims` | `aws-identity` |
| a listener signed in as one without webhooks | `packages/envoy/infra/aws/rendered_role_send_test.go`: `listenerEntry` begins with `listener/` | `aws-webhook` |
| a hub's store outside its volume | `packages/envoy/infra/aws/natsservice.go`, `defaultNatsServerArgs`: another path in place of `/data` | `container-restart` |
| a writer that writes each token once | `packages/envoy/cmd/envoy-identity/internal/tokenfile/tokenfile.go`, `keep`: `wait = 24 * time.Hour` in place of `wait = lifetime / 6` | `renewal` |
| a service that reads its token once | `packages/envoy/natscred/service.go`, `serviceFile.Read`: keep the first token in a package variable and return it from then on | `renewal` |
| a hub with stock flags | `packages/envoy/infra/core/nats_auth.go`, `jetStreamLines`: leave out `sync_interval: always` | `running-hub` |
| one setup with another hub image | `packages/envoy/infra/aws/rendering/nats.go`, `DefaultNatsImage`: another digest | `TestSetupHubPinsEqualHubImage` in `//packages/envoy/infra/aws/rendering:rendering_test` |
| a callout without its settings | `packages/envoy/infra/aws/rendering/listener.go`, `ListenerContainerDefinitions`: `if true {` in place of the `if` that adds the token writer | `TestAWSUnchangedWithoutTheNewInputs` in `//packages/envoy/infra/aws:aws_test` |
