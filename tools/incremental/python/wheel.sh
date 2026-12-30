#!/usr/bin/env bash
# wheel.sh [OUT]: the wheel of incremental-python for Linux on x86-64, manylinux_2_28 (glibc 2.28 or newer), into OUT (default:
# target/wheels beside this file). It holds the module `incremental_python`, with the C library that hears started programs inside it
# (`watch_library()`), and the package `incremental_watch` of the same sources. The program `incremental-engine` is not in it: Pivot
# drives the engine through the module.
#
#   wheel.sh --root     only makes the root of glibc 2.28 (WHEEL_SYSROOT), and says where it is
#
# Needs cargo and rustc (1.98 or newer), maturin 1.9 or newer, gcc with GNU ld, readelf, curl, ar and tar, and a Python 3.13
# (PYO3_PYTHON, else python3). Takes from the environment:
#   INCREMENTAL_COMMIT  the 40 hex digits of the commit that the sources are of. Default: HEAD of the checkout, and the version then
#                       ends in .dirty where tools/incremental differs from HEAD. Give it where the checkout is not that commit.
#   WHEEL_SYSROOT       a directory for the root of glibc 2.28 that the build links against; made there from Debian 10's packages
#                       (fixed below by URL and SHA-256) where it is not complete. Default: ~/.cache/incremental-python/glibc-2.28.
#   CARGO_TARGET_DIR    as for cargo. Default: target beside this file.
#
# The version is the crate's with the commit as a local part, 0.1.0+g<first 12 of the commit>: no index takes a local version,
# so a requirement of exactly that version is met by this wheel alone. At the end the script checks what the wheel holds: the
# module and the package give one revision (`revision()`, `incremental_watch/_revision.py`), the package is every file of the
# source package and nothing else, the C library is there, and neither the module nor the library needs a glibc newer than 2.28.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=${WHEEL_SYSROOT:-${XDG_CACHE_HOME:-$HOME/.cache}/incremental-python/glibc-2.28}
python=${PYO3_PYTHON:-python3}

# Debian 10 (buster) has glibc 2.28. Its kernel headers (4.19) have no linux/openat2.h, which the C library includes: those of
# Debian 13 (6.12) stand in, as headers of a newer kernel describe an older one's calls as well.
debs=(
	"http://archive.debian.org/debian/pool/main/g/glibc/libc6_2.28-10+deb10u1_amd64.deb 0ee0f0bfcd7b59ffda1dbc76ef58fa79512913204f2a336206467bfbf45bc69f"
	"http://archive.debian.org/debian/pool/main/g/glibc/libc6-dev_2.28-10+deb10u1_amd64.deb 76b8413920d91a9a4289f99839933d0d30095e0ec12b05bb4f1a7f27e5ef4a55"
	"http://archive.debian.org/debian/pool/main/g/gcc-8/libgcc1_8.3.0-6_amd64.deb b1bb7611f3372732889d502cb1d09fe572b5fbb5288a4a8b1ed0363fecc3555a"
	"https://snapshot.debian.org/file/70a24f2faafa6d008249156b7ec085e6a5740c49 8b4848725a2705e5b1612f2135c44300716690ba762368ab87df127e9a5ed416"
)

make_root() {
	[ -f "$root/.complete" ] && return 0
	rm -rf "$root"
	mkdir -p "$root"
	local get one url sum
	get=$(mktemp -d)
	for one in "${debs[@]}"; do
		url=${one% *} sum=${one#* }
		curl -fsSL --retry 3 -o "$get/p.deb" "$url"
		echo "$sum  $get/p.deb" | sha256sum -c --quiet
		(cd "$get" && ar x p.deb && tar -xf data.tar.* -C "$root" && rm -f p.deb data.tar.* control.tar.* debian-binary)
	done
	rm -rf "$get"
	# Links that name a path from / would lead to the host's glibc: each is made to lead to its place in the root.
	find "$root" -type l -lname '/*' | while read -r link; do ln -sfnr "$root$(readlink "$link")" "$link"; done
	touch "$root/.complete"
}

make_root
if [ "${1:-}" = --root ]; then
	echo "$root"
	exit 0
fi
out=$(mkdir -p "${1:-$here/target/wheels}" && cd "${1:-$here/target/wheels}" && pwd)

if [ -n "${INCREMENTAL_COMMIT:-}" ]; then
	commit=$INCREMENTAL_COMMIT dirty=
else
	commit=$(git -C "$here" rev-parse HEAD)
	dirty=$([ -z "$(git -C "$here/.." status --porcelain --untracked-files=normal -- .)" ] || echo .dirty)
fi
[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "wheel.sh: the commit is not 40 hex digits: $commit" >&2; exit 64; }
base=$(sed -n 's/^version = "\(.*\)"$/\1/p' "$here/Cargo.toml" | sed -n 1p)
version="$base+g${commit:0:12}$dirty"

# The sources in a directory of their own, where the version can be written down: the crate, and the crates it names by path.
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tar -C "$here/.." --exclude=target --exclude=__pycache__ --exclude='*.pyc' -cf - python engine observer | tar -C "$work" -xf -
sed -i "s/^dynamic = \[\"version\"\]$/version = \"$version\"/" "$work/python/pyproject.toml"
grep -q "^version = \"$version\"$" "$work/python/pyproject.toml" || { echo "wheel.sh: no version written in pyproject.toml" >&2; exit 70; }

# gcc and GNU ld against the root: Debian's gcc takes its own multiarch directory before the root's unless the root's come first.
cat >"$work/cc" <<EOF
#!/bin/sh
exec cc --sysroot="$root" -B"$root/usr/lib/x86_64-linux-gnu/" -L"$root/lib/x86_64-linux-gnu" -L"$root/usr/lib/x86_64-linux-gnu" "\$@"
EOF
chmod +x "$work/cc"
export CC=$work/cc CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_LINKER=$work/cc INCREMENTAL_COMMIT=$commit
export CARGO_TARGET_DIR=${CARGO_TARGET_DIR:-$here/target}
(cd "$work/python" && maturin build --release --locked --target x86_64-unknown-linux-gnu --compatibility manylinux_2_28 \
	--auditwheel check -i "$python" --out "$work/wheels")
wheel=$(ls "$work"/wheels/*.whl)
[ "$(echo "$wheel" | wc -l)" = 1 ] || { echo "wheel.sh: more than one wheel: $wheel" >&2; exit 70; }

# The module is the plain file incremental_python.abi3.so at the top of the wheel, as a module directory has it. Where maturin
# made it a package (incremental_python/__init__.py and the file below it), the file is put at the top and RECORD written anew.
"$python" -I - "$wheel" <<'EOF'
import base64, hashlib, os, sys, zipfile

wheel = sys.argv[1]
with zipfile.ZipFile(wheel) as held:
    entries = [(info, held.read(info)) for info in held.infolist()]
names = [info.filename for info, _ in entries]
if "incremental_python.abi3.so" in names and not any(name.startswith("incremental_python/") for name in names):
    print("== maturin put the module at the top of the wheel")
    sys.exit(0)
assert "incremental_python/incremental_python.abi3.so" in names, names
moved = []
for info, data in entries:
    if info.filename == "incremental_python/__init__.py":
        continue
    if info.filename == "incremental_python/incremental_python.abi3.so":
        info.filename = "incremental_python.abi3.so"
    moved.append((info, data))
record = next(info for info, _ in moved if info.filename.endswith(".dist-info/RECORD"))
rows = []
for info, data in moved:
    if info is record:
        continue
    digest = base64.urlsafe_b64encode(hashlib.sha256(data).digest()).rstrip(b"=").decode()
    rows.append(f"{info.filename},sha256={digest},{len(data)}")
rows.append(f"{record.filename},,")
moved = [(info, ("\n".join(rows) + "\n").encode() if info is record else data) for info, data in moved]
with zipfile.ZipFile(wheel + ".new", "w", zipfile.ZIP_DEFLATED) as written:
    for info, data in moved:
        written.writestr(info, data)
os.replace(wheel + ".new", wheel)
print("== maturin made the module a package: wheel.sh put the file at the top and wrote RECORD anew")
EOF

# What the wheel holds, from the wheel itself.
mkdir "$work/in"
"$python" -I -B - "$wheel" "$work/in" "$here/incremental_watch" "$commit" "$version" <<'EOF'
import os, sys, zipfile

wheel, into, source, commit, version = sys.argv[1:]
with zipfile.ZipFile(wheel) as held:
    names = held.namelist()
    held.extractall(into)
assert os.path.basename(wheel).startswith(f"incremental_python-{version}-cp313-abi3-manylinux_2_28_x86_64"), wheel
assert "incremental_python.abi3.so" in names and not any(name.startswith("incremental_python/") for name in names), names
sys.path.insert(0, into)
import incremental_python, incremental_watch
from incremental_watch import _revision

assert incremental_python.__file__ == os.path.join(into, "incremental_python.abi3.so"), incremental_python.__file__
assert incremental_watch.__file__.startswith(into)
said = incremental_python.revision()
mine = incremental_watch.revision()
from_source = _revision.of_the_package(source)
assert said["watch"] == mine == from_source, (said, mine, from_source)
assert said["commit"] == commit, said
def files(top):
    return sorted(
        os.path.relpath(os.path.join(at, name), top)
        for at, dirs, found in os.walk(top)
        if "__pycache__" not in at.split(os.sep)
        for name in found
        if not name.endswith(".pyc")
    )
assert files(os.path.join(into, "incremental_watch")) == files(source), "the package in the wheel is not the source package"
library = incremental_python.watch_library()
assert library, "the module holds no C library: watch/watch.c did not compile"
with open(os.path.join(into, "watch.so"), "wb") as file:
    file.write(library)
print("== the wheel's files:", " ".join(name for name in names if not name.startswith("incremental_watch/")))
print(f"== module and package of one revision {mine[:12]}, commit {commit}, C library {len(library)} bytes")
EOF
for elf in "$work/in/incremental_python.abi3.so" "$work/in/watch.so"; do
	newest=$(readelf -V --wide "$elf" | grep -o 'GLIBC_[0-9][0-9.]*' | sed 's/GLIBC_//' | sort -uV | tail -n 1)
	if [ "$(printf '%s\n2.28\n' "$newest" | sort -V | tail -n 1)" != 2.28 ] || readelf -V --wide "$elf" | grep -q GLIBC_ABI_DT_RELR ||
		readelf -d --wide "$elf" | grep -q '(RELR)'; then
		echo "wheel.sh: ${elf##*/} needs more than glibc 2.28 gives: GLIBC_$newest$(readelf -V --wide "$elf" | grep -o -m1 ' GLIBC_ABI_DT_RELR')" >&2
		exit 70
	fi
	echo "== ${elf##*/}: glibc $newest at most, no packed relocations"
	# A symbol that the root's glibc lacks is linked in without a version (the module may leave names to its loader), and the
	# versions above then do not show it: `gettid` came so, with glibc 2.30. Weak ones and Python's own are left to the loader.
	strong=$(readelf --dyn-syms --wide "$elf" | awk '$7 == "UND" && $5 == "GLOBAL" && $8 != "" && $8 !~ /@/ && $8 !~ /^_?Py/ {print $8}')
	if [ -n "$strong" ]; then
		echo "wheel.sh: ${elf##*/} needs names that no glibc version names, so the loader must find them or refuse it:" $strong >&2
		exit 70
	fi
done
# The module, loaded as Python loads it (every name bound at once), in a process whose glibc is the root's own: its loader and
# its libraries. The Python must itself run on glibc 2.28 (python-build-standalone does).
if ! PYTHONHOME=$("$python" -I -c 'import sys; print(sys.base_prefix)') "$root/lib/x86_64-linux-gnu/ld-2.28.so" \
	--library-path "$root/lib/x86_64-linux-gnu:$root/usr/lib/x86_64-linux-gnu" "$(realpath "$(command -v "$python")")" -I -B -c '
import ctypes, sys
version = ctypes.CDLL(None).gnu_get_libc_version
version.restype = ctypes.c_char_p
assert version() == b"2.28", version()
sys.path.insert(0, sys.argv[1])
import incremental_python, incremental_watch
assert incremental_python.revision()["watch"] == incremental_watch.revision()
print(f"== the module loads with glibc {version().decode()} (its own loader and libraries), every name bound at once")
' "$work/in"; then
	echo "wheel.sh: the module does not load with glibc 2.28, or $python does not run there (name one that does: PYO3_PYTHON)" >&2
	exit 70
fi
cp "$wheel" "$out/"
echo "$out/${wheel##*/} $(sha256sum "$wheel" | cut -d' ' -f1) $(stat -c %s "$wheel") bytes"
