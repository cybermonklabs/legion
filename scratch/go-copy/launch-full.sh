#!/usr/bin/env bash
# launch-full.sh <commit>
set -euo pipefail
in=in/legion/infra-10563/go-copy; dir=$TMPDIR/gocopy/stage; args=()
for f in go-copy-tools.tar.gz texts-of-2-january.tar.xz; do
  gen=$(gcloud storage objects describe "gs://theorem-build-io/$in/$f" --format='value(generation)')
  args+=(--input "$f=${in#in/}/$f#$gen@$(sha256sum "$dir/$f" | cut -d' ' -f1)")
done
cd /legion/workspaces/cybermonklabs/legion/infra-10563.go-copy
exec "$LEGION_REMOTE_TEST" --ref "$1" --second-ref 3e0f77b897b1$(git rev-parse 3e0f77b897b1 | cut -c13-) "${args[@]}" --cpus 16 --cpu-request 8 --mem 48Gi --work-disk 96Gi --artifacts /work/full \
  --sh 'set -euo pipefail; mkdir -p /work/tools /work/texts; tar -xzf "$RT_INPUTS/go-copy-tools.tar.gz" -C /work/tools; tar -xJf "$RT_INPUTS/texts-of-2-january.tar.xz" -C /work/texts; root=$PWD; /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > /work/install.log 2>&1 || { tail -20 /work/install.log; exit 1; }; cd /work/tools; time bash tools/full.sh "$root" "$RT_SECOND_ROOT" /work/texts/texts-of-2-january /work/full 16'
