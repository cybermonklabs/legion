#!/bin/bash
# treecmp.sh <new head>: what the new head has beyond the tested merge tree, and which of it can touch c-moved-over
set -u
new=$1; old=${2:-b5a633fe724bb32827e24bff5bead6b779e3412f}; out=$TMPDIR/t10504/treecmp-${new:0:10}
git -C "$LEGION_WORKSPACE" fetch -q origin "$new" "$old" || git -C "$LEGION_WORKSPACE" fetch -q origin
g() { git -C "$LEGION_WORKSPACE" "$@"; }
echo "trees: $(g rev-parse $old^{tree}) $(g rev-parse $new^{tree})"
echo "parents of the new head: $(g log -1 --format=%P $new)"
echo "c1f4d1de40 is in it: $(g merge-base --is-ancestor c1f4d1de404a1462d1d8f30a2f16304b426b5071 $new && echo yes || echo no)"
g diff --stat=200 $old $new | tail -60
g diff $old $new > $out.diff
echo "--- paths in the Go module of Dispatch and its migrations"
g diff --name-only $old $new -- packages/envoy | grep -E 'internal/dispatch|cmd/dispatch|internal/(pg|bus|mcp)|go\.(mod|sum)|\.sql$'
echo "--- base: $(g merge-base origin/main $new) main: $(g rev-parse origin/main)"
