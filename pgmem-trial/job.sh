#!/usr/bin/env bash
# The Job's command: the pgmem binary with pg_textsearch, from this key's store where an earlier
# Job of the key built it, else built here (build-pgmem.sh), then the interleaved runs
# (run-trial.sh).
set -euo pipefail
trial=$(cd "$(dirname "$0")" && pwd)
mkdir -p /work/pgmem
if [[ -n ${RT_STORE:-} ]] && "$RT_STORE" get pgmem/pgmem /work/pgmem/pgmem-pg_textsearch 2>/dev/null; then
	chmod +x /work/pgmem/pgmem-pg_textsearch
	echo "pgmem-trial: the pgmem binary comes from this key's store, $(sha256sum /work/pgmem/pgmem-pg_textsearch | cut -d' ' -f1)"
else
	"$trial/build-pgmem.sh"
fi
"$trial/run-trial.sh"
