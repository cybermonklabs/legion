#!/usr/bin/env bash
# The real dev launcher keeps its build/copy sequence, but scenario execution
# consumes the command binaries the proof's build mode has already produced.
{ set +x; } 2>/dev/null
set -uo pipefail
[[ $# == 4 && "$1" == build && "$2" == -o && "$3" == /* ]] || {
  printf '%s\n' 'database-role proof: the launcher requested an unstaged Go command' >&2
  exit 2
}
case "$4" in
  ./cmd/cipher) name=agent-secrets ;;
  ./cmd/cipher-helper) name=agent-secrets-helper ;;
  ./cmd/cipher-devrelay) name=agent-secrets-devrelay ;;
  ./cmd/dev-oidc-issuer) name=dev-oidc-issuer ;;
  ./cmd/dev-proxy-stands) name=dev-airlock-stands ;;
  *) printf '%s\n' 'database-role proof: no prebuilt companion matches the launcher command' >&2; exit 2 ;;
esac
[[ "${CIPHER_ROLE_COMPANIONS:-}" == /* && -x "$CIPHER_ROLE_COMPANIONS/$name" ]] || exit 2
exec cp -- "$CIPHER_ROLE_COMPANIONS/$name" "$3"
