#!/usr/bin/env bash
# cargo.sh (cargo.bzl): runs cargo in one crate of this package, on a copy of its files, with the pinned Rust, the crates that the
# lock files name, and Zig as the linker. With --binary it builds that program and puts it at --out, else it runs the crate's tests.
set -euo pipefail

usage='usage: cargo.sh --package <package> --crate <directory> --cargo <cargo> --crates <file beside them> --zig <zig> --cc <zig-cc.sh> [--binary <name> --out <file>] -- <file>...'
package='' crate='' cargo='' crates='' zig='' cc='' binary='' out=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --package) package=${2:?$usage}; shift 2 ;;
    --crate) crate=${2:?$usage}; shift 2 ;;
    --cargo) cargo=$PWD/${2:?$usage}; shift 2 ;;
    --crates) crates=$PWD/$(dirname "${2:?$usage}"); shift 2 ;;
    --zig) zig=$PWD/${2:?$usage}; shift 2 ;;
    --cc) cc=$PWD/${2:?$usage}; shift 2 ;;
    --binary) binary=${2:?$usage}; shift 2 ;;
    --out) out=$PWD/${2:?$usage}; shift 2 ;;
    --) shift; break ;;
    *) echo "$usage" >&2; exit 2 ;;
  esac
done
[ -n "$package" ] && [ -n "$crate" ] && [ -n "$cargo" ] && [ -n "$crates" ] && [ -n "$zig" ] && [ -n "$cc" ] && [ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
[ -z "$binary" ] || [ -n "$out" ] || { echo "$usage" >&2; exit 2; }

scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/cargo.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
mkdir "$scratch/tree" "$scratch/home"
for file in "$@"; do
  relative=${file#"$package"/}
  [ "$relative" != "$file" ] || { echo "cargo.sh: $file is not a file of $package" >&2; exit 2; }
  mkdir -p "$scratch/tree/$(dirname "$relative")"
  cp -L "$file" "$scratch/tree/$relative"
done
printf '[source.crates-io]\nreplace-with = "declared"\n[source.declared]\ndirectory = "%s"\n' "$crates" > "$scratch/home/config.toml"

PATH=$(dirname "$cargo"):$PATH
# zig-cc.sh keeps its cache in TEST_TMPDIR, which only a test has.
export PATH CARGO_HOME=$scratch/home CARGO_TARGET_DIR=$scratch/target CARGO_TERM_COLOR=never
export CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_LINKER=$cc LEGION_ZIG=$zig TEST_TMPDIR=${TEST_TMPDIR:-$scratch}
cd "$scratch/tree/$crate"
if [ -z "$binary" ]; then
  # The tests and their programs call gettid, which glibc has from 2.30 on. zig-cc.sh links for an older one, as what is released needs it.
  printf '#!/bin/sh\nexec "$LEGION_ZIG" cc -target x86_64-linux-gnu.2.31 "$@"\n' > "$scratch/cc"
  chmod +x "$scratch/cc"
  export CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_LINKER=$scratch/cc ZIG_GLOBAL_CACHE_DIR=$scratch/zig/global ZIG_LOCAL_CACHE_DIR=$scratch/zig/local
  # Bazel starts a test with a pipe as its input, and a test here counts what is open at a program's start.
  cargo test --locked --offline < /dev/null
  exit
fi
# Where the program says at which line it is, it names no directory of this one run.
RUSTFLAGS="--remap-path-prefix=$scratch=/cargo --remap-path-prefix=$crates=/crates" cargo build --release --locked --offline --bin "$binary"
cp "$scratch/target/release/$binary" "$out"
