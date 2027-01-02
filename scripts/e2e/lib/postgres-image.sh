# shellcheck shell=bash
: "${root:?postgres-image.sh needs root, the root of the checkout}"
postgres_image=$(awk '
  /^oci\.pull\(/ { selected = 0; digest = ""; image = "" }
  /^[[:space:]]*name[[:space:]]*=[[:space:]]*"ci_pgvector_textsearch"/ { selected = 1 }
  /^[[:space:]]*digest[[:space:]]*=/ { split($0, a, "\""); digest = a[2] }
  /^[[:space:]]*image[[:space:]]*=/ { split($0, a, "\""); image = a[2] }
  /^\)/ { if (selected && digest && image) print image "@" digest; selected = 0 }
' "$root/bazel/images/images.MODULE.bazel") || postgres_image=""
if ! [[ $postgres_image =~ ^[a-z0-9][a-z0-9._:/-]*@sha256:[0-9a-f]{64}$ ]]; then
  echo "postgres-image.sh: cannot read one digest-pinned ci_pgvector_textsearch row from $root/bazel/images/images.MODULE.bazel" >&2
  exit 1
fi
