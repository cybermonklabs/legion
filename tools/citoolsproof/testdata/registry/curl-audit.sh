#!/usr/bin/env bash
# Keep the helper's transport behavior while bounding fixture outage retries.
printf '%s\0' curl "$@" >> "$REG_CURL_ARGUMENTS"
exec "$REG_REAL_CURL" "$@" --retry-max-time 1
