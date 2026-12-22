# shellcheck shell=bash disable=SC2154,SC2034 # dgv_root, dgv_work, dgv_store_dir and dgv_filer_collection are the caller's; dgv_store_ports is the caller's to read
# The S3 file store of dispatch-github-verified.sh: its ports, its start and its readiness, as the
# CI browser image's shard job runs them (packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh). Sourced
# by that driver alone, once it sets dgv_root; the functions read dgv_work, dgv_store_dir and
# dgv_filer_collection, which the driver sets later, only when its steps run them. It defines the
# store's ports and file_store_start, file_store_ready and file_store_endpoint, which the driver
# exports to its steps.
#
# `weed server` can neither serve on a socket the run holds nor report a port 0 bind, so its ports
# are fixed, held by no other proof, and below a gVisor pod's ephemeral range (16000-65535; the
# driver checks them with lib/port-range.sh). Left to its defaults it binds 18333, 9333, 8888, 8080
# and their gRPC ports at +10000, all inside that range.

# The store's ports, in the order its flags name them.
dgv_s3_port=15092
dgv_s3_grpc_port=15093
dgv_master_port=15094
dgv_master_grpc_port=15095
dgv_filer_port=15096
dgv_filer_grpc_port=15097
dgv_volume_port=15098
dgv_volume_grpc_port=15099
# All eight, which the driver checks with given_ports_problem (lib/port-range.sh).
dgv_store_ports=("$dgv_s3_port" "$dgv_s3_grpc_port" "$dgv_master_port" "$dgv_master_grpc_port"
  "$dgv_filer_port" "$dgv_filer_grpc_port" "$dgv_volume_port" "$dgv_volume_grpc_port")

# file_store_endpoint prints the store's S3 endpoint, the ordinary profile's
# DISPATCH_E2E_FILE_STORE_ENDPOINT.
file_store_endpoint() {
  echo "http://127.0.0.1:$dgv_s3_port"
}

# file_store_start starts the store with the shard job's command on the eight ports and with the
# filer's own collection (dgv_filer_collection), its log where
# packages/dispatch/e2e/tools/dispatch-browser-wait-for-store.sh reads it ($RUNNER_TEMP/weed.log), and keeps
# its pid for file_store_ready.
file_store_start() {
  set -euo pipefail
  mkdir -p "$dgv_work/weed" "$dgv_store_dir"
  nohup weed server -s3 -dir="$dgv_work/weed" -ip=127.0.0.1 \
    -s3.port="$dgv_s3_port" -s3.port.grpc="$dgv_s3_grpc_port" \
    -master.port="$dgv_master_port" -master.port.grpc="$dgv_master_grpc_port" \
    -filer.port="$dgv_filer_port" -filer.port.grpc="$dgv_filer_grpc_port" \
    -volume.port="$dgv_volume_port" -volume.port.grpc="$dgv_volume_grpc_port" \
    -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
    -master.raftHashicorp -master.raftBootstrap -filer.collection="$dgv_filer_collection" \
    >"$dgv_store_dir/weed.log" 2>&1 </dev/null &
  echo "$!" >"$dgv_work/weed.pid"
  echo "weed server pid $!, its log $dgv_store_dir/weed.log"
}

# file_store_ready runs, from the driver's checkout, the shard job's readiness for the store
# file_store_start started, as dispatch-browser-shard-suite.sh calls it: under bash, the store's pid
# and its collections as its two arguments (the filer's own, then the bucket, which the ordinary
# profile's one worker's one stack writes into: packages/dispatch/e2e/harness-pool.ts's
# stackBucket), the checkout as GITHUB_WORKSPACE (it sources scripts/e2e/lib/process-tree.sh from
# there), the store's endpoint and bucket, and the master and filer ports
# packages/envoy/internal/tests3/one-collection.sh reaches. The script needs all of these, and a
# call under sh with none of them fails at once. The driver's own copy is the one that matches its
# own store, whatever the Dispatch commit's copy expects.
file_store_ready() {
  set -euo pipefail
  local pid bucket=dispatch-e2e-files
  pid=$(cat "$dgv_work/weed.pid")
  env RUNNER_TEMP="$dgv_store_dir" GITHUB_WORKSPACE="$dgv_root" \
    DISPATCH_E2E_FILE_STORE_ENDPOINT="$(file_store_endpoint)" \
    DISPATCH_E2E_FILE_STORE_BUCKET="$bucket" \
    SEAWEED_MASTER_PORT="$dgv_master_port" SEAWEED_MASTER_GRPC_PORT="$dgv_master_grpc_port" \
    SEAWEED_FILER_PORT="$dgv_filer_port" SEAWEED_FILER_GRPC_PORT="$dgv_filer_grpc_port" \
    bash packages/dispatch/e2e/tools/dispatch-browser-wait-for-store.sh "$pid" "$dgv_filer_collection,$bucket"
}
