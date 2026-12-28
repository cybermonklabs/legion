#!/usr/bin/env bash
# Runs a part of .measure/plain-job/plain-stamps.sh: the render of the short stamps and the tests that they touch.
export PLAIN_STEPS="render tests"
exec bash "$(git rev-parse --show-toplevel)/.measure/plain-job/plain-stamps.sh" "$@"
