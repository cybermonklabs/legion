#!/usr/bin/env bash
# Authorized CI only. Native proof Jobs consume these credential-free outputs.
{ set +x; } 2>/dev/null
set -uo pipefail
image='' out='' run=''
while (($#)); do
  (($# >= 2)) || exit 2
  case "$1" in
    --image) [[ -z "$image" ]] || exit 2; image="$2" ;;
    --out) [[ -z "$out" ]] || exit 2; out="$2" ;;
    --ci-run) [[ -z "$run" ]] || exit 2; run="$2" ;;
    *) exit 2 ;;
  esac
  shift 2
done
[[ "${CI:-}" == true && "$image" =~ ^[^[:space:]@]+@sha256:[0-9a-f]{64}$ && "$out" == /* && "$run" =~ ^https://github[.]com/cybermonklabs/legion/actions/runs/[0-9]+$ ]] || {
  printf '%s\n' 'usage (authorized public-source CI only): database-roles-extract-compatible.sh --image REPOSITORY@sha256:DIGEST --out ABSOLUTE_EMPTY_DIR --ci-run https://github.com/cybermonklabs/legion/actions/runs/ID' >&2
  exit 2
}
for tool in docker go jq sha256sum; do command -v "$tool" >/dev/null || exit 2; done
if [[ -e "$out" ]]; then
  [[ -d "$out" && -z "$(find "$out" -mindepth 1 -maxdepth 1 -print -quit)" ]] || exit 2
else
  mkdir -p "$out" || exit 1
fi
platform="$(go env GOOS)/$(go env GOARCH)" || exit 1
docker pull --platform "$platform" "$image" || exit 1
docker image inspect "$image" | jq --arg image "$image" 'if length==1 and (.[0].RepoDigests | index($image)) then [.[0] | {Id,RepoDigests:[$image],Os,Architecture,Config:{Labels:{"org.opencontainers.image.revision":.Config.Labels["org.opencontainers.image.revision"]}}}] else error("digest mismatch") end' >"$out/image-inspect.json" || exit 1
revision="$(jq -er --arg image "$image" 'if length==1 and (.[0].RepoDigests | index($image)) then .[0].Config.Labels["org.opencontainers.image.revision"] else error("digest mismatch") end' "$out/image-inspect.json")" || exit 1
[[ "$revision" =~ ^[0-9a-f]{40}$ ]] || exit 1
config_digest="$(jq -er '.[0].Id' "$out/image-inspect.json")" || exit 1
[[ "$config_digest" =~ ^sha256:[0-9a-f]{64}$ ]] || exit 1
container="$(docker create --platform "$platform" --cpus 1 --memory 256m "$image")" || exit 1
cleanup() { docker rm -f -v "$container" >/dev/null || exit 1; }
trap cleanup EXIT
docker cp "$container:/usr/local/bin/envoy-broker" "$out/broker" || exit 1
chmod 755 "$out/broker" || exit 1
hash="$(sha256sum "$out/broker")" || exit 1
jq -n --arg image "$image" --arg config_digest "$config_digest" --arg platform "$platform" --arg source "$revision" --arg hash "${hash%% *}" --arg run "$run" \
  '{format:"cipher-role-image-extraction/1",image:$image,image_config_digest:$config_digest,platform:$platform,source_commit:$source,binary_sha256:$hash,image_binary_path:"/usr/local/bin/envoy-broker",authorized_ci_run:$run}' >"$out/extraction.json" || exit 1
printf 'CIPHER_ROLES_COMPATIBLE_BINARY=%s/broker\nCIPHER_ROLES_COMPATIBLE_EXTRACTION=%s/extraction.json\nCIPHER_ROLES_COMPATIBLE_IMAGE_INSPECT=%s/image-inspect.json\n' "$out" "$out" "$out"
