#!/usr/bin/env bash
# This fixture is packed into the archive the copier verifies and extracts.
printf '%s\0' oras "$@" >> "$REG_ORAS_ARGUMENTS"
for argument in "$@"; do
  case "$argument" in
    --password* | --username* | --registry-config*)
      printf 'ORAS upload received an explicit credential or config argument\n' >&2
      exit 96
      ;;
  esac
done
# The matrix runs the copier with a canary line on its standard input (regCopier), so a copier
# that stops handing ORAS none fails here.
if IFS= read -r -n 1 _; then
  printf 'ORAS upload received standard input\n' >&2
  exit 96
fi
if [ -z "${DOCKER_CONFIG:-}" ] ||
  ! jq -e --arg host "$REG_REGISTRY_HOST" \
    '.auths | (keys == [$host]) and (.[$host].auth | type == "string" and length > 0)' \
    < "$DOCKER_CONFIG/config.json" > /dev/null; then
  printf 'ORAS upload has no fixture Docker login for this registry\n' >&2
  exit 96
fi
printf 'docker-config upload\n' >> "$REG_ORAS_CONFIGS"
exec "$REG_REAL_ORAS" "$@"
