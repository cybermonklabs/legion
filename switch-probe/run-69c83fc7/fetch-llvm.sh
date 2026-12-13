# Extracts /opt/llvm from the last layer of the image .github/ci-images.yaml pins for
# .github/llvm/llvm.Dockerfile, as .github/actions/install-llvm does, with curl alone.
set -euo pipefail
digest=$(awk '/built: \.github\/llvm\/llvm\.Dockerfile/{f=1} f&&/digest:/{print $2; exit}' .github/ci-images.yaml)
repo=cybermonklabs/legion/ci
tok=$(curl -fsS "https://ghcr.io/token?scope=repository:$repo:pull" | python3 -c 'import json,sys;print(json.load(sys.stdin)["token"])')
accept='application/vnd.oci.image.index.v1+json,application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.oci.image.manifest.v1+json,application/vnd.docker.distribution.manifest.v2+json'
get() { curl -fsSL -H "Authorization: Bearer $tok" -H "Accept: $accept" "https://ghcr.io/v2/$repo/$1"; }
index=$(get "manifests/$digest")
manifest=$(printf '%s' "$index" | python3 -c '
import json,sys
d=json.load(sys.stdin)
ms=d.get("manifests")
if ms is None: print(""); sys.exit()
print([m["digest"] for m in ms if m.get("platform",{}).get("os")=="linux" and m["platform"].get("architecture")=="amd64"][0])')
if [ -n "$manifest" ]; then index=$(get "manifests/$manifest"); fi
layer=$(printf '%s' "$index" | python3 -c 'import json,sys;print(json.load(sys.stdin)["layers"][-1]["digest"])')
echo "llvm image $digest layer $layer"
if [ "${1:-}" = --resolve-only ]; then exit 0; fi
mkdir -p /work/tmp/legion-llvm
get "blobs/$layer" | tar -xzf - --strip-components=2 -C /work/tmp/legion-llvm opt/llvm
/work/tmp/legion-llvm/bin/clang --version | head -1
