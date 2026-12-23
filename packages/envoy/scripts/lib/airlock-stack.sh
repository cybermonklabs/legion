# shellcheck shell=bash

airlock_stands_start() {
  local binary="$1" work_dir="$2" host="$3" image="$4" container="$5"
  local stands_dir="$work_dir/stands" stands_json="$work_dir/stands.json" stands_log="$work_dir/stands.log"
  mkdir -p "$stands_dir"
  : >"$stands_log"
  AIRLOCK_STANDS_CONTAINER=""
  docker rm -f "$container" >/dev/null 2>&1 || true
  if ! docker run -d --name "$container" \
    -v "$binary:/dev-airlock-stands:ro" -v "$stands_dir:/stands" \
    "$image" /dev-airlock-stands --dir /stands --address "s=0.0.0.0:443" --host "s=$host" \
    >"$work_dir/stands-container" 2>"$stands_log"; then
    echo "airlock-stack: docker refused to start the stands; see $stands_log" >&2
    return 1
  fi
  AIRLOCK_STANDS_CONTAINER="$container"
  local waited=0 listening=""
  while [ "$waited" -lt 120 ]; do
    docker logs "$container" >"$stands_json" 2>"$stands_log" || true
    if grep -q 'stands listening records=' "$stands_log" 2>/dev/null; then
      listening=yes
      break
    fi
    sleep 0.5
    waited=$((waited + 1))
  done
  if [ -z "$listening" ]; then
    echo "airlock-stack: dev-airlock-stands never logged its addresses within 60s; see $stands_log" >&2
    return 1
  fi
  AIRLOCK_CA_CERT_FILE="$(jq -r .ca_cert_file "$stands_json")"
  AIRLOCK_CA_KEY_FILE="$(jq -r .ca_key_file "$stands_json")"
  AIRLOCK_CA_CERT_FILE="${stands_dir}${AIRLOCK_CA_CERT_FILE#/stands}"
  AIRLOCK_CA_KEY_FILE="${stands_dir}${AIRLOCK_CA_KEY_FILE#/stands}"
  docker exec "$container" chmod 0644 /stands/ca.crt /stands/ca.key >/dev/null 2>&1 || true
  if [ ! -s "$AIRLOCK_CA_CERT_FILE" ] || [ ! -s "$AIRLOCK_CA_KEY_FILE" ]; then
    echo "airlock-stack: the stands wrote no certificate authority this machine can read ($AIRLOCK_CA_CERT_FILE)" >&2
    return 1
  fi
  local address
  address="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$container" 2>/dev/null | head -n1)"
  if [ -z "$address" ]; then
    echo "airlock-stack: the stands container $container has no address of its own" >&2
    return 1
  fi
  # shellcheck disable=SC2034 # the caller's: dev-stack.sh prints and exports it
  AIRLOCK_S_URL="https://$host"
  AIRLOCK_DIAL_ALLOW="$host:443"
  AIRLOCK_RESOLVE="$host=$address"
}

airlock_stands_stop() {
  [ -z "${AIRLOCK_STANDS_CONTAINER:-}" ] || docker rm -f "$AIRLOCK_STANDS_CONTAINER" >/dev/null 2>&1 || true
}

airlock_profiles_write() {
  jq -n --arg kind "$2" --arg host "$3" '{kinds: [{name: $kind, hosts: [$host], ways: ["swap"]}], profiles: []}' >"$1"
  chmod 600 "$1"
}

airlock_broker_env() {
  local profiles_file="$1" proxy_url="$2" listen_addr="$3"
  printf '%s\n' \
    "BROKER_PROFILES_FILE=$profiles_file" \
    "BROKER_AIRLOCK_LISTEN_ADDR=$listen_addr" \
    "BROKER_AIRLOCK_PROXY_URL=$proxy_url" \
    "BROKER_AIRLOCK_CA_CERT_FILE=$AIRLOCK_CA_CERT_FILE" \
    "BROKER_AIRLOCK_CA_KEY_FILE=$AIRLOCK_CA_KEY_FILE" \
    "BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=$AIRLOCK_CA_CERT_FILE" \
    "BROKER_AIRLOCK_TEST_DIAL_ALLOW=$AIRLOCK_DIAL_ALLOW" \
    "BROKER_AIRLOCK_TEST_RESOLVE=$AIRLOCK_RESOLVE"
}
