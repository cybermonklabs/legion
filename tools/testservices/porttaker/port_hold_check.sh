#!/usr/bin/env bash
set -euo pipefail
: "${PORTTAKER_VERDICT:?the service_test sets PORTTAKER_VERDICT}" "${PGPORT:?the service_test sets PGPORT}"
verdict=
for _ in $(seq 1200); do
  verdict=$(<"$PORTTAKER_VERDICT")
  case $verdict in
    probing:*) sleep 0.05 ;;
    *) break ;;
  esac
done
case $verdict in
  refused:*) ;;
  *)
    echo "port_hold_test: porttaker: port $PGPORT $verdict; svcinit did not hold the server's port until the server bound it" >&2
    exit 1
    ;;
esac
exec 3<>"/dev/tcp/127.0.0.1/$PGPORT"
echo "port_hold_test: porttaker: $verdict; the server listens on port $PGPORT"
