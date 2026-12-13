#!/usr/bin/env bash
# Scratch CI only; run on a disposable ubuntu-24.04 or ubuntu-24.04-arm runner.
# Preload repositories, tools and images before invoking this driver. Upload
# evidence after it exits. Endpoints are literal TCP IP:port tuples; bracket IPv6.
# A Docker canary image must already be local and contain python3.
#
# Usage: declared-inputs-drill.sh --evidence-dir DIR
#   [--allow-endpoint IP:PORT]... [--canary-v4 IP:PORT]
#   [--canary-v6 '[IP]:PORT'] [--docker-canary-image IMAGE] -- COMMAND...
#
# Only explicitly owned Docker networks are allowed, never all private ranges.
# Set LEGION_DRILL_DOCKER_NETWORKS to comma-separated precreated target-owned
# bridge network names if the command needs them. They are inspected and logged.
# With a Docker canary image, this driver also creates an owned canary network,
# exports LEGION_DRILL_DOCKER_NETWORK for the command, and removes only that
# network on exit. New/unlisted bridges get no local-traffic exception.
set -euo pipefail

usage() {
  printf '%s\n' 'Usage: declared-inputs-drill.sh --evidence-dir DIR [--allow-endpoint IP:PORT]... [--canary-v4 IP:PORT] [--canary-v6 [IP]:PORT] [--docker-canary-image IMAGE] -- COMMAND...'
}

die() { printf 'declared-inputs-drill: %s\n' "$*" >&2; exit 2; }

evidence_dir=''
canary_v4='1.1.1.1:443'
canary_v6=''
docker_image=''
allow_endpoints=()
while (($#)); do
  case "$1" in
    --evidence-dir|--allow-endpoint|--canary-v4|--canary-v6|--docker-canary-image)
      (($# >= 2)) || die "$1 requires a value"
      case "$1" in
        --evidence-dir) evidence_dir=$2 ;;
        --allow-endpoint) allow_endpoints+=("$2") ;;
        --canary-v4) canary_v4=$2 ;;
        --canary-v6) canary_v6=$2 ;;
        --docker-canary-image) docker_image=$2 ;;
      esac
      shift 2 ;;
    --) shift; break ;;
    --help|-h) usage; exit 0 ;;
    *) usage >&2; die "unknown option $1" ;;
  esac
done
[[ -n "$evidence_dir" && $# -gt 0 ]] || { usage >&2; exit 2; }
[[ "${GITHUB_ACTIONS:-}" == true && "${GITHUB_REF:-}" == refs/heads/scratch/* ]] ||
  die 'run only in GitHub Actions on a refs/heads/scratch/* proof branch'
for tool in python3 ip iptables ip6tables timeout; do
  command -v "$tool" >/dev/null || die "required tool is unavailable: $tool"
done
mkdir -p -- "$evidence_dir"
evidence_dir=$(realpath -- "$evidence_dir")
# Do not mix a previous run's transcripts with this one.
[[ ! -e "$evidence_dir/drill.log" ]] || die "evidence directory already contains drill.log"
exec 3>"$evidence_dir/drill.log"
log() { printf '%s\n' "$*" >&3; printf '%s\n' "$*" >&2; }
printf '%q ' "$@" >"$evidence_dir/command.txt"
printf '\n' >>"$evidence_dir/command.txt"

privilege=()
if ((EUID != 0)); then
  command -v sudo >/dev/null || die 'root or passwordless sudo is required'
  sudo -n true || die 'passwordless sudo is required'
  privilege=(sudo -n)
fi
fw() { "${privilege[@]}" "$1" -w 10 "${@:2}"; }
docker_cmd() { "${privilege[@]}" docker "$@"; }

# Own each successful mutation individually, so partial setup is also cleaned.
owned_chains=()
owned_jumps=()
created_network=''
cleanup_done=0
cleanup() {
  local rc=$? failed=0 item binary parent chain
  trap - EXIT TERM INT
  if ((cleanup_done)); then exit "$rc"; fi
  cleanup_done=1
  set +e
  for binary in iptables ip6tables; do
    {
      printf '\n### %s rules before cleanup\n' "$binary"
      fw "$binary" -S
      for chain in LEGION_DRILL_OUT LEGION_DRILL_FWD; do
        printf '\n### %s %s packet/byte counters\n' "$binary" "$chain"
        fw "$binary" -L "$chain" -v -n -x
      done
    } >>"$evidence_dir/firewall-final.txt" 2>&1
  done
  for item in "${owned_jumps[@]}"; do
    read -r binary parent chain <<<"$item"
    fw "$binary" -D "$parent" -j "$chain" >>"$evidence_dir/cleanup.txt" 2>&1 || failed=1
  done
  for item in "${owned_chains[@]}"; do
    read -r binary chain <<<"$item"
    fw "$binary" -F "$chain" >>"$evidence_dir/cleanup.txt" 2>&1 || failed=1
    fw "$binary" -X "$chain" >>"$evidence_dir/cleanup.txt" 2>&1 || failed=1
  done
  if [[ -n "$created_network" ]]; then
    docker_cmd network rm "$created_network" >>"$evidence_dir/cleanup.txt" 2>&1 || failed=1
  fi
  log "CLEANUP_STATUS=$failed ORIGINAL_EXIT_CODE=$rc"
  if ((failed && rc == 0)); then
    # Keep the wrapped status in wrapped-exit-code.txt, but fail the driver when
    # its own network changes could not be restored.
    log 'CLEANUP_FAILED: remove only the owned chains/network recorded above'
    rc=2
  fi
  printf '%s\n' "$rc" >"$evidence_dir/driver-exit-code.txt"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT

# ipaddress validates literals, not DNS names or CIDR ranges. Canary addresses
# must be globally routable: denying an unavailable/local path proves nothing.
parse_endpoint() {
  python3 - "$1" "${2:-0}" "${3:-endpoint}" <<'PY'
import ipaddress
import sys
text, family, kind = sys.argv[1], int(sys.argv[2]), sys.argv[3]
try:
    if text.startswith('['):
        host, sep, port = text[1:].partition(']:')
        if not sep:
            raise ValueError('bracketed IPv6 needs ]:PORT')
    else:
        host, sep, port = text.rpartition(':')
        if not sep:
            raise ValueError('expected IP:PORT')
    address = ipaddress.ip_address(host)
    if '%' in host or not port.isascii() or not port.isdecimal() or not 1 <= int(port) <= 65535:
        raise ValueError('expected an unscoped IP and port 1..65535')
    if family and address.version != family:
        raise ValueError(f'expected IPv{family}')
    if kind == 'canary' and not address.is_global:
        raise ValueError('canary must be a globally routable outside address')
    print(f'{address.version}\t{address}\t{int(port)}')
except ValueError as error:
    sys.exit(f'invalid {kind} {text!r}: {error}')
PY
}

ip -j address show >"$evidence_dir/host-addresses.json"
ip -j -4 route show table all >"$evidence_dir/host-routes-v4.json"
ip -j -6 route show table all >"$evidence_dir/host-routes-v6.json"
ip -j link show type bridge >"$evidence_dir/host-bridges.json"
ip -6 route show default >"$evidence_dir/host-ipv6-default-routes.txt"
has_v6=0
if [[ -s "$evidence_dir/host-ipv6-default-routes.txt" ]]; then has_v6=1; fi
log "HOST_IPV6_DEFAULT_ROUTE=$has_v6"
if ((has_v6)); then
  [[ -n "$canary_v6" ]] || canary_v6='[2606:4700:4700::1111]:443'
else
  [[ -z "$canary_v6" ]] || die 'IPv6 canary requested but host has no IPv6 default route'
  log 'IPV6_DENIAL=NOT_PROVED_NO_DEFAULT_ROUTE (no IPv6 denial pass is claimed)'
fi

canary_rows=()
normalized=$(parse_endpoint "$canary_v4" 4 canary) || die 'invalid IPv4 canary'
canary_rows+=("$normalized")
if ((has_v6)); then
  normalized=$(parse_endpoint "$canary_v6" 6 canary) || die 'invalid IPv6 canary'
  canary_rows+=("$normalized")
fi
allow_rows=()
for endpoint in "${allow_endpoints[@]}"; do
  normalized=$(parse_endpoint "$endpoint") || die 'invalid allow endpoint'
  for canary in "${canary_rows[@]}"; do
    [[ "$normalized" != "$canary" ]] || die "canary endpoint is allowlisted: $endpoint"
  done
  allow_rows+=("$normalized")
  log "ALLOW_TCP_ENDPOINT=$normalized"
done
printf '%s\n' "${allow_rows[@]}" >"$evidence_dir/allow-endpoints.tsv"

for binary in iptables ip6tables; do
  fw "$binary" -S >"$evidence_dir/$binary-before.rules"
  # Refuse a second drill instead of flushing somebody else's chain.
  for chain in LEGION_DRILL_OUT LEGION_DRILL_FWD; do
    if fw "$binary" -S "$chain" >/dev/null 2>&1; then die "$binary chain $chain already exists"; fi
  done
done

docker_present=0
if command -v docker >/dev/null; then
  docker_present=1
  docker_cmd info >"$evidence_dir/docker-info.txt" 2>&1 || die 'Docker is present but its daemon is unavailable'
  docker_cmd network ls --no-trunc >"$evidence_dir/docker-networks-before.txt"
fi
if [[ -n "$docker_image" && "$docker_present" == 0 ]]; then die 'Docker canary image given but Docker is unavailable'; fi
log "DOCKER_PRESENT=$docker_present"

network_names=()
if [[ -n "${LEGION_DRILL_DOCKER_NETWORKS:-}" ]]; then
  ((docker_present)) || die 'target-owned Docker networks require Docker'
  IFS=',' read -r -a network_names <<<"$LEGION_DRILL_DOCKER_NETWORKS"
fi
if [[ -n "$docker_image" ]]; then
  docker_cmd image inspect "$docker_image" >"$evidence_dir/docker-canary-image.json" || die 'canary image is not preloaded'
  network_name="legion-drill-${GITHUB_RUN_ID:-local}-${BASHPID}"
  network_args=(--driver bridge --label legion.declared-inputs-drill.owner="$network_name")
  if ((has_v6)); then
    # A per-run ULA subnet gives the canary container an IPv6 path to probe.
    ula=$(python3 -c 'import secrets; print("fd" + secrets.token_hex(5)[:2] + ":" + secrets.token_hex(2) + ":" + secrets.token_hex(2) + "::/64")')
    network_args+=(--ipv6 --subnet "$ula")
  fi
  created_network=$(docker_cmd network create "${network_args[@]}" "$network_name")
  network_names+=("$network_name")
  export LEGION_DRILL_DOCKER_NETWORK="$network_name"
else
  log 'DOCKER_CANARY=NOT_CONFIGURED (no container-denial probe pass is claimed)'
fi

# The only local network exceptions come from specifically named Docker bridge
# networks. Match both subnet and actual bridge interface, never private/WAN CIDRs.
network_rows=()
for network in "${network_names[@]}"; do
  [[ -n "$network" ]] || die 'empty target-owned network name'
  inspect=$(docker_cmd network inspect "$network")
  printf '%s\n' "$inspect" >>"$evidence_dir/docker-owned-networks.jsonl"
  normalized=$(python3 -c '
import ipaddress, json, re, sys
net = json.load(sys.stdin)[0]
if net["Driver"] != "bridge" or net.get("Scope") != "local":
    sys.exit("only local Docker bridge networks are supported")
iface = net.get("Options", {}).get("com.docker.network.bridge.name")
if not iface:
    iface = "docker0" if net["Name"] == "bridge" else "br-" + net["Id"][:12]
if not re.fullmatch(r"[a-zA-Z0-9_.-]{1,15}", iface):
    sys.exit("invalid bridge interface")
for item in net["IPAM"].get("Config", []):
    if item.get("Subnet"):
        subnet = ipaddress.ip_network(item["Subnet"], strict=True)
        if not subnet.is_private or subnet.is_unspecified or subnet.prefixlen == 0:
            sys.exit("owned bridge subnet must be local, not a WAN/default range")
        print(f"{subnet.version}\t{iface}\t{subnet}")
' <<<"$inspect") || die "unsupported target-owned network $network"
  [[ -n "$normalized" ]] || die "target-owned network has no subnet: $network"
  while IFS= read -r row; do network_rows+=("$row"); done <<<"$normalized"
  log "TARGET_OWNED_NETWORK=$network"
done
printf '%s\n' "${network_rows[@]}" >"$evidence_dir/docker-owned-subnets.tsv"

# Each probe opens a fresh TCP connection, closes it, and logs its actual result.
# A Docker launch failure is not accepted as a network denial: only python's
# DENIED marker and status 42 establish a failed connect during restriction.
probe_code='import socket,sys
family=socket.AF_INET if sys.argv[1]=="4" else socket.AF_INET6
s=socket.socket(family, socket.SOCK_STREAM)
s.settimeout(5)
try:
    s.connect((sys.argv[2], int(sys.argv[3])))
except OSError as error:
    print("CONNECT_DENIED", type(error).__name__, str(error), flush=True)
    sys.exit(42)
else:
    print("CONNECT_SUCCEEDED", flush=True)
finally:
    s.close()'
probe() {
  local phase=$1 origin=$2 family=$3 address=$4 port=$5 rc=0 transcript
  transcript="$evidence_dir/canary-$phase-$origin-v$family.txt"
  printf 'phase=%s origin=%s family=%s address=%s port=%s\n' "$phase" "$origin" "$family" "$address" "$port" >"$transcript"
  if [[ "$origin" == host ]]; then
    python3 -c "$probe_code" "$family" "$address" "$port" >>"$transcript" 2>&1 || rc=$?
  else
    timeout --kill-after=2s 20s "${privilege[@]}" docker run --rm --pull=never \
      --network "$LEGION_DRILL_DOCKER_NETWORK" --entrypoint python3 "$docker_image" \
      -c "$probe_code" "$family" "$address" "$port" >>"$transcript" 2>&1 || rc=$?
  fi
  printf 'exit_code=%s\n' "$rc" >>"$transcript"
  log "CANARY phase=$phase origin=$origin IPv$family exit_code=$rc transcript=$transcript"
  if [[ "$phase" == before ]]; then
    ((rc == 0)) || die "$origin IPv$family canary was not reachable before restriction"
  elif ((rc == 0)); then
    log "CANARY_BREACH origin=$origin IPv$family"
    exit 1
  elif ((rc != 42)); then
    die "$origin IPv$family canary failed for a reason other than a denied connect (exit $rc)"
  fi
}

for canary in "${canary_rows[@]}"; do
  read -r family address port <<<"$canary"
  probe before host "$family" "$address" "$port"
  if [[ -n "$docker_image" ]]; then probe before docker "$family" "$address" "$port"; fi
done

new_chain() {
  fw "$1" -N "$2"
  owned_chains+=("$1 $2")
}
jump() {
  fw "$1" -I "$2" 1 -j "$3"
  owned_jumps+=("$1 $2 $3")
}
for binary in iptables ip6tables; do
  family=4
  [[ "$binary" != ip6tables ]] || family=6
  new_chain "$binary" LEGION_DRILL_OUT
  new_chain "$binary" LEGION_DRILL_FWD
  fw "$binary" -A LEGION_DRILL_OUT -o lo -j RETURN
  if ((family == 4)); then
    fw "$binary" -A LEGION_DRILL_OUT -d 127.0.0.0/8 -j RETURN
  else
    fw "$binary" -A LEGION_DRILL_OUT -d ::1/128 -j RETURN
  fi
  for chain in LEGION_DRILL_OUT LEGION_DRILL_FWD; do
    fw "$binary" -A "$chain" -m conntrack --ctstate ESTABLISHED,RELATED --ctdir REPLY -j RETURN
    for endpoint in "${allow_rows[@]}"; do
      read -r endpoint_family address port <<<"$endpoint"
      if [[ "$endpoint_family" == "$family" ]]; then
        fw "$binary" -A "$chain" -p tcp -d "$address" --dport "$port" -j RETURN
      fi
    done
  done
  for row in "${network_rows[@]}"; do
    read -r network_family interface subnet <<<"$row"
    [[ "$network_family" == "$family" ]] || continue
    fw "$binary" -A LEGION_DRILL_OUT -o "$interface" -d "$subnet" -j RETURN
    for peer in "${network_rows[@]}"; do
      read -r peer_family peer_interface peer_subnet <<<"$peer"
      [[ "$peer_family" == "$family" ]] || continue
      fw "$binary" -A LEGION_DRILL_FWD -i "$interface" -o "$peer_interface" -s "$subnet" -d "$peer_subnet" -j RETURN
    done
    if ((family == 6)); then
      # Neighbor discovery is link-local and confined to an owned bridge.
      fw "$binary" -A LEGION_DRILL_OUT -o "$interface" -p ipv6-icmp --icmpv6-type neighbor-solicitation -j RETURN
      fw "$binary" -A LEGION_DRILL_OUT -o "$interface" -p ipv6-icmp --icmpv6-type neighbor-advertisement -j RETURN
    fi
  done
  fw "$binary" -A LEGION_DRILL_OUT -j REJECT
  fw "$binary" -A LEGION_DRILL_FWD -j REJECT
  # FORWARD also covers Docker versions/backends that omit DOCKER-USER or
  # create it later. Both jumps precede Docker's own accept rules.
  jump "$binary" OUTPUT LEGION_DRILL_OUT
  jump "$binary" FORWARD LEGION_DRILL_FWD
  if fw "$binary" -S DOCKER-USER >/dev/null 2>&1; then
    jump "$binary" DOCKER-USER LEGION_DRILL_FWD
  fi
  fw "$binary" -S >"$evidence_dir/$binary-restricted.rules"
done
log 'RESTRICTION_INSTALLED=host-and-forwarded-ipv4-and-ipv6'

for canary in "${canary_rows[@]}"; do
  read -r family address port <<<"$canary"
  probe during host "$family" "$address" "$port"
  if [[ -n "$docker_image" ]]; then probe during docker "$family" "$address" "$port"; fi
done
log 'CANARY_CHECKS_HELD; starting wrapped command'
wrapped_rc=0
# Keep live command output for Actions while recording a separate exact status.
# No pipeline can substitute tee's status for the wrapped command's status.
"$@" || wrapped_rc=$?
printf '%s\n' "$wrapped_rc" >"$evidence_dir/wrapped-exit-code.txt"
log "WRAPPED_EXIT_CODE=$wrapped_rc"
exit "$wrapped_rc"
