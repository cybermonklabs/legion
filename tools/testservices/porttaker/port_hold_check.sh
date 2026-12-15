#!/usr/bin/env bash
# The check of //tools/testservices/porttaker:port_hold_test, which svcinit runs once porttaker tried
# to take the PostgreSQL server's port and the server then answered its health check on that port.
# It fails when porttaker was handed the port (then the server could not bind it, and svcinit fails
# the target before this runs), and when no server listens on the port.
#
# Environment: PORTTAKER_VERDICT, porttaker's verdict file; PGPORT, the port svcinit assigned the
# server.
set -euo pipefail
verdict=$(<"${PORTTAKER_VERDICT:?the service_test sets PORTTAKER_VERDICT}")
case $verdict in
  refused:*) ;;
  *)
    echo "port_hold_test: porttaker: port ${PGPORT:-} $verdict; svcinit did not hold the server's port" >&2
    exit 1
    ;;
esac
exec 3<>"/dev/tcp/127.0.0.1/${PGPORT:?the service_test sets PGPORT}"
echo "port_hold_test: porttaker was $verdict; the server listens on port $PGPORT"
