#!/bin/sh
set -eu
: "${GITHUB_TOKEN:?required}"
curl --header "Authorization: Bearer ${GITHUB_TOKEN}" https://api.github.com/rate_limit
