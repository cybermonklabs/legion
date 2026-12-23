#!/usr/bin/env bash
set -euo pipefail

output=${1:?pack-fixture.sh: name an output directory}
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd -P)
package="$root/packages/pi-envoy"
# Check that prepack strips group write bits from source files and new bundle files.
umask 0002
chmod g+w "$package/package.json" "$package/README.md" "$package/bin/dispatch"
for file in "$package/package.json" "$package/README.md" "$package/bin/dispatch"; do
  [[ $(stat -c %A -- "$file") == ?????w* ]]
done
dest="$output/packages/pi-envoy/prepack-fixture"
tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$dest")
mv -- "$tarball" "$dest/pi-envoy.tgz"
