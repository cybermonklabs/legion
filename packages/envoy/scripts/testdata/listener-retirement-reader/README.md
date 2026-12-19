# Fixtures of listener-retirement-reader.test.sh

Each file was captured on 2026-12-12 from the source named, and every private name in it replaced
before commit: the Google Cloud project with `example-project`, the cluster with `example-cluster`,
its region with `example-region` (a zone with `example-region-b`), each pod with a name of its own
shape (`envoy-listener-aaaaaaaaaa-run00`), the VM hub's instance with `vm-listener-0` and its
numeric id with `1111111111111111111`, each machine id with `machine-a` to `machine-d`, each
container id and log insert id with a repeated letter, and the deployment repository's Pulumi
project names with `example-<stack>`. The fleet each case runs is built from these shapes by
`lib/listener-retirement-fleet.jq`, test-authored, at the times each case names.

- `cloud-logging/`: production's Cloud Logging, read as the issue pod with
  `gcloud logging read 'resource.type="k8s_container" AND resource.labels.cluster_name="<cluster>" AND resource.labels.namespace_name="<namespace>" AND jsonPayload.msg="listener legacy subjects" AND timestamp>="<from>" AND timestamp<="<to>"' --project=<cluster project> --order=asc --limit=50 --format=json`,
  each entry kept with its logName, resource, jsonPayload, timestamp, receiveTimestamp and severity:
  `running.json`, envoy from 17:04:00Z to 17:07:30Z of 2026-12-12 (two running pods);
  `restart.json`, envoy from 10:00:00Z to 10:05:30Z of 2026-11-28 (a pod whose container restarted:
  two start times, the first process's lines ending with no last line); `replace.json`, dispatch
  from 01:54:00Z to 02:00:30Z of 2026-12-12 (a rollout that replaced the listener's pod, the old
  pod's lines ending with no last line). These builds predate the collector's two new families and
  its last line, so the lines carry the old-form counter and the start gauge alone, and none carries
  `final`. The first entry of `running.json` is the template of every generated line of a pod;
  each generated stop line carries `final: true`, as `cmd/listener`'s collector now writes it.
  `vm.json`: the VM hub's listener, read with `gcloud logging read 'resource.type!="k8s_container"
  AND jsonPayload.msg="listener legacy subjects"' --project=<project> --freshness=2d --limit=2
  --format=json`: two `gce_instance` lines of the log `cos_containers` (its container
  `envoy-listener` on Container-Optimized OS), 20:28:07Z and 20:29:07Z of 2026-12-11, whose
  `jsonPayload.instance` is the instance `--vm-listener` names; its first entry is the template of
  every generated VM line.
- `cluster/`: `kubectl -n envoy get pods,deployments,statefulsets -o json` and the same for
  `dispatch`, as the issue pod, joined into one List and cut to the listener pods, the
  Deployments and StatefulSets that run a listener and the hub's StatefulSet `envoy-nats`, each to
  the fields the reader reads; `envoy-listener-deployment.json`, `kubectl -n envoy get deployment
  envoy-listener -o json`, cut the same way. Departure from the plan: the plan names a capture from
  the kind cluster of `scripts/e2e/*-kind.sh`, which needs docker; this pod has none, and its
  read-only grant reaches production's listeners, so the capture is of production's.
- `deployment/`: the deployment repository at `1df5185980b6072afd148c4c856dd92f3fd057a0`, read with
  `gh api repos/<owner>/<deployment-repo>/contents/<stack>/Pulumi.yaml` and
  `.../<stack>/Pulumi.prod.yaml` (`-H "Accept: application/vnd.github.raw"`) for envoy,
  envoy-cluster and dispatch, each cut to its project name and the listener pins the reader reads
  (`stack_pin`): envoy's listenerImage, envoy-cluster's envoyImage, dispatch's envoyImage and
  listenerImage. That commit's `envoy/main.go` calls `envoygcp.NewNatsHub` (line 500), so the
  deployment declares the VM hub. Departure from the plan: the test writes the envoy/ program the VM
  hub's reader reads (`lib/daemon-release-gate-read-vm-hub.sh`) as a test-authored `go.mod` and
  `main.go` holding that call, in place of the repository's archive and tree, whose whole program
  would be committed otherwise.
- `compare/`: `gh api repos/cybermonklabs/legion/compare/<base>...<head> --jq '{status, behind_by}'`
  for four pairs of real commits of cybermonklabs/legion, each file named `<base>...<head>.json`:
  `64b0f34a...398b70c6` ahead, `398b70c6...398b70c6` identical, `398b70c6...64b0f34a` behind by 5,
  and `398b70c6...feb49501` (an open pull request's head) diverged, behind by 38.
- `nats/`: nats-server 2.15.1 of `internal/testnats`, through a one-off Go test (deleted after the
  capture, since the pod has no nats CLI and no system-account hub to ask), which made the stream
  ENVOY_NOTIFICATIONS with `bus.ConnectOwningStream`, stored two take-over records on
  `notifications.envoy.takeover.reviewer` and `.builder`, made the consumers `s-session-capture` and
  `listener-machine-a`, connected clients named as a listener's three connections and a session
  plugin's, and asked: `$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS` `{"offset":0}`
  (`consumer-list.json`), `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS`
  `{"subjects_filter":"notifications.envoy.takeover.>"}` (`stream-info.json`, whose `ts` is the
  server's time of the answer), `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS`
  `{"seq":1,"next_by_subj":"notifications.envoy.takeover.>"}` (`msg-get.json`) and past the last
  record (`msg-get-404.json`), and `$SYS.REQ.SERVER.PING.CONNZ` `{"offset":0,"limit":1024,"auth":true}`
  (`connz-reply.json`, one server's reply, its addresses written 127.0.0.1). Departure from the
  plan: the plan names a capture through `lib/legacy-subjects-gate-census.sh` and after a listener
  take-over pass; the census script needs the nats CLI, so the server's own answers were captured
  and the test runs the census script and the reader's scan script on them behind the fake nats,
  and the take-over records were stored directly rather than by a take-over pass.
- `dispatch/`: see its README.
- The line `listener role retirement counts` and INFRA-8588's four counters do not exist yet: the
  test writes them as test-authored vectors from INFRA-8588 plan v20 (`lib/listener-retirement-fleet.jq`):
  its `## Measurement contract`, and its shutdown line's `final: true`, which its start and minute
  lines do not carry. The second of INFRA-8588 and INFRA-8590 to merge replaces them with captured
  lines. A VM listener's `/metrics` is written the same way, as the collector's text and the role
  counts' families the listener serves on that page, the start gauge once: no dev stack runs here
  to read one from.
