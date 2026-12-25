#!/usr/bin/env bash
set -euo pipefail

root=$(pwd)
command_label=//packages/envoy/internal/pgmigrate/cmd/edited-migrations:edited-migrations
bazel build --config=ci "$command_label"
bazel build --config=ci //bazel/postgres:postgres
execution_root=$(bazel info execution_root)
binary=$(bazel cquery --output=files "$command_label")
postgres=$(bazel cquery --output=files //bazel/postgres:bin_postgres)
binary=$execution_root/$binary
postgres=$execution_root/$postgres
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

printf '\n== All runtime cases through the actual command ==\n'
python3 packages/envoy/internal/pgmigrate/cmd/edited-migrations/cli_proof.py "$binary" "$postgres"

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

printf '\n== Full schema: no added file starts no database ==\n'
"$binary" --base-state "$scratch/base/state" --tables-base-state "$scratch/tables-state" --postgres /not-a-program
printf '\n== Full schema: one valid added file ==\n'
file=packages/envoy/internal/dispatch/store/migrations/20261225000000_owner_proof.up.sql
printf '%s\n' '-- owner: platform' 'select 1;' > "$file"
"$binary" --base-state "$scratch/base/state" --tables-base-state "$scratch/tables-state" --postgres "$postgres"
rm -- "$file"
printf '\n== Snapshot mode ==\n'
"$binary" --schema-snapshot "$root" --postgres "$postgres" > "$scratch/schema.json"
python3 - "$scratch/schema.json" <<'PY'
import json, sys
with open(sys.argv[1]) as source:
    schema = json.load(source)
print('snapshot tables=%d functions=%d views=%d' % (
    len(schema['Tables']), len(schema['Functions']), len(schema['Views'])))
PY
printf '\n== Historical migration proof ==\n'
"$binary" --history-after fd466c8e --postgres "$postgres"
