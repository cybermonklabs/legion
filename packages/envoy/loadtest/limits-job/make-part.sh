#!/usr/bin/env bash
# make-part.sh PART SNAPSHOT BASE HEAD MEASURE INPUTS_FILE RUN_ID [make-job.py option...] > job.json:
# one of the four Jobs of c-limits, c-boot-read and c-v1-same at a frozen head (parts.sh): PART is
# L-V, L-B, L-H or L-C, SNAPSHOT the base's copy as its producing run's COPY-STORED line gives it
# ('<object> <generation> <sha256>'), BASE, HEAD and MEASURE run.sh's three commits, INPUTS_FILE the
# staged inputs (stage.sh's INPUTS lines: the copy's shapes, writes, links read and workload,
# skeletons.json and counted-relations.txt). Each Job has today's one Job's resources and timing
# labels: 16 CPUs with request = limit, 64 GiB, a 200 GiB volume, 86,400 s, and the freeze's timed
# label with its anti-affinity. DEPLOYED_RELEASE, SCRIPTS_COMMIT and SESSION (env) pass through;
# later options go to make-job.py.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
usage='usage: make-part.sh PART SNAPSHOT BASE HEAD MEASURE INPUTS_FILE RUN_ID [make-job.py option...]'
[ "$#" -ge 7 ] || { echo "$usage" >&2; exit 2; }
part=$1 snapshot=$2 base=$3 head=$4 measure=$5 inputs=$6 run_id=$7
shift 7
fail() { echo "make-part.sh: $*" >&2; exit 2; }
# shellcheck source=parts.sh
source "$here/parts.sh"
[ -n "${LIMITS_PART_PHASES[$part]:-}" ] || fail "PART '$part' is none of ${!LIMITS_PART_PHASES[*]}"
read -r object generation sha <<< "$snapshot"
[[ -n $object && $generation =~ ^[0-9]+$ && $sha =~ ^[0-9a-f]{64}$ ]] || fail "SNAPSHOT '$snapshot': want '<object> <generation> <sha256>'"
for commit in "$base" "$head" "$measure"; do
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || fail "'$commit' is no full commit (BASE, HEAD and MEASURE)"
done
[ -s "$inputs" ] || fail "no inputs file at '$inputs'"
env_args=(--env "RUN_ID=$run_id" --env "LIMITS_PART=$part" --env "LIMITS_PHASES=${LIMITS_PART_PHASES[$part]}"
  --env "TEMPLATE_SNAPSHOT=$object $generation $sha" --env "INPUTS=$(cat "$inputs")"
  --env "DEPLOYED_RELEASE=${DEPLOYED_RELEASE:-27e1d7d46385609815ad105be1fdf5466c481393}"
  --env FORMS_PARALLEL=4 --env V1SAME_PARALLEL=128)
[ -z "${SCRIPTS_COMMIT:-}" ] || env_args+=(--env "SCRIPTS_COMMIT=$SCRIPTS_COMMIT")
exec python3 "$here/make-job.py" "limits-${part,,}" "$here/run.sh" "$base" "$head" "$measure" "${env_args[@]}" \
  --label "infra-7290-limits-part=${part,,}" --timed-label infra-7290-freeze=timed \
  --deadline 86400 --cpu 16 --memory 64 --storage 200 \
  --session "${SESSION:-01a28e10-4f26-7726-ba42-995ba6615cc5}" "$@"
