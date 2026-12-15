#!/usr/bin/env bash
# The health check of //tools/testservices/porttaker:porttaker: it passes once porttaker wrote its
# verdict, the file it names, so svcinit starts the server that depends on porttaker only after
# porttaker tried to take that server's port.
#
# Usage: ready.sh <verdict file>
set -euo pipefail
[ -s "${1:?usage: ready.sh <verdict file>}" ]
