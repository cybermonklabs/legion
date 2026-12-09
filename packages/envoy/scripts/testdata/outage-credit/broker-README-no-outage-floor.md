**How far back a rollback may pin.** Until dispatch://EXAMPLE-1, no build without
cybermonklabs/legion#4303's merge, 6c46f6bb, is a rollback target. A pod that moved by
dispatch://EXAMPLE-1 holds its session name under its new
account, and only a build with the pairs gives the name back to `example-account` when the move is
reverted. No test holds that floor, so it is a convention rather than a rule.
"The image this broker runs" above names the rollback target, the build its rollback-target
paragraph names, and the builds below it down to c7e1cbd5's, each of which
holds that merge, and what a rollback to 4055c4a5 would have cost from
dispatch://EXAMPLE-1 on. The floors below hold beside that one. 4055c4a5's build is below one of
them, the `e41043d4` floor, so it is no target.
While the secret `example-admin-app-secret` stands in `example-project` (`bootstrap/main.go`,
`adminAppSecretID`, which retains it on delete, so dropping the declaration does not end it;
dispatch://EXAMPLE-1, R16), no build older than legion-envoy-v30.45.0,
cybermonklabs/legion f3dc51da8b (#4144), is a rollback target. That secret carries
`type: github-app` and no `kind` (dispatch://EXAMPLE-1, R5), and every build from
legion-envoy-v16.0.0 to legion-envoy-v30.44.0 reads a secret's class from `kind` alone, so it
would serve that secret as a stored value, which is the admin App's private key, to every grant
(#4144's text, "Risk"). 4055c4a5's build (legion-envoy-v30.38.0) and de329f23's are below that
floor, and so no longer rollback targets whatever else holds; that is the first condition
"The image this broker runs" gives for 4055c4a5, "No secret carried `type` without `kind`",
which the secret breaks. c7e1cbd5 holds f3dc51da8b, and so does 8eb09dc7, which descends from
c7e1cbd5 (GitHub compare API, 2026-11-20: c7e1cbd5 is 169 commits ahead of f3dc51da8b and 0
behind, 4055c4a5 34 behind and de329f23 245 behind). `TestTheBrokerPinIsNoBuildBelowTheTypeFloor`
(`typefloor_test.go`) holds this floor: it fails when `envoyImage` is any build this program has
pinned below it, or legion-envoy-v30.44.0's. Production Dispatch
runs a build from dispatch://EXAMPLE-1, so the oldest broker build a
rollback may pin is one built from `9771c5f47715116aeab44839f91b7573066ecd3e` or a later commit
on `main`, because a Dispatch build from dispatch://EXAMPLE-1 has no Approve on a secret request
at all. A broker older than that commit names no approval page on a secret-request record, so a
rollback of the broker alone to such a build would leave a secret request with no page that
decides it; `sha256:20a58318…`, 4b0b98ec's build, is below the floor and is no longer a target.
The broker's own airlock sets a later floor while `profiles.json` puts a production secret behind
the proxy. A broker that does not hold cybermonklabs/legion#4595 (dispatch://EXAMPLE-1) reads
no `BROKER_PROFILES_FILE`, so a rollback of the pin alone to such a build would start a broker
with no airlock, which releases the real value of every secret `profiles.json` proxies. A
rollback below that build therefore reverts the whole pull request that brought the file
(dispatch://EXAMPLE-1) — the pin, `profiles.json` and the setting together — and so goes back
to `airlock.json` and `BROKER_AIRLOCK_RULES_FILE`, which every build from cybermonklabs/legion
46c4162b (cybermonklabs/legion#2859, dispatch://EXAMPLE-1) up to that one reads.
While the three Anthropic admin secrets of `bootstrap/anthropicadmin.go` stand, a build without
cybermonklabs/legion#4722 (01a25ba6) serves none of them, since it does not know the
`anthropic-federation` type. This floor is about function and not about safety, since their stored
value holds no credential. The pinned build, `81484dd2`, and the rollback target, `600918f`,
both hold #4722 (`git merge-base --is-ancestor 01a25ba6` against either build exits 0).
No test holds this floor, so it
is a convention rather than a rule.
From dispatch://EXAMPLE-1's round 4 on, no build without cybermonklabs/legion#5323's merge,
92c3d5518aed (dispatch://EXAMPLE-1's round 1), is a rollback target. Round 4 moves each write
entry this program renders, the Legion daemons' and pods' among them, out of
`BROKER_EXCHANGE_ACCOUNTS` into the job settings `BROKER_EXCHANGE_JOB_ACCOUNTS`,
`BROKER_EXCHANGE_JOB_WORKFLOWS` and `BROKER_VM_EXCHANGE_JOB_ACCOUNTS`. A build without #5323 reads
no job setting and starts with one set: `legion/checks/envoy-pin-check.sh load` of 9b7fd99ead's
`config.Load`, with this program's rendered environment and one entry of each job setting, loaded
each (2026-11-26T04:55:06Z to 04:55:21Z), where 79c6d8f537's build, the pin from #7622, refused each entry by its setting's
name ("The image this broker runs" above). So below #5323 the broker reads no write
entry and mints those accounts no token, and every Legion write to Dispatch fails. The pinned
build, `81484dd2`, descends from the rollback target, `600918f`. Both descend from
79c6d8f537's (release `legion-envoy-v35.12.0`), the first pinned build that holds it
(`git merge-base --is-ancestor 92c3d5518aed 79c6d8f537` exits 0, and against 9b7fd99ead exits 1,
2026-11-26). The first release of `main` that holds it is 55ccc1ec4b's, `legion-envoy-v35.2.0`,
a child of 92c3d5518aed (`git rev-parse 55ccc1ec4b^`); release-envoy-listener.yaml has no run
for 92c3d5518aed itself (`gh run list --commit`, 2026-11-26T05:36:59Z).
9b7fd99ead's build and every pin before it lack it. The job settings this program renders are
`BROKER_EXCHANGE_JOB_WORKFLOWS`, beside the two GitHub settings its entries need, and
`BROKER_EXCHANGE_JOB_ACCOUNTS` ("The token exchange" below; `TestBrokerContainerEnv` refuses a
variable it does not list). A build without #5323 ignores both, because its `config.Load` refuses
only the names in `removedVars`, and it reads the two GitHub settings as the pinned build does:
as a pair, with GitHub's discovery document read at start (`Load` in
`packages/envoy/internal/cipher/config/config.go` and `issuerKeys` in `cmd/cipherd/main.go`, at
9b7fd99ead; a reading of the code, not a measurement).
So a rollback below the floor still mints every other write entry its token. It mints no token for
a run of `envoy.yaml`, so that run's deploy records in Dispatch fail, and none for the measurement
probes (dispatch-measure's probe, envoy-measure's runner and its probe Job), so their runs fail.
It also takes back what the rollback-target paragraph of "The image this broker runs" lists, and
what its paragraphs of 79c6d8f537's and 9b7fd99ead's builds list. From round 4's apply on, a rollback below it
reverts round 4 first. No test holds this floor, so it is a convention rather than a rule.
While `envoy-cluster/`'s `hubListenerToken` is `"on"`, no build without cybermonklabs/legion#4194's
merge, 1b58b7cd9, is a rollback target. With that setting the clustered hub's session listener
connects by a token, which the NATS auth service admits as `listener/envoy-hub`, and a build
without #4194 gives that listener a grant with no publish deny on Dispatch's lane,
`notifications.dispatch.>`, and on GitHub's lane, `notifications.github.>`, which the listener's
seeded user denies (cybermonklabs/legion `natsgrant/natsgrant.go`, `listenerGrant`, at 79c6d8f537
and at 1b58b7cd95; "The NATS auth service's grants at this move" above). So while the setting is
`"on"`, 79c6d8f537's build is below this floor. The rollback target that "The image this broker
runs" names, `600918f`, holds #4194 (`git merge-base --is-ancestor 1b58b7cd9 600918f` exits 0,
2026-12-05). The floor ends once an apply of `envoy-cluster/` with that setting `"off"` has put the
listener back on its seed (`envoy-cluster/README.md`, "The way back"). No test holds this floor, so
it is a convention rather than a rule.
Every build from cybermonklabs/legion 07f1fa73 (#1919), the first whose broker reads
`BROKER_SERVICE_LOGINS`, to the parent of de329f23 also refuses at boot an account that
`BROKER_SERVICES` binds and `BROKER_SERVICE_LOGINS` names too, and this program's agent-session
entry is such an account (`main.go`, `brokerServiceLogins` and `brokerServices`). Every build
older than 07f1fa73 is also below the `9771c5f4` floor above, since 07f1fa73 is an ancestor of
`9771c5f4`, 912 commits behind it (GitHub compare API, 2026-11-15). de329f23's
`TestLoadTakesOneAccountInBothServiceLists`, in `packages/envoy/internal/broker/config`, holds the
loader change. So while that entry stands, de329f23, the pin before 4055c4a5, is the oldest
build that floor allows, with Dispatch's pin below 5171d7c9 too (below), and c2540e99's build
(`sha256:bcba6cb6…`), the pin before de329f23, is no longer a target; while the admin App's key
stands, the legion-envoy-v30.45.0 floor above is the higher one. A rollback below
cybermonklabs/legion 8a4dbb9f (#4153), 4055c4a5's build among them, was a target only while no
Legion daemon registered pods' sessions with a release that holds 8a4dbb9f: such a daemon sends a
key's thumbprint and a generation with each registration, an older broker refuses both fields,
and a pod then trades only until its registration lapses ("The image this broker runs", the
paragraph on 4055c4a5's build). The `e41043d4` floor below now excludes every such build.
No broker build below dispatch://EXAMPLE-1's merge e41043d4 (cybermonklabs/legion#4396) is
a target from the first apply that sets `BROKER_POD_REGISTRARS` on (dispatch://EXAMPLE-1): such a
build does not read `BROKER_POD_REGISTRARS`, so it lets any `BROKER_SERVICE_LOGINS` login register
any pod's session. Each build that holds e41043d4 also holds 8a4dbb9f, which is older on `main`'s
linear history, and 4055c4a5's build holds neither. No test holds the e41043d4 floor, so it is a
convention rather than a rule. Dispatch has a floor of its own at cybermonklabs/legion ac1c9a33
(#4392, dispatch://EXAMPLE-1), from the first apply of `dispatch/` that sets
`DISPATCH_PROOF_ORIGINS` on (`dispatch/README.md`, "Earlier pins and the rollback floors"). The
push run of `.github/workflows/envoy.yaml` makes that apply in its `stack` job, before `broker/`'s
apply in `services (broker)` that sets `BROKER_POD_REGISTRARS`. `BROKER_API_ACCOUNTS`'
`access-review` entries (dispatch://EXAMPLE-1) need a build that
knows that caller, because `config.Load` refuses the boot on a caller name the build's own table
does not hold (`api.AccountFor`): every build from cybermonklabs/legion cb5b5b7b (#2880) on knows
it, and cb5b5b7b is an ancestor of 46c4162b, so the airlock's floor already is such a build. While
`BROKER_DISPATCH_SIGNIN=on` stands, no build below cybermonklabs/legion#5686 (`a869784c4e0f`,
`legion-envoy-v35.38.0`) is a rollback target. A replica of such a build decides and trades a
Dispatch sign-in as a machine login, which reads its person's secrets (`operate.md` of
cybermonklabs/legion). The pinned build, `81484dd2`, and the rollback target, `600918f`, both
hold #5686 (`git merge-base --is-ancestor a869784c4e0f` against either build exits 0,
2026-12-05). Before a rollback below #5686, do steps 1 to 3 of "Rolling `BROKER_DISPATCH_SIGNIN`
back" below, until step 3 exits 0, as its step 4 says. No test holds this floor, so it is a
convention rather than a rule. The
rollback of a change to the
profiles file is a revert of its profiles in `profiles.json`, not an image move ("Undoing a change
to this file is a revert of its profiles", under "The profiles file" below). Two costs the
rule does not name on its face: a revert of the pin rolls the front door again, since the pin is
also `cert-publish`'s image, so it is bound by the certificate count below; and a revert is a
pull request through the merge queue, not a command, so it takes a merge to apply. A pin move
records its checks with `legion/checks/envoy-pin-check.sh move` and pastes its output into the
pull request: that the stack file the move writes (`--pin-file`, this program's
`Pulumi.prod.yaml`) pins the image it checks, the image's attestation, that the target is not
behind the pin it replaces, each floor above given as `--holds`, the migrations each build lists,
the kind tag and `config.Load` against `testdata/objects.yaml` (the script's header gives the
arguments; `move` refuses to run without `--pin-file`). No check reads a pin move's pull request for
that output, so this is a convention rather than a rule.

**A rollback below cybermonklabs/legion 5171d7c9 (#4119) is also a Dispatch rollback.**
de329f23, the oldest build the agent-session floor above allows, is below it; 4055c4a5, c7e1cbd5 and 8eb09dc7 each hold it,
and so does f3dc51da8b, the admin App key's floor, which descends from 4055c4a5. A Dispatch of the present build refuses a
broker's answer that names `project` for a named token, and a Dispatch below 5171d7c9 refuses a
named answer of the present broker, which names no `project`. So a broker revert below 5171d7c9
moves `dispatch/Pulumi.prod.yaml`'s `envoyImage` below it too, and `dispatch/Pulumi.private-openai.yaml`'s
with it (`dispatch/README.md`, "Moving the image"), in the same pull request, and a
Dispatch revert below it moves this pin too. Until dispatch://EXAMPLE-1 no broker build without
cybermonklabs/legion#4303's merge, 6c46f6bb, is a rollback target ("How far back a rollback may
pin" above), so until then a Dispatch revert below 5171d7c9 waits as a whole. It cannot go
alone: a Dispatch below 5171d7c9 beside this pin refuses every named token that names a
project, with `401 BROKER_TOKEN_NOT_A_SESSION`. No test holds the two pins together, so that
pairing is a convention rather than a rule. `dispatch/README.md`, "Reverts to an older build",
names the Dispatch build. The tokens this affects are named tokens that name a project, and each
entry of `BROKER_EXCHANGE_ACCOUNTS` mints such tokens (`main.go`, `brokerExchangeAccounts`).
Person and service tokens are unaffected (cybermonklabs/legion#4119's text, "Rollout").
"The image this broker runs", above, gives the code for each refusal. A rollback below
cybermonklabs/legion ea2f5f93 leaves `BROKER_EXCHANGE_READ_ACCOUNTS` unread, so the broker
mints no read-only token for those accounts. At de329f23, `config.Load` does not read that setting.

**A rollback keeps `EnableConfigMapMutable`.** An apply that takes `EnableConfigMapMutable` out of
`main.go`'s provider `k8s` and also changes a ConfigMap's data replaces that ConfigMap, and the
Deployment that takes its name as an output with it. In a replace the provider deletes a ConfigMap
with a fixed name first, which is how the 2026-11-13 deploy of a new `serve.json` took the front
door down. So never take the setting out in the same apply as a ConfigMap data change.
`TestKubernetesProviderMutatesConfigMaps` fails any change that takes it out, so taking it out
means changing that test too. A plain revert of dispatch://EXAMPLE-1's change is such an apply:
that change also took the trailing newline off `serve.json`, and k4's rig on that issue measured
the revert's plan as the serve ConfigMap and the front-door Deployment replaced.
A rollback of the priority class removes `PriorityClassName` from `deployment.go`'s `declareBroker`
and `frontdoor.go`'s `declareFrontDoor`. It removes `TestDeploymentsRunAtSharedInfraPriority`.
Update `testdata/objects.yaml` from CI. See
[A golden from a CI run](../shared/goldenfile/README.md#a-golden-from-a-ci-run).
The rollback keeps `EnableConfigMapMutable` and `serve.json` unchanged. It rolls both Deployments once.

The front door must hold a certificate before the broker's pods can serve. The `tls-terminator`
waits for `/certs/tls.crt` to be non-empty before nginx starts, and its startup probe on `tlsPort`
allows `failureThreshold: 60` × `periodSeconds: 5` — five minutes (`deployment.go`). On a stack
whose `example-tls-secret` holds no certificate, the front door's pods must be running, approved as
hosts of `svc:example` (which this program declares, protected) and have a certificate published
inside that window; past it the kubelet kills and restarts the terminator, and the broker's pods
stay out of the Service's endpoints until the certificate arrives. The front door seeds each new
pod from the same Secret, so this cost is paid once rather than at every roll.

**The certificate count comes first.** Before any apply that can roll the front door, count the
certificates logged for `secrets.internal.example` in the last 7 days ("Forcing one renewal"
below has the commands). That count plus the orders the apply can make (none while
`example-tls-secret` holds the certificate with more than 31 days left, since new pods seed from
it; otherwise one per front-door pod the apply starts) must be at most 5, Let's Encrypt's limit
per exact name; if it is not, the apply waits. This, not the claim ledger, is the binding rule
("The front door's certificate budget" below says why).

An apply comes from two places, and nothing in either refuses one: the push run of a merge to
`main` that changes `broker/` or a path under `shared/` that reaches this program
(`.github/scripts/envoy-select` and its header, "A change under shared/ counts for"), and a run
started by hand. No pull request plans this program ("The preview" above). A merge's first plan is
the Preview step of its push run's `services (broker)` job, whose Apply step follows with no gate,
and a preview-only run of `envoy.yaml` on `main` previews `main`'s program. The two conditions
above are therefore met before the merge rather than before the run, from the diff: the
certificate count is taken then, and the pull request says whether its change can roll the front
door or take both replicas at once, and what that apply can stop. Nobody schedules a minute, a
drain, an announcement or a window for such a merge before the enqueue
(`../legion/instructions/infra.md`, "A merge of a disruptive program is a deploy").

A run started by hand applies `main`'s program, so read a preview-only run of the same `main`
first. The run that applies is this one command:

```sh
previewed=<the headSha of the preview-only run of envoy.yaml whose output was read>
gh workflow run envoy.yaml -R example-org/example-deploy --ref main -f stacks=broker -f apply=true
gh run list --repo example-org/example-deploy --workflow envoy.yaml --event workflow_dispatch --limit 5 \
  --json databaseId,displayTitle,createdAt,headSha,url | jq -r --arg previewed "$previewed" '.[] | [.createdAt, .databaseId, .displayTitle, .headSha, (if .headSha == $previewed then "MATCHES" else "DIFFERS" end), .url] | @tsv'
```

The dispatch returns before the run exists, so the listing may need a retry of a few seconds; take
the newest run whose `createdAt` is after the dispatch, since this workflow is dispatched for other
reasons too, and record its id and `headSha` on the issue the apply is for. The title column shows
from the moment a run is created whether it applies (`envoy · broker · apply`) or only previews;
its Apply step reads `pending` until its preview ends, in a preview-only run too. A `DIFFERS`
there is an unpreviewed apply: record it as one, with
`gh api repos/example-org/example-deploy/compare/$previewed...<the run's headSha>` showing what it
applied that no preview showed, as `legion/docs/applying/moving-the-issue-pods-onto-a-new-image/infras-move-to-the-one-container-issue-pod-legion-v15-4/infras-move-to-the-one-container-issue-pod-legion-v15-4.md`, "The commit check", does for its own window. A merge's apply is
the earliest push run on `main`, listed from ten minutes before the pull request's `mergedAt`,
whose `headSha` is its merge commit or a descendant of it: the merge queue merges up to four pull
requests and pushes once, so only a batch's last merge commit has a run of its own. If no such
run carries it, there is no run yet. Record that run on the issue the merge is for the same way;
`legion/instructions/infra.md`, under "Production check of a change to example-org/example-deploy",
says how to find it (`git merge-base --is-ancestor`) and how to read which run applied it.

