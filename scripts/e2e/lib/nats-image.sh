# shellcheck shell=bash
: "${root:?nats-image.sh needs root, the root of the checkout}"
nats_image=$(sed -n 's/^const HubImage = "\(.*\)"$/\1/p' "$root/packages/envoy/internal/testnats/nats.go" 2>/dev/null) || nats_image=""
if [ -z "$nats_image" ]; then
  echo "nats-image.sh: cannot read const HubImage from $root/packages/envoy/internal/testnats/nats.go" >&2
  exit 1
fi
