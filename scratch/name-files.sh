#!/usr/bin/env bash
# Scratch (INFRA-8856 c-key): each sha256 own-network.sh printed for /etc/hosts and /etc/resolv.conf
# inside its namespace must be the declared file's.
set -uo pipefail
log=$1
want_hosts=$(sha256sum < packages/dispatch/e2e/own-network.hosts | cut -d' ' -f1)
want_resolv=$(sha256sum < packages/dispatch/e2e/own-network.resolv.conf | cut -d' ' -f1)
status=0
seen=0
while IFS= read -r line; do
  seen=$((seen + 1))
  file=$(sed -E 's/.*own-network.sh: ([^ ]+) holds sha256 ([0-9a-f]+).*/\1/' <<< "$line")
  got=$(sed -E 's/.*own-network.sh: ([^ ]+) holds sha256 ([0-9a-f]+).*/\2/' <<< "$line")
  case $file in
    /etc/hosts) want=$want_hosts ;;
    /etc/resolv.conf) want=$want_resolv ;;
    *) want=unknown ;;
  esac
  if [ "$got" = "$want" ]; then echo "name file: $file held the declared bytes ($got)"; else echo "NAME FILE MISMATCH: $file held $got, the declared file is $want"; status=1; fi
done < <(grep -oE 'own-network.sh: /etc/(hosts|resolv.conf) holds sha256 [0-9a-f]+' "$log")
[ "$seen" -gt 0 ] || { echo "NAME FILE: own-network.sh printed no sha256 line in $log"; status=1; }
exit "$status"
