#!/usr/bin/env bash
set -euo pipefail
root=$PWD
out=/work/contract-proof
mkdir -p "$out/bin"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$out/bin/bazel"
chmod 755 "$out/bin/bazel"
bazel=("$out/bin/bazel" --host_jvm_args=-Xmx1536m)
flags=(--config=ci --jobs=4 --local_test_jobs=1 --local_resources=memory=4096)
checker_label=//packages/envoy/internal/pgmigrate/cmd/edited-migrations:edited-migrations
contract_label=//packages/envoy/internal/dispatch/tables/cmd/contractcheck:contractcheck
"${bazel[@]}" build "${flags[@]}" "$checker_label" "$contract_label" //bazel/postgres:postgres
execution_root=$("${bazel[@]}" info --config=ci execution_root)
checker=$("${bazel[@]}" cquery --config=ci --output=files "$checker_label")
contracts=$("${bazel[@]}" cquery --config=ci --output=files "$contract_label")
postgres=$("${bazel[@]}" cquery --config=ci --output=files //bazel/postgres:bin_postgres)
python3 scripts/contract-cli-proof.py "$execution_root/$checker" "$execution_root/$contracts" "$execution_root/$postgres"
