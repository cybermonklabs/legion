#!/usr/bin/env bash
# remote-cmp.sh <ref> <texts file in the pack> <size> <jobs> <cpus> <mem> <log> [no-base]
base='$RT_SECOND_ROOT'; [ "${8:-}" = no-base ] && base=-
"$LEGION_REMOTE_TEST" --ref $1 --second-ref 3e0f77b897b1e1204231ab288a267e395f95dcbf \
  --input "probe=legion/INFRA-10563/editor-reader-probe-2.tgz#$(cat pack2.gen)@$(cat pack2.sha)" \
  --class build-nosandbox-spot --cpus $5 --mem $6 --work-disk 64Gi --artifacts /work/cmp --deadline 7200 \
  --sh "mkdir -p /work/p && tar xzf \$RT_INPUTS/probe -C /work/p && bash /work/p/full.sh \$PWD $base /work/p/$2 /work/cmp $3 $4" > $7 2>&1
tail -60 $7
