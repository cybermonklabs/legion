#!/usr/bin/env bash
# goinfra.sh <head> <suffix>: the containment render and the AWS health check, by their Bazel labels.
G=$(cd "$(dirname "$0")" && pwd); cd /legion/workspaces/cybermonklabs/legion/infra-9586
"$LEGION_REMOTE_TEST" --ref $1 --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --title "INFRA-9586 containment and AWS health$2" --out $G/logs/infra$2.log --tail 60 --bazel //packages/envoy/infra/core:layoutlive_test --bazel //packages/envoy/infra/aws:aws_test --test-arg -test.v > $G/logs/infra$2.launch 2>&1; echo "infra$2 exit $?"
