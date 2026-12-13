# shellcheck shell=bash
# The previous released `dispatch` command, @sjawhar/pi-envoy@21.115.0, which a proof runs as an
# old client: issue-create-clients.sh and dispatch-inline-clients.sh. Its archive is held to the
# registry's SHA-512 integrity digest before anything is extracted, so every caller runs the same
# bytes, whether downloaded or supplied.
#
# Sourced, never run. The caller defines fail, which exits.

released_cli_version=21.115.0

# released_cli DIR SUPPLIED puts the package into DIR, an existing directory: the archive SUPPLIED
# names, or the registry's download where SUPPLIED is empty, kept as DIR/pi-envoy-<version>.tgz,
# checked against the integrity digest, then extracted. It sets archive (that copy), integrity
# (its SHA-512 in base64) and old_cli (DIR/package/bin/dispatch, which runs
# DIR/package/dist/dispatch.js), and fails naming the step that refused.
released_cli() {
  local dir=$1 supplied=$2
  archive=$dir/pi-envoy-$released_cli_version.tgz
  if [ -n "$supplied" ]; then
    cp -- "$supplied" "$archive" || fail 'copy supplied released CLI archive'
  else
    curl -fsSL --max-time 120 -o "$archive" "https://registry.npmjs.org/@sjawhar/pi-envoy/-/pi-envoy-$released_cli_version.tgz" || fail 'download pinned released CLI'
  fi
  integrity=$(openssl dgst -sha512 -binary "$archive" | openssl base64 -A)
  [ "$integrity" = 'iDbSXee8QG900/jx+Y40aPp9HnapRW9UbBJ4ueBUjZpjpg11muy//PwT1BmcLP8BjW2R7gMcjWP7cnhaxTa+ng==' ] || fail 'released CLI integrity mismatch; archive not extracted'
  tar -xzf "$archive" -C "$dir" || fail 'extract verified released CLI'
  old_cli=$dir/package/bin/dispatch
  [ -x "$old_cli" ] && [ -f "$dir/package/dist/dispatch.js" ] || fail 'released CLI package lacks its executable or bundle'
  bun -e 'const p=await Bun.file(process.argv[1]).json(); if(p.name!=="@sjawhar/pi-envoy"||p.version!==process.argv[2])process.exit(1)' "$dir/package/package.json" "$released_cli_version" || fail 'wrong released package name/version'
}
