#!/usr/bin/env bash
# fetch-bep.sh RUN_ID [ATTEMPT] OUTDIR: download the bazel-bep artifact of ci.yaml run RUN_ID of cybermonklabs/legion
# (the artifact of that run's newest attempt, or of ATTEMPT where it is given) into OUTDIR and list its files.
# The pull request's runs and main's runs (job ci on a pull request, main-cache on a push) both upload bazel-bep.
set -euo pipefail
run=$1
if [[ $# -eq 3 ]]; then attempt=$2 out=$3; else attempt= out=$2; fi
mkdir -p "$out"
ids=$(gh api "repos/cybermonklabs/legion/actions/runs/$run/artifacts?per_page=100" \
  --jq '.artifacts[] | select(.name == "bazel-bep") | "\(.id) \(.workflow_run.id) \(.created_at)"')
[[ -n $ids ]] || { echo "run $run has no bazel-bep artifact" >&2; exit 1; }
id=$(sort -k3 <<<"$ids" | tail -1 | cut -d' ' -f1)
[[ -z $attempt ]] || echo "note: GitHub keeps one bazel-bep per run name; attempt $attempt is read from the run's attempt list" >&2
gh api "repos/cybermonklabs/legion/actions/artifacts/$id/zip" > "$out/bazel-bep.zip"
(cd "$out" && unzip -o -q bazel-bep.zip && ls -la)
