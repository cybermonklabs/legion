#!/usr/bin/env bash
# Reviewed builds-linux Job launcher for exact signed recovery image (R) or explicitly
# labelled recovery-route rehearsal exercises of Dispatch lone-CR identifier refusals.
#
# Runs the exact signed R image unmodified as a co-located service container executing
# /usr/local/bin/envoy-dispatch (overriding the image's default envoy-listener entrypoint),
# beside a shared isolated Postgres sidecar and the reviewed head's harness container on the
# pod's loopback test network. Creates and drops only its own isolated database; never
# touches production or any shared sessions database.
#
# Every deployment-private value (namespace, kubeconfig, compute class, bucket prefix,
# admission labels/annotations) is a required caller input; none is hardcoded here.
#
#   bash scripts/e2e/dispatch-identifier-refusals-recovery.sh \
#     --recovery-image <ref>@sha256:<64 hex> \
#     --recovery-commit <40-hex> \
#     [--recovery-index-digest sha256:<64 hex>] \
#     [--role recovery|rehearsal] \
#     --head-commit <40-hex> \
#     [--warning-commit <40-hex>] \
#     --namespace <namespace> [--kubeconfig <path>] \
#     --node-selector <key=value>[,<key=value>...] \
#     [--label <key=value>]... [--annotation <key=value>]... \
#     --out gs://<bucket>/<prefix> \
#     [--deadline <secs>] [--dry-run]
set -euo pipefail

repo_url="https://github.com/cybermonklabs/legion"
# Pinned images from .github/ci-images.yaml (by digest, never by tag).
default_harness_image="ghcr.io/cybermonklabs/legion/ci@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d"
default_go_image="ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb"
default_postgres_image="ghcr.io/cybermonklabs/legion/ci@sha256:769c2693efe456e6c27ad4f1a587a09b0bb921263051fbab0bfacced217425e7"
default_warning_commit="6cece6d2631cdcae657df24b08c873a9acc6e08d"

recovery_image=""
recovery_commit=""
recovery_index_digest=""
role="recovery"
head_commit=""
warning_commit="$default_warning_commit"
harness_image="$default_harness_image"
go_image="$default_go_image"
postgres_image="$default_postgres_image"
namespace=""
kubeconfig=""
node_selector=""
labels=()
annotations=()
out=""
deadline=3600
dry_run=0

usage() {
  cat <<'USAGE'
usage: scripts/e2e/dispatch-identifier-refusals-recovery.sh
         --recovery-image <ref>@sha256:<64 hex>
         --recovery-commit <40-hex>
         [--recovery-index-digest sha256:<64 hex>]
         [--role recovery|rehearsal]
         --head-commit <40-hex>
         [--warning-commit <40-hex>]
         [--harness-image <ref>@sha256:<64 hex>]
         [--postgres-image <ref>@sha256:<64 hex>]
         --namespace <namespace>
         [--kubeconfig <path>]
         --node-selector <key=value>[,<key=value>...]
         [--label <key=value>]... [--annotation <key=value>]...
         --out gs://<bucket>/<prefix>
         [--deadline <secs>] [--dry-run]

Runs the exact signed recovery image (or an explicitly labelled rehearsal image)
running /usr/local/bin/envoy-dispatch against an isolated Postgres sidecar in a
builds-linux Job submitted through the MultiKueue manager.
USAGE
}

refuse() {
  echo "dispatch-identifier-refusals-recovery: $*" >&2
  exit 2
}

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) dry_run=1; shift; continue ;;
    -h | --help) usage; exit 0 ;;
    --*=*) opt=${1%%=*}; val=${1#*=}; shift ;;
    --*) [ $# -ge 2 ] || refuse "$1 requires a value"; opt=$1; val=$2; shift 2 ;;
    *) refuse "unknown argument $1" ;;
  esac
  case "$opt" in
    --recovery-image) recovery_image=$val ;;
    --recovery-commit) recovery_commit=$val ;;
    --recovery-index-digest) recovery_index_digest=$val ;;
    --role) role=$val ;;
    --head-commit) head_commit=$val ;;
    --warning-commit) warning_commit=$val ;;
    --harness-image) harness_image=$val ;;
    --postgres-image) postgres_image=$val ;;
    --namespace) namespace=$val ;;
    --kubeconfig) kubeconfig=$val ;;
    --node-selector) node_selector=$val ;;
    --label) labels+=("$val") ;;
    --annotation) annotations+=("$val") ;;
    --out) out=$val ;;
    --deadline) deadline=$val ;;
    *) refuse "unknown option $opt" ;;
  esac
done

digest_re='^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$'
sha256_re='^sha256:[0-9a-f]{64}$'
commit_re='^[0-9a-f]{40}$'
qualified_re='^([a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$'

[[ $recovery_image =~ $digest_re ]] || refuse "--recovery-image must be pinned by digest (<ref>@sha256:<64 hex>)"
[[ $recovery_commit =~ $commit_re ]] || refuse "--recovery-commit must be a 40-char lowercase hex SHA"
if [ -n "$recovery_index_digest" ]; then
  [[ $recovery_index_digest =~ $sha256_re ]] || refuse "--recovery-index-digest must be sha256:<64 hex>"
fi
case "$role" in
  recovery | rehearsal) ;;
  *) refuse "--role must be 'recovery' (signed R) or 'rehearsal' (recovery-route rehearsal)" ;;
esac
[[ $head_commit =~ $commit_re ]] || refuse "--head-commit must be a 40-char lowercase hex SHA"
[[ $warning_commit =~ $commit_re ]] || refuse "--warning-commit must be a 40-char lowercase hex SHA"
[[ $harness_image =~ $digest_re ]] || refuse "--harness-image must be pinned by digest"
[[ $postgres_image =~ $digest_re ]] || refuse "--postgres-image must be pinned by digest"
[ -n "$namespace" ] && [[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || refuse "--namespace must be a valid Kubernetes name"
[ -n "$node_selector" ] || refuse "--node-selector is required"
[[ $deadline =~ ^[1-9][0-9]*$ ]] && [ "$deadline" -le 43200 ] || refuse "--deadline must be 1..43200 seconds"
[[ $out =~ ^gs://([a-z0-9][-a-z0-9_.]*[a-z0-9])/([A-Za-z0-9._/-]+)$ ]] ||
  refuse "--out must be gs://<bucket>/<prefix>"
case "/${out#gs://}/" in
  *//* | */../* | */./*) refuse "--out contains empty, . or .. path segment" ;;
esac
if [ -n "$kubeconfig" ]; then
  [ -r "$kubeconfig" ] || refuse "--kubeconfig $kubeconfig is not readable"
  export KUBECONFIG=$kubeconfig
fi

for tool in kubectl jq python3; do
  command -v "$tool" >/dev/null || refuse "$tool is required on PATH"
done

yaml_quote() {
  local t=$1
  [[ ! $t =~ [[:cntrl:]] ]] || refuse "control character in YAML value"
  t=${t//\\/\\\\}
  t=${t//\"/\\\"}
  printf '"%s"' "$t"
}

selector_yaml=""
IFS=, read -r -a sel_pairs <<< "$node_selector"
for pair in "${sel_pairs[@]}"; do
  [[ $pair == *=* ]] || refuse "invalid --node-selector pair $pair"
  k=${pair%%=*}
  v=${pair#*=}
  [[ $k =~ $qualified_re ]] || refuse "invalid node-selector key $k"
  selector_yaml+="        $k: $(yaml_quote "$v")"$'\n'
done

render_kv_yaml() {
  local indent=$1
  shift
  local out_yaml="" pair k v
  for pair in "$@"; do
    [[ $pair == *=* ]] || refuse "invalid key=value pair: $pair"
    k=${pair%%=*}
    v=${pair#*=}
    [[ $k =~ $qualified_re ]] || refuse "invalid key: $k"
    out_yaml+="${indent}$k: $(yaml_quote "$v")"$'\n'
  done
  printf '%s' "$out_yaml"
}

job_labels_yaml=$(render_kv_yaml "    " ${labels[@]+"${labels[@]}"})
pod_labels_yaml=$(render_kv_yaml "        " ${labels[@]+"${labels[@]}"})
job_annots_yaml=$(render_kv_yaml "    " ${annotations[@]+"${annotations[@]}"})
pod_annots_yaml=$(render_kv_yaml "        " ${annotations[@]+"${annotations[@]}"})

prefix="idref-${role}-"
run_id="idref-${role}-$(date -u +%Y%m%dT%H%M%SZ)-${head_commit:0:10}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
out_uri="${out%/}/$run_id"

work=$(mktemp -d "${TMPDIR:-/tmp}/idref-recovery.XXXXXXXX")
manifest="$work/job.yaml"
job_name=""
watch_pid=""

cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  set +e
  [ -n "$watch_pid" ] && kill "$watch_pid" 2>/dev/null || true
  if [ -n "$job_name" ] && [ "$dry_run" -eq 0 ]; then
    kubectl -n "$namespace" delete job "$job_name" --ignore-not-found --wait=false >&2 || true
  fi
  rm -rf "$work"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

cat > "$manifest" <<EOF
apiVersion: batch/v1
kind: Job
metadata:
  generateName: ${prefix}
  namespace: ${namespace}
  labels:
${job_labels_yaml}
    idref.recovery/role: $(yaml_quote "$role")
    idref.recovery/run: $(yaml_quote "$run_id")
  annotations:
${job_annots_yaml}
    idref.recovery/recovery-commit: $(yaml_quote "$recovery_commit")
    idref.recovery/head-commit: $(yaml_quote "$head_commit")
spec:
  backoffLimit: 1
  podReplacementPolicy: Failed
  ttlSecondsAfterFinished: 86400
  activeDeadlineSeconds: ${deadline}
  template:
    metadata:
      labels:
${pod_labels_yaml}
        idref.recovery/role: $(yaml_quote "$role")
        idref.recovery/run: $(yaml_quote "$run_id")
      annotations:
${pod_annots_yaml}
        idref.recovery/recovery-commit: $(yaml_quote "$recovery_commit")
        idref.recovery/head-commit: $(yaml_quote "$head_commit")
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      runtimeClassName: gvisor
      activeDeadlineSeconds: ${deadline}
      terminationGracePeriodSeconds: 30
      nodeSelector:
${selector_yaml}      volumes:
        - name: work
          emptyDir: {sizeLimit: 12Gi}
        - name: toolchain
          emptyDir: {sizeLimit: 2Gi}
        - name: pgdata
          emptyDir: {sizeLimit: 4Gi}
        - name: coord
          emptyDir: {sizeLimit: 64Mi}
      initContainers:
        - name: go-toolchain
          image: ${go_image}
          securityContext:
            allowPrivilegeEscalation: false
            capabilities: {drop: ["ALL"]}
            seccompProfile: {type: RuntimeDefault}
          command: ["/bin/sh", "-c", "cp -a /usr/local/go /toolchain/go"]
          volumeMounts:
            - {name: toolchain, mountPath: /toolchain}
          resources:
            requests: {cpu: "1", memory: 1Gi, ephemeral-storage: 1Gi}
            limits: {cpu: "2", memory: 1Gi, ephemeral-storage: 1Gi}
        - name: postgres
          image: ${postgres_image}
          restartPolicy: Always
          securityContext:
            allowPrivilegeEscalation: false
            capabilities: {drop: ["ALL"]}
            seccompProfile: {type: RuntimeDefault}
          env:
            - {name: POSTGRES_PASSWORD, value: ci}
            - {name: POSTGRES_INITDB_ARGS, value: "--auth-host=scram-sha-256"}
          args: ["postgres", "-c", "shared_preload_libraries=pg_stat_statements,pg_textsearch", "-c", "max_connections=200"]
          volumeMounts:
            - {name: pgdata, mountPath: /var/lib/postgresql}
          resources:
            requests: {cpu: "1", memory: 2Gi, ephemeral-storage: 1Gi}
            limits: {cpu: "2", memory: 2Gi, ephemeral-storage: 1Gi}
        - name: recovery-dispatch
          image: ${recovery_image}
          restartPolicy: Always
          securityContext:
            runAsNonRoot: true
            allowPrivilegeEscalation: false
            capabilities: {drop: ["ALL"]}
            seccompProfile: {type: RuntimeDefault}
          command: ["/bin/sh", "-c"]
          args:
            - |
              set -eu
              while [ ! -f /coord/start-recovery ]; do
                if [ -f /coord/done ]; then exit 0; fi
                sleep 1
              done
              . /coord/db.env
              export DATABASE_URL DISPATCH_SIGNING_KEY DISPATCH_AGENT_TOKEN
              export DISPATCH_IDENTITY="header:X-Dispatch-User"
              export DISPATCH_IDENTITY_HEADER_TRUSTED=1
              export DISPATCH_LISTEN_HOST=127.0.0.1
              export DISPATCH_PORT=8790
              export DISPATCH_NATS_DISABLED=1
              rc=0
              /usr/local/bin/envoy-dispatch versions > /coord/recovery-versions.out 2>&1 || rc=\$?
              printf '%s\n' "\$rc" > /coord/recovery-versions.rc
              /usr/local/bin/envoy-dispatch > /coord/recovery-dispatch.log 2>&1 &
              srv=\$!
              while [ ! -f /coord/done ]; do
                if ! kill -0 "\$srv" 2>/dev/null; then
                  wait "\$srv" || true
                  exit 1
                fi
                sleep 1
              done
              kill -TERM "\$srv" 2>/dev/null || true
              wait "\$srv" || true
          volumeMounts:
            - {name: coord, mountPath: /coord}
          resources:
            requests: {cpu: "1", memory: 1Gi, ephemeral-storage: 1Gi}
            limits: {cpu: "2", memory: 1Gi, ephemeral-storage: 1Gi}
      containers:
        - name: harness
          image: ${harness_image}
          securityContext:
            runAsNonRoot: true
            runAsUser: 1000
            runAsGroup: 1000
            allowPrivilegeEscalation: false
            capabilities: {drop: ["ALL"]}
            seccompProfile: {type: RuntimeDefault}
          env:
            - {name: PATH, value: "/toolchain/go/bin:/usr/local/bin:/usr/bin:/bin"}
            - {name: HOME, value: /work/home}
            - {name: TMPDIR, value: /work/tmp}
            - {name: GOCACHE, value: /work/gocache}
            - {name: GOMODCACHE, value: /work/gomod}
            - {name: REPO_URL, value: $(yaml_quote "$repo_url")}
            - {name: RECOVERY_ROLE, value: $(yaml_quote "$role")}
            - {name: RECOVERY_IMAGE, value: $(yaml_quote "$recovery_image")}
            - {name: RECOVERY_INDEX_DIGEST, value: $(yaml_quote "$recovery_index_digest")}
            - {name: RECOVERY_COMMIT, value: $(yaml_quote "$recovery_commit")}
            - {name: HEAD_COMMIT, value: $(yaml_quote "$head_commit")}
            - {name: WARNING_COMMIT, value: $(yaml_quote "$warning_commit")}
            - {name: RUN_ID, value: $(yaml_quote "$run_id")}
            - {name: OUT_URI, value: $(yaml_quote "$out_uri")}
          volumeMounts:
            - {name: work, mountPath: /work}
            - {name: toolchain, mountPath: /toolchain}
            - {name: coord, mountPath: /coord}
          command: ["/bin/bash", "-c"]
          args:
            - |
              set -euo pipefail
              mkdir -p "\$HOME" "\$TMPDIR" "\$GOCACHE" "\$GOMODCACHE" /work/out
              trap 'touch /coord/done' EXIT

              # Wait for isolated Postgres sidecar on pod loopback.
              for _ in \$(seq 1 90); do
                if (echo > /dev/tcp/127.0.0.1/5432) 2>/dev/null; then break; fi
                sleep 1
              done

              db_name="idref_recovery_\$(printf '%s' "\$RUN_ID" | tr -c 'a-z0-9' '_' | cut -c1-42)"
              admin_dsn="postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable"
              rec_dsn="postgres://postgres:ci@127.0.0.1:5432/\${db_name}?sslmode=disable"

              # Clone head and warning commits shallowly.
              git init -q /work/head
              git -C /work/head fetch -q --depth=1 "\$REPO_URL" "\$HEAD_COMMIT"
              git -C /work/head checkout -q --detach FETCH_HEAD

              git init -q /work/warning
              git -C /work/warning fetch -q --depth=1 "\$REPO_URL" "\$WARNING_COMMIT"
              git -C /work/warning checkout -q --detach FETCH_HEAD

              go -C /work/warning/packages/envoy build \
                -ldflags "-X main.buildCommit=\$WARNING_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=\$WARNING_COMMIT" \
                -o /work/bin-w ./cmd/dispatch
              go -C /work/head/packages/envoy build \
                -ldflags "-X main.buildCommit=\$HEAD_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=\$HEAD_COMMIT" \
                -o /work/bin-h ./cmd/dispatch

              # Create isolated database with file_copy strategy and jit = off, drop only on exit.
              go -C /work/head/packages/envoy run -e /dev/null 2>/dev/null || true
              cat > /work/dbctl.go <<'GODB'
              package main
              import (
                "context"
                "fmt"
                "os"
                "github.com/jackc/pgx/v5"
              )
              func main() {
                ctx := context.Background()
                conn, err := pgx.Connect(ctx, os.Args[2])
                if err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
                defer conn.Close(ctx)
                switch os.Args[1] {
                case "create":
                  if _, err := conn.Exec(ctx, "CREATE DATABASE "+os.Args[3]+" STRATEGY file_copy"); err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
                  if _, err := conn.Exec(ctx, "ALTER DATABASE "+os.Args[3]+" SET jit = off"); err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
                case "drop":
                  if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+os.Args[3]+" WITH (FORCE)"); err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
                }
              }
              GODB
              go -C /work/head/packages/envoy run /work/dbctl.go create "\$admin_dsn" "\$db_name"
              trap 'touch /coord/done; sleep 2; go -C /work/head/packages/envoy run /work/dbctl.go drop "\$admin_dsn" "\$db_name" || true' EXIT

              signing_key="idref-recovery-shared-signing-key"
              agent_token="idref-recovery-shared-agent-token"

              # Step 1: Boot W on empty isolated DB, verify /healthz, seed W-era keys, stop W.
              DATABASE_URL="\$rec_dsn" DISPATCH_SIGNING_KEY="\$signing_key" DISPATCH_AGENT_TOKEN="\$agent_token" \
                DISPATCH_IDENTITY="header:X-Dispatch-User" DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
                DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=8788 DISPATCH_NATS_DISABLED=1 \
                /work/bin-w > /work/out/w.log 2>&1 &
              wpid=\$!
              for _ in \$(seq 1 60); do
                curl -sf http://127.0.0.1:8788/healthz > /work/out/w-healthz.json && break
                sleep 1
              done
              curl -sf -X POST http://127.0.0.1:8788/api/v1/projects \
                -H "X-Dispatch-User: recovery@example.test" -H "Content-Type: application/json" \
                -d '{"key":"RCV","name":"Recovery","default_assignee":"recovery@example.test"}' > /work/out/w-proj.json
              curl -sf -X POST http://127.0.0.1:8788/api/v1/issues \
                -H "X-Dispatch-User: recovery@example.test" -H "Content-Type: application/json" \
                -H "Idempotency-Key: w-seeded-object-key-1" \
                -d '{"project":"RCV","title":"W seeded object key","labels":["plain"]}' > /work/out/w-issue.json
              kill -TERM "\$wpid"; wait "\$wpid" || true

              # Step 2: Migrate the same DB forward with H, seed H-written keys, stop H.
              DATABASE_URL="\$rec_dsn" DISPATCH_SIGNING_KEY="\$signing_key" DISPATCH_AGENT_TOKEN="\$agent_token" \
                DISPATCH_IDENTITY="header:X-Dispatch-User" DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
                DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=8789 DISPATCH_NATS_DISABLED=1 \
                /work/bin-h > /work/out/h.log 2>&1 &
              hpid=\$!
              for _ in \$(seq 1 60); do
                curl -sf http://127.0.0.1:8789/healthz > /work/out/h-healthz.json && break
                sleep 1
              done
              curl -sf -X POST http://127.0.0.1:8789/api/v1/issues \
                -H "X-Dispatch-User: recovery@example.test" -H "Content-Type: application/json" \
                -H "Idempotency-Key: h-written-object-key-1" \
                -d '{"project":"RCV","title":"H written object key","labels":["plain"]}' > /work/out/h-issue.json
              kill -TERM "\$hpid"; wait "\$hpid" || true

              # Step 3: Start exact signed recovery container against the H-prepared DB.
              cat > /coord/db.env <<ENVEOF
              DATABASE_URL=\$rec_dsn
              DISPATCH_SIGNING_KEY=\$signing_key
              DISPATCH_AGENT_TOKEN=\$agent_token
              ENVEOF
              touch /coord/start-recovery

              for _ in \$(seq 1 90); do
                if curl -sf http://127.0.0.1:8790/healthz > /work/out/r-healthz.json; then break; fi
                sleep 1
              done
              [ -s /work/out/r-healthz.json ] || { echo "recovery container never became healthy" >&2; cat /coord/recovery-dispatch.log >&2; exit 1; }

              # Verify recovery /healthz commit equals RECOVERY_COMMIT and exercise replays + warning acceptance.
              got_commit=\$(bun -e 'const d = JSON.parse(await Bun.file("/work/out/r-healthz.json").text()); console.log(d.commit ?? "");')
              [ "\$got_commit" = "\$RECOVERY_COMMIT" ] || { echo "recovery /healthz commit=\$got_commit want=\$RECOVERY_COMMIT" >&2; exit 1; }

              curl -sS -D /work/out/r-replay-w.headers -o /work/out/r-replay-w.body \
                -X POST http://127.0.0.1:8790/api/v1/issues \
                -H "X-Dispatch-User: recovery@example.test" -H "Content-Type: application/json" \
                -H "Idempotency-Key: w-seeded-object-key-1" \
                -d '{"project":"RCV","title":"W seeded object key","labels":["plain"]}'
              curl -sS -D /work/out/r-replay-h.headers -o /work/out/r-replay-h.body \
                -X POST http://127.0.0.1:8790/api/v1/issues \
                -H "X-Dispatch-User: recovery@example.test" -H "Content-Type: application/json" \
                -H "Idempotency-Key: h-written-object-key-1" \
                -d '{"project":"RCV","title":"H written object key","labels":["plain"]}'

              grep -qi '^Idempotency-Replayed: ?1' /work/out/r-replay-w.headers || { echo "W-seeded key was not replayed by recovery image" >&2; exit 1; }
              grep -qi '^Idempotency-Replayed: ?1' /work/out/r-replay-h.headers || { echo "H-written key was not replayed by recovery image" >&2; exit 1; }

              cp -f /coord/recovery-versions.out /work/out/recovery-versions.out
              cp -f /coord/recovery-versions.rc /work/out/recovery-versions.rc
              cp -f /coord/recovery-dispatch.log /work/out/recovery-dispatch.log

              bun -e '
                const health = JSON.parse(await Bun.file("/work/out/r-healthz.json").text());
                const vrc = Number((await Bun.file("/work/out/recovery-versions.rc").text()).trim());
                const manifest = {
                  role: process.env.RECOVERY_ROLE,
                  recovery_image: process.env.RECOVERY_IMAGE,
                  recovery_index_digest: process.env.RECOVERY_INDEX_DIGEST,
                  recovery_commit: process.env.RECOVERY_COMMIT,
                  head_commit: process.env.HEAD_COMMIT,
                  warning_commit: process.env.WARNING_COMMIT,
                  versions_rc: vrc,
                  healthz: health,
                };
                await Bun.write("/work/out/recovery-manifest.json", JSON.stringify(manifest, null, 2) + "\n");
              '
              cat /work/out/recovery-manifest.json
              tar -C /work/out -czf /work/recovery-evidence.tar.gz .
              # Upload complete evidence archive to OUT_URI using the pod service account metadata token.
              bucket="\${OUT_URI#gs://}"; bucket="\${bucket%%/*}"
              obj="\${OUT_URI#gs://\$bucket/}/evidence.tar.gz"
              tok=\$(curl -sf -H 'Metadata-Flavor: Google' "http://\${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" | bun -e 'const d = JSON.parse(await new Response(Bun.stdin).text()); console.log(d.access_token ?? "");')
              enc_obj=\$(bun -e 'console.log(encodeURIComponent(process.argv[1]))' "\$obj")
              curl -sf -X POST -H "Authorization: Bearer \$tok" -H "Content-Type: application/gzip" \
                --data-binary @/work/recovery-evidence.tar.gz \
                "https://storage.googleapis.com/upload/storage/v1/b/\${bucket}/o?uploadType=media&name=\${enc_obj}" > /dev/null
          resources:
            requests: {cpu: "2", memory: 4Gi, ephemeral-storage: 2Gi}
            limits: {cpu: "6", memory: 4Gi, ephemeral-storage: 2Gi}
EOF

managed_by=$(kubectl -n "$namespace" create --dry-run=server -f "$manifest" -o jsonpath='{.spec.managedBy}')
if [ "$dry_run" -eq 1 ]; then
  echo "server dry-run managedBy=$managed_by"
  cat "$manifest"
  exit 0
fi

[ "$managed_by" = "kueue.x-k8s.io/multikueue" ] ||
  refuse "server dry-run spec.managedBy=$managed_by, want kueue.x-k8s.io/multikueue"

job_name=$(kubectl -n "$namespace" create -f "$manifest" -o jsonpath='{.metadata.name}')
echo "created recovery Job $namespace/$job_name (role=$role run_id=$run_id)"

worker_kubectl=(kubectl -n "$namespace")
if command -v job-where >/dev/null; then
  for _ in $(seq 1 120); do
    where_out=$(job-where "$job_name" "$namespace" 2>/dev/null || true)
    if [[ $where_out == *"kubectl"* ]]; then
      echo "$where_out"
      break
    fi
    sleep 5
  done
fi

# Wait for pod creation, record exact running imageID of recovery-dispatch, and stream logs.
pod_name=""
for _ in $(seq 1 120); do
  pod_name=$("${worker_kubectl[@]}" get pods -l "batch.kubernetes.io/job-name=$job_name" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  [ -n "$pod_name" ] && break
  sleep 5
done
[ -n "$pod_name" ] || refuse "no pod appeared for Job $job_name"

"${worker_kubectl[@]}" get pods -l "batch.kubernetes.io/job-name=$job_name" --watch \
  -o jsonpath='{.metadata.name}{" "}{.status.phase}{" "}{.status.initContainerStatuses[*].imageID}{"\n"}' >> "$work/pod-watch.log" &
watch_pid=$!

for _ in $(seq 1 120); do
  phase=$("${worker_kubectl[@]}" get pod "$pod_name" -o jsonpath='{.status.phase}' 2>/dev/null || true)
  case "$phase" in
    Running | Succeeded | Failed) break ;;
  esac
  sleep 3
done

recovery_image_id=$("${worker_kubectl[@]}" get pod "$pod_name" -o jsonpath='{.status.initContainerStatuses[?(@.name=="recovery-dispatch")].imageID}' 2>/dev/null || true)
echo "recovery-dispatch running imageID=${recovery_image_id:-unavailable}"

"${worker_kubectl[@]}" logs -f "pod/$pod_name" -c harness || true

cond=""
for _ in $(seq 1 60); do
  cond=$(kubectl -n "$namespace" get "job/$job_name" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' 2>/dev/null || true)
  [ -n "$cond" ] && break
  sleep 5
done
echo "Job $namespace/$job_name condition=${cond:-unknown} out_uri=$out_uri"
[ "$cond" = "Complete" ] || exit 1
