# aws-rendered-role-send.sh

- `aws-rendered-role-send.sh`

  under Docker beside PostgreSQL, the containers that `envoy-infra render` prints for the AWS components, with a fake STS in place of `GetWebIdentityToken`: the cases of INFRA-7055's `roles-v-setups` that the AWS components carry and of `setups-v-running-hub` and `setups-v-renewal`, each written with its outcome to `cases.tsv`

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
The hub runs `aws:NatsService`'s default image, and PostgreSQL runs the copy of PostgreSQL with pgvector and pg_textsearch that the repository's tests run (`testpg.Image`, the `pgvector-textsearch` row of `.github/ci-images.yaml`), each pulled by digest; `AWS_SCENARIO_NATS_IMAGE` and `AWS_SCENARIO_POSTGRES_IMAGE` may name another reference at the same digest.
The test builds the fake STS, `packages/envoy/infra/aws/internal/fakests`, with cgo off, and copies it into a container of the Envoy image.
It proves the head of the checkout it runs in, whose Envoy image it builds.

All the cases share one bring-up.
The test runs, each from its render: the hub from `nats-start-script` with the auth callout and the static `buckets` user, the auth service from `secrets-broker-containers`, the provisioning job and its token writer from `role-service-provision-containers`, the role service and its separate NATS and Dispatch writers from `role-service-containers`, Dispatch and its writer from `dispatch-containers`, and the listener and its writer as `aws:WebhookListener` registers them (`rendering.ListenerContainerDefinitions`), whose environment is the one `webhook-listener-env` prints, with the API token the component gives the listener as a secret.
Before them it runs `aws:SecretsBroker`'s database bootstrap and generation-authority bootstrap as the component registers them, as the cluster's master.
That master stands in for an RDS master: a login with `NOSUPERUSER INHERIT CREATEDB CREATEROLE NOREPLICATION`, the attributes AWS gives it, and a member of a role `rds_superuser`.
That role holds what AWS documents for it: `rds_password` with its `ADMIN` option, the `ADMIN` option on `rds_replication` and on `rds_iam`, which the master grants to each IAM database user, and membership in `pg_use_reserved_connections`.
It also holds the `ADMIN` option on `pg_read_all_data`, which AWS documents nowhere: the deployment's own bootstrap, whose SQL `packages/envoy/infra/aws/testdata/oracle/secrets-broker.values.json` records, grants that role as the master, which PostgreSQL 16 and later allow only to a holder of that option, and the component's bootstrap revokes it.
Each container gets its rendered image, entry point, command, user, environment and mounts; a task's containers start in their `dependsOn` order, each once the container it waits for passes its rendered health check, and the listener and Dispatch start once the provisioning job has exited 0.

The proof uses the production renderers, with these substitutions for services and infrastructure outside Docker:
The fake STS answers `GetWebIdentityToken` as STS does: it refuses a request with no `SigningAlgorithm`, signs with the algorithm the request names, names in `principal_id` the role it maps the caller's access key to, and serves its discovery document and keys at the issuer URL the auth service is rendered with.
Each task's containers get the region and an access key of their task role, which the fake maps to that role; each ECS secret is a variable holding a value the test makes; no awslogs driver runs.
The test's CA replaces the image's system roots and its RDS bundle, so the services verify the fake and the database server.
The IAM database users sign in with passwords the test sets after the bootstraps, where Aurora takes an IAM token.
The auth service runs with `BROKER_SECRETS_STORE=none`, without its KMS key's variable, in place of Secrets Manager.
Dispatch's database holds `vector`, which `aws:Dispatch`'s bootstrap makes, and `pg_textsearch`, which the test's superuser makes there: Dispatch's migrations need it, and [Aurora PostgreSQL offers no such extension](https://docs.aws.amazon.com/AmazonRDS/latest/AuroraPostgreSQLReleaseNotes/AuroraPostgreSQL.Extensions.html).
So a pass shows nothing about Dispatch's database on Aurora, which offers no `pg_textsearch`; how Dispatch runs there is the open issue [INFRA-9980](dispatch://INFRA-9980).
Containers of a public role-service task share a proof-local network namespace, so the SOCKS client is reached through the task's actual localhost route.
The other containers retain their declared Docker networking.

On a case's failure the test prints each container's name, its state and exit code as Docker reads them, and the last 200 lines of its log, and it prints the same at the end of the bring-up when a long-running container is not running.
Each wait is bounded by what it proves: a service's first connection through the callout is due within 3 minutes and its failure names the container, and renewal's waits end 2 minutes past each first token's expiry.

| case | what it holds |
| :--- | :--- |
| `straight-send` | Native authenticated named-private lease read and SEND through the real callout and role service, with Dispatch stopped; an unclaimed keep, a held-role forward with the holder's actual receipt, durable admission evidence and immutable same-id replay. Stopping the service yields no answer and missing authority keeps `/readyz` at 503. |
| `durable-write` | the hub runs the configuration `nats-config` prints for its authorization, and its JetStream `sync_interval` is `always` |
| `running-hub` | the running hub's `/varz` reports `sync_always` and a file store limit at least `reconcile.FileStore(topology.Declared())` |
| `database-user` | the auth service names `agent_secrets_broker`, the provisioning job `role_generation_provision`, and the runtime `role_generation_service`; each signs in to its own database and is refused the other service's for want of `CONNECT`; live connections confirm the broker and role service use their own users |
| `callout` | the listener, Dispatch and both role-service profiles are admitted by the callout, as `listener/<machine>`, `dispatch/<machine>`, `role-service-rpc` and `role-service-storage`; no client but the auth service's own static user connects otherwise |
| `principal` | `BROKER_NATS_SERVICES` names each service's task role, with only the role service's RPC/storage pair sharing a principal; each writer's token names its own task role, and another service's token cannot enter either role-service profile |
| `Dispatch-credential` | Dispatch's `NATS_SERVICE_TOKEN_FILE` is in the read-only mount of the volume its own writer writes, and Dispatch connects through the callout as itself with its publisher up; a Dispatch with no token mount, and one that reads the listener's token, are never admitted as Dispatch |
| `restore` | an answered send and a real stored-but-uncompleted action survive restoration of an older authority beside newer generation keys; recovery exceeds every observed generation, preserves action identity and original times, replays the recorded answer and completes the open action without another physical copy |
| `renewal` | with each writer's `--lifetime 1m`, the listener, Dispatch and role service remain admitted after their first token expires, every writer replaces its token, Dispatch's publisher stays up and another native role SEND records its durable answer |
| `same-release-mismatch` | The component receives the actual broker's image output and refuses a different provisioning image before producing a runnable task. |
| `broker-first` | The actual component registrations require steady broker and hub services and make provisioning depend on both; this is component-mock evidence, not an ECS rollout. |
| `named-only-public-unavailable` | Named-private delivery needs no Dispatch authority; unlisted public scope is not silently granted. |
| `public-authority` | Real rendered Dispatch classifies a public database project for a separate public-only session. The actual executor request, stored copy, durable answer and holder receipt establish delivery. |
| `public-privacy` | The same project key changes through preparing, cancelled, private and absent states. Non-public states record `forbidden_caller`, refuse READ and create no action, copy, executor request or holder receipt. |
| `public-authority-outage` | Stopped Dispatch and an unreadable database produce unavailable SEND and READ, not a private or public fallback. |
| `public-authority-restart` | Restarted real authority permits fresh delivery, with new publication and stored evidence. |
| `public-principal` | The receiver matches the verified stable STS role independently of `sub`, and refuses missing, malformed, foreign, expired, wrong-audience, wrong-issuer and invalid-signature credentials. |
| `public-discovery-unavailable` | Required discovery and JWKS reads must succeed; a still-reachable classification route cannot substitute for them. |
| `public-renewal` | Fresh delivery outlasts the role service's first separate Dispatch credential and observes its replacement. |
| `public-https-wrong-host` | The configured HTTPS hostname is verified against the certificate. |
| `public-tailnet` | Task-local SOCKS resolves the original TLS hostname. Stopping the proxy makes classification unavailable even while a direct authenticated TLS route remains usable; restarting it permits fresh delivery. |

The script writes every named case of the AWS setup to `cases.tsv` in the evidence directory, one line each: the case, its outcome (`pass`, `skip` or `fail`) and, for a skip or a fail the test did not report, the reason, separated by tabs.
The `cases` array in `scripts/e2e/aws-rendered-role-send.sh` lists every required case, including both named-only and public-authority paths.
A case of a test that skipped whole takes the test's skip and its reason; a case the test reported no outcome for, or one the run never reached, is `fail` with the reason.
The run passes only when `go test` exits 0 and the test and every named case passed: a skip of any case fails the run.

`AWS_RENDERED_ROLE_SEND_EVIDENCE_DIR`, a fresh directory under `TMPDIR` when unset, keeps `cases.tsv`, the transcript, `envoy-image.log`, `go-test.json` and `go-test.stderr`.
Every container and the network carry the label `legion.e2e.aws-scenario=<run>`, and each volume's name holds the run's id; the `EXIT` trap removes what a killed test left, by that label and that name, and the run's image.
The test sets each container's CPU and memory limits, PostgreSQL's 2 CPUs, 2 GiB and a 1 GiB `/dev/shm`, and runs with Testcontainers' reaper off.

The evidence records image-build and test durations separately.
The proof includes token-expiry waits and runs outside the 60-second Bazel test limit.

The public-authority cases use the real restricted Dispatch route and database state, not canned classification replies.
The transparent proof-local NATS relay records executor requests; it is test instrumentation, not a production observation service.
Provisioning receives the hub's actual final resolved configuration and calls the shared topology command with its own-release denied-family input.
The common command owns retirement of older admitted connections; this setup adds no historical-exemption flag, observer, evidence filesystem or separate wait.

A Docker pass does not establish managed Aurora compatibility, IAM or SigV4 enforcement, live STS availability, ALB routing, Tailscale enrollment or policy, or Fargate resource suitability.
The SOCKS fixture proves the configured transport and refusal behavior, not a deployed tailnet.
Image-build, token-expiry and test durations come from the run's evidence; a compile-only or component-mock pass is not a hosted runtime pass.
