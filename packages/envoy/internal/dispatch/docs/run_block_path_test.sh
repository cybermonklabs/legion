#!/usr/bin/env bash
set -euo pipefail
: "${DISPATCH_TEST_DATABASE_URL:?missing the PostgreSQL service URL}"
memory_checker=$PWD/$1
binary=$PWD/$2
log=${TEST_TMPDIR:?}/block-path.log
cd packages/envoy/internal/dispatch/docs
python3 "$memory_checker" "$binary" -test.paniconexit0 -test.v \
  "-test.timeout=${TEST_TIMEOUT:?}s" '-test.run=^TestBlockPathVisitsInProportionToItsPath$' | tee "$log"
grep -q '^--- PASS: TestBlockPathVisitsInProportionToItsPath (' "$log"
