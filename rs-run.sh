#!/bin/bash
bash /legion/scratch/tmp/rs-vet.sh internal/fanout/store internal/fanout/scan internal/fanout/router
bash /legion/scratch/tmp/rs-tests2.sh \
  internal/fanout/store:store/rebuild_boundary_live_test.go:6 \
  internal/fanout/store:store/restore_live_test.go:7 \
  internal/fanout/store:store/heads_reads_live_test.go:5 \
  internal/fanout/store:store/restored_identity_live_test.go:1 \
  internal/fanout/store:store/predecessor_live_test.go:8 \
  internal/fanout/store:store/laneblock_live_test.go:4 \
  internal/fanout/store:store/deposed_live_test.go:5 \
  internal/fanout/store:store/fence_identity_live_test.go:2 \
  internal/fanout/store:store/readers_restore_live_test.go:5 \
  internal/fanout/scan:scan/predecessor_live_test.go:3 \
  internal/fanout/router:router/restore_live_test.go:3 \
  internal/fanout/router:router/reroute_live_test.go:4
