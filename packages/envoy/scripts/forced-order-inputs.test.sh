#!/usr/bin/env bash
# packages/envoy/scripts/forced-order-inputs.test.sh: two cases for forced-order-inputs.sh.
#   - parse: its read of the query's answer, on testdata/forced-order-targets.jsonproto, the answer
#     captured at the head with the query its header names (Bazel 8's --output=streamed_jsonproto),
#     writes exactly the committed internal/testnats/testdata/hooked/selections.txt. Captured with
#       bazel query --output=streamed_jsonproto --proto:output_rule_attrs=args --noproto:rule_inputs_and_outputs --noproto:locations 'attr(args, "forced-order", attr(generator_function, harness_test, //packages/envoy/scripts:all))'
#     A target added, or args changed, without the lists written again fails this case or
#     bazel/services-inventory.sh's rule 3.
#   - scratch: on a scratch checkout, a scratch query answer (a selection of 2.15.3, a target of the
#     refusal harness it leaves out, a service_test beside its inner sh_test) and a file:// module
#     proxy standing in for proxy.golang.org, with a stand-in for forced-order.sh that fetches one
#     module through go mod download and reports its two checksums, the script writes the
#     selections, each version's go.sum and the tree's list with each file's sha256 of the proxy's
#     bytes, as expected, and runs the harness once a line with the line's environment.
# No case reaches the network. Needs go, jq and curl.
set -u
here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
inputs="$here/forced-order-inputs.sh"
out="$(mktemp -d)"
trap 'chmod -R u+w "$out" 2>/dev/null; rm -rf -- "$out"' EXIT
failed=0
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-modcacherw"
export GOCACHE="${GOCACHE:-$out/gocache}"

# scratch_root <dir>: a checkout with packages/envoy/go.mod and the hooked versions' directories.
scratch_root() {
  mkdir -p "$1/packages/envoy/internal/testnats/testdata/hooked" "$1/bazel/go"
  cp "$envoy/go.mod" "$1/packages/envoy/go.mod"
  for version in 2.15.1 2.15.3 2.10.29; do
    mkdir -p "$1/packages/envoy/internal/testnats/testdata/hooked/v$version"
  done
}

# parse
scratch_root "$out/parse"
status=0
FORCED_ORDER_INPUTS_ROOT="$out/parse" FORCED_ORDER_INPUTS_QUERY="$here/testdata/forced-order-targets.jsonproto" \
  "$inputs" --selections-only >"$out/parse.log" 2>&1 || status=$?
written="$out/parse/packages/envoy/internal/testnats/testdata/hooked/selections.txt"
if [ "$status" -eq 0 ] && diff -u "$envoy/internal/testnats/testdata/hooked/selections.txt" "$written" >"$out/parse.diff"; then
  echo "PASS parse: the captured answer gives the committed selections.txt, $(grep -cv '^#' "$written") lines"
else
  echo "FAIL parse: exit $status, or the selections differ from the committed ones (forced-order-inputs.sh writes them again):"
  cat "$out/parse.log" "$out/parse.diff" 2>/dev/null
  failed=$((failed + 1))
fi

# scratch: a module proxy of one module, example.com/dep v1.0.0, made with go's own archive/zip.
proxy="$out/proxy/example.com/dep/@v"
mkdir -p "$proxy" "$out/zipper"
printf 'module example.com/dep\n\ngo 1.21\n' >"$proxy/v1.0.0.mod"
printf '{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}\n' >"$proxy/v1.0.0.info"
cat >"$out/zipper/main.go" <<'EOF'
package main

import (
	"archive/zip"
	"os"
)

// main writes the module zip of example.com/dep v1.0.0: its go.mod and one file, under the
// module's own prefix, as a module proxy serves it.
func main() {
	file, err := os.Create(os.Args[1])
	if err != nil {
		panic(err)
	}
	w := zip.NewWriter(file)
	for name, body := range map[string]string{
		"example.com/dep@v1.0.0/go.mod": "module example.com/dep\n\ngo 1.21\n",
		"example.com/dep@v1.0.0/dep.go": "package dep\n",
	} {
		f, err := w.Create(name)
		if err != nil {
			panic(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			panic(err)
		}
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	if err := file.Close(); err != nil {
		panic(err)
	}
}
EOF
(cd "$out/zipper" && GOWORK=off GOFLAGS='' go run main.go "$proxy/v1.0.0.zip") >"$out/zipper.log" 2>&1 ||
  { echo "FAIL scratch: UNKNOWN, the module zip could not be made"; cat "$out/zipper.log"; exit 1; }

# The stand-in harness: it records its arguments and environment, fetches example.com/dep in a
# scratch module of its own through the proxy the script gives it, and reports the module's two
# checksums as forced-order.sh reports nats-server's (FORCED_ORDER_SUMS_OUT).
cat >"$out/stand-in.sh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
printf 'GOWORK=%s %s\n' "${GOWORK:-}" "$*" >>"$STAND_IN_LOG"
module="$(mktemp -d)"
printf 'module standin\n\ngo 1.21\n' >"$module/go.mod"
(cd "$module" && GOWORK=off GONOSUMDB=example.com go mod download -json example.com/dep@v1.0.0) >"$module/download.json"
jq -r '"example.com/dep v1.0.0 \(.Sum)", "example.com/dep v1.0.0/go.mod \(.GoModSum)"' "$module/download.json" >>"$FORCED_ORDER_SUMS_OUT"
rm -rf "$module"
EOF
chmod +x "$out/stand-in.sh"
args='"packages/envoy/scripts/forced-order.sh","-C","packages/envoy","-server","2.15.3","-run","^TestX$$","./pkg/"'
cat >"$out/query.json" <<EOF
{"type":"RULE","rule":{"name":"//packages/envoy/scripts:a_test","ruleClass":"sh_test","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":[$args]}]}}
{"type":"RULE","rule":{"name":"//packages/envoy/scripts:b_test","ruleClass":"service_test","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":[$args]}]}}
{"type":"RULE","rule":{"name":"//packages/envoy/scripts:b_test_inner","ruleClass":"sh_test","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":[$args]}]}}
{"type":"RULE","rule":{"name":"//packages/envoy/scripts:forced_order_test","ruleClass":"sh_test","attribute":[{"name":"args","type":"STRING_LIST","stringListValue":["packages/envoy/scripts/forced-order.test.sh"]}]}}
EOF
scratch_root "$out/scratch"
linked="$(awk '$1 == "github.com/nats-io/nats-server/v2" { sub(/^v/, "", $2); print $2; exit }' "$envoy/go.mod")"
: >"$out/stand-in.log"
status=0
env -u GOWORK STAND_IN_LOG="$out/stand-in.log" FORCED_ORDER_INPUTS_ROOT="$out/scratch" FORCED_ORDER_INPUTS_QUERY="$out/query.json" \
  FORCED_ORDER_INPUTS_PROXY="file://$out/proxy" FORCED_ORDER_INPUTS_HARNESS="$out/stand-in.sh" GONOSUMDB=example.com \
  "$inputs" >"$out/scratch.log" 2>&1 || status=$?
hooked="$out/scratch/packages/envoy/internal/testnats/testdata/hooked"
printf '%s -C packages/envoy -server 2.15.3 -run ^TestX$ ./pkg/\n%s GOWORK=off -C packages/envoy/scripts/testdata/forced-order-summary ./mixed ./pass\n' \
  2.15.3 "$linked" | LC_ALL=C sort >"$out/want-selections"
want_sum="$(cd "$out" && mkdir -p sum-module && cd sum-module && printf 'module s\n\ngo 1.21\n' >go.mod &&
  GOWORK=off GOPROXY="file://$out/proxy" GOMODCACHE="$out/sum-cache" GONOSUMDB=example.com go mod download -json example.com/dep@v1.0.0 |
  jq -r '"example.com/dep v1.0.0 \(.Sum)", "example.com/dep v1.0.0/go.mod \(.GoModSum)"')" || want_sum=""
{
  for file in info mod zip; do
    printf '    "example.com/dep/@v/v1.0.0.%s": "%s",\n' "$file" "$(sha256sum <"$proxy/v1.0.0.$file" | cut -d' ' -f1)"
  done
} >"$out/want-list"
problems=()
[ "$status" -eq 0 ] || problems+=("exit $status")
grep -v '^#' "$hooked/selections.txt" | diff -u "$out/want-selections" - >/dev/null || problems+=("selections.txt is not the two lines")
[ -n "$want_sum" ] && [ "$(cat "$hooked/v2.15.3/go.sum")" = "$(LC_ALL=C sort <<<"$want_sum")" ] ||
  problems+=("v2.15.3/go.sum is not example.com/dep's two lines")
[ "$(cat "$hooked/v$linked/go.sum")" = "$(LC_ALL=C sort <<<"$want_sum")" ] || problems+=("v$linked/go.sum is not example.com/dep's two lines")
[ ! -s "$hooked/v2.10.29/go.sum" ] || problems+=("v2.10.29/go.sum holds lines, though no selection is of 2.10.29")
grep '^    "' "$out/scratch/bazel/go/go_proxy_tree.bzl" | diff -u "$out/want-list" - >"$out/list.diff" ||
  problems+=("go_proxy_tree.bzl does not list example.com/dep's three files with their sha256: $(cat "$out/list.diff")")
[ "$(grep -c '' "$out/stand-in.log")" -eq 2 ] &&
  grep -qxF "GOWORK=off -build-only -C packages/envoy/scripts/testdata/forced-order-summary ./mixed ./pass" "$out/stand-in.log" &&
  grep -qxF 'GOWORK= -build-only -C packages/envoy -server 2.15.3 -run ^TestX$ ./pkg/' "$out/stand-in.log" ||
  problems+=("the harness did not run once a line, -build-only, with the line's environment: $(cat "$out/stand-in.log")")
if [ "${#problems[@]}" -eq 0 ]; then
  echo "PASS scratch: selections, each version's go.sum and the tree's list written from the runs, through the file:// proxy"
else
  echo "FAIL scratch: ${problems[*]}"
  cat "$out/scratch.log"
  failed=$((failed + 1))
fi

echo "forced-order-inputs.test.sh: $failed failed of 2"
[ "$failed" -eq 0 ]
