#!/usr/bin/env bash
# The check of //tools/testservices/porttaker:port_hold_test, which svcinit runs once the
# PostgreSQL server answered its health check. porttaker tried to bind the server's port before the
# server started and kept trying until the server listened (main.go). If one try got the port, the
# server could not bind it, and svcinit failed the target before this runs. This check fails when
# porttaker did not end with every try refused, or when no server listens on the port.
#
# porttaker writes its last line within milliseconds of the server listening; this waits for it,
# and gives up after 60 s, since a porttaker that never writes it is broken.
#
# Environment: PORTTAKER_VERDICT, porttaker's verdict file; PGPORT, the port svcinit assigned the
# server.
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
