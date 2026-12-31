#!/usr/bin/env bash
# cargo.sh (cargo.bzl): runs cargo in one crate of this package, on a copy of its files, with the pinned Rust, the crates that the
# lock files name, and Zig as the linker. With --binary it builds that program and puts it at --out, else it runs the crate's tests.
set -euo pipefail

usage='usage: cargo.sh --package <package> --crate <directory> --cargo <cargo> --zig <zig> --cc <zig-cc.sh> [--binary <name> --out <file>] -- <file>...'
package='' crate='' cargo='' zig='' cc='' binary='' out=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --package) package=${2:?$usage}; shift 2 ;;
    --crate) crate=${2:?$usage}; shift 2 ;;
    --cargo) cargo=$PWD/${2:?$usage}; shift 2 ;;
    --zig) zig=$PWD/${2:?$usage}; shift 2 ;;
    --cc) cc=$PWD/${2:?$usage}; shift 2 ;;
    --binary) binary=${2:?$usage}; shift 2 ;;
    --out) out=$PWD/${2:?$usage}; shift 2 ;;
    --) shift; break ;;
    *) echo "$usage" >&2; exit 2 ;;
  esac
done
[ -n "$package" ] && [ -n "$crate" ] && [ -n "$cargo" ] && [ -n "$zig" ] && [ -n "$cc" ] && [ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
[ -z "$binary" ] || [ -n "$out" ] || { echo "$usage" >&2; exit 2; }

scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/cargo.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
mkdir "$scratch/tree" "$scratch/crates" "$scratch/home"
for file in "$@"; do
  case $file in
    *.crate)
      # cargo reads a directory of unpacked crates, each with the checksum that Cargo.lock has for its archive.
      tar -xzf "$file" -C "$scratch/crates"
      sum=$(sha256sum < "$file")
      printf '{"files":{},"package":"%s"}' "${sum%% *}" > "$scratch/crates/$(basename "$file" .crate)/.cargo-checksum.json"
      ;;
    "$package"/*)
      relative=${file#"$package"/}
      mkdir -p "$scratch/tree/$(dirname "$relative")"
      cp -L "$file" "$scratch/tree/$relative"
      ;;
    *) echo "cargo.sh: $file is no file of $package and no crate" >&2; exit 2 ;;
  esac
done
printf '[source.crates-io]\nreplace-with = "declared"\n[source.declared]\ndirectory = "%s"\n' "$scratch/crates" > "$scratch/home/config.toml"

PATH=$(dirname "$cargo"):$PATH
# zig-cc.sh keeps its cache in TEST_TMPDIR, which only a test has.
export PATH CARGO_HOME=$scratch/home CARGO_TARGET_DIR=$scratch/target CARGO_TERM_COLOR=never
export CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_LINKER=$cc LEGION_ZIG=$zig TEST_TMPDIR=${TEST_TMPDIR:-$scratch}
cd "$scratch/tree/$crate"
if [ -z "$binary" ]; then
  cargo test --locked --offline
  exit
fi
# The program names no path of this one run, so the same files give the same program.
RUSTFLAGS="--remap-path-prefix=$scratch=/cargo" cargo build --release --locked --offline --bin "$binary"
cp "$scratch/target/release/$binary" "$out"
