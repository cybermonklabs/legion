#!/usr/bin/env bash
set -euo pipefail
work=$(mktemp -d)
curl -fsSL https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64 -o "$work/bazel"
echo "bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa  $work/bazel" | sha256sum -c -
chmod +x "$work/bazel"
"$work/bazel" query --output=xml --xml:default_values 'set(//scripts:delivery_rank_test //scripts:delivery_rank_upgrade_test //packages/envoy/cmd/dispatch:delivery_rank_cutover_test)' > "$work/rank.xml"
python3 - "$work/rank.xml" <<'PY'
import sys,xml.etree.ElementTree as ET
medium = ('medium', 'moderate', 'deadline:280')
large = ('large', 'long', 'deadline:840')
expected = {'//scripts:delivery_rank_test':medium, '//scripts:delivery_rank_upgrade_test':large, '//packages/envoy/cmd/dispatch:delivery_rank_cutover_test':medium}
seen = {}
for row in ET.parse(sys.argv[1]).findall('rule'):
    name = row.get('name').replace('@@//','//')
    values = {el.get('name'):el.get('value') for el in row.findall('string')}
    tags = [x.get('value') for x in row.findall("list[@name='tags']/string") if x.get('value').startswith('deadline:')]
    seen[name] = (values.get('size'), values.get('timeout'), *tags)
    print(name, seen[name])
if seen.get('//scripts:delivery_rank_upgrade_test') == medium: sys.exit('large control appeared as medium')
if seen != expected: sys.exit('expanded rules differ')
PY
