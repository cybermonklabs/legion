#!/bin/bash
# lines.sh <run> [<test part>] : a Bazel run's test log without the requests, tokens and expiry notes
B=/legion/scratch/tmp/t3/batch/runs
find "$B/$1.art" -name test.log | grep -- "${2:-.}" | while read -r f; do
  echo "#### ${f##*/cipherd/}"
  grep -vE '> (POST|GET|PUT) /v1/|^ *< [0-9]{3} |^nats: |test-setup.sh|no Hub|^$' "$f" | cut -c1-${WIDTH:-700}
done
