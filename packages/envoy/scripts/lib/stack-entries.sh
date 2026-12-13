#!/usr/bin/env bash
# The base stack's executable names and Go packages; optional components belong to the caller.
# shellcheck disable=SC2034 # Read by dev-stack.sh and pending-cap-check.sh when sourced.
STACK_ENTRIES=(broker=./cmd/cipherd dev-oidc-issuer=./cmd/dev-oidc-issuer dispatch=./cmd/dispatch
  listener=./cmd/listener agent-secrets=./cmd/cipher agent-secrets-helper=./cmd/cipher-helper
  natsd=./internal/testnats/cmd/natsd natsprobe=./cmd/natsprobe
  fixturebuckets=./internal/testnats/cmd/fixturebuckets)
