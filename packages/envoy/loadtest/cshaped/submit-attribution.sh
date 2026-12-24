#!/usr/bin/env bash
# submit-attribution.sh <job.json>: one Job created on the MultiKueue manager from its manifest
# (prepare-attribution.sh's), as place-attribution.sh makes each try. The manager's server dry run
# comes first and must name kueue.x-k8s.io/multikueue as the Job's manager; then the create; then
# every container of the created Job must hold CPU request = limit, the timed run's guarantee, or the
# Job is deleted and the script fails. It prints "<job> cpu: <container> <request> <limit>; ...",
# whose first field place-attribution.sh reads. The manager is KUBECONFIG=$TMPDIR/multikueue-kubeconfig.
set -uo pipefail

manager() { env KUBECONFIG="$TMPDIR/multikueue-kubeconfig" kubectl -n builds "$@"; }

# job_of <kubectl create -o name output>: the Job's name, or nothing for any other output.
job_of() {
  [[ $1 =~ ^job\.batch/([a-z0-9]([-a-z0-9]*[a-z0-9])?)$ ]] && echo "${BASH_REMATCH[1]}"
}

# cpu_guaranteed: true where each "<container> <request> <limit>" line of stdin names the same CPU
# quantity twice, in cores or millicores (the frozen submitter's test).
cpu_guaranteed() {
  awk 'function cores(q) { if (q ~ /^[+]?[0-9.]+m$/) return substr(q, 1, length(q) - 1) / 1000; if (q ~ /^[+]?[0-9.]+([eE][-+]?[0-9]+)?$/) return q + 0; return -1 }
    { n++ } NF < 3 || cores($2) < 0 || cores($2) != cores($3) { bad = 1 } END { exit bad || n == 0 }'
}

main() {
  local file=${1:-} managed created job cpu
  [ "$#" = 1 ] && [ -f "$file" ] || { echo "usage: submit-attribution.sh <job.json>: no such manifest '${file}'" >&2; return 1; }
  [ "$(jq -r '.kind // empty' "$file" 2> /dev/null)" = Job ] || { echo "submit-attribution.sh: $file is no Job manifest" >&2; return 1; }
  managed=$(manager create --dry-run=server -f "$file" -o jsonpath='{.spec.managedBy}') ||
    { echo "submit-attribution.sh: the manager's server dry run refused $file" >&2; return 1; }
  [ "$managed" = kueue.x-k8s.io/multikueue ] ||
    { echo "submit-attribution.sh: the server dry run names '$managed' as the Job's manager, not kueue.x-k8s.io/multikueue" >&2; return 1; }
  created=$(manager create -f "$file" -o name) || { echo "submit-attribution.sh: the create of $file failed" >&2; return 1; }
  job=$(job_of "$created") || { echo "submit-attribution.sh: the create printed '$created', no Job" >&2; return 1; }
  cpu=$(manager get job "$job" -o jsonpath='{range .spec.template.spec.initContainers[*]}{.name} {.resources.requests.cpu} {.resources.limits.cpu}{"\n"}{end}{range .spec.template.spec.containers[*]}{.name} {.resources.requests.cpu} {.resources.limits.cpu}{"\n"}{end}')
  if ! cpu_guaranteed <<< "$cpu"; then
    manager delete job "$job" --wait=false > /dev/null
    echo "submit-attribution.sh: $job did not keep CPU request = limit ($(tr '\n' ';' <<< "$cpu")); deleted" >&2
    return 1
  fi
  echo "$job cpu: $(sed '/^$/d; s/$/;/' <<< "$cpu" | paste -sd' ')"
}

[ "${BASH_SOURCE[0]}" != "$0" ] || main "$@"
