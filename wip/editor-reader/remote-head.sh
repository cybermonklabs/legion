#!/usr/bin/env bash
# remote-head.sh <ref> <texts file in the pack> <size> <jobs> <cpus> <mem> <log> : the head alone, whose rows pair.py compares with the stored rows of the base
"$LEGION_REMOTE_TEST" --ref $1 \
  --input "probe=legion/INFRA-10563/editor-reader-probe-2.tgz#$(cat pack2.gen)@$(cat pack2.sha)" \
  --class build-nosandbox-spot --cpus $5 --mem $6 --work-disk 64Gi --artifacts /work/cmp --deadline 7200 \
  --sh "python3 --version; jq --version; ls -ld /work/cmp; p=\$(mktemp -d) && tar xzf \$RT_INPUTS/probe -C \$p && bash \$p/full.sh \$PWD - \$p/$2 /work/cmp $3 $4" > $7 2>&1
tail -30 $7
