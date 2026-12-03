# shellcheck shell=bash
# A throwaway kind cluster running Agent Sandbox's controller under gVisor, for a test of Legion's
# Sandbox runtime on an amd64 Linux host: the rig of the kind job of ci.yaml, which
# packages/daemon/internal/kindtest drives from a Go test, and the cluster of each arm of
# scripts/e2e/issue-pod-start-kind.sh, a tool a person runs by hand. Sourced by the caller, never
# run. The caller defines `note MESSAGE` (one indented observation line) and `fail MESSAGE` (ends
# the run, naming its check) before it calls a function here, and calls kind_sandbox_teardown when
# it ends, so the cluster goes on any exit.
#
# Every pin of the rig is here: kind's release, which kind_sandbox_install_kind downloads, held to
# its sha256, and kind_sandbox_create holds the binary to; the node image, busybox and PostgreSQL
# by digest, each a row of .github/ci-images.yaml, which .github/scripts/check-ci-images.sh holds
# this file to; Agent Sandbox's v1.0.3 manifest, vendored beside its CRD in
# packages/daemon/internal/runtime/sandbox/testdata (the manifest's own header says how it differs
# from the release); and gVisor's dated release by sha512.
#
# The rig's fetches are kind_sandbox_fetch's alone, so a caller that runs it in a set-up step
# leaves the process that runs the rest nothing to fetch: the kind job runs it, and brings the
# cluster up, before its rule (.github/actions/kind/cluster.sh), and runs its tests in a cgroup
# whose outbound connections reach loopback and the kind network's bridge alone
# (.github/scripts/test-fence.sh). The worker image under test is imported onto the node from an
# archive (kind_sandbox_import_image), never pulled: the kind job's archive, or the one
# kind_sandbox_save_worker_image writes of a published worker image for the issue-pod start tool.
# The cluster pulls from ghcr.io alone (kind_sandbox_create), and once kind_sandbox_route_stand_ins
# has run its pods resolve no name outside cluster.local and the rig's stand-ins
# (kind_sandbox_check_public_dns). The issue-pod start tool routes no stand-ins, since its pods
# clone from GitHub itself, so its CoreDNS keeps kind's forward to the node's resolver.
#
# kind_retry COMMAND... runs COMMAND, a read of the network, up to kind_retry_tries times,
# kind_retry_pause seconds apart: it prints each try that failed, with its status, on standard
# error, and returns the last try's status when every try failed. Each fetch of kind_sandbox_fetch
# and kind_sandbox_save_worker_image goes through it, and so do the kind job's `go mod download`
# (.github/actions/kind/build) and its runtime legs' `bun install` (.github/actions/kind).
# kind_sandbox_install_kind DIR downloads the pinned kind into DIR, held to its sha256, and makes
# it kind_bin.
# kind_sandbox_fetch DIR fetches what the rig runs: the pinned kind into DIR/kind
# (kind_sandbox_install_kind), gVisor's release into DIR/gvisor.tar.zstd, held to its sha512, and,
# beside those two downloads, the node image into Docker; and it makes the kind network the cluster
# joins, as kind makes it, so a rule naming the network's bridge can stand before the cluster does.
# kind_sandbox_use NAME WORK names the cluster NAME and its files in WORK for the functions below,
# with no cluster made: a caller that runs each function in a shell of its own (internal/kindtest)
# calls it first in each.
# kind_sandbox_create NAME WORK [API_PORT [VOLUMES]] makes the cluster NAME, on the pinned node
# image, with its kubeconfig in a file of WORK (kind_kubeconfig) and the context kind-NAME
# (kind_context). Its one node (kind_node) carries no label or taint of Legion's, since Legion's
# pods share a cluster's general nodes, and the cluster has the legion namespace and kind's
# standard storage class. With API_PORT, the API server listens on 127.0.0.1:API_PORT, and its
# service-account issuer is https://127.0.0.1:API_PORT, whose discovery document and keys anyone
# may read, so a process of the host verifies a pod's service-account token as a broker does; an
# empty API_PORT leaves kind's own. VOLUMES, where given, is a host directory that holds the
# node's local-path volumes, the ones that class makes: a kind extraMounts entry puts it at
# /var/local-path-provisioner, where kind's provisioner writes each volume, so a run whose volumes
# outgrow the disk of docker's own storage puts them on a disk with room. kind delete cluster
# leaves the volumes' files there, for the caller to remove. Its node's containerd pulls from
# ghcr.io and from no other registry (/etc/containerd/certs.d/_default points every other one at
# kind_no_registry, an address of the node's own where nothing listens). kind_k runs kubectl
# against that file and context alone, so the caller's kubeconfig and its current context are
# never read. This host routes the node's pod subnet through the node's address on the kind
# network (kind_route_pods).
# kind_sandbox_install_agent_sandbox applies Agent Sandbox's CRD and manifest and waits for its
# controller.
# kind_sandbox_install_gvisor FETCHED WORK installs gVisor's release, which kind_sandbox_fetch
# left in FETCHED, unpacked in WORK, into the node's containerd as the runsc handler with a gvisor
# RuntimeClass, and holds a runtimeClassName: gvisor pod to gVisor's kernel.
# kind_sandbox_import_image ARCHIVE DIGEST REPOSITORY imports ARCHIVE, an OCI layout tar of the
# worker image under test (the kind job's docker archive, with zstd layers, or the archive
# kind_sandbox_save_worker_image writes), into the node's containerd as REPOSITORY@DIGEST, DIGEST
# being the manifest digest the layout's index.json names. It fails, naming what the node holds,
# where the node then holds no REPOSITORY@DIGEST.
# kind_sandbox_worker_image COMMIT prints the worker image of COMMIT by digest: the digest the
# registry gives ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of COMMIT>, which
# .github/workflows/worker-image.yaml publishes, read with an anonymous pull token. It fails where
# ghcr.io gives no token, and returns 1, printing nothing, where the registry has no such tag, so
# the caller fails naming the tag and what publishes it.
# kind_sandbox_save_worker_image IMAGE ARCHIVE writes ARCHIVE, an OCI layout tar of IMAGE, a
# worker image kind_sandbox_worker_image named by digest: its manifest, its config and each of its
# layers, read from ghcr.io with a fresh anonymous pull token for each read (kind_pull_header) and
# each held to its digest, with an index.json naming that manifest by IMAGE's digest, so
# kind_sandbox_import_image puts IMAGE on the node under the very reference its pods name. It
# fails where IMAGE's digest names no single image manifest.
# kind_sandbox_internal_kubeconfig FILE writes the kubeconfig a container on the kind network reads,
# whose server is the node's address on that network.
# kind_sandbox_on_kind NAME WORK OPTION… -- COMMAND… runs COMMAND, a static binary of WORK, in a
# busybox container (kind_busybox_image) named <the cluster>-NAME on the kind network beside the
# node, with WORK mounted at its own path, as the caller's user, and each docker run OPTION: the
# pods reach the kind network's containers, while a host firewall can drop what they send the host
# at the network's gateway. The caller's EXIT trap removes the container by that name.
# kind_sandbox_route_stand_ins ADDRESS GITHUB_PORT GITHUB_PLAIN_PORT SITES_PORT SITE... sends the
# cluster's pods to ADDRESS:GITHUB_PORT for github.com and api.github.com on 443 and to
# ADDRESS:GITHUB_PLAIN_PORT on 80, the fake GitHub's plain-HTTP listener, and to ADDRESS:SITES_PORT
# on 443 for each SITE, the public TLS hosts the rig stands in for beside GitHub
# (internal/kindtest's TLSSites.Hosts: the npm registry and the pods' web-search provider): for
# each, a selectorless Service whose one endpoint is that address, and a CoreDNS answer naming its
# cluster IP (kind_github_address, kind_sites_address). CoreDNS (kind_corefile) answers NXDOMAIN
# for every other name outside cluster.local, with no forward to the runner's resolver, and logs
# each such answer. It returns once every CoreDNS pod serves that Corefile (kind_wait_coredns).
# The rule reaches pods alone: the node, and containerd's pulls, resolve through Docker's DNS.
# kind_sandbox_check_public_dns runs a pod of the pinned busybox that looks up a public name
# (kind_public_name) and prints `CHECK kind-dns-public-name: PASS` where the answer is NXDOMAIN, and
# `CHECK kind-dns-public-name: FAIL: <what it got>` and returns 1 otherwise: the rig's own check
# that its pods reach no public DNS.
# kind_sandbox_start_postgres PASSWORD starts a PostgreSQL server in the cluster (pgvector's image,
# the services: Postgres of CI's other jobs), whose superuser postgres has PASSWORD, on a Service
# the cluster's pods reach at its cluster IP and this host reaches at the node's address on the
# kind network and the Service's node port, once it accepts connections.
# kind_sandbox_cluster_state EVIDENCE writes what the cluster holds to EVIDENCE: its nodes and
# every pod, the legion namespace's Sandboxes and volume claims, the descriptions of the legion
# and postgres namespaces' pods and each of their containers' logs, init containers included,
# every event, CoreDNS's ConfigMap and pods, the stand-ins' Services and EndpointSlices, and the
# Agent Sandbox controller's log.
# kind_sandbox_prepared_state DIR EVIDENCE writes kind_sandbox_cluster_state's files for the
# cluster a kind job's set-up brought up in DIR (.github/actions/kind/cluster.sh), where that
# cluster outlived the test process, and says what it found where it did not.
# kind_sandbox_teardown STATUS EVIDENCE prints each name CoreDNS answered NXDOMAIN for, saves each
# node's containerd journal to EVIDENCE/containerd-<node>.journal and names each image the nodes
# pulled from it (kind_node_pulls), then, when STATUS is not 0, writes what the cluster held to
# EVIDENCE (kind_sandbox_cluster_state), deletes the routes kind_route_pods made, and deletes the
# cluster. It does nothing before kind_sandbox_use or kind_sandbox_create has named a cluster, and
# deletes nothing once the cluster is gone. It returns 3 when kind_node_pulls fails, except for
# journals with no pull when STATUS is not 0: a rig that failed before its first pull leaves those.
#
# LEGION_E2E_KIND names the kind binary when kind_sandbox_install_kind has not run in this shell.

kind_bin=${LEGION_E2E_KIND:-kind}
kind_cluster=
kind_context=
kind_kubeconfig=
kind_node=
kind_pod_routes=
kind_github_address=
kind_sites_address=

kind_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)

# The kind release, held to the sha256 of its linux-amd64 binary, and the node image its release
# notes name the default of (Kubernetes v1.37.0, kindest/node at this digest).
kind_version=v0.33.0
kind_release_url=https://github.com/kubernetes-sigs/kind/releases/download/$kind_version/kind-linux-amd64
kind_release_sha256=aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d
kind_node_image=ghcr.io/cybermonklabs/legion/ci@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5
# The busybox of the gVisor check pod, the public-name check pod and kind_sandbox_on_kind's
# containers (1.37), and PostgreSQL with pgvector.
kind_busybox_image=ghcr.io/cybermonklabs/legion/ci@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec
kind_postgres_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11

kind_agent_sandbox_crd=$kind_root/packages/daemon/internal/runtime/sandbox/testdata/sandboxes.agents.x-k8s.io.yaml
kind_agent_sandbox_manifest=$kind_root/packages/daemon/internal/runtime/sandbox/testdata/agent-sandbox-v1.0.3.yaml
kind_gvisor_url=https://storage.googleapis.com/gvisor/releases/release/20261012.0/x86_64/gvisor.tar.zstd
kind_gvisor_sha512=ce2e1aeb853c104e854dea6644333a1dba0fbc9dd1646af97e1d013fdf810da6d4176dd96f2139d7b055e5382117c0d7c4567ebd64ed9bef47fdd15f80fd67ab
# The kind network, as kind v0.33 makes it when none is there (pkg/cluster/internal/providers/
# docker/network.go): a bridge that masquerades, the default bridge's MTU, and the IPv6 subnet
# kind derives from the name "kind".
kind_network=kind
kind_network_ipv6_subnet=fc00:f853:ccd:e793::/64
# Where the node's containerd sends a pull from a registry the rig does not name: its own loopback,
# on a port nothing listens on, so the pull is refused on the node and no packet leaves it.
kind_no_registry=127.0.0.1:1
# The public name a pod of the rig looks up, which CoreDNS must answer NXDOMAIN
# (kind_sandbox_check_public_dns).
kind_public_name=example.com

kind_k() { kubectl --kubeconfig "$kind_kubeconfig" --context "$kind_context" "$@"; }

# Three tries, 10 s apart: a read that fails on every try fails its step after 20 s of pauses.
kind_retry_tries=3
kind_retry_pause=10

kind_retry() {
  local try=1 status
  while :; do
    status=0
    "$@" || status=$?
    [ "$status" -ne 0 ] || return 0
    if [ "$try" -ge "$kind_retry_tries" ]; then
      note "try $try of $kind_retry_tries failed (status $status), the last one: $*" >&2
      return "$status"
    fi
    note "try $try of $kind_retry_tries failed (status $status), the next in $kind_retry_pause s: $*" >&2
    sleep "$kind_retry_pause"
    try=$((try + 1))
  done
}

kind_sandbox_install_kind() {
  kind_retry curl -fsSLo "$1/kind" "$kind_release_url"
  echo "$kind_release_sha256  $1/kind" | sha256sum -c -
  chmod +x "$1/kind"
  kind_bin=$1/kind
  note "$("$kind_bin" version)"
}

kind_sandbox_fetch() {
  local dir=$1 mtu pull status=0
  mkdir -p "$dir"
  # The node image's pull runs beside the two downloads. What it prints waits in two files until
  # it ends, so its lines keep their stream and their place after the downloads' lines, and no
  # process of it holds the caller's output open after a download fails.
  kind_retry docker pull --quiet "$kind_node_image" >"$dir/node-image.out" 2>"$dir/node-image.err" &
  pull=$!
  kind_sandbox_install_kind "$dir"
  kind_retry curl -fsSLo "$dir/gvisor.tar.zstd" "$kind_gvisor_url"
  echo "$kind_gvisor_sha512  $dir/gvisor.tar.zstd" | sha512sum -c -
  wait "$pull" || status=$?
  cat "$dir/node-image.err" >&2
  cat "$dir/node-image.out"
  rm -f "$dir/node-image.out" "$dir/node-image.err"
  [ "$status" = 0 ] || return "$status"
  note "pulled the node image $kind_node_image"
  if ! docker network inspect "$kind_network" >/dev/null 2>&1; then
    mtu=$(docker network inspect bridge --format '{{index .Options "com.docker.network.driver.mtu"}}' 2>/dev/null || true)
    local options=(-o com.docker.network.bridge.enable_ip_masquerade=true)
    [[ ! $mtu =~ ^[1-9][0-9]*$ ]] || options+=(-o "com.docker.network.driver.mtu=$mtu")
    docker network create -d=bridge "${options[@]}" --ipv6 --subnet "$kind_network_ipv6_subnet" "$kind_network" >/dev/null
  fi
  note "the $kind_network network: $(docker network inspect "$kind_network" --format '{{range .IPAM.Config}}{{.Subnet}} {{end}}')"
}

kind_sandbox_use() {
  kind_cluster=$1 kind_context=kind-$1 kind_kubeconfig=$2/kubeconfig kind_node=$1-control-plane
  kind_pod_routes=$2/pod-routes
}

kind_sandbox_create() {
  kind_sandbox_use "$1" "$2"
  local port=${3:-} volumes=${4:-} config=$2/kind-config.yaml version
  version=$("$kind_bin" version 2>&1) || fail "no kind runs as $kind_bin: $version; fetch the pinned one with kind_sandbox_install_kind"
  [[ $version == "kind $kind_version "* ]] ||
    fail "the rig is pinned to kind $kind_version, and $kind_bin is $version; fetch the pinned one with kind_sandbox_install_kind"
  {
    printf 'kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\n'
    [ -z "$port" ] || printf 'networking:\n  apiServerAddress: 127.0.0.1\n  apiServerPort: %s\n' "$port"
    printf 'nodes:\n- role: control-plane\n  image: %s\n' "$kind_node_image"
    [ -z "$volumes" ] || printf '  extraMounts:\n  - hostPath: %s\n    containerPath: /var/local-path-provisioner\n' "$volumes"
    # Kubernetes 1.37 takes kubeadm's v1beta4 configuration alone, whose extraArgs is a list of
    # name and value; a patch naming that apiVersion is applied as written, and kubeadm lets an
    # extra argument override its own default (https://kubernetes.default.svc.cluster.local).
    [ -z "$port" ] || cat <<EOF
  kubeadmConfigPatches:
  - |
    apiVersion: kubeadm.k8s.io/v1beta4
    kind: ClusterConfiguration
    apiServer:
      extraArgs:
      - name: service-account-issuer
        value: https://127.0.0.1:$port
      - name: service-account-jwks-uri
        value: https://127.0.0.1:$port/openid/v1/jwks
EOF
  } >"$config"
  "$kind_bin" create cluster --name "$kind_cluster" --config "$config" --kubeconfig "$kind_kubeconfig" --wait 180s
  # containerd reads a registry's hosts.toml under /etc/containerd/certs.d at each pull, and the
  # _default directory's for every registry with no directory of its own: ghcr.io keeps its own
  # server, and every other registry is sent to kind_no_registry, where the pull is refused.
  docker exec "$kind_node" sh -c 'mkdir -p /etc/containerd/certs.d/_default /etc/containerd/certs.d/ghcr.io &&
    printf "server = \"http://%s\"\n" "$1" >/etc/containerd/certs.d/_default/hosts.toml &&
    printf "server = \"https://ghcr.io\"\n" >/etc/containerd/certs.d/ghcr.io/hosts.toml' sh "$kind_no_registry"
  note "the node's containerd pulls from ghcr.io and sends a pull from any other registry to $kind_no_registry"
  kind_k create namespace legion
  kind_k get storageclass standard -o name
  if [ -n "$port" ]; then
    kind_k create clusterrolebinding service-account-issuer-discovery-anonymous \
      --clusterrole=system:service-account-issuer-discovery --group=system:unauthenticated
    note "the API server's service-account issuer is https://127.0.0.1:$port; anyone may read its discovery document and keys"
  fi
  note "$("$kind_bin" version), node $(kind_k get node "$kind_node" -o jsonpath='{.status.nodeInfo.kubeletVersion}, allocatable {.status.allocatable.cpu} cpu, {.status.allocatable.memory} memory, {.status.allocatable.ephemeral-storage} ephemeral storage')${volumes:+, local-path volumes in $volumes}"
  kind_route_pods
}

# kind_route_pods routes, from this host, the node's pod subnet (its spec.podCIDR, IPv4 as the
# rig's kind config leaves the cluster) through the node's address on the kind network, so a
# process here reaches a pod at the pod's own address, as a daemon outside the cluster does
# (internal/runtime/sandbox's readCacheHealth reads each repository cache's /healthz there): what
# it sends leaves through the kind network's bridge, which the kind job's rule passes. The route
# goes into kind_pod_routes, for kind_sandbox_teardown to delete. Where sudo -n is refused, it says
# that pod addresses are not routed from this host, and goes on.
kind_route_pods() {
  local cidr="" via refused deadline=$((SECONDS + 60))
  if ! refused=$(sudo -n true 2>&1); then
    note "pod addresses are not routed from this host, since sudo -n is refused: $refused"
    return 0
  fi
  # The controller manager gives the node its subnet once the node registers, which --wait
  # covers; the read waits a little for it all the same.
  until [ -n "$cidr" ]; do
    [ "$SECONDS" -lt "$deadline" ] || fail "the node $kind_node has no pod subnet (spec.podCIDR) after 60 s"
    cidr=$(kind_k get node "$kind_node" -o jsonpath='{.spec.podCIDR}')
    [ -n "$cidr" ] || sleep 1
  done
  via=$(docker inspect --format "{{with index .NetworkSettings.Networks \"$kind_network\"}}{{.IPAddress}}{{end}}" "$kind_node")
  [ -n "$via" ] || fail "the node $kind_node has no address on the $kind_network network to route $cidr through"
  sudo -n ip route replace "$cidr" via "$via"
  printf '%s %s\n' "$cidr" "$via" >>"$kind_pod_routes"
  note "this host routes the cluster's pod subnet: $(ip route show "$cidr")"
}

kind_sandbox_install_agent_sandbox() {
  kind_k apply -f "$kind_agent_sandbox_crd"
  # `kubectl wait --for=condition=` refuses a CRD whose status holds no conditions yet, which a
  # wait issued right after the create can meet (CI run 44538419665: ".status.conditions accessor
  # error: <nil>"), so this reads the condition until it is True, for at most 60 seconds.
  local established="" deadline=$((SECONDS + 60))
  until [ "$established" = True ]; do
    [ "$SECONDS" -lt "$deadline" ] || fail "the Sandbox CRD is not Established after 60 s"
    sleep 1
    established=$(kind_k get crd/sandboxes.agents.x-k8s.io \
      -o jsonpath='{.status.conditions[?(@.type=="Established")].status}' 2>/dev/null || true)
  done
  kind_k apply -f "$kind_agent_sandbox_manifest"
  kind_k -n agent-sandbox-system rollout status deployment/agent-sandbox-controller --timeout=300s
}

kind_sandbox_install_gvisor() {
  local archive=$1/gvisor.tar.zstd
  echo "$kind_gvisor_sha512  $archive" | sha512sum -c - ||
    fail "$archive is not gVisor's pinned release; fetch it with kind_sandbox_fetch"
  mkdir -p "$2/gvisor"
  tar --zstd -xf "$archive" -C "$2/gvisor"
  local part
  for part in runsc containerd-shim-runsc-v1 gvisor-bin; do
    docker cp "$2/gvisor/$part" "$kind_node:/usr/local/bin/$part"
  done
  docker exec "$kind_node" sh -c 'chown -R root:root /usr/local/bin/gvisor-bin &&
    printf "\n[plugins.\"io.containerd.grpc.v1.cri\".containerd.runtimes.runsc]\n  runtime_type = \"io.containerd.runsc.v1\"\n" >>/etc/containerd/config.toml &&
    systemctl restart containerd'
  kind_k wait --for=condition=Ready "node/$kind_node" --timeout=120s
  kind_k apply -f - <<'EOF'
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata:
  name: gvisor
handler: runsc
EOF
  kind_k run gvisor-check --image="$kind_busybox_image" --restart=Never \
    --overrides='{"spec":{"runtimeClassName":"gvisor"}}' -- dmesg
  kind_k wait --for=jsonpath='{.status.phase}'=Succeeded pod/gvisor-check --timeout=180s
  # The log is read whole before it is matched: `kind_k logs | grep -q` fails under pipefail when
  # grep's early exit stops kubectl with SIGPIPE, as in CI run 44865043944, whose log held the line.
  local logs
  logs=$(kind_k logs gvisor-check)
  [[ $logs == *'Starting gVisor'* ]] || fail "a gvisor pod's kernel is not gVisor's: $logs"
  note "a runtimeClassName: gvisor pod runs under $(docker exec "$kind_node" /usr/local/bin/runsc --version | head -1)"
  kind_k delete pod gvisor-check --wait=false
}

kind_sandbox_import_image() {
  local archive=$1 digest=$2 repository=$3 held
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail "the image to import must be named by its manifest digest (sha256:<64 hex>), got $digest"
  [ -f "$archive" ] || fail "no image archive at $archive"
  docker exec -i "$kind_node" ctr -n k8s.io images import --base-name "$repository" --digests - <"$archive"
  held=$(docker exec "$kind_node" ctr -n k8s.io images ls -q)
  grep -qxF -- "$repository@$digest" <<<"$held" ||
    fail "the node's containerd holds no $repository@$digest after importing $archive; it holds: $(tr '\n' ' ' <<<"$held")"
  note "the node's containerd holds $repository@$digest: $(docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$repository@$digest") bytes"
}

kind_sandbox_worker_image() {
  local token digest
  token=$(curl -fsS "https://ghcr.io/token?scope=repository:cybermonklabs/legion-worker:pull" | jq -er .token) ||
    fail "no anonymous pull token for ghcr.io/cybermonklabs/legion-worker"
  # The pull token goes to curl on standard input, never as an argument every process can read.
  digest=$(printf 'Authorization: Bearer %s\n' "$token" | curl -fsSI -H @- \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
    "https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/sha-${1:0:12}" | tr -d '\r' | awk 'tolower($1) == "docker-content-digest:" {print $2}') || true
  [[ $digest == sha256:* ]] || return 1
  echo "ghcr.io/cybermonklabs/legion-worker@$digest"
}

# kind_pull_header FILE writes to FILE the Authorization header of a fresh anonymous pull token of
# ghcr.io/cybermonklabs/legion-worker, so the token reaches curl in a file and never as an argument
# every process can read. kind_sandbox_save_worker_image writes one before each of its reads, so
# no read of a large image outlives its token.
kind_pull_header() {
  local token
  token=$(kind_retry curl -fsS "https://ghcr.io/token?scope=repository:cybermonklabs/legion-worker:pull" | jq -er .token) ||
    fail "no anonymous pull token for ghcr.io/cybermonklabs/legion-worker"
  (umask 077 && printf 'Authorization: Bearer %s\n' "$token" >"$1")
}

kind_sandbox_save_worker_image() {
  local image=$1 archive=$2 digest=${1##*@} scratch manifest media blob
  [[ ${image%@*} == ghcr.io/cybermonklabs/legion-worker && $digest =~ ^sha256:[0-9a-f]{64}$ ]] ||
    fail "kind_sandbox_save_worker_image saves ghcr.io/cybermonklabs/legion-worker by digest (@sha256:<64 hex>), got $image"
  scratch=$(mktemp -d "$archive.XXXXXXXX")
  mkdir -p "$scratch/layout/blobs/sha256"
  manifest=$scratch/layout/blobs/sha256/${digest#sha256:}
  kind_pull_header "$scratch/header"
  kind_retry curl -fsS -H @"$scratch/header" \
    -H 'Accept: application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json' \
    -o "$manifest" "https://ghcr.io/v2/cybermonklabs/legion-worker/manifests/$digest"
  echo "${digest#sha256:}  $manifest" | sha256sum -c --quiet - || fail "the manifest ghcr.io gave for $image is not that digest's"
  media=$(jq -er '.mediaType | select(. == "application/vnd.oci.image.manifest.v1+json" or . == "application/vnd.docker.distribution.manifest.v2+json")' "$manifest") ||
    fail "$image names no single image manifest, which is what the node imports: $(jq -c '{mediaType}' "$manifest")"
  # The blob requests are redirected to GitHub's package storage, to which curl sends no
  # Authorization header, since it names another host.
  for blob in $(jq -r '.config.digest, .layers[].digest' "$manifest"); do
    [[ $blob =~ ^sha256:[0-9a-f]{64}$ ]] || fail "the manifest of $image names the blob $blob, which is no sha256 digest"
    kind_pull_header "$scratch/header"
    kind_retry curl -fsSL -H @"$scratch/header" -o "$scratch/layout/blobs/sha256/${blob#sha256:}" \
      "https://ghcr.io/v2/cybermonklabs/legion-worker/blobs/$blob"
    echo "${blob#sha256:}  $scratch/layout/blobs/sha256/${blob#sha256:}" | sha256sum -c --quiet - ||
      fail "the blob ghcr.io gave for $blob of $image is not that digest's"
  done
  printf '{"imageLayoutVersion":"1.0.0"}\n' >"$scratch/layout/oci-layout"
  jq -n --arg media "$media" --arg digest "$digest" --argjson size "$(stat -c %s "$manifest")" \
    '{schemaVersion: 2, manifests: [{mediaType: $media, digest: $digest, size: $size}]}' >"$scratch/layout/index.json"
  tar -cf "$archive" -C "$scratch/layout" oci-layout index.json blobs
  note "saved $image to $archive: its manifest, its config and $(jq '.layers | length' "$manifest") layers, $(stat -c %s "$archive") bytes"
  rm -rf "$scratch"
}

kind_sandbox_internal_kubeconfig() {
  "$kind_bin" get kubeconfig --internal --name "$kind_cluster" >"$1"
}

kind_sandbox_on_kind() {
  local name=$1 work=$2 options=()
  shift 2
  while [ "$1" != -- ]; do
    options+=("$1")
    shift
  done
  shift
  docker run --rm --name "$kind_cluster-$name" --cpus 2 --memory 2g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -e HOME=/tmp "${options[@]}" "$kind_busybox_image" "$@"
}

# kind_wait_coredns waits until every CoreDNS pod serves the Corefile kind_sandbox_route_stand_ins
# restarted it on: the pods are its Deployment's newest ReplicaSet's alone, as many as the
# Deployment asks for, each Ready and none being deleted, and the kube-dns Service's endpoints are
# those pods' addresses alone, each ready. `rollout status` returns while an old pod still answers
# through its lameduck, and a lookup sent there gets the old Corefile's forward (CI run
# 46242041031). It fails after kind_coredns_wait seconds, naming the pods and endpoints it read.
kind_coredns_wait=120
kind_wait_coredns() {
  local deadline=$((SECONDS + kind_coredns_wait)) deployment revision replicas hash pods ips endpoints
  deployment=$(kind_k -n kube-system get deployment coredns -o go-template='{{index .metadata.annotations "deployment.kubernetes.io/revision"}} {{.spec.replicas}}')
  read -r revision replicas <<<"$deployment"
  hash=$(kind_k -n kube-system get replicaset -l k8s-app=kube-dns \
    -o go-template='{{range .items}}{{index .metadata.annotations "deployment.kubernetes.io/revision"}} {{index .metadata.labels "pod-template-hash"}}{{"\n"}}{{end}}' |
    awk -v revision="$revision" '$1 == revision { print $2 }')
  [ -n "$hash" ] || fail "CoreDNS's Deployment is at revision $revision, and no ReplicaSet of it is"
  while :; do
    pods=$(kind_k -n kube-system get pods -l k8s-app=kube-dns \
      -o go-template='{{range .items}}{{index .metadata.labels "pod-template-hash"}} {{if .metadata.deletionTimestamp}}deleting{{else}}running{{end}} {{range .status.conditions}}{{if eq .type "Ready"}}{{.status}}{{end}}{{end}} {{.status.podIP}}{{"\n"}}{{end}}')
    ips=$(awk -v hash="$hash" '$1 == hash && $2 == "running" && $3 == "True" && NF == 4 { print $4 " true" }' <<<"$pods" | sort)
    endpoints=$(kind_k -n kube-system get endpointslices -l kubernetes.io/service-name=kube-dns \
      -o go-template='{{range .items}}{{range .endpoints}}{{$ready := .conditions.ready}}{{range .addresses}}{{.}} {{$ready}}{{"\n"}}{{end}}{{end}}{{end}}' | sort -u)
    if [ "$(grep -c . <<<"$pods")" = "$replicas" ] && [ "$(grep -c . <<<"$ips")" = "$replicas" ] && [ "$endpoints" = "$ips" ]; then
      note "every CoreDNS pod serves the new Corefile: $replicas of ReplicaSet hash $hash, at $(cut -d' ' -f1 <<<"$ips" | tr '\n' ' ')"
      return 0
    fi
    [ "$SECONDS" -lt "$deadline" ] ||
      fail "CoreDNS did not settle on ReplicaSet hash $hash within $kind_coredns_wait s: pods $(tr '\n' ';' <<<"$pods") endpoints $(tr '\n' ';' <<<"$endpoints")"
    sleep 1
  done
}

# kind_stand_in_service NAMESPACE NAME ADDRESS PORT [PLAIN_PORT] applies a selectorless Service
# NAME in NAMESPACE whose one endpoint is ADDRESS: its port 443 reaches ADDRESS:PORT and, with
# PLAIN_PORT, its port 80 reaches ADDRESS:PLAIN_PORT. It prints the Service's cluster IP.
kind_stand_in_service() {
  local namespace=$1 name=$2 address=$3 port=$4 plain=${5:-} ip service_ports endpoint_ports
  service_ports="{name: https, port: 443, protocol: TCP}"
  endpoint_ports="{name: https, port: $port, protocol: TCP}"
  if [ -n "$plain" ]; then
    service_ports+=", {name: http, port: 80, protocol: TCP}"
    endpoint_ports+=", {name: http, port: $plain, protocol: TCP}"
  fi
  kind_k apply -f - >&2 <<EOF
apiVersion: v1
kind: Namespace
metadata: {name: $namespace}
---
apiVersion: v1
kind: Service
metadata: {name: $name, namespace: $namespace}
spec:
  ports: [$service_ports]
---
apiVersion: discovery.k8s.io/v1
kind: EndpointSlice
metadata:
  name: $name
  namespace: $namespace
  labels: {kubernetes.io/service-name: $name}
addressType: IPv4
ports: [$endpoint_ports]
endpoints: [{addresses: ["$address"]}]
EOF
  ip=$(kind_k -n "$namespace" get service "$name" -o jsonpath='{.spec.clusterIP}')
  [ -n "$ip" ] || fail "the Service $namespace/$name has no cluster IP"
  printf '%s\n' "$ip"
}

# kind_corefile GITHUB_IP SITES_IP SITE... prints the Corefile kind_sandbox_route_stand_ins gives
# CoreDNS. Its first server block is kind's own for cluster.local and the reverse zones, without
# the forward to the node's resolver and without the kubernetes plugin's fallthrough to it, so a
# name there that the cluster does not hold is NXDOMAIN. The second takes every other name:
# github.com and api.github.com are GITHUB_IP and each SITE is SITES_IP, any other record of
# those names is none, and every other name is NXDOMAIN, which its log plugin logs (the
# refusals kind_sandbox_teardown prints). That block is templates alone: CoreDNS runs its
# template plugin before hosts, and hosts answers a name it does not hold SERVFAIL, not NXDOMAIN.
kind_corefile() {
  local github=$1 sites=$2 site pattern=
  shift 2
  for site in "$@"; do pattern+="${pattern:+|}${site//./[.]}"; done
  cat <<EOF
cluster.local:53 in-addr.arpa:53 ip6.arpa:53 {
    errors
    health {
       lameduck 5s
    }
    ready
    kubernetes cluster.local in-addr.arpa ip6.arpa {
       pods insecure
       ttl 30
    }
    prometheus :9153
    cache 30 {
       disable success cluster.local
       disable denial cluster.local
    }
    loop
    reload
    loadbalance
}
.:53 {
    errors
    log . {
       class denial
    }
    template IN A github.com api.github.com {
       match "^(?:api[.])?github[.]com[.]\$"
       answer "{{ .Name }} 30 IN A $github"
       fallthrough
    }
    template IN A $* {
       match "^(?:$pattern)[.]\$"
       answer "{{ .Name }} 30 IN A $sites"
       fallthrough
    }
    template ANY ANY github.com api.github.com $* {
       match "^(?:api[.])?github[.]com[.]\$"
       match "^(?:$pattern)[.]\$"
       rcode NOERROR
       authority "{{ .Zone }} 30 IN SOA ns.kind-rig.invalid. hostmaster.kind-rig.invalid. 1 30 30 30 30"
       fallthrough
    }
    template ANY ANY {
       rcode NXDOMAIN
       authority ". 30 IN SOA ns.kind-rig.invalid. hostmaster.kind-rig.invalid. 1 30 30 30 30"
    }
}
EOF
}

kind_sandbox_route_stand_ins() {
  local address=$1 github_port=$2 github_plain_port=$3 sites_port=$4 corefile
  shift 4
  [ "$#" -gt 0 ] || fail "kind_sandbox_route_stand_ins names no TLS site to route"
  kind_github_address=$(kind_stand_in_service fake-github github "$address" "$github_port" "$github_plain_port")
  kind_sites_address=$(kind_stand_in_service tls-sites sites "$address" "$sites_port")
  corefile=$(kind_k -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')
  [[ $corefile == *".:53 {"* ]] || fail "CoreDNS's Corefile has no .:53 server block to route the stand-ins in: $corefile"
  [[ $corefile != *"template "* ]] || fail "CoreDNS's Corefile holds a template already, and the rig routes the stand-ins once: $corefile"
  corefile=$(kind_corefile "$kind_github_address" "$kind_sites_address" "$@")
  kind_k -n kube-system create configmap coredns --from-literal=Corefile="$corefile" --dry-run=client -o yaml |
    kind_k replace -f -
  # A restart rather than CoreDNS's reload, which waits on the ConfigMap volume's sync and then
  # 30 s and its jitter; the restart also drops the cache's answers for the names.
  kind_k -n kube-system rollout restart deployment/coredns
  kind_k -n kube-system rollout status deployment/coredns --timeout=180s
  kind_wait_coredns
  note "github.com and api.github.com resolve, for the cluster's pods, to $kind_github_address, whose 443 is $address:$github_port and whose 80 is $address:$github_plain_port"
  note "$* resolve, for the cluster's pods, to $kind_sites_address:443, whose endpoint is $address:$sites_port"
  note "CoreDNS answers NXDOMAIN for every other name outside cluster.local, and forwards nothing to the node's resolver"
}

kind_sandbox_check_public_dns() {
  local phase="" got deadline=$((SECONDS + 120))
  kind_k -n legion run public-dns-check --image="$kind_busybox_image" --restart=Never -- nslookup "$kind_public_name" >/dev/null
  until [ "$phase" = Succeeded ] || [ "$phase" = Failed ]; do
    [ "$SECONDS" -lt "$deadline" ] || fail "the public-name check pod did not end within 120 s: $(kind_k -n legion describe pod public-dns-check 2>&1)"
    sleep 1
    phase=$(kind_k -n legion get pod public-dns-check -o jsonpath='{.status.phase}' 2>/dev/null || true)
  done
  got=$(kind_k -n legion logs public-dns-check 2>&1 || true)
  kind_k -n legion delete pod public-dns-check --wait=false >/dev/null
  if [[ $got == *NXDOMAIN* ]] && [[ $got != *"Name:"*"$kind_public_name"* ]]; then
    note "CHECK kind-dns-public-name: PASS: a pod's lookup of $kind_public_name is NXDOMAIN"
    return 0
  fi
  note "CHECK kind-dns-public-name: FAIL: a pod's lookup of $kind_public_name answered: $(tr '\n' ' ' <<<"$got")"
  return 1
}

kind_sandbox_start_postgres() {
  local password=$1 service
  kind_k create namespace postgres
  # The data directory is the pod's own: one level above it is mounted, which is where both the
  # image's PostgreSQL 17 (/var/lib/postgresql/data) and 18 (/var/lib/postgresql/18) keep theirs.
  kind_k apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: postgres, namespace: postgres, labels: {app: postgres}}
spec:
  containers:
  - name: postgres
    image: $kind_postgres_image
    env: [{name: POSTGRES_PASSWORD, value: "$password"}]
    readinessProbe: {exec: {command: [pg_isready, -q, -h, 127.0.0.1, -U, postgres]}, periodSeconds: 2}
    resources: {requests: {cpu: 100m, memory: 256Mi}, limits: {memory: 1Gi}}
    volumeMounts: [{name: data, mountPath: /var/lib/postgresql}]
  volumes:
  - {name: data, emptyDir: {}}
---
apiVersion: v1
kind: Service
metadata: {name: postgres, namespace: postgres}
spec: {type: NodePort, selector: {app: postgres}, ports: [{name: postgres, port: 5432}]}
EOF
  kind_k -n postgres wait --for=condition=Ready pod/postgres --timeout=180s
  service=$(kind_k -n postgres get service postgres -o jsonpath='{.spec.clusterIP}:5432 {.spec.ports[0].nodePort}') || service=
  note "PostgreSQL at ${service% *} in the cluster, node port ${service##* }, accepting connections"
}

# kind_node_pulls JOURNAL... names each image a kind node's containerd pulled, read from JOURNAL,
# the node's containerd journal as `journalctl -u containerd -o cat` prints it, in a file named
# containerd-<node>.journal: the CRI plugin's line for a pull that succeeded (`PullImage "<ref>"
# returns image reference "<id>"`), since an image imported into the node (the worker image,
# kind_sandbox_import_image) and the node image's own are no pull, and a refused pull returns no
# reference. It prints `CHECK kind-node-pulls: PASS` when each is ghcr.io/cybermonklabs/legion/ci by
# digest; it prints `CHECK kind-node-pulls: FAIL` and returns 3 when one is not, and returns 4 when
# no journal holds a pull, since every rig that reaches its test pulls the gVisor check's busybox
# and Agent Sandbox's controller: a journal with no pull is one the reader did not read, not a
# cluster that pulled nothing, unless the rig failed before its first pull.
kind_node_pulls() {
  local journal node pulled ref outside=0 pulls=0
  for journal in "$@"; do
    node=${journal##*/containerd-}
    node=${node%.journal}
    pulled=$(sed -n 's/.*PullImage \\"\([^\\"]*\)\\" returns image reference.*/\1/p' "$journal" 2>/dev/null | sort -u || true)
    while read -r ref; do
      [ -n "$ref" ] || continue
      pulls=$((pulls + 1))
      case "$ref" in
        ghcr.io/cybermonklabs/legion/ci@sha256:*) note "the node $node pulled $ref" ;;
        *) note "the node $node pulled $ref, which is not ghcr.io/cybermonklabs/legion/ci by digest"; outside=1 ;;
      esac
    done <<<"$pulled"
  done
  if [ "$outside" -ne 0 ]; then
    note "CHECK kind-node-pulls: FAIL: a node pulled an image from outside ghcr.io/cybermonklabs/legion/ci by digest, each line above"
    return 3
  fi
  if [ "$pulls" -eq 0 ]; then
    note "CHECK kind-node-pulls: FAIL: no containerd journal of the nodes ($*) holds the line of a pull that succeeded, and every rig pulls at least the gVisor check's busybox"
    return 4
  fi
  note "CHECK kind-node-pulls: PASS: each of the $pulls images the nodes pulled is ghcr.io/cybermonklabs/legion/ci by digest"
}

# kind_sandbox_cluster_state EVIDENCE writes what the cluster holds into EVIDENCE: into
# cluster-state.txt its nodes, every pod (`get pods -A -o wide`), the legion namespace's
# Sandboxes and volume claims, the description of each pod of the legion and postgres namespaces
# with the last 200 lines of the log of each of its containers, init containers included, and of
# each container's previous run where it has one, every event, CoreDNS's ConfigMap and pods, and
# the Services and EndpointSlices of the fake-github and tls-sites namespaces, the stand-ins'
# routes (kind_sandbox_route_stand_ins); into agent-sandbox-controller.log the Agent Sandbox
# controller's log. A read that fails leaves its error in the file, and the reads after it run all
# the same. kind_sandbox_teardown calls it for a test that failed, and kind_sandbox_prepared_state
# for a test process that ended before its teardown ran.
kind_sandbox_cluster_state() {
  local evidence=$1 namespace pod container previous
  mkdir -p "$evidence"
  {
    kind_k get nodes -o wide
    kind_k get pods -A -o wide
    kind_k -n legion get sandboxes,persistentvolumeclaims -o yaml
    for namespace in legion postgres; do
      kind_k -n "$namespace" describe pods
      for pod in $(kind_k -n "$namespace" get pods -o name 2>/dev/null); do
        for container in $(kind_k -n "$namespace" get "$pod" -o jsonpath='{.spec.initContainers[*].name} {.spec.containers[*].name}' 2>/dev/null); do
          echo "== $namespace/${pod#pod/} $container: the last 200 lines of its log"
          kind_k -n "$namespace" logs "$pod" -c "$container" --tail=200
          if previous=$(kind_k -n "$namespace" logs "$pod" -c "$container" --tail=200 --previous 2>/dev/null) && [ -n "$previous" ]; then
            echo "== $namespace/${pod#pod/} $container: the last 200 lines of its previous run's log"
            printf '%s\n' "$previous"
          fi
        done
      done
    done
    kind_k get events -A --sort-by=.lastTimestamp
    kind_k -n kube-system get configmap coredns -o yaml
    kind_k -n kube-system get pods -l k8s-app=kube-dns -o wide
    kind_k -n fake-github get services,endpointslices -o yaml
    kind_k -n tls-sites get services,endpointslices -o yaml
  } >"$evidence/cluster-state.txt" 2>&1 || true
  kind_k -n agent-sandbox-system logs deployment/agent-sandbox-controller --all-containers --tail=2000 \
    >"$evidence/agent-sandbox-controller.log" 2>&1 || true
}

# kind_sandbox_prepared_state DIR EVIDENCE keeps in EVIDENCE (kind_sandbox_cluster_state) the
# state of the cluster a kind job's set-up brought up in DIR (.github/actions/kind/cluster.sh: the
# cluster's name in DIR/name, its kubeconfig DIR/kubeconfig, the kind it fetched DIR/fetched/kind),
# where that cluster is still there after the test process: a test that ends runs the teardown,
# which deletes the cluster and keeps its state itself where the test failed, and a test process
# that Go's alarm or the step's bound ended ran no teardown. It says which it found, and returns 0
# whatever it found, so the step that runs it fails on nothing of its own.
kind_sandbox_prepared_state() {
  local dir=$1 evidence=$2 name clusters
  if [ ! -s "$dir/name" ] || [ ! -s "$dir/kubeconfig" ]; then
    note "no cluster's state to keep: the set-up in $dir named no cluster, or wrote no kubeconfig"
    return 0
  fi
  name=$(<"$dir/name")
  kind_sandbox_use "$name" "$dir"
  [ ! -x "$dir/fetched/kind" ] || kind_bin=$dir/fetched/kind
  # Read whole, not piped into grep -q, whose early exit is the pipeline's failure under pipefail.
  if ! clusters=$("$kind_bin" get clusters 2>&1); then
    note "no cluster's state kept: $kind_bin could not list kind's clusters: $clusters"
    return 0
  fi
  if ! grep -qx -- "$name" <<<"$clusters"; then
    note "the cluster $name is gone: the test's teardown deleted it, keeping its state where the test failed"
    return 0
  fi
  kind_sandbox_cluster_state "$evidence"
  note "the cluster $name outlived the test process, which ran no teardown; its state is in $evidence/cluster-state.txt and $evidence/agent-sandbox-controller.log"
}

# kind_sandbox_teardown STATUS EVIDENCE: names each name CoreDNS refused, saves each node's
# containerd journal in EVIDENCE and names each image the nodes pulled (kind_node_pulls), keeps
# the cluster's state in EVIDENCE when STATUS is not 0 (kind_sandbox_cluster_state), then deletes
# the cluster and the routes kind_route_pods made. It returns 3, after the deletes, when
# kind_node_pulls failed, which the rig reports as the test's failure; a journal with no pull is no
# failure of its own when STATUS is not 0, since a rig that failed before its first pull leaves
# one.
kind_sandbox_teardown() {
  local status=$1 evidence=$2 clusters refused node journals=() verdict=0 cidr via out
  [ -n "$kind_cluster" ] || return 0
  # Read whole, not piped into grep -q, whose early exit is the pipeline's failure under pipefail.
  clusters=$("$kind_bin" get clusters 2>/dev/null || true)
  if grep -qx -- "$kind_cluster" <<<"$clusters"; then
    # Each name CoreDNS's catch-all answered NXDOMAIN for, from the log plugin of the server block
    # that holds every name outside cluster.local (kind_corefile), with how many queries asked it.
    refused=$(kind_k -n kube-system logs -l k8s-app=kube-dns --tail=-1 2>/dev/null |
      sed -n 's/.*"[A-Z0-9]* IN \([^ ]*\) [a-z]* [^"]*" NXDOMAIN .*/\1/p' | sort | uniq -c || true)
    if [ -n "$refused" ]; then
      while read -r count name; do note "CoreDNS refused $name: NXDOMAIN to $count queries"; done <<<"$refused"
    else
      note "CoreDNS refused no name"
    fi
    # Each node's containerd journal, which the kind job uploads with the rest of EVIDENCE, and
    # the images the nodes pulled, read from those very files.
    mkdir -p "$evidence"
    for node in $("$kind_bin" get nodes --name "$kind_cluster" 2>/dev/null); do
      docker exec "$node" journalctl -u containerd --no-pager -o cat >"$evidence/containerd-$node.journal" 2>/dev/null ||
        note "could not read the containerd journal of the node $node"
      journals+=("$evidence/containerd-$node.journal")
    done
    kind_node_pulls "${journals[@]+"${journals[@]}"}" || verdict=$?
    if [ "$verdict" -eq 4 ] && [ "$status" -ne 0 ]; then
      note "the test failed already (status $status), so a journal with no pull is no second failure: the rig may have failed before its first pull"
      verdict=0
    fi
    if [ "$status" -ne 0 ]; then
      kind_sandbox_cluster_state "$evidence"
      echo "the cluster's state at the failure: $evidence/cluster-state.txt and $evidence/agent-sandbox-controller.log" >&2
    fi
    "$kind_bin" delete cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig" >/dev/null 2>&1 ||
      echo "could not delete kind cluster $kind_cluster; delete it with: $kind_bin delete cluster --name $kind_cluster" >&2
  fi
  if [ -s "$kind_pod_routes" ]; then
    while read -r cidr via; do
      if out=$(sudo -n ip route del "$cidr" via "$via" 2>&1); then
        note "this host no longer routes the pod subnet $cidr through $via"
      else
        note "could not delete this host's route of $cidr through $via: $out"
      fi
    done <"$kind_pod_routes"
    rm -f "$kind_pod_routes"
  fi
  [ "$verdict" -eq 0 ] || return 3
}
