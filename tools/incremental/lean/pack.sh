#!/usr/bin/env bash
# pack.sh TOOLCHAIN OUT: makes OUT/lake-pack.tar.gz from the sources of this directory, for the Lake of TOOLCHAIN (the
# directory with bin/lake, lib/lean/libLake_shared.so and lib/lean/compiler-digest.manifest). Unpacked, its top holds:
#   lake, leanplug      the crate's programs (cargo build --release); `lake` takes Lake's arguments
#   lakeside, farside   built on that Lake's code (build.sh); they find its libraries through a link `toolchain` beside
#                       them, which `lake` makes
#   VERSION             one line: leanplug COMMIT for DIGEST-LINE and libLake_shared.so SHA256, where DIGEST-LINE is the
#                       line `digest ...` of the toolchain's compiler-digest.manifest
#   SHA256SUMS          the SHA-256 of each file above
# COMMIT is LEANPLUG_COMMIT, or else the commit of this checkout, which may then have no change below tools/incremental.
# LEANPLUG_FEATURES: cargo features of the crate, such as `planted` for a pack that a control runs; give such a pack a
# LEANPLUG_COMMIT of its own (planted-COMMIT), so that each of its builds says what it is.
# The same sources and toolchain give the same bytes wherever they lie: the crate is built in a copy whose workspace holds
# the crates that it takes by path, so that cargo names their code by their paths within it and not by where they lie;
# the build's paths are mapped out of the programs; and the archive has fixed names, times and owners.
set -euo pipefail
usage="usage: pack.sh TOOLCHAIN OUT"
tc=$(cd "${1:?$usage}" && pwd)
out=$(mkdir -p "${2:?$usage}" && cd "$2" && pwd)
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
sources=$(dirname "$here") # tools/incremental: the crate and the crates that it takes by path
began=$(date +%s)

commit=${LEANPLUG_COMMIT:-} features=${LEANPLUG_FEATURES:-}
[ -z "$features" ] || [ -n "$commit" ] || { echo "pack.sh: a pack with the features $features needs a LEANPLUG_COMMIT of its own" >&2; exit 2; }
if [ -z "$commit" ]; then
	commit=$(git -C "$here" rev-parse HEAD) || { echo "pack.sh: no commit: set LEANPLUG_COMMIT" >&2; exit 2; }
	[ -z "$(git -C "$here" status --porcelain -- "$sources")" ] ||
		{ echo "pack.sh: $sources has changes that $commit does not hold: commit them, or set LEANPLUG_COMMIT" >&2; exit 2; }
fi
library=$tc/lib/lean/libLake_shared.so manifest=$tc/lib/lean/compiler-digest.manifest
digest=$(awk -F '\t' '$1 == "digest" { print $1 " " $2 }' "$manifest")
[ -n "$digest" ] || { echo "pack.sh: $manifest has no line digest" >&2; exit 2; }
lake_sha=$(sha256sum "$library" | cut -d ' ' -f 1)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
pack=$work/pack
mkdir "$pack"

# The crate, in a copy of tools/incremental with a workspace at its top: cargo names the code of a crate by its path, which
# is then one below the workspace for each crate. The profiles of the crate go to the workspace, where cargo reads them.
# Its own target directory, as the mapped paths are options of the compiler, which cargo keeps apart. The copy lies in it at
# one place, with the times of the sources, so that a pack for another Lake takes the crate's build that is there already.
target=${CARGO_TARGET_DIR:-$here/target}/pack
cargo_home=${CARGO_HOME:-${HOME:?}/.cargo}
mkdir -p "$target"
target=$(cd "$target" && pwd)
src=$target/sources
rm -rf "$src"
mkdir "$src"
tar -C "$sources" --exclude=target --exclude=.lake -cf - lean engine observer | tar -C "$src" -xf -
awk '/^\[/ { in_profile = ($0 ~ /^\[profile/) } in_profile' "$here/Cargo.toml" >"$work/profiles.toml"
awk '/^\[/ { in_profile = ($0 ~ /^\[profile/) } !in_profile' "$here/Cargo.toml" >"$src/lean/Cargo.toml"
printf '[workspace]\nmembers = ["lean"]\nresolver = "3"\n\n' | cat - "$work/profiles.toml" >"$src/Cargo.toml"
cp -p "$here/Cargo.lock" "$src/Cargo.lock"
touch -r "$here/Cargo.toml" "$src/Cargo.toml" "$src/lean/Cargo.toml"
# The copy lies in the target directory, so its mapping comes last, which rustc then takes first.
remap="--remap-path-prefix=$cargo_home=/cargo --remap-path-prefix=$target=/target --remap-path-prefix=$src=/src"
(cd "$src/lean" && INCREMENTAL_COMMIT=$commit CARGO_TARGET_DIR=$target RUSTFLAGS=$remap cargo build --release --locked \
	${features:+--features "$features"} --bin leanplug --bin lake)
cp "$target/release/leanplug" "$target/release/lake" "$pack/"

# The programs on Lake's code, in a copy of their sources, so that nothing of an earlier build of this directory is in them
mkdir "$work/lean"
cp -a "$here"/{build.sh,lakefile.toml,lean-toolchain,LeanPlug.lean,LeanPlug,programs} "$work/lean/"
# shellcheck disable=SC2016 # $ORIGIN is for the dynamic loader
LEANPLUG_RUNPATH='$ORIGIN/toolchain/lib:$ORIGIN/toolchain/lib/lean' bash "$work/lean/build.sh" "$tc" programs/lakeside.lean programs/farside.lean
cp "$work/lean/.lake/build/bin/lakeside" "$work/lean/.lake/build/bin/farside" "$pack/"

echo "leanplug $commit for $digest and libLake_shared.so $lake_sha" >"$pack/VERSION"
(cd "$pack" && sha256sum lake leanplug lakeside farside VERSION >SHA256SUMS)
chmod 0755 "$pack"/{lake,leanplug,lakeside,farside}
chmod 0644 "$pack"/{VERSION,SHA256SUMS}
tar --sort=name --format=gnu --mtime=@0 --owner=0 --group=0 --numeric-owner -C "$pack" -cf - \
	lake leanplug lakeside farside VERSION SHA256SUMS | gzip -9 -n >"$out/lake-pack.tar.gz.part"
mv "$out/lake-pack.tar.gz.part" "$out/lake-pack.tar.gz"
cat "$pack/VERSION"
sha256sum "$out/lake-pack.tar.gz"
echo "pack.sh: $(($(date +%s) - began)) s"
