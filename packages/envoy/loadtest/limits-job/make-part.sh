#!/usr/bin/env bash
# make-part.sh PART SNAPSHOT BASE HEAD MEASURE INPUTS_FILE RUN_ID [make-job.py option...] > job.json:
# one of the Jobs of c-limits, c-boot-read and c-v1-same at a frozen head, or the diagnostic L-U
# (parts.sh): PART is L-V, L-B, L-H, L-C, L-6916 or L-U, SNAPSHOT the copy as its producing run's
# COPY-STORED line gives it ('<object> <generation> <sha256>'), BASE, HEAD and MEASURE run.sh's three
# commits, INPUTS_FILE the staged inputs (stage.sh's INPUTS lines: the copy's shapes, writes, links
# read and workload, skeletons.json and counted-relations.txt). Each Job has today's one Job's
# resources: 16 CPUs with request = limit, 64 GiB, a 200 GiB volume, 86,400 s; each but
# LIMITS_UNTIMED_PARTS' also the freeze's timed label with its anti-affinity, and each of
# LIMITS_DIAGNOSTIC_PARTS the label infra-7290-reading=not-a-reading. L-6916 needs
# V1SAME_ROUTES_COMMIT (env), the frozen head's measuring commit, whose route list it reads.
# DEPLOYED_RELEASE, SCRIPTS_COMMIT and SESSION (env) pass through; later options go to make-job.py.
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
if [ "$part" = L-6916 ]; then
  [[ ${V1SAME_ROUTES_COMMIT:-} =~ ^[0-9a-f]{40}$ ]] || fail "L-6916 needs V1SAME_ROUTES_COMMIT, the frozen head's measuring commit"
  env_args+=(--env "V1SAME_ROUTES_COMMIT=$V1SAME_ROUTES_COMMIT")
fi
timed=(--timed-label infra-7290-freeze=timed)
[[ " $LIMITS_UNTIMED_PARTS " != *" $part "* ]] || timed=()
diagnostic=()
[[ " $LIMITS_DIAGNOSTIC_PARTS " != *" $part "* ]] || diagnostic=(--label infra-7290-reading=not-a-reading)
exec python3 "$here/make-job.py" "limits-${part,,}" "$here/run.sh" "$base" "$head" "$measure" "${env_args[@]}" \
  --label "infra-7290-limits-part=${part,,}" "${timed[@]}" "${diagnostic[@]}" \
  --deadline 86400 --cpu 16 --memory 64 --storage 200 \
  --session "${SESSION:-01a28e10-4f26-7726-ba42-995ba6615cc5}" "$@"
