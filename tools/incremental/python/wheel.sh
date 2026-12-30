#!/usr/bin/env bash
# wheel.sh [--target x86_64|aarch64] [OUT]: the wheel of incremental-python for Linux, manylinux_2_28 (glibc 2.28 or newer), into
# OUT (default: target/wheels beside this file). The target is the processor; x86_64 where none is given. It holds the module
# `incremental_python` and the package `incremental_watch` of the same sources. On x86_64 the module holds the C library that hears
# started programs (`watch_library()`); on aarch64 it has none yet (build.rs compiles watch/watch.c for x86-64 alone), and
# `watch_library()` gives None there. The program `incremental-engine` is not in it: Pivot drives the engine through the module.
#
#   wheel.sh --root [--target ...]   only makes the root of glibc 2.28 for that processor (WHEEL_SYSROOT), and says where it is
#   wheel.sh --check WHEEL           checks a wheel on a machine of its processor: what a build checks, without the build
#
# Needs cargo and rustc (1.98 or newer, with the standard library of the target), maturin 1.9 or newer, readelf, and a Python
# 3.13 (PYO3_PYTHON, else python3) that runs on glibc 2.28 (python-build-standalone's does). x86_64 links with gcc and GNU ld
# against the root. aarch64 links with zig (`maturin --zig`), whose glibc 2.28 the build names; wheel.sh fetches zig itself
# (fixed below by URL and SHA-256), so a build of it needs no root and no compiler for that processor. --check needs no compiler.
# Takes from the environment:
#   INCREMENTAL_COMMIT  the 40 hex digits of the commit that the sources are of. Default: HEAD of the checkout, and the version then
#                       ends in .dirty where tools/incremental differs from HEAD. Give it where the checkout is not that commit.
#   WHEEL_SYSROOT       a directory for the root of glibc 2.28 of the target; made there from Debian 10's packages (fixed below by
#                       URL and SHA-256) where it is not complete. Default: ~/.cache/incremental-python/glibc-2.28 for x86_64,
#                       glibc-2.28-aarch64 beside it for aarch64.
#   CARGO_TARGET_DIR    as for cargo. Default: target beside this file.
#
# The version is the crate's with the commit as a local part, 0.1.0+g<first 12 of the commit>: no index takes a local version,
# so a requirement of exactly that version is met by this wheel alone. At the end the script checks what the wheel holds: the
# package is every file of the source package and nothing else; neither the module nor the library needs a glibc newer than 2.28,
# has packed relocations, or needs a name that no glibc version names. On a machine of the wheel's processor (always for --check)
# also: the module and the package give one revision (`revision()`, `incremental_watch/_revision.py`) of the commit, the C library
# is there exactly where the build compiles it, and the module loads in a process whose glibc is the root's 2.28.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
python=${PYO3_PYTHON:-python3}
cache=${XDG_CACHE_HOME:-$HOME/.cache}/incremental-python

target=x86_64 mode=build out='' checked=''
while [ $# -gt 0 ]; do
	case $1 in
	--target) target=${2:?wheel.sh: --target takes x86_64 or aarch64} && shift 2 ;;
	--target=*) target=${1#*=} && shift ;;
	--root) mode=root && shift ;;
	--check) mode=check checked=${2:?wheel.sh: --check takes a wheel} && shift 2 ;;
	-*) echo "wheel.sh: no option $1" >&2 && exit 64 ;;
	*) out=$1 && shift ;;
	esac
done
if [ "$mode" = check ]; then
	checked=$(realpath "$checked")
	case ${checked##*/} in
	*-manylinux_2_28_x86_64.whl) target=x86_64 ;;
	*-manylinux_2_28_aarch64.whl) target=aarch64 ;;
	*) echo "wheel.sh: ${checked##*/} is no manylinux_2_28 wheel for x86_64 or aarch64" >&2 && exit 64 ;;
	esac
fi

# Debian 10 (buster) has glibc 2.28. Its x86_64 kernel headers (4.19) have no linux/openat2.h, which the C library includes: those
# of Debian 13 (6.12) stand in, as headers of a newer kernel describe an older one's calls as well. aarch64 needs only what loads
# the module (the libraries and the loader), as zig links it.
case $target in
x86_64)
	multiarch=x86_64-linux-gnu has_library=yes root=${WHEEL_SYSROOT:-$cache/glibc-2.28}
	debs=(
		"http://archive.debian.org/debian/pool/main/g/glibc/libc6_2.28-10+deb10u1_amd64.deb 0ee0f0bfcd7b59ffda1dbc76ef58fa79512913204f2a336206467bfbf45bc69f"
		"http://archive.debian.org/debian/pool/main/g/glibc/libc6-dev_2.28-10+deb10u1_amd64.deb 76b8413920d91a9a4289f99839933d0d30095e0ec12b05bb4f1a7f27e5ef4a55"
		"http://archive.debian.org/debian/pool/main/g/gcc-8/libgcc1_8.3.0-6_amd64.deb b1bb7611f3372732889d502cb1d09fe572b5fbb5288a4a8b1ed0363fecc3555a"
		"https://snapshot.debian.org/file/70a24f2faafa6d008249156b7ec085e6a5740c49 8b4848725a2705e5b1612f2135c44300716690ba762368ab87df127e9a5ed416"
	)
	;;
aarch64)
	multiarch=aarch64-linux-gnu has_library=no root=${WHEEL_SYSROOT:-$cache/glibc-2.28-aarch64}
	debs=(
		"http://archive.debian.org/debian/pool/main/g/glibc/libc6_2.28-10+deb10u1_arm64.deb 09f5e92b1527cdc06b757499bb4d97ddf1b064fc3d163f978e5de18b131cd330"
		"http://archive.debian.org/debian/pool/main/g/gcc-8/libgcc1_8.3.0-6_arm64.deb 2851ac25d12958586c035de5ec4f2fc17272dec48f776dd0dd24c62f62674fd9"
	)
	;;
*) echo "wheel.sh: no target $target: x86_64 or aarch64" >&2 && exit 64 ;;
esac
# zig 0.14.1 for the machine that builds, as ziglang.org/download/index.json gives it.
case $(uname -m) in
x86_64) zig="https://ziglang.org/download/0.14.1/zig-x86_64-linux-0.14.1.tar.xz 24aeeec8af16c381934a6cd7d95c807a8cb2cf7df9fa40d359aa884195c4716c" ;;
aarch64) zig="https://ziglang.org/download/0.14.1/zig-aarch64-linux-0.14.1.tar.xz f7a654acc967864f7a050ddacfaa778c7504a0eca8d2b678839c21eea47c992b" ;;
*) zig= ;;
esac

# Fetches URLs held to their SHA-256, and unpacks each into DIR: a .deb's data, or a tarball whose one top directory is left out.
# Python alone, so that a machine with no curl, ar, xz or GNU tar (such as a slim image) can make the root too.
fetch() {
	"$python" -I - "$@" <<'EOF'
import hashlib, io, os, sys, tarfile, time, urllib.request

into, pairs = sys.argv[1], sys.argv[2:]
for one in pairs:
    url, sum_ = one.rsplit(" ", 1)
    for attempt in range(4):
        try:
            with urllib.request.urlopen(url, timeout=120) as answer:
                data = answer.read()
            break
        except OSError:
            if attempt == 3:
                raise
            time.sleep(5 * (attempt + 1))
    got = hashlib.sha256(data).hexdigest()
    if got != sum_:
        sys.exit(f"wheel.sh: {url} has SHA-256 {got}, not {sum_}")
    if data[:8] == b"!<arch>\n":  # a .deb: an ar archive whose member data.tar.* holds the files
        at, body = 8, None
        while at < len(data):
            head = data[at : at + 60]
            name, size = head[:16].decode().strip().rstrip("/"), int(head[48:58])
            if name.startswith("data.tar"):
                body = data[at + 60 : at + 60 + size]
            at += 60 + size + (size & 1)
        with tarfile.open(fileobj=io.BytesIO(body)) as held:
            held.extractall(into, filter="tar")
    else:
        with tarfile.open(fileobj=io.BytesIO(data)) as held:
            for member in held.getmembers():
                member.name = member.name.partition("/")[2]
            held.extractall(into, members=[m for m in held.getmembers() if m.name], filter="tar")
# Links that name a path from / would lead to the host's files: each is made to lead to its place in DIR.
for at, dirs, files in os.walk(into):
    for name in dirs + files:
        link = os.path.join(at, name)
        if os.path.islink(link) and os.readlink(link).startswith("/"):
            goal = os.path.relpath(into + os.readlink(link), at)
            os.unlink(link)
            os.symlink(goal, link)
EOF
}

make_root() {
	[ -f "$root/.complete" ] && return 0
	rm -rf "$root"
	mkdir -p "$root"
	fetch "$root" "${debs[@]}"
	touch "$root/.complete"
}

zig_here() {
	[ -n "$zig" ] || { echo "wheel.sh: no zig for a machine of $(uname -m)" >&2 && exit 69; }
	local at
	at=$cache/zig-0.14.1-$(uname -m)
	if [ ! -f "$at/.complete" ]; then
		rm -rf "$at" && mkdir -p "$at"
		fetch "$at" "$zig"
		touch "$at/.complete"
	fi
	echo "$at"
}

# Checks that need no machine of the processor: the files of the wheel, and what its ELF files ask of glibc. Takes the wheel, the
# directory it is unpacked in, and the version and the start of the commit that it must be of.
layout_checks() {
	"$python" -I -B - "$1" "$2" "$here/incremental_watch" "$3" "$target" <<'EOF'
import os, sys, zipfile

wheel, into, source, version, target = sys.argv[1:]
with zipfile.ZipFile(wheel) as held:
    names = held.namelist()
    held.extractall(into)
assert os.path.basename(wheel).startswith(f"incremental_python-{version}-cp313-abi3-manylinux_2_28_{target}."), wheel
assert "incremental_python.abi3.so" in names and not any(name.startswith("incremental_python/") for name in names), names
sys.path.insert(0, into)
import incremental_watch
from incremental_watch import _revision

assert incremental_watch.__file__.startswith(into)
def files(top):
    return sorted(
        os.path.relpath(os.path.join(at, name), top)
        for at, dirs, found in os.walk(top)
        if "__pycache__" not in at.split(os.sep)
        for name in found
        if not name.endswith(".pyc")
    )
assert files(os.path.join(into, "incremental_watch")) == files(source), "the package in the wheel is not the source package"
assert incremental_watch.revision() == _revision.of_the_package(source), "the package's revision is not of the source package"
print("== the wheel's files:", " ".join(name for name in names if not name.startswith("incremental_watch/")))
print(f"== the package is the source package, revision {incremental_watch.revision()[:12]}")
EOF
}

elf_checks() {
	local elf newest strong
	for elf in "$@"; do
		newest=$(readelf -V --wide "$elf" | grep -o 'GLIBC_[0-9][0-9.]*' | sed 's/GLIBC_//' | sort -uV | tail -n 1)
		if [ "$(printf '%s\n2.28\n' "$newest" | sort -V | tail -n 1)" != 2.28 ] || readelf -V --wide "$elf" | grep -q GLIBC_ABI_DT_RELR ||
			readelf -d --wide "$elf" | grep -q '(RELR)'; then
			echo "wheel.sh: ${elf##*/} needs more than glibc 2.28 gives: GLIBC_$newest$(readelf -V --wide "$elf" | grep -o -m1 ' GLIBC_ABI_DT_RELR')$(readelf -d --wide "$elf" | grep -o -m1 '(RELR)')" >&2
			exit 70
		fi
		echo "== ${elf##*/}: $(readelf -h "$elf" | sed -n 's/^ *Machine: *//p'), glibc $newest at most, no packed relocations"
		# A symbol that the root's glibc lacks is linked in without a version (the module may leave names to its loader), and the
		# versions above then do not show it: `gettid` came so, with glibc 2.30. Weak ones and Python's own are left to the loader.
		strong=$(readelf --dyn-syms --wide "$elf" | awk '$7 == "UND" && $5 == "GLOBAL" && $8 != "" && $8 !~ /@/ && $8 !~ /^_?Py/ {print $8}')
		if [ -n "$strong" ]; then
			echo "wheel.sh: ${elf##*/} needs names that no glibc version names, so the loader must find them or refuse it:" $strong >&2
			exit 70
		fi
	done
}

# Checks that load the module, so they need a machine of its processor. Takes the unpacked wheel and the start of the commit.
machine_checks() {
	"$python" -I -B - "$1" "$2" "$has_library" <<'EOF'
import os, sys

into, commit, has_library = sys.argv[1:]
sys.path.insert(0, into)
import incremental_python, incremental_watch

assert incremental_python.__file__ == os.path.join(into, "incremental_python.abi3.so"), incremental_python.__file__
said = incremental_python.revision()
assert said["watch"] == incremental_watch.revision(), (said, incremental_watch.revision())
assert said["commit"].startswith(commit), (said, commit)
library = incremental_python.watch_library()
if has_library == "yes":
    assert library, "the module holds no C library: watch/watch.c did not compile"
    with open(os.path.join(into, "watch.so"), "wb") as file:
        file.write(library)
    told = f"C library {len(library)} bytes"
else:
    assert library is None, f"a C library of {len(library)} bytes where the build compiles none"
    told = "no C library, as the build compiles none for this processor (watch_library() is None)"
print(f"== module and package of one revision {said['watch'][:12]}, commit {said['commit']}, {told}")
EOF
	[ "$has_library" = no ] || elf_checks "$1/watch.so"
	# The module, loaded as Python loads it (every name bound at once), in a process whose glibc is the root's own: its loader and
	# its libraries. The Python must itself run on glibc 2.28 (python-build-standalone does).
	if ! PYTHONHOME=$("$python" -I -c 'import sys; print(sys.base_prefix)') "$root/lib/$multiarch/ld-2.28.so" \
		--library-path "$root/lib/$multiarch:$root/usr/lib/$multiarch" "$(realpath "$(command -v "$python")")" -I -B -c '
import ctypes, platform, sys
version = ctypes.CDLL(None).gnu_get_libc_version
version.restype = ctypes.c_char_p
assert version() == b"2.28", version()
sys.path.insert(0, sys.argv[1])
import incremental_python, incremental_watch
assert incremental_python.revision()["watch"] == incremental_watch.revision()
print(f"== the module loads on {platform.machine()} with glibc {version().decode()} (its own loader and libraries), every name bound at once")
' "$1"; then
		echo "wheel.sh: the module does not load with glibc 2.28, or $python does not run there (name one that does: PYO3_PYTHON)" >&2
		exit 70
	fi
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if [ "$mode" = root ]; then
	make_root
	echo "$root"
	exit 0
fi

if [ "$mode" = check ]; then
	[ "$(uname -m)" = "$target" ] || { echo "wheel.sh: ${checked##*/} is for $target, and this machine is $(uname -m)" >&2 && exit 64; }
	version=${checked##*/incremental_python-} version=${version%%-*}
	commit=${INCREMENTAL_COMMIT:-${version#*+g}} commit=${commit%.dirty}
	make_root
	layout_checks "$checked" "$work/in" "$version"
	if command -v readelf >/dev/null; then
		elf_checks "$work/in/incremental_python.abi3.so"
	else
		echo "== no readelf here: the build checked what the ELF files ask of glibc"
	fi
	machine_checks "$work/in" "$commit"
	echo "== $checked $(sha256sum "$checked" | cut -d' ' -f1): checked on $(uname -m)"
	exit 0
fi

out=$(mkdir -p "${out:-$here/target/wheels}" && cd "${out:-$here/target/wheels}" && pwd)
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
tar -C "$here/.." --exclude=target --exclude=__pycache__ --exclude='*.pyc' -cf - python engine observer | tar -C "$work" -xf -
sed -i "s/^dynamic = \[\"version\"\]$/version = \"$version\"/" "$work/python/pyproject.toml"
grep -q "^version = \"$version\"$" "$work/python/pyproject.toml" || { echo "wheel.sh: no version written in pyproject.toml" >&2; exit 70; }
export INCREMENTAL_COMMIT=$commit CARGO_TARGET_DIR=${CARGO_TARGET_DIR:-$here/target}
if [ "$target" = x86_64 ]; then
	# gcc and GNU ld against the root: Debian's gcc takes its own multiarch directory before the root's unless the root's come first.
	make_root
	cat >"$work/cc" <<EOF
#!/bin/sh
exec cc --sysroot="$root" -B"$root/usr/lib/$multiarch/" -L"$root/lib/$multiarch" -L"$root/usr/lib/$multiarch" "\$@"
EOF
	chmod +x "$work/cc"
	export CC=$work/cc CARGO_TARGET_X86_64_UNKNOWN_LINUX_GNU_LINKER=$work/cc
	(cd "$work/python" && maturin build --release --locked --target x86_64-unknown-linux-gnu --compatibility manylinux_2_28 \
		--auditwheel check -i "$python" --out "$work/wheels")
else
	# zig links against the glibc 2.28 that maturin names to it (aarch64-linux-gnu.2.28); no C compiler of the host takes part.
	PATH=$(zig_here):$PATH
	unset CC
	(cd "$work/python" && maturin build --release --locked --zig --target aarch64-unknown-linux-gnu --compatibility manylinux_2_28 \
		--auditwheel check -i "$python" --out "$work/wheels")
fi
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
layout_checks "$wheel" "$work/in" "$version"
elf_checks "$work/in/incremental_python.abi3.so"
if [ "$(uname -m)" = "$target" ]; then
	make_root
	machine_checks "$work/in" "$commit"
else
	echo "== built for $target on $(uname -m): \`wheel.sh --check WHEEL\` on a machine of $target loads it"
fi
cp "$wheel" "$out/"
echo "$out/${wheel##*/} $(sha256sum "$wheel" | cut -d' ' -f1) $(stat -c %s "$wheel") bytes"
