#!/usr/bin/env bash
set -euo pipefail
root=$(git rev-parse --show-toplevel)
here=$root/packages/envoy/loadtest/testdata/fillcompat
server= out= previous=
while (($#)); do
  case $1 in
    --out) out=${2:?--out requires a directory}; shift 2 ;;
    --previous) previous=${2:?--previous requires a commit}; shift 2 ;;
    --*) echo 'usage: server-step.sh SERVER_COMMIT --out DIR [--previous COMMIT]' >&2; exit 1 ;;
    *) [[ -z $server ]] || exit 1; server=$1; shift ;;
  esac
done
[[ $server =~ ^[a-f0-9]{40}$ && -n $out && ! -e $out ]] || {
  echo 'server-step: give a full server commit and a new --out directory' >&2; exit 1;
}
if [[ -z $previous ]]; then
  previous=$(jq -rs --arg commit "$server" 'map(select(.server_commit != $commit)) | max_by([(.migrations | map(.version) | max), (.migrations | length)]) | .server_commit // empty' "$root"/packages/envoy/loadtest/copy-ledger-*.json)
fi
[[ $previous =~ ^[a-f0-9]{40}$ && $server != "$previous" ]] || {
  echo 'server-step: give a different full --previous commit' >&2; exit 1;
}
work=$(mktemp -d)
finished=0
cleanup() {
  rc=$?
  trap - EXIT
  rm -rf -- "$work"
  if ((finished == 0)); then
    echo 'server-step: did not finish; no output directory was published' >&2
    exit 1
  fi
  exit "$rc"
}
trap cleanup EXIT
FILL_COMPAT_OUT=$work/fixtures bash "$here/regenerate.sh" "$server" "$previous"
(cd "$root/packages/envoy" && GOWORK=off CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$work/loadgen" ./loadtest)
set +e
"$work/loadgen" server-step -root "$root" -server "$server" -previous "$previous" -fixtures "$work/fixtures" -out "$out"
rc=$?
set -e
[[ $rc == 0 || $rc == 3 ]] || exit 1
finished=1
printf 'server-step: server %s previous %s; output %s; exit %s\n' "$server" "$previous" "$out" "$rc"
exit "$rc"
