#!/usr/bin/env bash
# build.sh LEAN_PREFIX TARGET OUT: the trial's program, its library and the program beside it, into OUT.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd) prefix=$1 target=$2 out=$3
mkdir -p "$out"
CARGO_TARGET_DIR=$target cargo build -j2 --release --manifest-path "$here/Cargo.toml"
cp "$target/release/libleancall.so" "$target/release/lean-call-program" "$out/"
"$prefix/bin/leanc" -O3 -DNDEBUG -c -o "$out/shim.o" "$here/shim.c"
for one in Call Keys; do
	"$prefix/bin/lean" -c "$out/$one.c" "$here/$one.lean"
	"$prefix/bin/leanc" -O3 -DNDEBUG -c -o "$out/$one.o" "$out/$one.c"
	"$prefix/bin/leanc" -shared-libgcc -o "$out/${one,,}" "$out/$one.o" "$out/shim.o" -L"$out" -lleancall -Wl,--allow-shlib-undefined -Wl,-rpath,'$ORIGIN'
	rm "$out/$one.o" "$out/$one.c"
done
rm "$out/shim.o"
