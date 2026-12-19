#!/usr/bin/env bash
printf '%s\0' "$@" > "$HARNESS_POOL_DIR/command"
