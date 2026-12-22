#!/usr/bin/env bash
set -eu
printf '%s\n' 'INFRA-6469 timeout control started'
sleep 300
printf '%s\n' 'INFRA-6469 timeout control unexpectedly finished'
exit 1
