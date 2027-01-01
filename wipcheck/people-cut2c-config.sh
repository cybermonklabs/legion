#!/usr/bin/env bash
# people-cut2c-config.sh: vet and the config's tests, then the same test without the refusal of names while the cut is off
set -uo pipefail; export GOMAXPROCS=8
go -C packages/envoy vet ./internal/cipher/config ./cmd/cipherd 2>&1 | grep -v downloading | cut -c1-300 | head; echo "CUT2_VET_EXIT ${PIPESTATUS[0]}"
go -C packages/envoy test -count=1 ./internal/cipher/config ./cmd/cipher-refgen 2>&1 | grep -aE '^ *--- FAIL|^(ok|FAIL|panic)|\.go:[0-9]+:' | cut -c1-300 | head -30; echo "CUT2_CONFIG_EXIT ${PIPESTATUS[0]}"
python3 -I - <<'P'
p='packages/envoy/internal/cipher/config/nats.go'; t=open(p).read(); i=t.index("\tif todays == nil {\n"); j=t.index("\t}\n",i)+3
open(p,'w').write(t[:i]+t[j:])
P
go -C packages/envoy test -count=1 -run '^TestNATSCalloutSettings$' ./internal/cipher/config 2>&1 | grep -aE '^ *--- FAIL|^(ok|FAIL|panic)|\.go:[0-9]+:' | cut -c1-300 | head -30; echo "CUT2_WITHOUT_EXIT ${PIPESTATUS[0]} (want 1)"
