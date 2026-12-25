#!/usr/bin/env bash
set -euo pipefail

root=$(pwd)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
history_base=fd466c8e
if ! git cat-file -e "$history_base^{commit}" || ! git cat-file -e "$history_base^{tree}"; then
  printf 'proof: history base %s or its tree is missing; fetch the history before running this proof\n' "$history_base" >&2
  exit 1
fi
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$scratch/bazel"
chmod 755 "$scratch/bazel"
bazel=$scratch/bazel
command_label=//packages/envoy/internal/pgmigrate/cmd/edited-migrations:edited-migrations
"$bazel" --host_jvm_args=-Xmx1536m build --config=ci --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 "$command_label"
"$bazel" --host_jvm_args=-Xmx1536m build --config=ci --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //bazel/postgres:postgres
execution_root=$("$bazel" info --config=ci execution_root)
binary=$("$bazel" cquery --config=ci --output=files "$command_label")
postgres=$("$bazel" cquery --config=ci --output=files //bazel/postgres:bin_postgres)
binary=$execution_root/$binary
postgres=$execution_root/$postgres
if [[ ${1:-} == --history-only ]]; then
  time "$binary" --history-after "$history_base" --postgres "$postgres"
  exit
fi
if [[ ${1:-} == --owner-lines-only ]]; then
  python3 packages/envoy/internal/pgmigrate/cmd/edited-migrations/cli_proof.py "$binary" "$postgres" --owner-lines-only
  exit
fi

if [[ ${1:-} != --full-schema-only ]]; then
  printf '\n== All runtime cases through the actual command ==\n'
  python3 packages/envoy/internal/pgmigrate/cmd/edited-migrations/cli_proof.py "$binary" "$postgres"
fi

paths=(
  packages/envoy/internal/broker/store/migrations/
  packages/envoy/internal/cipher/store/migrations/
  packages/envoy/internal/dispatch/store/migrations/
  packages/envoy/internal/dispatch/telemetry/schema/
)
base=$(git rev-parse HEAD)
bash bazel/change-base.sh --name '*.up.sql' "$root" "$base" "$scratch/base" "${paths[@]}"
printf 'base\n' > "$scratch/base/state"
printf '%s\n' "${paths[@]}" > "$scratch/base/paths"
printf '*.up.sql\n' > "$scratch/base/names"
printf 'none\n' > "$scratch/tables-state"
export DISPATCH_PREVIOUS_RELEASE_TAG=legion-envoy-v45.0.3
status=0

printf '\n== Full schema: no added file starts no database ==\n'
time "$binary" --base-state "$scratch/base/state" --tables-base-state "$scratch/tables-state" --postgres /not-a-program || status=1
printf '\n== Full schema: one valid added file ==\n'
file=packages/envoy/internal/dispatch/store/migrations/20261225000000_owner_proof.up.sql
printf '%s\n' '-- owner: platform' 'select 1;' > "$file"
time "$binary" --base-state "$scratch/base/state" --tables-base-state "$scratch/tables-state" --postgres "$postgres" || status=1
rm -- "$file"
printf '\n== Snapshot mode ==\n'
if time "$binary" --schema-snapshot "$root" --postgres "$postgres" > "$scratch/schema.json"; then
  python3 - "$scratch/schema.json" <<'PY'
import json, sys
with open(sys.argv[1]) as source:
    schema = json.load(source)
print('snapshot tables=%d functions=%d views=%d' % (
    len(schema['Tables']), len(schema['Functions']), len(schema['Views'])))
PY
else
  status=1
fi
printf '\n== Historical migration proof ==\n'
time "$binary" --history-after "$history_base" --postgres "$postgres" || status=1
exit "$status"
