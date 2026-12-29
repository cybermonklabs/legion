#!/usr/bin/env bash
# build.sh LEAN_PREFIX OUT: the proved rule and its way in, compiled with Lean's runtime inside, as OUT/librule.so.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd) prefix=$1 out=$2
mkdir -p "$out/Incremental"
cd "$here/.."
"$prefix/bin/lean" -o "$out/Incremental/Rule.olean" -i "$out/Incremental/Rule.ilean" -c "$out/Rule.c" Incremental/Rule.lean
LEAN_PATH=$out "$prefix/bin/lean" -c "$out/RuleCall.c" lean-rule/RuleCall.lean
init=$(sed -n 's/^LEAN_EXPORT lean_object\* \(initialize_[A-Za-z0-9_]*RuleCall\)(.*/\1/p' "$out/RuleCall.c" | sed -n 1p)
for one in Rule RuleCall; do "$prefix/bin/leanc" -O3 -DNDEBUG -c -o "$out/$one.o" "$out/$one.c"; done
cc -O3 -DNDEBUG -fPIC -DLEAN_EXPORTING -I"$prefix/include" -DRULE_INIT="$init" -c -o "$out/shim.o" "$here/shim.c"
# The static runtime that Lean ships cannot go into a shared library (its thread-local data is laid out for programs), so
# this needs Lean's own shared one.
"$prefix/bin/leanc" -shared -o "$out/librule.so" "$out"/{Rule,RuleCall,shim}.o -L"$prefix/lib/lean" -lInit_shared -lleanshared_2 -lleanshared_1 -lleanshared \
	-Wl,-rpath,"$prefix/lib/lean" -Wl,--strip-all
